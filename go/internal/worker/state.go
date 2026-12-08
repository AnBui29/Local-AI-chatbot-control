package worker

import (
	"os"
	"strings"
	"sync"

	"botcontrolplane/internal/instancecfg"
)

// state mirrors connector_worker.ConnectorState. It is the shared state between
// the HTTP contract server and the connector bridge; every mutable field is
// guarded by mu because the heartbeat handler and the observers run in
// different goroutines.
type state struct {
	mu sync.Mutex

	cfg        *instancecfg.Config
	instanceID string
	platform   string
	port       int

	startedAt       float64
	lastHeartbeatAt float64
	activityStatus  string
	loginStatus     string
	startupProgress int
	startupStage    string
	lastError       *string

	qrReadyAt        *float64
	qrExpiresAt      *float64
	qrMtime          *float64
	loginRequestedAt *float64

	lastSessionKick   float64
	disconnectedSince float64
	lastSessionVerify float64
	lastConnectedAt   float64
	observeMiss       int

	connectorReady bool
	connectorBase  string

	identityKey   string
	identityName  string
	identityPhone string

	stopRequested bool
	stopCh        chan struct{}
	stopOnce      sync.Once
}

// snapshot is a copy of the shared fields an observer may read without holding
// the mutex while it performs network calls.
type snapshot struct {
	activityStatus    string
	loginStatus       string
	startupProgress   int
	startupStage      string
	lastError         *string
	qrReadyAt         *float64
	qrExpiresAt       *float64
	qrMtime           *float64
	loginRequestedAt  *float64
	lastSessionKick   float64
	disconnectedSince float64
	lastSessionVerify float64
	lastConnectedAt   float64
	observeMiss       int
	connectorReady    bool
	connectorBase     string
	stopRequested     bool
}

func newState(cfg *instancecfg.Config, port int) *state {
	started := nowSeconds()
	return &state{
		cfg:             cfg,
		instanceID:      cfg.InstanceID,
		platform:        cfg.Platform,
		port:            port,
		startedAt:       started,
		lastHeartbeatAt: started,
		activityStatus:  "starting",
		loginStatus:     "logged_out",
		startupProgress: 0,
		startupStage:    "Đang khởi tạo worker",
		stopCh:          make(chan struct{}),
	}
}

func (st *state) snapshot() snapshot {
	st.mu.Lock()
	defer st.mu.Unlock()
	return snapshot{
		activityStatus:    st.activityStatus,
		loginStatus:       st.loginStatus,
		startupProgress:   st.startupProgress,
		startupStage:      st.startupStage,
		lastError:         st.lastError,
		qrReadyAt:         st.qrReadyAt,
		qrExpiresAt:       st.qrExpiresAt,
		qrMtime:           st.qrMtime,
		loginRequestedAt:  st.loginRequestedAt,
		lastSessionKick:   st.lastSessionKick,
		disconnectedSince: st.disconnectedSince,
		lastSessionVerify: st.lastSessionVerify,
		lastConnectedAt:   st.lastConnectedAt,
		observeMiss:       st.observeMiss,
		connectorReady:    st.connectorReady,
		connectorBase:     st.connectorBase,
		stopRequested:     st.stopRequested,
	}
}

// mutate runs fn with the state lock held.
func (st *state) mutate(fn func(*state)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(st)
}

// heartbeatPayload builds the /heartbeat and /status body and, like Python,
// records the poll as the most recent heartbeat.
func (st *state) heartbeatPayload() map[string]any {
	st.mu.Lock()
	st.lastHeartbeatAt = nowSeconds()
	payload := map[string]any{
		"instance_id":       st.instanceID,
		"activity_status":   st.activityStatus,
		"login_status":      st.loginStatus,
		"pid":               os.Getpid(),
		"port":              st.port,
		"started_at":        st.startedAt,
		"last_heartbeat_at": st.lastHeartbeatAt,
		"last_error":        nil,
		"startup_progress":  st.startupProgress,
		"startup_stage":     st.startupStage,
	}
	if st.lastError != nil {
		payload["last_error"] = *st.lastError
	}
	if st.identityKey != "" {
		payload["platform_identity"] = map[string]any{
			"key":          st.identityKey,
			"display_name": st.identityName,
			"phone":        st.identityPhone,
		}
	}
	st.mu.Unlock()
	return payload
}

// setIdentity records the platform account behind the current session. The
// control plane uses it to bind the account to this bot.
func (st *state) setIdentity(key, name, phone string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	name = strings.TrimSpace(name)
	phone = strings.TrimSpace(phone)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.identityKey = key
	st.identityName = name
	st.identityPhone = phone
}

// hasIdentity reports whether the observer already learned the platform
// account, so callers can skip repeated device lookups.
func (st *state) hasIdentity() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.identityKey != ""
}

// clearIdentity drops the in-memory account. The control plane keeps the
// binding row, so logout does not unlock the account for another bot.
func (st *state) clearIdentity() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.identityKey = ""
	st.identityName = ""
	st.identityPhone = ""
}

// requestStop switches to "stopping" and closes the stop channel once.
func (st *state) requestStop() {
	st.mu.Lock()
	st.activityStatus = "stopping"
	st.stopRequested = true
	st.mu.Unlock()
	st.stopOnce.Do(func() { close(st.stopCh) })
}

func (st *state) stopped() <-chan struct{} { return st.stopCh }

func (st *state) isStopRequested() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stopRequested
}

// setLogin is ConnectorState.set_login: errorMessage may be nil.
func (st *state) setLogin(status string, errorMessage *string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if status != st.loginStatus {
		st.loginStatus = status
	}
	if errorMessage != nil {
		st.lastError = errorMessage
	}
}

// setStartup records boot progress (0-100). Progress is monotonic so a retried
// step never moves the bar backwards, exactly like ConnectorState.set_startup.
func (st *state) setStartup(progress int, stage string) {
	if progress < 0 {
		progress = 0
	}
	if progress > 100 {
		progress = 100
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if progress >= st.startupProgress {
		st.startupProgress = progress
		st.startupStage = stage
	}
}

func (st *state) setActivity(status string) {
	st.mu.Lock()
	st.activityStatus = status
	st.mu.Unlock()
}

func (st *state) setLastError(message string) {
	st.mu.Lock()
	st.lastError = &message
	st.mu.Unlock()
}

func (st *state) currentLoginStatus() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.loginStatus
}

func (st *state) setConnectorReady(ready bool) {
	st.mu.Lock()
	st.connectorReady = ready
	st.mu.Unlock()
}

func (st *state) isConnectorReady() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.connectorReady
}

func (st *state) setConnectorBase(base string) {
	st.mu.Lock()
	st.connectorBase = base
	st.mu.Unlock()
}

func (st *state) connectorBaseURL() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.connectorBase
}
