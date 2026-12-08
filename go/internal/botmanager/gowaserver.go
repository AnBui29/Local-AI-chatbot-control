package botmanager

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/proxy"
)

// GOWAServer owns the shared GOWA process (aldinokemal/go-whatsapp-web-multidevice)
// used by every WhatsApp bot. GOWA is itself a Go binary with one multi-device
// REST API, so unlike the old Node WPPConnect server it replaces the connector
// bridge as well: the worker talks to this API directly and GOWA delivers
// inbound messages through per-device webhooks.
type GOWAServer struct {
	dataDir   string
	binary    string
	baseURL   string
	basicAuth string
	autostart bool
	proxy     proxy.Proxy

	startMu sync.Mutex // serialises spawn: two bots must not race into two GOWA processes
	mu      sync.Mutex
	process *exec.Cmd
	client  *http.Client
}

// NewGOWAServer resolves the legacy shared GOWA binary, URL and credential.
func NewGOWAServer(settings *config.Settings) *GOWAServer {
	return NewGOWAServerFor(settings, settings.GOWADataDir, settings.GOWAURL, proxy.Proxy{})
}

// NewGOWAServerFor builds one GOWA process for a specific data directory and
// loopback URL. Each owner gets its own instance so its WhatsApp devices and
// outbound network path are isolated from every other account.
func NewGOWAServerFor(settings *config.Settings, dataDir, baseURL string, proxyValue proxy.Proxy) *GOWAServer {
	return &GOWAServer{
		dataDir:   dataDir,
		binary:    settings.GOWABinaryPath(),
		baseURL:   baseURL,
		basicAuth: settings.GOWABasicAuth(),
		autostart: settings.GOWAAutostart,
		proxy:     proxyValue,
		client:    &http.Client{Timeout: 3 * time.Second},
	}
}

// BaseURL is the loopback REST endpoint workers should use.
func (s *GOWAServer) BaseURL() string { return s.baseURL }

// BasicAuth is the shared "user:password" credential.
func (s *GOWAServer) BasicAuth() string { return s.basicAuth }

// IsRunning reports whether the GOWA REST API answers /health.
func (s *GOWAServer) IsRunning() bool {
	request, err := http.NewRequest(http.MethodGet, s.baseURL+"/health", nil)
	if err != nil {
		return false
	}
	if user, password, found := strings.Cut(s.basicAuth, ":"); found {
		request.SetBasicAuth(user, password)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// EnsureRunning starts the bundled GOWA binary when nothing listens on the
// configured port yet. It returns false when GOWA is not installed; the worker
// then reports a clear login error instead of crashing.
func (s *GOWAServer) EnsureRunning(timeout time.Duration) bool {
	// Fast path: GOWA already answers /health, so there is nothing to spawn and
	// bots must not queue behind startMu. Holding the lock for every start made
	// N bots pay N serial health checks (TS-N4); this only reads.
	if s.IsRunning() {
		return true
	}
	if !s.autostart {
		// Nothing to spawn: the health check above is the answer.
		return false
	}
	// Check-then-spawn used to run without mutual exclusion: two bots starting
	// together both saw "not running" and each spawned a GOWA process, so one
	// died on the shared port while s.process could point at the dead one and
	// Stop() then left the live GOWA behind.
	s.startMu.Lock()
	defer s.startMu.Unlock()
	// Another bot may have spawned GOWA while this one waited for the lock.
	if s.IsRunning() {
		return true
	}
	if !fileExists(s.binary) {
		if resolved, err := exec.LookPath(s.binary); err == nil {
			s.binary = resolved
		} else {
			return false
		}
	}
	if err := os.MkdirAll(filepath.Join(s.dataDir, "storages"), 0o755); err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Join(s.dataDir, "statics"), 0o755); err != nil {
		return false
	}

	s.mu.Lock()
	running := s.process != nil && s.process.Process != nil && s.process.ProcessState == nil
	s.mu.Unlock()
	if !running {
		logFile, err := os.OpenFile(filepath.Join(s.dataDir, "gowa.log"),
			os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			logFile = nil
		}
		// GOWA v9 serves the REST gateway through the `rest` subcommand; port and
		// credentials come from the APP_* env vars (readme.md "Environment").
		command := exec.Command(s.binary, "rest")
		command.Dir = s.dataDir
		command.Env = append(os.Environ(),
			"APP_HOST=127.0.0.1",
			"APP_PORT="+strconv.Itoa(portFromURL(s.baseURL)),
			"APP_BASIC_AUTH="+s.basicAuth,
			"APP_OS=BotControlPlane",
			// Inbound media is written under statics/ so the Control Plane can
			// fetch it through /statics or the message download endpoint.
			"WHATSAPP_AUTO_DOWNLOAD_MEDIA=true",
			"WHATSAPP_WEBHOOK_EVENTS=message,message.ack,message.reaction",
		)
		if s.proxy.Host != "" {
			for key, value := range s.proxy.Env() {
				command.Env = setEnv(command.Env, key, value)
			}
		}
		if logFile != nil {
			command.Stdout = logFile
			command.Stderr = logFile
		}
		configureProcess(command)
		if err := command.Start(); err != nil {
			if logFile != nil {
				logFile.Close()
			}
			return false
		}
		go func() {
			_ = command.Wait()
			if logFile != nil {
				logFile.Close()
			}
		}()
		s.mu.Lock()
		s.process = command
		s.mu.Unlock()
	}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.IsRunning() {
			return true
		}
		s.mu.Lock()
		exited := s.process == nil || s.process.ProcessState != nil
		s.mu.Unlock()
		if exited {
			return false
		}
		time.Sleep(500 * time.Millisecond)
	}
	return s.IsRunning()
}

// Stop terminates the GOWA process owned by this Control Plane. A GOWA instance
// started by the operator is left untouched.
func (s *GOWAServer) Stop() {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.mu.Lock()
	command := s.process
	s.process = nil
	s.mu.Unlock()
	if command == nil || command.Process == nil {
		return
	}
	_ = terminateProcessTree(command)
}

// ExportEnv adds the GOWA variables to a worker environment.
func (s *GOWAServer) ExportEnv(env []string, instanceID, webhookURL, webhookSecret string) []string {
	out := env
	for key, value := range map[string]string{
		"GOWA_BASE_URL":       s.baseURL,
		"GOWA_BASIC_AUTH":     s.basicAuth,
		"GOWA_DEVICE_ID":      instanceID,
		"GOWA_WEBHOOK_URL":    webhookURL,
		"GOWA_WEBHOOK_SECRET": webhookSecret,
	} {
		if value == "" {
			continue
		}
		out = setEnv(out, key, value)
	}
	return out
}

func portFromURL(raw string) int {
	if _, rest, found := strings.Cut(raw, "://"); found {
		raw = rest
	}
	if _, after, found := strings.Cut(raw, ":"); found {
		raw = after
	}
	if index := strings.IndexAny(raw, "/?"); index >= 0 {
		raw = raw[:index]
	}
	if parsed, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && parsed > 0 {
		return parsed
	}
	return 3001
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

// setEnv replaces or appends KEY=VALUE entries.
func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for index, item := range env {
		if strings.HasPrefix(item, prefix) {
			env[index] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}
