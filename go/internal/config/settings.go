// Package config loads Control Plane runtime settings from the environment.
package config

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultHost = "127.0.0.1"
	DefaultPort = 3000
)

// Settings mirrors apps/control_plane/settings.py.
type Settings struct {
	Root string

	Host                 string
	Port                 int
	PublicWebhookBaseURL string
	DatabaseURL          string
	QueueBackend         string
	FeatureRealtime      string
	LogLevel             string
	LogDir               string

	WorkerHeartbeatSeconds     int
	WorkerStartTimeoutSeconds  int
	WorkerStopGraceSeconds     int
	AIJobTimeoutSeconds        int
	OutboundSendTimeoutSeconds int
	AIContactLockTTLSeconds    int
	EventRetentionDays         int
	AICoalesceWindowMS         int
	QueueWarningDepth          int
	QueueCriticalDepth         int
	AdminUsername              string
	AdminPassword              string
	AuthPassword               string
	LoginLockThreshold         int
	LoginLockWindowMinutes     int
	LoginLockMinutes           int
	LoginLockPermanentAfter    int
	AllowRegistration          bool
	TrustProxyHeaders          bool
	HTTPS                      bool
	PublicOrigin               string
	GOWAURL                    string
	GOWAAutostart              bool
	GOWABin                    string
	GOWADataDir                string
	WorkerBin                  string
	FrontendDir                string
	BotsDir                    string
	DisableManager             bool
	DisableAI                  bool

	SMTPHost string
	SMTPPort int
	SMTPUser string
	SMTPPass string
	MailFrom string
}

// Load reads .env (without overriding the process environment) and then builds
// the settings object.
func Load() *Settings {
	root := findRoot()
	loadDotEnv(filepath.Join(root, ".env"))
	root = envString("BOT_ROOT", root)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}

	s := &Settings{
		Root:                       root,
		Host:                       envString("CONTROL_PLANE_HOST", DefaultHost),
		Port:                       envInt("CONTROL_PLANE_PORT", DefaultPort),
		PublicWebhookBaseURL:       strings.TrimRight(envString("PUBLIC_WEBHOOK_BASE_URL", "http://127.0.0.1:3000"), "/"),
		DatabaseURL:                envString("DATABASE_URL", "sqlite:///data/control_plane.db"),
		QueueBackend:               envString("QUEUE_BACKEND", "inprocess"),
		FeatureRealtime:            envString("FEATURE_REALTIME", "sse"),
		LogLevel:                   envString("LOG_LEVEL", "info"),
		LogDir:                     envPath("LOG_DIR", "data/logs", root),
		WorkerHeartbeatSeconds:     envInt("WORKER_HEARTBEAT_SECONDS", 10),
		WorkerStartTimeoutSeconds:  envInt("WORKER_START_TIMEOUT_SECONDS", 30),
		WorkerStopGraceSeconds:     envInt("WORKER_STOP_GRACE_SECONDS", 15),
		AIJobTimeoutSeconds:        envInt("AI_JOB_TIMEOUT_SECONDS", 120),
		OutboundSendTimeoutSeconds: envInt("OUTBOUND_SEND_TIMEOUT_SECONDS", 45),
		AIContactLockTTLSeconds:    envInt("AI_CONTACT_LOCK_TTL_SECONDS", 180),
		EventRetentionDays:         envInt("EVENT_RETENTION_DAYS", 30),
		AICoalesceWindowMS:         envInt("AI_COALESCE_WINDOW_MS", 2500),
		QueueWarningDepth:          envInt("QUEUE_WARNING_DEPTH", 100),
		QueueCriticalDepth:         envInt("QUEUE_CRITICAL_DEPTH", 500),
		AdminUsername:              strings.ToLower(strings.TrimSpace(envString("CONTROL_PLANE_ADMIN_USERNAME", "admin"))),
		AdminPassword:              strings.TrimSpace(envString("CONTROL_PLANE_ADMIN_PASSWORD", "")),
		AuthPassword:               strings.TrimSpace(envString("CONTROL_PLANE_AUTH_PASSWORD", "")),
		LoginLockThreshold:         envInt("AUTH_LOCK_THRESHOLD", 5),
		LoginLockWindowMinutes:     envInt("AUTH_LOCK_WINDOW_MINUTES", 15),
		LoginLockMinutes:           envInt("AUTH_LOCK_MINUTES", 300),
		LoginLockPermanentAfter:    envInt("AUTH_LOCK_PERMANENT_AFTER", 0),
		AllowRegistration:          envBool("CONTROL_PLANE_ALLOW_REGISTRATION", false),
		TrustProxyHeaders:          envBool("CONTROL_PLANE_TRUST_PROXY", true),
		HTTPS:                      envBool("CONTROL_PLANE_HTTPS", false),
		PublicOrigin:               strings.TrimRight(envString("CONTROL_PLANE_PUBLIC_ORIGIN", ""), "/"),
		GOWAURL:                    strings.TrimRight(envString("GOWA_BASE_URL", "http://127.0.0.1:3001"), "/"),
		GOWAAutostart:              envBool("GOWA_AUTOSTART", true),
		GOWABin:                    envString("GOWA_BINARY", ""),
		GOWADataDir:                envPath("GOWA_DATA_DIR", "data/gowa", root),
		WorkerBin:                  envString("CP_WORKER_BIN", ""),
		FrontendDir:                filepath.Join(root, "apps", "frontend"),
		BotsDir:                    filepath.Join(root, "data", "bots"),
		DisableManager:             envBool("CONTROL_PLANE_DISABLE_MANAGER", false),
		DisableAI:                  envBool("CONTROL_PLANE_DISABLE_AI", false),
		SMTPHost:                   envString("SMTP_HOST", "smtp.gmail.com"),
		SMTPPort:                   envInt("SMTP_PORT", 587),
		SMTPUser:                   envString("SMTP_USER", ""),
		SMTPPass:                   envString("SMTP_PASS", ""),
		MailFrom:                   envString("MAIL_FROM", ""),
	}
	if s.AdminUsername == "" {
		s.AdminUsername = "admin"
	}
	if s.AdminPassword == "" {
		s.AdminPassword = s.AuthPassword
	}
	if s.WorkerBin == "" {
		s.WorkerBin = defaultWorkerBin()
	}
	return s
}

// DatabasePath resolves DATABASE_URL=sqlite:///... exactly like Python.
func (s *Settings) DatabasePath() string {
	raw := s.DatabaseURL
	const prefix = "sqlite:///"
	if strings.HasPrefix(raw, prefix) {
		candidate := raw[len(prefix):]
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(s.Root, candidate)
		}
		if abs, err := filepath.Abs(candidate); err == nil {
			return abs
		}
		return candidate
	}
	return filepath.Join(s.Root, "data", "control_plane.db")
}

// SessionSecretPath is data/.session_secret unless the env overrides it.
func (s *Settings) SessionSecretPath() string {
	return filepath.Join(s.Root, "data", ".session_secret")
}

// FindRoot exported for the worker binary.
func FindRoot() string { return findRoot() }

// GOWAPort is the loopback port GOWA listens on.
func (s *Settings) GOWAPort() int {
	parsed, err := url.Parse(s.GOWAURL)
	if err == nil {
		if port := parsed.Port(); port != "" {
			if number, convErr := strconv.Atoi(port); convErr == nil && number > 0 {
				return number
			}
		}
	}
	return 3001
}

// GOWAAuthPath is where the generated basic-auth credential is kept.
func (s *Settings) GOWAAuthPath() string {
	return filepath.Join(s.Root, "data", ".gowa_auth")
}

// GOWABasicAuth returns "user:password" for the GOWA REST API. A random
// credential is generated once and stored with mode 0600, so every local
// component (Control Plane, worker, GOWA itself) shares it without config.
func (s *Settings) GOWABasicAuth() string {
	if value := strings.TrimSpace(os.Getenv("GOWA_BASIC_AUTH")); value != "" {
		return value
	}
	path := s.GOWAAuthPath()
	if data, err := os.ReadFile(path); err == nil {
		if text := strings.TrimSpace(string(data)); text != "" {
			return text
		}
	}
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return "gowa:" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	value := "gowa:" + hex.EncodeToString(raw)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(value+"\n"), 0o600)
	return value
}

// GOWABinaryPath resolves the GOWA executable: GOWA_BINARY, then the bundled
// tools directory, then go/bin, then PATH.
func (s *Settings) GOWABinaryPath() string {
	if value := strings.TrimSpace(s.GOWABin); value != "" {
		return value
	}
	name := "gowa"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, candidate := range []string{
		filepath.Join(s.Root, "tools", "gowa", name),
		filepath.Join(s.Root, "go", "bin", name),
		filepath.Join(s.Root, "tools", name),
	} {
		if fileExists(candidate) {
			return candidate
		}
	}
	return name
}

func findRoot() string {
	if value := strings.TrimSpace(os.Getenv("BOT_ROOT")); value != "" {
		if abs, err := filepath.Abs(value); err == nil {
			return abs
		}
		return value
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if fileExists(filepath.Join(dir, "apps", "frontend", "index.html")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return cwd
}

func defaultWorkerBin() string {
	if value := strings.TrimSpace(os.Getenv("CP_WORKER_BIN")); value != "" {
		return value
	}
	exe, err := os.Executable()
	if err == nil {
		name := "cp-worker"
		if strings.EqualFold(filepath.Ext(exe), ".exe") {
			name += ".exe"
		}
		candidate := filepath.Join(filepath.Dir(exe), name)
		if fileExists(candidate) {
			return candidate
		}
	}
	return filepath.Join(findRoot(), "go", "bin", "cp-worker.exe")
}

func loadDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		line = strings.TrimPrefix(line, "\uFEFF")
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, _ := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		_ = os.Setenv(key, value)
	}
}

func envString(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return fallback
}

func envInt(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envBool(name string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	if value == "" {
		return fallback
	}
	switch value {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envPath(name, fallback, root string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		value = fallback
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(root, value)
	}
	if abs, err := filepath.Abs(value); err == nil {
		return abs
	}
	return value
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
