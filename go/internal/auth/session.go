package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

const (
	CookieName = "cp_session"

	// Server-side sessions use a sliding idle timeout plus an absolute cap.
	// The cookie is only an opaque token; it carries no user data.
	SessionIdleLifetime = 7 * 24 * time.Hour
	SessionMaxLifetime  = 30 * 24 * time.Hour
)

// Session is the live server-side session attached to a request.
type Session struct {
	ID        string
	UserID    string
	DeviceID  string
	CSRF      string
	Token     string // raw cookie token, never persisted
	ExpiresAt time.Time
	CreatedAt time.Time
}

// NewSessionID returns a public, non-secret session identifier.
func NewSessionID() string { return "s_" + jsonx.RandomURLToken(18) }

// NewSessionToken returns the opaque cookie value. Only its HMAC hash is
// stored in SQLite.
func NewSessionToken() string { return jsonx.RandomURLToken(32) }

// NewDeviceKey returns a high-entropy browser-held device secret.
func NewDeviceKey() string { return jsonx.RandomURLToken(32) }

// HashSecret hashes a bearer value with the server secret so a stolen database
// alone cannot use stored hashes as cookies or device keys.
func HashSecret(secret, value string) string {
	sum := hmac.New(sha256.New, []byte(secret))
	_, _ = sum.Write([]byte(value))
	return hex.EncodeToString(sum.Sum(nil))
}

// CSRFFor derives a stable CSRF token from the session id. It is returned to
// the frontend in the session payload and never stored in the cookie.
func CSRFFor(secret, sessionID string) string {
	sum := hmac.New(sha256.New, []byte(secret))
	_, _ = sum.Write([]byte("csrf:" + sessionID))
	return base64.RawURLEncoding.EncodeToString(sum.Sum(nil))
}

// Ticket signs a short-lived capability, used where a browser cannot attach a
// custom device header (SSE and <img>/<video> URLs).
func Ticket(secret, kind, sessionID string, expiresAt int64) string {
	payload := kind + ":" + sessionID + ":" + strconv.FormatInt(expiresAt, 10)
	sum := hmac.New(sha256.New, []byte(secret))
	_, _ = sum.Write([]byte("ticket:" + payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(sum.Sum(nil))
}

// ParseTicket verifies a ticket and returns its session id and expiry.
func ParseTicket(secret, kind, value string) (string, int64, bool) {
	encoded, signature, found := strings.Cut(value, ".")
	if !found {
		return "", 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(string(raw), ":")
	if len(parts) != 3 || parts[0] != kind {
		return "", 0, false
	}
	sum := hmac.New(sha256.New, []byte(secret))
	_, _ = sum.Write([]byte("ticket:" + string(raw)))
	expected := base64.RawURLEncoding.EncodeToString(sum.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(signature), []byte(expected)) != 1 {
		return "", 0, false
	}
	expiresAt, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() > expiresAt {
		return "", 0, false
	}
	return parts[1], expiresAt, true
}

// ValidDeviceID accepts the browser-generated opaque id.
func ValidDeviceID(value string) bool {
	if len(value) < 16 || len(value) > 80 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return false
	}
	return true
}

// ValidDeviceKey accepts the base64url-encoded 32-byte browser secret.
func ValidDeviceKey(value string) bool {
	if len(value) < 32 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return false
	}
	return true
}

// Manager keeps the server secret used to hash opaque session tokens and to
// derive CSRF/ticket signatures.
type Manager struct {
	secret []byte
	secure bool
}

func NewManager(secret string, secure bool) *Manager {
	return &Manager{secret: []byte(secret), secure: secure}
}

// LoadSessionSecret reads CONTROL_PLANE_SESSION_SECRET or data/.session_secret.
func LoadSessionSecret(root string) string {
	if value := strings.TrimSpace(os.Getenv("CONTROL_PLANE_SESSION_SECRET")); value != "" {
		return value
	}
	path := filepath.Join(root, "data", ".session_secret")
	if data, err := os.ReadFile(path); err == nil {
		if value := strings.TrimSpace(string(data)); value != "" {
			return value
		}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	value := jsonx.RandomURLToken(48)
	_ = os.WriteFile(path, []byte(value), 0o600)
	return value
}

func sign(secret, payload string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func (m *Manager) Secure() bool { return m.secure }

// HashToken / HashDeviceKey keep the server secret inside the manager.
func (m *Manager) HashToken(value string) string { return HashSecret(string(m.secret), value) }
func (m *Manager) HashDeviceKey(value string) string {
	return HashSecret(string(m.secret), "device:"+value)
}
func (m *Manager) CSRF(sessionID string) string {
	return CSRFFor(string(m.secret), sessionID)
}
func (m *Manager) SignTicket(kind, sessionID string, expiresAt int64) string {
	return Ticket(string(m.secret), kind, sessionID, expiresAt)
}
func (m *Manager) ParseTicket(kind, value string) (string, int64, bool) {
	return ParseTicket(string(m.secret), kind, value)
}

// SecureEqual is the constant-time comparison used for CSRF/bridge tokens.
func SecureEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// --- validation -----------------------------------------------------------

var usernameRE = regexp.MustCompile(usernamePattern)

func NormalizeUsername(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func ValidUsername(username string, allowReserved bool) bool {
	if !usernameRE.MatchString(username) {
		return false
	}
	if !allowReserved && store.ReservedUsernames[username] {
		return false
	}
	return true
}

// ValidPassword reports whether a password satisfies the public policy.
// Passwords are always stored hashed, so administrators never see plaintext.
func ValidPassword(password string) bool {
	return PasswordProblem("", password) == ""
}

// weakPasswords is a small first-line blocklist. It is not a substitute for a
// breached-password service; it stops the passwords operators choose for a
// fresh control plane before a session can be issued.
var weakPasswords = map[string]bool{
	"12345678":     true,
	"123456789":    true,
	"password":     true,
	"password1":    true,
	"password123":  true,
	"qwerty123":    true,
	"admin123":     true,
	"letmein1":     true,
	"welcome1":     true,
	"iloveyou":     true,
	"abc12345":     true,
	"matkhau1":     true,
	"matkhau123":   true,
	"vietnam123":   true,
	"controlplane": true,
}

// PasswordProblem explains why a candidate password is rejected.
// It is used for setup/register/admin reset/self change, never for login, so an
// existing weak password can still authenticate and be rotated.
func PasswordProblem(username, password string) string {
	if strings.TrimSpace(password) == "" {
		return "empty"
	}
	length := len([]rune(password))
	if length < PasswordMinLength {
		return "too_short"
	}
	if length > PasswordMaxLength {
		return "too_long"
	}
	lower := strings.ToLower(password)
	if weakPasswords[lower] {
		return "weak"
	}
	name := strings.ToLower(strings.TrimSpace(username))
	if len([]rune(name)) >= 3 && strings.Contains(lower, name) {
		return "contains_username"
	}
	runes := []rune(lower)
	repeated := true
	for _, char := range runes[1:] {
		if char != runes[0] {
			repeated = false
			break
		}
	}
	if repeated {
		return "repeated"
	}
	return ""
}

// ValidPasswordFor applies the length rule plus common/username-derived checks.
func ValidPasswordFor(username, password string) bool {
	return PasswordProblem(username, password) == ""
}

func ValidateDisplayName(value string) (string, bool) {
	name := strings.TrimSpace(value)
	length := len([]rune(name))
	if length < DisplayNameMin || length > DisplayNameMax {
		return "", false
	}
	return name, true
}

func PublicUser(raw store.Row) store.Row {
	return store.Row{
		"id":                   raw["id"],
		"username":             raw["username"],
		"display_name":         raw["display_name"],
		"role":                 raw["role"],
		"status":               raw["status"],
		"created_at":           raw["created_at"],
		"last_login_at":        raw["last_login_at"],
		"must_change_password": raw["must_change_password"],
		"email":                raw["email"],
		"email_verified":       raw["email_verified"],
	}
}

func NewUserID() string { return "u_" + jsonx.Hex(6) }

func SessionVersion(raw store.Row) int {
	switch typed := raw["session_version"].(type) {
	case int64:
		return int(typed)
	case int:
		return typed
	case string:
		parsed, _ := strconv.Atoi(typed)
		return parsed
	default:
		return 1
	}
}

func randomBytes(n int) []byte {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return buf
}
