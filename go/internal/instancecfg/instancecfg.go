// Package instancecfg loads and validates data/bots/<instance_id>/bot.json.
//
// It is a direct port of shared/instance_config.py: the same defaults, the same
// validation rules, and the same Vietnamese error messages, so the Go worker
// accepts exactly the files the Python worker accepts.
package instancecfg

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Platforms lists the supported platforms in the order Python reports them.
var Platforms = []string{"zalo", "messenger", "whatsapp"}

// Transports maps a platform to its required transport value.
var Transports = map[string]string{
	"zalo":      "zca-js",
	"messenger": "graph",
	"whatsapp":  "gowa",
}

// DefaultWorkerPorts mirrors DEFAULT_WORKER_PORTS from the Python module.
var DefaultWorkerPorts = map[string]int{
	"zalo":      5010,
	"messenger": 5410,
	"whatsapp":  5110,
}

// Paths holds the instance-relative paths declared by bot.json.
type Paths struct {
	AuthDir    string
	MediaDir   string // legacy paths.media_dir; media is shared (see MediaDir)
	LogDir     string
	PromptFile string
}

// Config is a validated instance configuration.
type Config struct {
	InstanceID  string
	Name        string
	Platform    string
	Transport   string
	Enabled     bool
	LoginStatus string
	Ports       map[string]int
	Paths       Paths
	InstanceDir string
	BotRoot     string
	Raw         map[string]any
}

// Error mirrors shared.instance_config.InstanceConfigError.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func newError(format string, args ...any) *Error {
	return &Error{Message: fmt.Sprintf(format, args...)}
}

// WorkerPort is ports["worker"].
func (c *Config) WorkerPort() int { return c.Ports["worker"] }

// AuthDir resolves paths.auth_dir inside the instance directory.
func (c *Config) AuthDir() string {
	return filepath.Join(c.InstanceDir, filepath.FromSlash(c.Paths.AuthDir))
}

// MediaDir is the shared chat_media root used by the control plane, webhooks
// and every connector. paths.media_dir is legacy and is intentionally ignored:
// storing inbound media per instance made the webhook look in a different
// directory from the one the connector wrote to.
func (c *Config) MediaDir() string {
	return filepath.Join(c.BotRoot, "data", "chat_media")
}

// LogDir resolves paths.log_dir inside the instance directory.
func (c *Config) LogDir() string {
	return filepath.Join(c.InstanceDir, filepath.FromSlash(c.Paths.LogDir))
}

// PromptFilePath resolves paths.prompt_file against the instance directory.
func (c *Config) PromptFilePath() string {
	return filepath.Join(c.InstanceDir, filepath.FromSlash(c.Paths.PromptFile))
}

// BotDefaults are the database values needed to create a missing bot.json.
type BotDefaults struct {
	InstanceID  string
	Name        string
	Platform    string
	Transport   string
	LoginStatus string
	OwnerID     string
	AuthDir     string
	Enabled     bool
	WorkerPort  int
}

// DefaultDocument builds the canonical bot.json for a bot. Media is shared at
// <root>/data/chat_media, so no media_dir is written; old files keep the field
// for compatibility and Config.MediaDir ignores it.
func DefaultDocument(defaults BotDefaults) map[string]any {
	return map[string]any{
		"id":           defaults.InstanceID,
		"name":         defaults.Name,
		"platform":     defaults.Platform,
		"transport":    defaults.Transport,
		"enabled":      defaults.Enabled,
		"login_status": defaults.LoginStatus,
		"owner_id":     defaults.OwnerID,
		"ports":        map[string]any{"worker": defaults.WorkerPort},
		"paths": map[string]any{
			"auth_dir":    safeSubdir(defaults.AuthDir, "auth"),
			"log_dir":     "logs",
			"prompt_file": "../../../workers/" + defaults.Platform + "/prompt.txt",
		},
		"ai_provider_priority": []any{1, 2, 3, 4},
		"plugins":              map[string]any{},
	}
}

// WriteBotJSONIfMissing creates bot.json only when it does not exist. Existing
// operator configuration is never overwritten.
func WriteBotJSONIfMissing(instanceDir string, document map[string]any) (bool, error) {
	path := filepath.Join(instanceDir, "bot.json")
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return false, fmt.Errorf("bot.json là thư mục: %s", path)
		}
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		return false, err
	}
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureInstanceLayout creates the instance, auth, log and shared media
// directories so a newly created bot can start without a separate setup step.
func EnsureInstanceLayout(instanceDir, botRoot string, document map[string]any) error {
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		return err
	}
	authDir, logDir := "auth", "logs"
	if paths, ok := document["paths"].(map[string]any); ok {
		authDir = safeSubdir(pyStrOr(paths["auth_dir"]), authDir)
		logDir = safeSubdir(pyStrOr(paths["log_dir"]), logDir)
	}
	for _, dir := range []string{authDir, logDir} {
		if err := os.MkdirAll(filepath.Join(instanceDir, filepath.FromSlash(dir)), 0o755); err != nil {
			return err
		}
	}
	return os.MkdirAll(filepath.Join(botRoot, "data", "chat_media"), 0o755)
}

func safeSubdir(value, fallback string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return fallback
	}
	text = strings.ReplaceAll(text, "\\", "/")
	if isAbsolutePath(text) {
		return fallback
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(text)))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fallback
	}
	return cleaned
}

// Load reads and validates one instance's bot.json. botRoot may be empty, in
// which case BOT_ROOT and then the working directory are used, matching
// _default_bot_root() in the Python module.
func Load(instanceID, botRoot string) (*Config, error) {
	root := strings.TrimSpace(botRoot)
	if root == "" {
		root = strings.TrimSpace(os.Getenv("BOT_ROOT"))
	}
	if root == "" {
		if cwd, err := os.Getwd(); err == nil {
			root = cwd
		}
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}

	directory := filepath.Join(root, "data", "bots", instanceID)
	configFile := filepath.Join(directory, "bot.json")
	info, statErr := os.Stat(configFile)
	if statErr != nil || info.IsDir() {
		return nil, newError("Không tìm thấy cấu hình bot: %s", configFile)
	}
	raw, readErr := os.ReadFile(configFile)
	if readErr != nil {
		return nil, newError("bot.json không đọc được: %v", readErr)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, newError("bot.json không đọc được: %v", err)
	}
	if data == nil {
		data = map[string]any{}
	}

	platformRaw := get(data, "platform", nil)
	platform := strings.ToLower(strings.TrimSpace(pyStrOr(platformRaw)))
	if !isPlatform(platform) {
		return nil, newError(
			"platform không hợp lệ: %s; phải là một trong %s",
			pyRepr(platformRaw), pyReprTuple(Platforms),
		)
	}

	expectedTransport := Transports[platform]
	transport := strings.TrimSpace(pyStrOr(get(data, "transport", nil)))
	if transport == "" {
		transport = expectedTransport
	}
	if platform == "whatsapp" && transport == "wppconnect" {
		// Legacy bot.json written before the GOWA switch.
		transport = expectedTransport
	}
	if transport != expectedTransport {
		return nil, newError(
			"transport %s không khớp nền tảng %s; phải là %s",
			pyRepr(transport), pyRepr(platform), pyRepr(expectedTransport),
		)
	}

	rawPorts := get(data, "ports", nil)
	if rawPorts == nil {
		rawPorts = map[string]any{}
	}
	portValues, ok := rawPorts.(map[string]any)
	if !ok {
		return nil, newError("ports phải là đối tượng")
	}
	ports := make(map[string]int, len(portValues))
	for key, value := range portValues {
		parsed, err := toInt(value)
		if err != nil {
			return nil, newError("ports.%s phải là số nguyên", key)
		}
		ports[key] = parsed
	}
	if _, present := ports["worker"]; !present {
		ports["worker"] = DefaultWorkerPorts[platform]
	}
	// BOT_PORT (exported by the Bot Manager) overrides bot.json.
	if envPort, present := os.LookupEnv("BOT_PORT"); present && envPort != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(envPort))
		if err != nil {
			return nil, newError("BOT_PORT phải là số nguyên")
		}
		ports["worker"] = parsed
	}

	rawPaths := get(data, "paths", nil)
	if rawPaths == nil {
		rawPaths = map[string]any{}
	}
	pathValues, ok := rawPaths.(map[string]any)
	if !ok {
		return nil, newError("paths phải là đối tượng")
	}
	authDir, err := safeRelPath(get(pathValues, "auth_dir", "auth"), "paths.auth_dir", false)
	if err != nil {
		return nil, err
	}
	mediaDir, err := safeRelPath(get(pathValues, "media_dir", "media"), "paths.media_dir", false)
	if err != nil {
		return nil, err
	}
	logDir, err := safeRelPath(get(pathValues, "log_dir", "logs"), "paths.log_dir", false)
	if err != nil {
		return nil, err
	}
	promptFile, err := safeRelPath(
		get(pathValues, "prompt_file", "../../../workers/prompt.txt"),
		"paths.prompt_file",
		true,
	)
	if err != nil {
		return nil, err
	}

	instance := pyStrOr(get(data, "id", nil))
	if instance == "" {
		instance = instanceID
	}
	name := pyStrOr(get(data, "name", nil))
	if name == "" {
		name = instanceID
	}
	loginStatus := pyStrOr(get(data, "login_status", nil))
	if loginStatus == "" {
		loginStatus = "logged_out"
	}

	return &Config{
		InstanceID:  instance,
		Name:        name,
		Platform:    platform,
		Transport:   transport,
		Enabled:     truthy(get(data, "enabled", false)),
		LoginStatus: loginStatus,
		Ports:       ports,
		Paths: Paths{
			AuthDir:    authDir,
			MediaDir:   mediaDir,
			LogDir:     logDir,
			PromptFile: promptFile,
		},
		InstanceDir: directory,
		BotRoot:     root,
		Raw:         data,
	}, nil
}

// safeRelPath rejects absolute paths and, unless allowParent is set, any path
// that can escape the instance directory.
func safeRelPath(value any, field string, allowParent bool) (string, error) {
	text := strings.ReplaceAll(pyStr(value), "\\", "/")
	if isAbsolutePath(text) {
		return "", newError("%s phải là đường dẫn tương đối", field)
	}
	if !allowParent {
		for _, part := range strings.Split(text, "/") {
			if part == ".." {
				return "", newError(
					"%s phải nằm trong thư mục instance và không được chứa '..'", field,
				)
			}
		}
	}
	// as_posix(): collapse "." segments and keep a forward-slash representation.
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(text))), nil
}

func isAbsolutePath(path string) bool {
	if filepath.IsAbs(path) {
		return true
	}
	// Windows drive-absolute paths such as "C:/bots/x".
	if len(path) >= 3 {
		head := path[0]
		if ((head >= 'a' && head <= 'z') || (head >= 'A' && head <= 'Z')) &&
			path[1] == ':' && (path[2] == '/' || path[2] == '\\') {
			return true
		}
	}
	return false
}

func isPlatform(value string) bool {
	for _, candidate := range Platforms {
		if candidate == value {
			return true
		}
	}
	return false
}

func get(values map[string]any, key string, fallback any) any {
	if value, present := values[key]; present {
		return value
	}
	return fallback
}

// pyStr approximates Python's str() for the JSON value kinds bot.json contains.
func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return strconv.FormatFloat(typed, 'g', -1, 64)
		}
		if typed == math.Trunc(typed) && math.Abs(typed) < 1e16 {
			return strconv.FormatFloat(typed, 'f', 1, 64)
		}
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// pyStrOr is str(value or "").
func pyStrOr(value any) string {
	if !truthy(value) {
		return ""
	}
	return pyStr(value)
}

// truthy reproduces Python truthiness for JSON values.
func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

// pyRepr approximates Python's repr() for error messages.
func pyRepr(value any) string {
	if text, ok := value.(string); ok {
		return pyReprString(text)
	}
	return pyStr(value)
}

func pyReprString(text string) string {
	quote := byte('\'')
	if strings.ContainsRune(text, '\'') && !strings.ContainsRune(text, '"') {
		quote = '"'
	}
	var builder strings.Builder
	builder.WriteByte(quote)
	for _, char := range text {
		switch char {
		case '\\':
			builder.WriteString(`\\`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			if byte(char) == quote {
				builder.WriteByte('\\')
			}
			builder.WriteRune(char)
		}
	}
	builder.WriteByte(quote)
	return builder.String()
}

func pyReprTuple(items []string) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, pyReprString(item))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// toInt reproduces int(value) for the JSON value kinds bot.json contains.
func toInt(value any) (int, error) {
	switch typed := value.(type) {
	case nil:
		return 0, fmt.Errorf("không phải số nguyên")
	case bool:
		if typed {
			return 1, nil
		}
		return 0, nil
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, fmt.Errorf("không phải số nguyên")
		}
		return int(typed), nil
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, err
		}
		return parsed, nil
	case int:
		return typed, nil
	case int64:
		return int(typed), nil
	default:
		return 0, fmt.Errorf("không phải số nguyên")
	}
}
