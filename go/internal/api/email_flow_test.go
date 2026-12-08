package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/store"
)

type capturedMail struct {
	to      string
	subject string
	html    string
}

type fakeMailer struct {
	sent []capturedMail
}

func (m *fakeMailer) Enabled() bool { return true }

func (m *fakeMailer) Send(to, subject, html string) error {
	m.sent = append(m.sent, capturedMail{to: to, subject: subject, html: html})
	return nil
}

func (m *fakeMailer) lastToken(t *testing.T) string {
	t.Helper()
	if len(m.sent) == 0 {
		t.Fatal("no mail sent")
	}
	body := m.sent[len(m.sent)-1].html
	index := strings.Index(body, "token=")
	if index < 0 {
		t.Fatalf("no token in mail: %s", body)
	}
	rest := body[index+len("token="):]
	if end := strings.IndexAny(rest, "\"&<"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

type emailTestApp struct {
	app  *App
	mail *fakeMailer
}

func newEmailTestApp(t *testing.T) *emailTestApp {
	t.Helper()
	auth.ResetEmailLimits()
	t.Cleanup(auth.ResetEmailLimits)
	db, err := store.Open(filepath.Join(t.TempDir(), "email.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_test", Username: "tester", DisplayName: "Tester",
		PasswordHash: auth.HashPassword("secret123"), Role: "admin",
		Email: "tester@example.com",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := db.MarkEmailVerified("u_test"); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	mail := &fakeMailer{}
	app := &App{
		Settings: &config.Settings{AllowRegistration: true},
		DB:       db,
		Sessions: auth.NewManager("test-secret", false),
		Mailer:   mail,
		limits:   newRequestLimits(),
		inflight: defense.NewSemaphore(256),
		stats:    &defense.Stats{},
		mux:      http.NewServeMux(),
		started:  time.Now(),
	}
	app.registerRoutes()
	return &emailTestApp{app: app, mail: mail}
}

func (e *emailTestApp) post(t *testing.T, path string, payload map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	return e.postFrom(t, "192.0.2.1:1234", path, payload)
}

func (e *emailTestApp) postFrom(t *testing.T, remote, path string, payload map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func devicePayload() map[string]any {
	return map[string]any{
		"device_id":    "device-aaaaaaaaaaaa",
		"device_key":   "key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"device_label": "Test browser",
	}
}

func TestForgotPasswordResetFlow(t *testing.T) {
	env := newEmailTestApp(t)
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusOK || body["sent"] != true {
		t.Fatalf("forgot = %d %+v", rec.Code, body)
	}
	if len(env.mail.sent) != 1 || env.mail.sent[0].to != "tester@example.com" {
		t.Fatalf("mail = %+v", env.mail.sent)
	}
	token := env.mail.lastToken(t)

	rec, body = env.post(t, "/api/auth/reset-password", map[string]any{"token": token, "new_password": "New-Password-2026!"})
	if rec.Code != http.StatusOK || body["updated"] != true {
		t.Fatalf("reset = %d %+v", rec.Code, body)
	}
	rec, body = env.post(t, "/api/auth/reset-password", map[string]any{"token": token, "new_password": "again"})
	if rec.Code != http.StatusBadRequest || errorCode(t, body) != "EMAIL_TOKEN_INVALID" {
		t.Fatalf("token replay = %d %+v", rec.Code, body)
	}

	login := devicePayload()
	login["username"], login["password"] = "tester", "secret123"
	rec, _ = env.post(t, "/api/auth/login", login)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d, want 401", rec.Code)
	}
	login["password"] = "New-Password-2026!"
	rec, body = env.post(t, "/api/auth/login", login)
	if rec.Code != http.StatusOK || body["authenticated"] != true {
		t.Fatalf("new password login = %d %+v", rec.Code, body)
	}
}

func TestForgotPasswordDoesNotEnumerate(t *testing.T) {
	env := newEmailTestApp(t)
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "nobody@example.com"})
	if rec.Code != http.StatusOK || body["sent"] != true || len(env.mail.sent) != 0 {
		t.Fatalf("unknown email = %d %+v, mail %d", rec.Code, body, len(env.mail.sent))
	}
	rec, body = env.post(t, "/api/auth/forgot-password", map[string]any{"username": "tester"})
	if rec.Code != http.StatusOK || body["sent"] != true || len(env.mail.sent) != 1 {
		t.Fatalf("username lookup = %d %+v, mail %d", rec.Code, body, len(env.mail.sent))
	}
}

func TestForgotPasswordRateLimited(t *testing.T) {
	env := newEmailTestApp(t)
	for i := 0; i < 5; i++ {
		rec, _ := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d = %d, want 200", i+1, rec.Code)
		}
	}
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusTooManyRequests || errorCode(t, body) != "EMAIL_RATE_LIMITED" {
		t.Fatalf("sixth request = %d %+v", rec.Code, body)
	}
}

func TestForgotPasswordWithoutSMTP(t *testing.T) {
	env := newEmailTestApp(t)
	env.app.Mailer = nil
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusServiceUnavailable || errorCode(t, body) != "MAIL_NOT_CONFIGURED" {
		t.Fatalf("no smtp = %d %+v", rec.Code, body)
	}
}

func TestVerifyEmailToken(t *testing.T) {
	env := newEmailTestApp(t)
	if err := env.app.DB.CreateEmailToken("u_test", store.EmailTokenVerify,
		env.app.Sessions.HashToken("raw-verify-token"), "tester@example.com", time.Hour); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	rec, body := env.post(t, "/api/auth/verify-email", map[string]any{"token": "raw-verify-token"})
	if rec.Code != http.StatusOK || body["verified"] != true {
		t.Fatalf("verify = %d %+v", rec.Code, body)
	}
	raw, err := env.app.DB.GetUserRaw("u_test")
	if err != nil || asInt(raw["email_verified"]) != 1 {
		t.Fatalf("email_verified = %v, %v", raw["email_verified"], err)
	}
	rec, body = env.post(t, "/api/auth/verify-email", map[string]any{"token": "raw-verify-token"})
	if rec.Code != http.StatusBadRequest || errorCode(t, body) != "EMAIL_TOKEN_INVALID" {
		t.Fatalf("replay = %d %+v", rec.Code, body)
	}
}

func TestVerifyEmailTokenWrongAddress(t *testing.T) {
	env := newEmailTestApp(t)
	if err := env.app.DB.CreateEmailToken("u_test", store.EmailTokenVerify,
		env.app.Sessions.HashToken("stale-token"), "other@example.com", time.Hour); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	rec, body := env.post(t, "/api/auth/verify-email", map[string]any{"token": "stale-token"})
	if rec.Code != http.StatusBadRequest || errorCode(t, body) != "EMAIL_TOKEN_INVALID" {
		t.Fatalf("stale address = %d %+v", rec.Code, body)
	}
}

func TestResetPasswordRejectsExpired(t *testing.T) {
	env := newEmailTestApp(t)
	if err := env.app.DB.CreateEmailToken("u_test", store.EmailTokenReset,
		env.app.Sessions.HashToken("expired-token"), "tester@example.com", -time.Minute); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	rec, body := env.post(t, "/api/auth/reset-password", map[string]any{"token": "expired-token", "new_password": "New-Password-2026!"})
	if rec.Code != http.StatusBadRequest || errorCode(t, body) != "EMAIL_TOKEN_INVALID" {
		t.Fatalf("expired = %d %+v", rec.Code, body)
	}
}

func TestResetEmailDailyCapAndAdminManualSend(t *testing.T) {
	env := newEmailTestApp(t)
	day := store.MailDay(time.Now())
	for i := 0; i < emailResetDailyLimit; i++ {
		ok, err := env.app.DB.ReserveResetEmailSlot("tester@example.com", day, emailResetDailyLimit)
		if err != nil || !ok {
			t.Fatalf("reserve %d = %v, %v", i+1, ok, err)
		}
	}
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusOK || body["sent"] != true || len(env.mail.sent) != 0 {
		t.Fatalf("capped forgot = %d %+v, mail %d", rec.Code, body, len(env.mail.sent))
	}

	login := devicePayload()
	login["username"], login["password"] = "tester", "secret123"
	rec, loginBody := env.post(t, "/api/auth/login", login)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login set no cookie")
	}
	csrf, _ := loginBody["csrf"].(string)
	req := httptest.NewRequest(http.MethodPost, "/api/users/u_test/reset-email", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("X-Device-Id", login["device_id"].(string))
	req.Header.Set("X-Device-Key", login["device_key"].(string))
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	env.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manual send = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.mail.sent) != 1 || env.mail.sent[0].to != "tester@example.com" {
		t.Fatalf("manual mail = %+v", env.mail.sent)
	}
}

func TestForgotPasswordRequiresVerifiedEmail(t *testing.T) {
	env := newEmailTestApp(t)
	if err := env.app.DB.SetUserEmail("u_test", "tester@example.com", false); err != nil {
		t.Fatalf("SetUserEmail: %v", err)
	}
	rec, body := env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusOK || body["sent"] != true || len(env.mail.sent) != 0 {
		t.Fatalf("unverified forgot = %d %+v, mail %d", rec.Code, body, len(env.mail.sent))
	}
	if err := env.app.DB.MarkEmailVerified("u_test"); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	rec, body = env.post(t, "/api/auth/forgot-password", map[string]any{"email": "tester@example.com"})
	if rec.Code != http.StatusOK || body["sent"] != true || len(env.mail.sent) != 1 {
		t.Fatalf("verified forgot = %d %+v, mail %d", rec.Code, body, len(env.mail.sent))
	}
}

func TestSetMyEmailRequiresCurrentPassword(t *testing.T) {
	env := newEmailTestApp(t)
	user, err := env.app.DB.GetUserRaw("u_test")
	if err != nil {
		t.Fatal(err)
	}
	call := func(payload map[string]any) *apierr.Error {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPut, "/api/auth/email", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		c := &Ctx{App: env.app, W: httptest.NewRecorder(), R: req, Raw: user}
		return env.app.setMyEmail(c)
	}
	if apiErr := call(map[string]any{"email": "new@example.com", "current_password": "wrong"}); apiErr == nil ||
		apiErr.Spec.Code != "AUTH_PASSWORD_INVALID" {
		t.Fatalf("wrong password = %#v, want AUTH_PASSWORD_INVALID", apiErr)
	}
	if apiErr := call(map[string]any{"email": "new@example.com", "current_password": "secret123"}); apiErr != nil {
		t.Fatalf("correct password: %v", apiErr)
	}
	raw, err := env.app.DB.GetUserRaw("u_test")
	if err != nil {
		t.Fatal(err)
	}
	if asString(raw["email"]) != "new@example.com" || asBool(raw["email_verified"]) {
		t.Fatalf("email change = %#v, want new@example.com unverified", raw)
	}
}

func TestRegisterWithEmailSendsVerification(t *testing.T) {
	env := newEmailTestApp(t)
	payload := devicePayload()
	payload["username"], payload["password"], payload["email"] = "newuser", "Secret-Pass-2026", "new@example.com"
	rec, body := env.post(t, "/api/auth/register", payload)
	if rec.Code != http.StatusCreated || body["authenticated"] != true {
		t.Fatalf("register = %d %+v", rec.Code, body)
	}
	if len(env.mail.sent) != 1 || env.mail.sent[0].to != "new@example.com" {
		t.Fatalf("mail = %+v", env.mail.sent)
	}
	user := body["user"].(map[string]any)
	if user["email"] != "new@example.com" || user["email_verified"] != false {
		t.Fatalf("user = %+v", user)
	}
	token := env.mail.lastToken(t)
	rec, body = env.post(t, "/api/auth/verify-email", map[string]any{"token": token})
	if rec.Code != http.StatusOK || body["verified"] != true {
		t.Fatalf("verify = %d %+v", rec.Code, body)
	}

	dup := devicePayload()
	dup["username"], dup["password"], dup["email"] = "otheruser", "Secret-Pass-2026", "new@example.com"
	rec, body = env.postFrom(t, "192.0.2.2:1234", "/api/auth/register", dup)
	if rec.Code != http.StatusConflict || errorCode(t, body) != "EMAIL_TAKEN" {
		t.Fatalf("duplicate email = %d %+v", rec.Code, body)
	}
}
