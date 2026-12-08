package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

type mailAdminEnv struct {
	app        *App
	secretRoot string
}

func newMailAdminEnv(t *testing.T) *mailAdminEnv {
	t.Helper()
	auth.ResetEmailLimits()
	t.Cleanup(auth.ResetEmailLimits)
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "mail.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, params := range []store.CreateUserParams{
		{ID: "u_admin", Username: "boss", DisplayName: "Boss", PasswordHash: auth.HashPassword("secret123"), Role: "admin", Email: "admin@example.com"},
		{ID: "u_plain", Username: "plain", DisplayName: "Plain", PasswordHash: auth.HashPassword("secret123"), Role: "user"},
	} {
		if _, err := db.CreateUser(params); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
	}
	if err := db.MarkEmailVerified("u_admin"); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	secretRoot := filepath.Join(root, "secrets")
	if err := os.MkdirAll(secretRoot, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	app := &App{
		Settings: &config.Settings{},
		DB:       db,
		Sessions: auth.NewManager("test-secret", false),
		Secrets:  secrets.New(secretRoot),
		limits:   newRequestLimits(),
		inflight: defense.NewSemaphore(256),
		stats:    &defense.Stats{},
		mux:      http.NewServeMux(),
		started:  time.Now(),
	}
	app.Mailer = &mailService{app: app}
	app.registerRoutes()
	return &mailAdminEnv{app: app, secretRoot: secretRoot}
}

func (e *mailAdminEnv) login(t *testing.T, username string) (*http.Cookie, string) {
	t.Helper()
	body := map[string]any{
		"username": username, "password": "secret123",
		"device_id": "device-mail-aaaaaaa", "device_key": "key-mail-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"device_label": "Mail test",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s = %d %+v", username, rec.Code, payload)
	}
	return cookieFor(t, rec), asString(payload["csrf"])
}

func (e *mailAdminEnv) request(t *testing.T, method, path string, body map[string]any, cookie *http.Cookie, csrf string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-Id", "device-mail-aaaaaaa")
	req.Header.Set("X-Device-Key", "key-mail-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec, payload
}

func TestMailSettingsAdminRoundTrip(t *testing.T) {
	env := newMailAdminEnv(t)
	cookie, csrf := env.login(t, "boss")
	const appPass = "abcd-efgh-ijkl-mnop"
	rec, payload := env.request(t, http.MethodPut, "/api/admin/mail-settings", map[string]any{
		"smtp_user": "app@gmail.com", "smtp_pass": appPass,
		"from_name": "My App", "daily_limit": 5,
	}, cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %+v", rec.Code, payload)
	}
	if payload["has_password"] != true || payload["enabled"] != true {
		t.Fatalf("put payload = %+v", payload)
	}
	if payload["password_hint"] != "••••mnop" {
		t.Fatalf("hint = %v", payload["password_hint"])
	}
	if strings.Contains(rec.Body.String(), appPass) {
		t.Fatal("app password leaked in API response")
	}

	rec, payload = env.request(t, http.MethodGet, "/api/admin/mail-settings", nil, cookie, csrf)
	if rec.Code != http.StatusOK || payload["smtp_user"] != "app@gmail.com" || payload["daily_limit"] != float64(5) {
		t.Fatalf("get = %d %+v", rec.Code, payload)
	}
	if strings.Contains(rec.Body.String(), appPass) {
		t.Fatal("app password leaked in GET response")
	}

	raw, err := os.ReadFile(filepath.Join(env.secretRoot, secrets.MailSecretsFile))
	if err != nil {
		t.Fatalf("secrets file: %v", err)
	}
	if strings.Contains(string(raw), appPass) {
		t.Fatal("app password stored in plaintext")
	}
	service, ok := env.app.Mailer.(*mailService)
	if !ok {
		t.Fatalf("mailer type %T", env.app.Mailer)
	}
	if got := service.config().Pass; got != appPass {
		t.Fatalf("decrypted pass = %q", got)
	}

	rec, payload = env.request(t, http.MethodPut, "/api/admin/mail-settings", map[string]any{
		"daily_limit": 9,
	}, cookie, csrf)
	if rec.Code != http.StatusOK || payload["has_password"] != true || payload["daily_limit"] != float64(9) {
		t.Fatalf("keep-password put = %d %+v", rec.Code, payload)
	}
}

func TestMailSettingsRequiresAdmin(t *testing.T) {
	env := newMailAdminEnv(t)
	cookie, csrf := env.login(t, "plain")
	rec, payload := env.request(t, http.MethodGet, "/api/admin/mail-settings", nil, cookie, csrf)
	if rec.Code != http.StatusForbidden || errorCode(t, payload) != "FORBIDDEN" {
		t.Fatalf("non-admin get = %d %+v", rec.Code, payload)
	}
	rec, payload = env.request(t, http.MethodPut, "/api/admin/mail-settings", map[string]any{"daily_limit": 1}, cookie, csrf)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin put = %d %+v", rec.Code, payload)
	}
}

func TestMailDailyQuotaBlocksSend(t *testing.T) {
	env := newMailAdminEnv(t)
	if err := env.app.DB.SaveMailSettings(store.MailSettings{
		SMTPHost: "smtp.gmail.com", SMTPPort: 587, SMTPUser: "app@gmail.com", DailyLimit: 2,
	}); err != nil {
		t.Fatalf("SaveMailSettings: %v", err)
	}
	if err := env.app.Secrets.SetMailPassword("app-pass"); err != nil {
		t.Fatalf("SetMailPassword: %v", err)
	}
	day := store.MailDay(time.Now())
	if _, err := env.app.DB.Exec("INSERT INTO mail_usage (day, sent) VALUES (?, 2)", day); err != nil {
		t.Fatalf("seed usage: %v", err)
	}
	rec, payload := env.request(t, http.MethodPost, "/api/auth/forgot-password", map[string]any{"email": "admin@example.com"}, nil, "")
	if rec.Code != http.StatusTooManyRequests || errorCode(t, payload) != "MAIL_QUOTA_EXCEEDED" {
		t.Fatalf("over-quota forgot = %d %+v", rec.Code, payload)
	}
}
