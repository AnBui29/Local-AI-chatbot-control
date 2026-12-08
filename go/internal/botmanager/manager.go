// Package botmanager is the only component allowed to spawn or kill workers.
package botmanager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/instancecfg"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

var ActiveStates = map[string]bool{"starting": true, "running": true, "stopping": true}

type WorkerHandle struct {
	BotID         string
	InstanceID    string
	Port          int
	Cmd           *exec.Cmd
	AuthLock      string
	StartedAt     time.Time
	LastHeartbeat time.Time
	StopRequested bool
	done          chan struct{}
	mu            sync.Mutex
	exited        bool
}

func (h *WorkerHandle) markStopRequested() {
	h.mu.Lock()
	h.StopRequested = true
	h.mu.Unlock()
}

func (h *WorkerHandle) stopWasRequested() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.StopRequested
}

func (h *WorkerHandle) setHeartbeat(at time.Time) {
	h.mu.Lock()
	h.LastHeartbeat = at
	h.mu.Unlock()
}

func (h *WorkerHandle) heartbeatAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.LastHeartbeat
}

func (h *WorkerHandle) Alive() bool {
	if h.done != nil {
		select {
		case <-h.done:
			return false
		default:
			return true
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.exited
}

type Manager struct {
	Settings *config.Settings
	DB       *store.DB
	Logger   *slog.Logger

	OnActivity         func(botID, status, reason string)
	OnLogin            func(botID, status, reason string)
	OnStartup          func(botID string, progress int, stage *string)
	OnIdentityConflict func(botID string, conflict map[string]any)

	GOWAPool *GOWAPool

	mu                  sync.Mutex
	handles             map[string]*WorkerHandle
	startInFlight       map[string]bool
	stopMonitor         chan struct{}
	monitorDone         chan struct{}
	client              *http.Client
	platformLock        sync.Mutex
	recoveryAt          map[string]time.Time
	loginAnnounced      map[string]bool
	loginFailureAt      map[string]time.Time
	proxyCheckAt        map[string]time.Time
	lastExpiryCheck     time.Time
	identityConflictKey map[string]string
	identityConflictAt  map[string]time.Time
}

func New(settings *config.Settings, db *store.DB, logger *slog.Logger) *Manager {
	return &Manager{
		Settings:            settings,
		DB:                  db,
		Logger:              logger,
		GOWAPool:            NewGOWAPool(settings, db),
		handles:             map[string]*WorkerHandle{},
		startInFlight:       map[string]bool{},
		client:              &http.Client{Timeout: 3 * time.Second},
		recoveryAt:          map[string]time.Time{},
		loginAnnounced:      map[string]bool{},
		loginFailureAt:      map[string]time.Time{},
		proxyCheckAt:        map[string]time.Time{},
		identityConflictKey: map[string]string{},
		identityConflictAt:  map[string]time.Time{},
	}
}

// beginStart marks one bot as having a start in flight. Concurrent callers lose
// the race and must reuse the acknowledgement instead of spawning again.
func (m *Manager) beginStart(botID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startInFlight == nil {
		m.startInFlight = map[string]bool{}
	}
	if m.startInFlight[botID] {
		return false
	}
	m.startInFlight[botID] = true
	return true
}

func (m *Manager) endStart(botID string) {
	m.mu.Lock()
	delete(m.startInFlight, botID)
	m.mu.Unlock()
}

func (m *Manager) StartMonitor() {

	m.mu.Lock()
	if m.stopMonitor != nil {
		m.mu.Unlock()
		return
	}
	m.stopMonitor = make(chan struct{})
	done := make(chan struct{})
	m.monitorDone = done
	m.mu.Unlock()
	go m.monitorLoop(m.stopMonitor, done)
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	handles := make([]*WorkerHandle, 0, len(m.handles))
	for _, handle := range m.handles {
		handles = append(handles, handle)
	}
	stop := m.stopMonitor
	done := m.monitorDone
	m.stopMonitor = nil
	m.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	var wg sync.WaitGroup
	for _, handle := range handles {
		wg.Add(1)
		go func(handle *WorkerHandle) {
			defer wg.Done()
			m.stopWorker(handle, true)
		}(handle)
	}
	wg.Wait()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	if m.GOWAPool != nil {
		m.GOWAPool.StopAll()
	}
}

// StartBot spawns the Go worker for a bot.
func (m *Manager) StartBot(botID string) (map[string]any, *apierr.Error) {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if expires := asString(bot["expires_at"]); expires != "" {
		if until, ok := store.ParseTime(expires); ok && !time.Now().UTC().Before(until) {
			return nil, apierr.Raise("BOT_EXPIRED", map[string]any{"expires_at": expires})
		}
	}
	instanceID := asString(bot["instance_id"])
	if asString(bot["platform"]) == "zalo" {
		switch zaloLoginMode(bot) {
		case "oa":
			return nil, apierr.Raise("ZALO_OA_CONTACT_ADMIN", map[string]any{
				"message": "Chế độ Zalo OA API chưa mở. Vui lòng liên hệ admin để được cấp quyền.",
			})
		case "token":
			token := secrets.New(m.Settings.Root).GetInstanceSecret(instanceID, secrets.ZaloBotTokenField)
			if strings.TrimSpace(token) == "" {
				return nil, apierr.Raise("ZALO_BOT_TOKEN_REQUIRED", map[string]any{
					"message": "Chưa có token Zalo Bot API. Chọn chế độ HTTPS và nhập token trước khi bật bot.",
				})
			}
		}
	}
	// Spam clicks must not queue more starts: the first request owns the start
	// and every duplicate gets the same "starting" acknowledgement.
	if !m.beginStart(botID) {
		return map[string]any{"activity_status": "starting", "instance_id": instanceID, "login_required": false}, nil
	}
	defer m.endStart(botID)
	if apiErr := m.ensureProxyReady(bot); apiErr != nil {
		return nil, apiErr
	}
	m.mu.Lock()
	delete(m.identityConflictKey, botID)
	delete(m.identityConflictAt, botID)
	m.mu.Unlock()
	current := asString(bot["activity_status"])
	if ActiveStates[current] {
		return map[string]any{"activity_status": current, "instance_id": instanceID, "login_required": false}, nil
	}
	loginRequired := m.resetSessionOnProxyChange(bot)
	_ = m.DB.ResetBotLoginFailures(botID)
	m.mu.Lock()
	delete(m.loginFailureAt, botID)
	m.mu.Unlock()
	if asString(bot["platform"]) == "whatsapp" {
		if server, apiErr := m.gowaForBot(bot); apiErr == nil {
			_ = server.EnsureRunning(15 * time.Second)
		}
	}
	m.mu.Lock()
	existing := m.handles[instanceID]
	m.mu.Unlock()
	if existing != nil && existing.Alive() {
		return map[string]any{"activity_status": "starting", "instance_id": instanceID, "login_required": loginRequired}, nil
	}
	acquired, err := m.DB.AcquireInstanceLock(instanceID, os.Getpid())
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if !acquired {
		return nil, apierr.Raise("INSTANCE_LOCKED", map[string]any{"instance_id": instanceID})
	}
	handle, apiErr := m.spawnWorker(botID, instanceID, bot)
	if apiErr != nil {
		_ = m.DB.ReleaseInstanceLock(instanceID)
		m.setActivity(botID, "error", "spawn_failed")
		return nil, apiErr
	}
	m.mu.Lock()
	m.handles[instanceID] = handle
	m.mu.Unlock()
	m.setActivity(botID, "starting", "start_requested")
	stage := "Đang khởi động worker"
	m.setStartup(botID, 0, &stage)
	m.touchEnabled(botID, true)
	return map[string]any{"activity_status": "starting", "instance_id": instanceID, "login_required": loginRequired}, nil
}

func (m *Manager) StopBot(botID string, force bool) (map[string]any, *apierr.Error) {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if (asString(bot["activity_status"]) == "disabled" || asString(bot["activity_status"]) == "stopped") && !force {
		return nil, apierr.Raise("BOT_NOT_RUNNING", map[string]any{"activity_status": asString(bot["activity_status"])})
	}
	pending, err := m.DB.ListBotPendingMessageIDs(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if len(pending) > 0 && !force {
		return nil, apierr.Raise("BOT_BUSY", map[string]any{
			"pending_count": len(pending), "pending_message_ids": pending,
		})
	}
	// Flip the status first: the sender re-reads it before every network call,
	// so any job that was already leased refuses to send from this point.
	m.setActivity(botID, "stopping", "stop_requested")
	if force {
		// The operator chose "stop now": fail every queued outbound row before
		// the worker is torn down so a restart cannot replay the backlog.
		if _, err := m.DB.CancelBotPendingMessages(botID, "BOT_STOPPED",
			"Bot đã được dừng trước khi tin nhắn được gửi."); err != nil {
			return nil, apierr.Unexpected(err)
		}
	}
	instanceID := asString(bot["instance_id"])
	m.mu.Lock()
	handle := m.handles[instanceID]
	m.mu.Unlock()
	if handle != nil {
		m.stopWorker(handle, false)
	}
	m.mu.Lock()
	delete(m.handles, instanceID)
	m.mu.Unlock()
	_ = m.DB.ReleaseInstanceLock(instanceID)
	m.removeAuthLock(instanceID)
	m.touchEnabled(botID, false)
	m.setActivity(botID, "stopped", "stopped")
	if asString(bot["login_status"]) != "logged_out" {
		m.setLogin(botID, "paused", "stopped")
	}
	return map[string]any{"activity_status": "stopped"}, nil
}

func (m *Manager) RestartBot(botID string) (map[string]any, *apierr.Error) {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	status := asString(bot["activity_status"])
	if status != "running" && status != "error" {
		return nil, apierr.Raise("BOT_NOT_RUNNING", map[string]any{"activity_status": status})
	}
	if status == "running" {
		if _, apiErr := m.StopBot(botID, true); apiErr != nil {
			return nil, apiErr
		}
	}
	return m.StartBot(botID)
}

func (m *Manager) RequestLogin(botID string) (map[string]any, *apierr.Error) {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if apiErr := m.ensureProxyReady(bot); apiErr != nil {
		return nil, apiErr
	}
	activity := asString(bot["activity_status"])
	if activity == "stopping" {
		return nil, apierr.Raise("BOT_NOT_RUNNING", map[string]any{"activity_status": activity})
	}
	started := false
	if activity == "stopped" || activity == "disabled" || activity == "error" {
		if _, apiErr := m.StartBot(botID); apiErr != nil {
			return nil, apiErr
		}
		started = true
	}
	m.setLogin(botID, "login_pending", "login_requested")
	m.mu.Lock()
	handle := m.handles[asString(bot["instance_id"])]
	m.mu.Unlock()
	if handle != nil && !started && activity == "running" {
		_, _ = m.postWorker(handle, "/login", map[string]any{}, 3*time.Second)
	}
	resultActivity := activity
	if started {
		resultActivity = "starting"
	}
	return map[string]any{"login_status": "login_pending", "activity_status": resultActivity}, nil
}

func (m *Manager) RequestLogout(botID string) (map[string]any, *apierr.Error) {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	m.mu.Lock()
	handle := m.handles[asString(bot["instance_id"])]
	m.mu.Unlock()
	if handle != nil {
		_, _ = m.postWorker(handle, "/logout", map[string]any{}, 5*time.Second)
	}
	m.clearAuthDir(asString(bot["instance_id"]))
	m.markLoggedOut(asString(bot["instance_id"]))
	m.setLogin(botID, "logged_out", "logout_requested")
	return map[string]any{"login_status": "logged_out"}, nil
}

func (m *Manager) Snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]any{}
	for instanceID, handle := range m.handles {
		out[instanceID] = map[string]any{
			"bot_id":         handle.BotID,
			"pid":            processID(handle),
			"port":           handle.Port,
			"alive":          handle.Alive(),
			"last_heartbeat": float64(handle.heartbeatAt().UnixNano()) / 1e9,
		}
	}
	return out
}

func (m *Manager) WorkerQR(instanceID string) ([]byte, string, *apierr.Error) {
	m.mu.Lock()
	handle := m.handles[instanceID]
	m.mu.Unlock()
	if handle == nil || !handle.Alive() {
		return nil, "", apierr.Raise("QR_EXPIRED", nil)
	}
	response, err := m.client.Get(fmt.Sprintf("http://127.0.0.1:%d/qr", handle.Port))
	if err != nil {
		return nil, "", apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": err.Error()})
	}
	defer response.Body.Close()
	if response.StatusCode == 410 {
		return nil, "", apierr.Raise("QR_EXPIRED", nil)
	}
	if response.StatusCode != 200 {
		return nil, "", apierr.Raise("WORKER_UNAVAILABLE", nil)
	}
	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "image/png"
	}
	data := make([]byte, 0, 64*1024)
	buf := make([]byte, 32*1024)
	for {
		n, err := response.Body.Read(buf)
		if n > 0 {
			data = append(data, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	return data, contentType, nil
}

func (m *Manager) RequestQRRefresh(instanceID string) map[string]any {
	m.mu.Lock()
	handle := m.handles[instanceID]
	m.mu.Unlock()
	if handle == nil || !handle.Alive() {
		return nil
	}
	result, _ := m.postWorker(handle, "/qr/refresh", map[string]any{}, 5*time.Second)
	return result
}

func (m *Manager) WorkerState(instanceID string) map[string]any {
	m.mu.Lock()
	handle := m.handles[instanceID]
	m.mu.Unlock()
	if handle == nil || !handle.Alive() {
		return nil
	}
	response, err := m.client.Get(fmt.Sprintf("http://127.0.0.1:%d/status", handle.Port))
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
		return nil
	}
	return out
}

func (m *Manager) Handle(botID, instanceID string) *WorkerHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	handle := m.handles[instanceID]
	if handle == nil || handle.BotID != botID {
		return nil
	}
	return handle
}

// --- internals ------------------------------------------------------------

func (m *Manager) spawnWorker(botID, instanceID string, bot store.Row) (*WorkerHandle, *apierr.Error) {
	instanceDir := filepath.Join(m.Settings.BotsDir, instanceID)
	if apiErr := m.ensureBotJSON(instanceDir, instanceID, bot); apiErr != nil {
		return nil, apiErr
	}
	authDir := filepath.Join(instanceDir, "auth")
	authLock, apiErr := m.acquireAuthLock(authDir, instanceID)
	if apiErr != nil {
		return nil, apiErr
	}
	port := asInt(bot["worker_port"])
	if port > 0 && portInUse(port) {
		_ = os.Remove(authLock)
		return nil, apierr.Raise("PORT_IN_USE", map[string]any{"port": port})
	}
	logDir := filepath.Join(instanceDir, "logs")
	_ = os.MkdirAll(logDir, 0o755)
	logFile, err := os.OpenFile(filepath.Join(logDir, "worker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		_ = os.Remove(authLock)
		return nil, apierr.Unexpected(err)
	}
	command := exec.Command(m.Settings.WorkerBin, "--instance", instanceID, "--port", fmt.Sprint(port))
	command.Dir = m.Settings.Root
	command.Stdout = logFile
	command.Stderr = logFile
	command.Env = append(os.Environ(),
		"BOT_INSTANCE_ID="+instanceID,
		"BOT_ROOT="+m.Settings.Root,
		"BOT_PORT="+fmt.Sprint(port),
		// The worker pushes /inbound back to this Control Plane; pin the URL to
		// the port we actually listen on instead of relying on the 3000 default
		// (connector_worker.py:53) so a non-default CONTROL_PLANE_PORT still
		// delivers inbound events.
		"CONTROL_PLANE_INTERNAL_URL="+m.internalURL(),
		"PUBLIC_WEBHOOK_BASE_URL="+m.Settings.PublicWebhookBaseURL,
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)
	ownerProxy, _, apiErr := m.proxyForBot(bot)
	if apiErr != nil {
		logFile.Close()
		_ = os.Remove(authLock)
		return nil, apiErr
	}
	for key, value := range ownerProxy.Env() {
		command.Env = setEnv(command.Env, key, value)
	}
	platformName := asString(bot["platform"])
	if platformName == "whatsapp" {
		server, apiErr := m.gowaForBot(bot)
		if apiErr != nil {
			logFile.Close()
			_ = os.Remove(authLock)
			return nil, apiErr
		}
		secret, secretErr := m.webhookSecret(instanceID, "whatsapp")
		if secretErr != nil {
			logFile.Close()
			_ = os.Remove(authLock)
			return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": secretErr.Error()})
		}
		command.Env = server.ExportEnv(
			command.Env,
			instanceID,
			m.internalURL()+"/api/webhooks/whatsapp/gowa",
			secret,
		)
	}
	if platformName == "zalo" {
		// The zca-js connector forwards inbound events to
		// /api/webhooks/zalo with this shared token.
		secret, secretErr := m.webhookSecret(instanceID, "zalo")
		if secretErr != nil {
			logFile.Close()
			_ = os.Remove(authLock)
			return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": secretErr.Error()})
		}
		command.Env = setEnv(command.Env, "ZALO_JS_SECRET", secret)
		mode := zaloLoginMode(bot)
		command.Env = setEnv(command.Env, "ZALO_LOGIN_MODE", mode)
		if mode == "token" {
			token := secrets.New(m.Settings.Root).GetInstanceSecret(instanceID, secrets.ZaloBotTokenField)
			if strings.TrimSpace(token) == "" {
				logFile.Close()
				_ = os.Remove(authLock)
				return nil, apierr.Raise("ZALO_BOT_TOKEN_REQUIRED", map[string]any{
					"message": "Chưa có token Zalo Bot API. Chọn chế độ HTTPS và nhập token trước khi bật bot.",
				})
			}
			command.Env = setEnv(command.Env, "ZALO_BOT_TOKEN", token)
		}
	}
	configureProcess(command)
	if err := command.Start(); err != nil {
		logFile.Close()
		_ = os.Remove(authLock)
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": err.Error()})
	}
	handle := &WorkerHandle{
		BotID:         botID,
		InstanceID:    instanceID,
		Port:          port,
		Cmd:           command,
		AuthLock:      authLock,
		StartedAt:     time.Now(),
		LastHeartbeat: time.Now(),
		done:          make(chan struct{}),
	}
	// The handle must exist before the waiter closes done: Alive() relies on
	// that channel, and without it a worker that exits on its own looks alive
	// until the stop grace expires.
	go func() {
		_ = command.Wait()
		close(handle.done)
		logFile.Close()
	}()
	return handle, nil
}

func zaloLoginMode(bot store.Row) string {
	mode := strings.ToLower(strings.TrimSpace(asString(bot["login_mode"])))
	switch mode {
	case "qr", "token", "oa":
		return mode
	default:
		return "qr"
	}
}

// ensureBotJSON writes the instance configuration the worker loads before it
// starts. Boot only mirrors an existing bot.json, so a fresh install (or a lost
// data/bots directory) would otherwise make every start fail with
// "Không tìm thấy cấu hình bot". An existing file is never rewritten.
func (m *Manager) ensureBotJSON(instanceDir, instanceID string, bot store.Row) *apierr.Error {
	document := instancecfg.DefaultDocument(instancecfg.BotDefaults{
		InstanceID:  instanceID,
		Name:        asString(bot["name"]),
		Platform:    asString(bot["platform"]),
		Transport:   asString(bot["transport"]),
		LoginStatus: asString(bot["login_status"]),
		OwnerID:     asString(bot["owner_id"]),
		AuthDir:     asString(bot["auth_dir"]),
		Enabled:     truthyValue(bot["enabled"]),
		WorkerPort:  asInt(bot["worker_port"]),
	})
	if _, err := instancecfg.WriteBotJSONIfMissing(instanceDir, document); err != nil {
		return apierr.Unexpected(err)
	}
	cfg, loadErr := instancecfg.Load(instanceID, m.Settings.Root)
	if loadErr != nil {
		return apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": loadErr.Error()})
	}
	if err := instancecfg.EnsureInstanceLayout(instanceDir, m.Settings.Root, cfg.Raw); err != nil {
		return apierr.Unexpected(err)
	}
	return nil
}

func truthyValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed == "1" || strings.EqualFold(typed, "true")
	}
	return false
}

func (m *Manager) stopWorker(handle *WorkerHandle, hard bool) {
	handle.markStopRequested()
	if !hard && handle.Alive() {
		_, _ = m.postWorker(handle, "/stop", map[string]any{}, 2*time.Second)
		deadline := time.Now().Add(time.Duration(m.Settings.WorkerStopGraceSeconds) * time.Second)
		for handle.Alive() && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
		}
	}
	// handle.Alive() only knows whether the supervisor goroutine already reaped
	// the child. Ask the OS before forcing a kill: otherwise a worker that has
	// just exited gets a pointless taskkill (exit status 1) and a bogus
	// bot.worker_killed warning.
	if m.workerProcessAlive(handle) {
		if err := terminateProcessTree(handle.Cmd); err != nil && m.Logger != nil {
			m.Logger.Warn("bot.worker.terminate_failed", "instance_id", handle.InstanceID, "error", err)
		}
		_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.worker_killed", "warning",
			fmt.Sprintf("Worker %s không thoát trong %d giây nên bị kill cứng.",
				handle.InstanceID, m.Settings.WorkerStopGraceSeconds))
	}
	// Wait for the supervisor to reap the child before releasing the instance
	// lock: otherwise an immediate RestartBot can hit PORT_IN_USE.
	if handle.done != nil {
		select {
		case <-handle.done:
		case <-time.After(2 * time.Second):
		}
	}
	handle.mu.Lock()
	handle.exited = true
	handle.mu.Unlock()
	_ = os.Remove(handle.AuthLock)
}

// workerProcessAlive reports whether the spawned process still exists.
func (m *Manager) workerProcessAlive(handle *WorkerHandle) bool {
	if !handle.Alive() {
		return false
	}
	if handle.Cmd == nil || handle.Cmd.Process == nil {
		return false
	}
	return processAlive(handle.Cmd.Process.Pid)
}

// internalURL is the loopback base URL workers use to call back into the
// Control Plane.
func (m *Manager) internalURL() string {
	host := m.Settings.Host
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d", host, m.Settings.Port)
}

// webhookSecret is the shared secret platform connectors use to authenticate
// inbound webhook deliveries. Fresh databases get one generated here so
// verification is always possible; a missing secret fails closed in the
// webhook service.
func (m *Manager) webhookSecret(instanceID, platformName string) (string, error) {
	webSecrets := secrets.New(m.Settings.Root)
	if existing := webSecrets.GetWebhookSecret(instanceID, platformName); existing != "" {
		return existing, nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate %s webhook secret: %w", platformName, err)
	}
	value := hex.EncodeToString(raw)
	if err := webSecrets.SetWebhookSecret(instanceID, platformName, value); err != nil {
		return "", fmt.Errorf("store %s webhook secret: %w", platformName, err)
	}
	return value, nil
}

func (m *Manager) monitorLoop(stop <-chan struct{}, done chan struct{}) {
	defer close(done)
	base := time.Duration(m.Settings.WorkerHeartbeatSeconds) * time.Second / 2
	if base < time.Second {
		base = time.Second
	}
	for {
		select {
		case <-stop:
			return
		case <-time.After(m.pollInterval(base)):
		}
		now := time.Now()
		m.enforceBotExpiry(now)
		m.mu.Lock()
		handles := make([]*WorkerHandle, 0, len(m.handles))
		for _, handle := range m.handles {
			handles = append(handles, handle)
		}
		m.mu.Unlock()
		if len(handles) == 0 {
			continue
		}

		// Probe in parallel: a dead worker answered only after its 3s timeout,
		// so a serial loop made a 20-bot fleet look like a 30s stall and
		// triggered bogus start_timeout events.
		type probe struct {
			handle  *WorkerHandle
			payload map[string]any
			ok      bool
		}
		results := make([]probe, len(handles))
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for index, handle := range handles {
			wg.Add(1)
			go func(index int, handle *WorkerHandle) {
				defer wg.Done()
				sem <- struct{}{}
				payload, ok := m.getHeartbeat(handle)
				<-sem
				results[index] = probe{handle: handle, payload: payload, ok: ok}
			}(index, handle)
		}
		wg.Wait()

		for _, result := range results {
			handle := result.handle
			bot, err := m.DB.GetBotRaw(handle.BotID)
			if err != nil || bot == nil {
				continue
			}
			status := asString(bot["activity_status"])
			login := asString(bot["login_status"])
			if status == "running" && (login == "reconnecting" || login == "auth_error" || login == "login_pending") {
				m.recoverPlatformServer(bot)
			}
			if !handle.Alive() {
				m.handleExit(handle, nil, "")
				continue
			}
			if result.ok {
				handle.setHeartbeat(now)
				m.applyHeartbeat(handle, result.payload)
				continue
			}
			if now.Sub(handle.StartedAt) > time.Duration(m.Settings.WorkerStartTimeoutSeconds)*time.Second {
				if handle.stopWasRequested() || status == "stopping" {
					// A stop is in flight; the exit will be reported by StopBot.
					continue
				}
				m.handleExit(handle, nil, "start_timeout")
			} else if now.Sub(handle.heartbeatAt()) > 30*time.Second {
				_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.heartbeat_missed", "warning",
					fmt.Sprintf("Worker %s không gửi heartbeat trong 30 giây.", handle.InstanceID))
				handle.setHeartbeat(now)
			}
		}
	}
}

func (m *Manager) pollInterval(base time.Duration) time.Duration {
	m.mu.Lock()
	handles := make([]*WorkerHandle, 0, len(m.handles))
	for _, handle := range m.handles {
		handles = append(handles, handle)
	}
	m.mu.Unlock()
	for _, handle := range handles {
		bot, _ := m.DB.GetBotRaw(handle.BotID)
		if bot != nil && asString(bot["activity_status"]) == "starting" {
			return time.Second
		}
	}
	return base
}

func (m *Manager) handleExit(handle *WorkerHandle, exitCode *int, reason string) {
	m.mu.Lock()
	current, present := m.handles[handle.InstanceID]
	if !present || current != handle {
		// A restart may already have registered a newer handle for this
		// instance; deleting it here would orphan that worker.
		m.mu.Unlock()
		return
	}
	delete(m.handles, handle.InstanceID)
	m.mu.Unlock()
	_ = os.Remove(handle.AuthLock)
	_ = m.DB.ReleaseInstanceLock(handle.InstanceID)
	// An operator- or scheduler-requested stop is not a crash: the worker was
	// asked to exit and did so. Without this carve-out a graceful stop can look
	// like "start_timeout"/"worker_crash" when the supervisor sees the process
	// end before StopBot finishes its own bookkeeping.
	bot, _ := m.DB.GetBotRaw(handle.BotID)
	status := ""
	if bot != nil {
		status = asString(bot["activity_status"])
	}
	if handle.stopWasRequested() || status == "stopping" {
		m.setActivity(handle.BotID, "stopped", "stopped")
		_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.worker_exited", "info",
			fmt.Sprintf("Worker %s đã dừng theo yêu cầu.", handle.InstanceID))
		return
	}
	severity := "info"
	if exitCode == nil && handle.Cmd != nil && handle.Cmd.ProcessState != nil {
		code := handle.Cmd.ProcessState.ExitCode()
		exitCode = &code
	}
	var message string
	if reason == "start_timeout" {
		message = fmt.Sprintf("Worker %s không báo sẵn sàng trong %d giây.",
			handle.InstanceID, m.Settings.WorkerStartTimeoutSeconds)
		m.setActivity(handle.BotID, "error", "start_timeout")
		severity = "error"
	} else if exitCode == nil || *exitCode == 0 {
		message = fmt.Sprintf("Worker %s đã thoát.", handle.InstanceID)
		m.setActivity(handle.BotID, "stopped", "worker_exit")
	} else {
		message = fmt.Sprintf("Worker %s crash với exit code %d.", handle.InstanceID, *exitCode)
		m.setActivity(handle.BotID, "error", "worker_crash")
		severity = "error"
	}
	_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.worker_exited", severity, message)
}

func (m *Manager) applyHeartbeat(handle *WorkerHandle, payload map[string]any) {
	reported := asString(payload["instance_id"])
	if reported != handle.InstanceID {
		_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.worker_identity_mismatch", "error",
			fmt.Sprintf("Worker báo instance %q nhưng được spawn cho %q.", reported, handle.InstanceID))
		m.stopWorker(handle, true)
		m.handleExit(handle, nil, "identity_mismatch")
		return
	}
	_ = m.DB.HeartbeatInstanceLock(handle.InstanceID, os.Getpid())
	bot, _ := m.DB.GetBotRaw(handle.BotID)
	if bot == nil {
		return
	}
	if asString(payload["activity_status"]) == "running" && asString(bot["activity_status"]) != "running" {
		m.setActivity(handle.BotID, "running", "heartbeat_ok")
	}
	if progress, ok := payload["startup_progress"].(float64); ok {
		var stage *string
		if value, ok := payload["startup_stage"].(string); ok {
			stage = &value
		}
		m.setStartup(handle.BotID, int(progress), stage)
	}
	if login := asString(payload["login_status"]); login != "" {
		// Always pass through: setLogin de-duplicates, but it must still announce
		// the first "connected" of this process even when the DB already held
		// that status across a restart. Otherwise RequeueBacklog never runs and
		// messages received while the app was down stay unanswered.
		m.setLogin(handle.BotID, login, "worker_report")
		if login == "auth_error" && asString(bot["activity_status"]) == "running" {
			m.noteLoginFailure(handle.BotID, time.Now())
		}
	}
	if identity, ok := payload["platform_identity"].(map[string]any); ok {
		m.applyPlatformIdentity(handle, bot, identity)
	}
}

// applyPlatformIdentity binds the account reported by the worker to this bot.
// A cross-account conflict (another web account already holds the account)
// forces this bot to logout and stop. When the holder belongs to the same web
// account, the binding moves to this bot and the previous bot is stopped.
func (m *Manager) applyPlatformIdentity(handle *WorkerHandle, bot store.Row, identity map[string]any) {
	key := strings.TrimSpace(asString(identity["key"]))
	if key == "" {
		return
	}
	platformName := asString(bot["platform"])
	displayName := strings.TrimSpace(asString(identity["display_name"]))
	if displayName == "" && platformName == "messenger" {
		// Graph metadata can be unavailable while the Page token is still the
		// right one; the Page name saved when it was picked fills the gap.
		if page, ok, err := m.DB.MessengerPage(key); err == nil && ok {
			displayName = strings.TrimSpace(page.PageName)
		}
	}
	phone := strings.TrimSpace(asString(identity["phone"]))
	// A bot already being stopped must not take a binding back while a
	// same-owner move is in progress.
	if asString(bot["activity_status"]) == "stopping" {
		return
	}
	_, conflict, err := m.DB.ClaimPlatformIdentity(handle.BotID, platformName, key, displayName, phone, "{}")
	if err != nil {
		if m.Logger != nil {
			m.Logger.Warn("identity claim failed", "bot_id", handle.BotID, "error", err)
		}
		return
	}
	if conflict == nil {
		m.mu.Lock()
		delete(m.identityConflictKey, handle.BotID)
		delete(m.identityConflictAt, handle.BotID)
		m.mu.Unlock()
		return
	}
	if conflict.SameOwner {
		m.moveSameOwnerIdentity(handle, bot, platformName, key, displayName, phone, conflict)
		return
	}
	m.reportIdentityConflict(handle, platformName, key, displayName, phone, conflict)
}

// moveSameOwnerIdentity transfers a binding between two bots of the same web
// account. The previous bot is stopped and logged out so only one bot keeps the
// platform login, then the binding is moved and the conflict is cleared.
func (m *Manager) moveSameOwnerIdentity(handle *WorkerHandle, bot store.Row, platformName, key, displayName, phone string, conflict *store.IdentityConflict) {
	holderID := conflict.HolderBotID
	if holderID == "" || holderID == handle.BotID {
		return
	}
	m.setActivity(holderID, "stopping", "identity_moved")
	go func(previous string) {
		_, _ = m.RequestLogout(previous)
		_, _ = m.StopBot(previous, true)
		_ = m.DB.ClearBotIdentityConflict(previous)
	}(holderID)
	if err := m.DB.ReleasePlatformIdentity(holderID, platformName, key, "owner_reuse"); err != nil {
		if m.Logger != nil {
			m.Logger.Warn("identity move release failed", "bot_id", holderID, "error", err)
		}
		return
	}
	_, retryConflict, err := m.DB.ClaimPlatformIdentity(handle.BotID, platformName, key, displayName, phone, "{}")
	if err != nil {
		if m.Logger != nil {
			m.Logger.Warn("identity move claim failed", "bot_id", handle.BotID, "error", err)
		}
		return
	}
	if retryConflict != nil {
		if retryConflict.SameOwner {
			// Another same-owner bot won the race; retry on the next heartbeat.
			return
		}
		m.reportIdentityConflict(handle, platformName, key, displayName, phone, retryConflict)
		return
	}
	m.mu.Lock()
	delete(m.identityConflictKey, handle.BotID)
	delete(m.identityConflictAt, handle.BotID)
	m.mu.Unlock()
	_ = m.DB.ClearBotIdentityConflict(handle.BotID)
	_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.identity_moved", "info",
		fmt.Sprintf("Tài khoản %s %q đã được chuyển từ bot %q sang bot này vì cùng tài khoản web.",
			platformDisplayName(platformName), displayNameOrKey(displayName, key), conflict.HolderBotName))
	_ = m.DB.AddEvent(jsonx.NewID("e"), holderID, "bot.identity_moved", "info",
		fmt.Sprintf("Tài khoản %s %q đã được chuyển sang bot %q.",
			platformDisplayName(platformName), displayNameOrKey(displayName, key), asString(bot["name"])))
}

// reportIdentityConflict records a cross-account conflict and stops this bot.
func (m *Manager) reportIdentityConflict(handle *WorkerHandle, platformName, key, displayName, phone string, conflict *store.IdentityConflict) {
	conflictKey := platformName + "|" + key + "|" + conflict.HolderBotID
	m.mu.Lock()
	lastKey := m.identityConflictKey[handle.BotID]
	lastAt := m.identityConflictAt[handle.BotID]
	if lastKey == conflictKey && time.Since(lastAt) < 30*time.Second {
		m.mu.Unlock()
		return
	}
	m.identityConflictKey[handle.BotID] = conflictKey
	m.identityConflictAt[handle.BotID] = time.Now()
	m.mu.Unlock()

	message := fmt.Sprintf(
		"Tài khoản %s %q đã được đăng nhập ở ứng dụng khác. Bot này đã bị đăng xuất để tránh dùng chung tài khoản.",
		platformDisplayName(platformName), displayNameOrKey(displayName, key))
	payload := map[string]any{
		"message":         message,
		"platform":        platformName,
		"identity_key":    key,
		"display_name":    displayName,
		"phone":           phone,
		"holder_bot_id":   conflict.HolderBotID,
		"holder_owner":    conflict.HolderOwner,
		"holder_owner_id": conflict.HolderOwnerID,
	}
	if encoded, err := jsonx.Marshal(payload); err == nil {
		_ = m.DB.SetBotIdentityConflict(handle.BotID, string(encoded))
	}
	_ = m.DB.AddEvent(jsonx.NewID("e"), handle.BotID, "bot.identity_conflict", "error", message)
	if m.OnIdentityConflict != nil {
		m.OnIdentityConflict(handle.BotID, payload)
	}
	go func(botID string) {
		_, _ = m.RequestLogout(botID)
		_, _ = m.StopBot(botID, true)
		m.setLogin(botID, "auth_error", "identity_conflict")
	}(handle.BotID)
}

func platformDisplayName(name string) string {
	switch name {
	case "zalo":
		return "Zalo"
	case "messenger":
		return "Messenger"
	case "whatsapp":
		return "WhatsApp"
	}
	return name
}

func displayNameOrKey(displayName, key string) string {
	if strings.TrimSpace(displayName) != "" {
		return displayName
	}
	return key
}

// enforceBotExpiry turns off bots whose 30-day lifetime has elapsed. It runs
// from the monitor loop at most once every 30 seconds.
func (m *Manager) enforceBotExpiry(now time.Time) {
	m.mu.Lock()
	if !m.lastExpiryCheck.IsZero() && now.Sub(m.lastExpiryCheck) < 30*time.Second {
		m.mu.Unlock()
		return
	}
	m.lastExpiryCheck = now
	m.mu.Unlock()
	bots, err := m.DB.ExpiredBots(now)
	if err != nil {
		return
	}
	for _, bot := range bots {
		botID := asString(bot["id"])
		_, _ = m.StopBot(botID, true)
		_ = m.DB.DisableBot(botID, "Bot hết hạn 30 ngày")
		_ = m.DB.AddEvent(jsonx.NewID("e"), botID, "bot.expired", "warning",
			fmt.Sprintf("Bot %q đã hết hạn 30 ngày và được tắt. Gia hạn trong Hạn mức bot để bật lại.", asString(bot["name"])))
	}
}

// noteLoginFailure counts one failed login attempt, debounced so the 10s
// heartbeat cannot burn all five retries in under a minute.
func (m *Manager) noteLoginFailure(botID string, now time.Time) {
	m.mu.Lock()
	last := m.loginFailureAt[botID]
	if !last.IsZero() && now.Sub(last) < 15*time.Second {
		m.mu.Unlock()
		return
	}
	m.loginFailureAt[botID] = now
	m.mu.Unlock()
	count, err := m.DB.IncrementBotLoginFailure(botID)
	if err != nil {
		return
	}
	if count == store.BotLoginFailureLimit {
		go m.disableAfterLoginFailures(botID, count)
	}
}

func (m *Manager) disableAfterLoginFailures(botID string, count int) {
	_, _ = m.StopBot(botID, true)
	_ = m.DB.DisableBot(botID, fmt.Sprintf("Đăng nhập thất bại %d lần", count))
	_ = m.DB.AddEvent(jsonx.NewID("e"), botID, "bot.login_failed_off", "warning",
		fmt.Sprintf("Bot đã tắt sau %d lần đăng nhập thất bại liên tiếp. Bấm Bật để thử lại từ đầu.", count))
}

func (m *Manager) getHeartbeat(handle *WorkerHandle) (map[string]any, bool) {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/heartbeat", handle.Port))
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

func (m *Manager) postWorker(handle *WorkerHandle, path string, payload map[string]any, timeout time.Duration) (map[string]any, error) {
	body, _ := jsonx.Marshal(payload)
	client := &http.Client{Timeout: timeout}
	request, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", handle.Port, path), strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(response.Body).Decode(&out)
	return out, nil
}

func (m *Manager) gowaForBot(bot store.Row) (*GOWAServer, *apierr.Error) {
	if m.GOWAPool == nil {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{
			"reason": "Chưa cấu hình GOWA cho proxy này.",
		})
	}
	value, proxyID, apiErr := m.proxyForBot(bot)
	if apiErr != nil {
		return nil, apiErr
	}
	return m.GOWAPool.ForProxy(proxyID, value)
}

func (m *Manager) proxyForBot(bot store.Row) (proxy.Proxy, string, *apierr.Error) {
	record, value, ok, err := m.DB.VerifiedProxyForBot(bot)
	if err != nil {
		return proxy.Proxy{}, "", apierr.Unexpected(err)
	}
	if !ok {
		return proxy.Proxy{}, "", apierr.Raise("PROXY_REQUIRED", map[string]any{
			"message": "Bot chưa có proxy đã xác minh. Chọn proxy trong cấu hình bot.",
		})
	}
	if asString(bot["proxy_id"]) == "" && record.ID != "" {
		if _, err := m.DB.Exec("UPDATE bots SET proxy_id = ?, updated_at = ? WHERE id = ?",
			record.ID, jsonx.Now(), asString(bot["id"])); err == nil {
			bot["proxy_id"] = record.ID
		}
	}
	return value, record.ID, nil
}

// ResetProxyGOWA drops the proxy's gateway so the next start uses the new value.
func (m *Manager) ResetProxyGOWA(proxyID string) {
	if m.GOWAPool != nil {
		m.GOWAPool.Invalidate(proxyID)
	}
}

func (m *Manager) ensureProxyReady(bot store.Row) *apierr.Error {
	record, value, ok, err := m.DB.VerifiedProxyForBot(bot)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !ok {
		return apierr.Raise("PROXY_REQUIRED", map[string]any{
			"message": "Proxy của bot đã hết hạn hoặc chưa xác minh. Cập nhật proxy trước khi bật bot.",
		})
	}
	m.mu.Lock()
	checked := m.proxyCheckAt[record.ID]
	m.mu.Unlock()
	if time.Since(checked) < 2*time.Minute {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	check, checkErr := proxy.Check(ctx, value, 8*time.Second)
	if checkErr != nil {
		m.failProxy(record, checkErr)
		return apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": "Proxy của bot đang không hoạt động: " + checkErr.Error(),
		})
	}
	_ = m.DB.MarkProxyVerified(record.ID, check)
	m.mu.Lock()
	m.proxyCheckAt[record.ID] = time.Now()
	m.mu.Unlock()
	return nil
}

func (m *Manager) WatchProxies(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	// Give the host network a moment after a restart. Checking immediately used
	// to mark working proxies as failed (and stop their bots) while the network
	// or the old bot sessions were still settling.
	select {
	case <-time.After(15 * time.Second):
	case <-ctx.Done():
		return
	}
	m.checkAllProxies(ctx, 2)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.checkAllProxies(ctx, 1)
		}
	}
}

func (m *Manager) checkAllProxies(ctx context.Context, attempts int) {
	records, err := m.DB.ListActiveProxyRecords()
	if err != nil {
		return
	}
	for _, record := range records {
		value, ok := record.Value()
		if !ok {
			continue
		}
		check, checkErr := m.checkProxyWithRetry(ctx, value, 12*time.Second, attempts)
		if checkErr != nil {
			m.failProxy(record, checkErr)
			continue
		}
		_ = m.DB.MarkProxyVerified(record.ID, check)
		m.mu.Lock()
		m.proxyCheckAt[record.ID] = time.Now()
		m.mu.Unlock()
	}
}

func (m *Manager) checkProxyWithRetry(ctx context.Context, value proxy.Proxy, timeout time.Duration, attempts int) (proxy.CheckResult, error) {
	if attempts < 1 {
		attempts = 1
	}
	var result proxy.CheckResult
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				return proxy.CheckResult{}, ctx.Err()
			}
		}
		checkCtx, cancel := context.WithTimeout(ctx, timeout)
		result, lastErr = proxy.Check(checkCtx, value, timeout)
		cancel()
		if lastErr == nil {
			return result, nil
		}
	}
	return result, lastErr
}

func (m *Manager) failProxy(record store.ProxyRecord, failure error) {
	wasFailed := record.Status == "failed"
	_ = m.DB.MarkProxyFailed(record.ID, failure.Error())
	if m.GOWAPool != nil {
		m.GOWAPool.Invalidate(record.ID)
	}
	rows, err := m.DB.Query(
		"SELECT b.id, b.name, u.username FROM bots b LEFT JOIN users u ON u.id = b.owner_id "+
			"WHERE b.proxy_id = ? AND b.deleted_at IS NULL "+
			"AND b.activity_status IN ('running','starting','stopping')", record.ID)
	if err != nil {
		return
	}
	notified := false
	for _, row := range rows {
		botID := asString(row["id"])
		_, _ = m.StopBot(botID, true)
		description := fmt.Sprintf(
			"Proxy %q không hoạt động (%v). Bot %q đã tạm dừng. Tài khoản: @%s",
			record.Label, failure, asString(row["name"]), asString(row["username"]))
		_ = m.DB.AddEvent(m.DB.NewEventID(), botID, "proxy.expired", "error", description)
		notified = true
	}
	if notified || wasFailed {
		return
	}
	first, err := m.DB.QueryOne(
		"SELECT b.id, b.name, u.username FROM bots b LEFT JOIN users u ON u.id = b.owner_id "+
			"WHERE b.proxy_id = ? AND b.deleted_at IS NULL ORDER BY b.created_at LIMIT 1", record.ID)
	if err != nil || first == nil {
		return
	}
	description := fmt.Sprintf(
		"Proxy %q không hoạt động (%v). Tài khoản: @%s",
		record.Label, failure, asString(first["username"]))
	_ = m.DB.AddEvent(m.DB.NewEventID(), asString(first["id"]), "proxy.expired", "error", description)
}

// resetSessionOnProxyChange clears a Zalo QR session created through a
// different proxy. The zca-js login is bound to the proxy exit IP, so starting
// with a new proxy must go back through the QR flow instead of trying the old
// session. Token mode keeps its token and any other platform keeps its session.
func (m *Manager) resetSessionOnProxyChange(bot store.Row) bool {
	if asString(bot["platform"]) != "zalo" || zaloLoginMode(bot) != "qr" {
		return false
	}
	botID := asString(bot["id"])
	instanceID := asString(bot["instance_id"])
	proxyID := strings.TrimSpace(asString(bot["proxy_id"]))
	loginProxyID := strings.TrimSpace(asString(bot["login_proxy_id"]))
	if loginProxyID == "" {
		if asString(bot["login_status"]) != "logged_out" {
			_, _ = m.DB.Exec("UPDATE bots SET login_proxy_id = ?, updated_at = ? WHERE id = ?",
				proxyID, jsonx.Now(), botID)
		}
		return false
	}
	if loginProxyID == proxyID {
		return false
	}
	if _, err := m.DB.Exec(
		"UPDATE bots SET login_status = 'logged_out', login_proxy_id = '', startup_progress = 0, "+
			"startup_stage = NULL, login_failures = 0, identity_conflict_json = '', updated_at = ? WHERE id = ?",
		jsonx.Now(), botID); err != nil {
		return false
	}
	m.clearAuthDir(instanceID)
	_ = m.DB.ReleasePlatformIdentitiesForBot(botID, "zalo", "proxy_changed")
	m.mu.Lock()
	delete(m.loginAnnounced, botID)
	m.mu.Unlock()
	return true
}

// EnsureGOWAForBot starts the owner's WhatsApp gateway before a login request.
func (m *Manager) EnsureGOWAForBot(botID string) *apierr.Error {
	bot, err := m.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if asString(bot["platform"]) != "whatsapp" {
		return nil
	}
	server, apiErr := m.gowaForBot(bot)
	if apiErr != nil {
		return apiErr
	}
	if !server.EnsureRunning(15 * time.Second) {
		return apierr.Raise("WORKER_UNAVAILABLE", map[string]any{
			"reason": "Không khởi động được GOWA cho tài khoản này.",
		})
	}
	return nil
}

func (m *Manager) recoverPlatformServer(bot store.Row) {
	if asString(bot["platform"]) != "whatsapp" || m.GOWAPool == nil {
		return
	}
	key := "whatsapp:" + asString(bot["owner_id"])
	m.platformLock.Lock()
	last := m.recoveryAt[key]
	if time.Since(last) < 30*time.Second {
		m.platformLock.Unlock()
		return
	}
	m.recoveryAt[key] = time.Now()
	m.platformLock.Unlock()
	go func() {
		if server, apiErr := m.gowaForBot(bot); apiErr == nil {
			_ = server.EnsureRunning(15 * time.Second)
		}
	}()
}

// --- callbacks ------------------------------------------------------------

func (m *Manager) setActivity(botID, status, reason string) {
	bot, _ := m.DB.GetBotRaw(botID)
	previous := ""
	if bot != nil {
		previous = asString(bot["activity_status"])
	}
	if previous == status {
		return
	}
	_ = m.DB.SetActivityStatus(botID, status)
	if m.OnActivity != nil {
		m.OnActivity(botID, status, reason)
	}
	if status == "disabled" || status == "stopped" || status == "error" {
		m.setStartup(botID, 0, nil)
	}
}

func (m *Manager) setLogin(botID, status, reason string) {
	bot, _ := m.DB.GetBotRaw(botID)
	changed := bot == nil || asString(bot["login_status"]) != status
	m.mu.Lock()
	announced := m.loginAnnounced[botID]
	if status == "connected" {
		m.loginAnnounced[botID] = true
	} else {
		delete(m.loginAnnounced, botID)
	}
	m.mu.Unlock()
	if !changed && (status != "connected" || announced) {
		return
	}
	if changed {
		_ = m.DB.SetLoginStatus(botID, status)
	}
	if changed && status == "connected" {
		_ = m.DB.ResetBotLoginFailures(botID)
	}
	if status == "connected" && bot != nil {
		proxyID := asString(bot["proxy_id"])
		if asString(bot["login_proxy_id"]) != proxyID {
			_, _ = m.DB.Exec("UPDATE bots SET login_proxy_id = ? WHERE id = ?", proxyID, botID)
		}
	}
	if m.OnLogin != nil {
		m.OnLogin(botID, status, reason)
	}
}

func (m *Manager) setStartup(botID string, progress int, stage *string) {
	if progress < 0 {
		progress = 0
	}
	if progress > 100 {
		progress = 100
	}
	bot, _ := m.DB.GetBotRaw(botID)
	if bot == nil {
		return
	}
	current := 0
	if value, ok := bot["startup_progress"].(int64); ok {
		current = int(value)
	}
	currentStage := asString(bot["startup_stage"])
	newStage := ""
	if stage != nil {
		newStage = *stage
	}
	if current == progress && currentStage == newStage {
		return
	}
	_ = m.DB.SetStartupProgress(botID, progress, stage)
	if m.OnStartup != nil {
		m.OnStartup(botID, progress, stage)
	}
}

func (m *Manager) touchEnabled(botID string, enabled bool) {
	value := 0
	if enabled {
		value = 1
	}
	_, _ = m.DB.Exec("UPDATE bots SET enabled = ?, updated_at = ? WHERE id = ?", value, jsonx.Now(), botID)
}

// --- auth dir lock --------------------------------------------------------

func (m *Manager) acquireAuthLock(authDir, instanceID string) (string, *apierr.Error) {
	_ = os.MkdirAll(authDir, 0o755)
	lock := filepath.Join(authDir, ".lock")
	if data, err := os.ReadFile(lock); err == nil {
		var value map[string]any
		if json.Unmarshal(data, &value) == nil {
			pid := asInt(value["pid"])
			if pid > 0 && processAlive(pid) {
				return "", apierr.Raise("SESSION_DIR_LOCKED", map[string]any{"instance_id": instanceID})
			}
		}
		_ = os.Remove(lock)
	}
	raw, _ := json.Marshal(map[string]any{"instance_id": instanceID, "pid": os.Getpid()})
	if err := os.WriteFile(lock, raw, 0o644); err != nil {
		return "", apierr.Unexpected(err)
	}
	return lock, nil
}

func (m *Manager) removeAuthLock(instanceID string) {
	_ = os.Remove(filepath.Join(m.Settings.BotsDir, instanceID, "auth", ".lock"))
}

func (m *Manager) clearAuthDir(instanceID string) {
	authDir := filepath.Join(m.Settings.BotsDir, instanceID, "auth")
	entries, err := os.ReadDir(authDir)
	if err != nil {
		return
	}
	keep := map[string]bool{
		".lock": true, ".whatsapp_state.json": true, ".wppconnect_bridge_state.json": true,
		".logged_out": true,
	}
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		_ = os.RemoveAll(filepath.Join(authDir, entry.Name()))
	}
}

// markLoggedOut writes the worker's operator-logout latch itself. The worker
// normally writes it during /logout, but the manager must not depend on that
// call succeeding before it deletes the rest of the auth directory.
func (m *Manager) markLoggedOut(instanceID string) {
	if strings.TrimSpace(instanceID) == "" {
		return
	}
	authDir := filepath.Join(m.Settings.BotsDir, instanceID, "auth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(authDir, ".logged_out"), []byte("1"), 0o644)
}

func portInUse(port int) bool {
	connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	connection.Close()
	return true
}

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		var parsed int
		fmt.Sscanf(typed, "%d", &parsed)
		return parsed
	}
	return 0
}
