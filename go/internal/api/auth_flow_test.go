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

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/store"
)

type authTestApp struct {
	app *App
}

func newAuthTestApp(t *testing.T) *authTestApp {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "auth.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_auth", Username: "tester", DisplayName: "Tester",
		PasswordHash: auth.HashPassword("secret123"), Role: "admin",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	app := &App{
		Settings: &config.Settings{AllowRegistration: true},
		DB:       db,
		Sessions: auth.NewManager("test-secret", false),
		limits:   newRequestLimits(),
		inflight: defense.NewSemaphore(256),
		stats:    &defense.Stats{},
		mux:      http.NewServeMux(),
		started:  time.Now(),
	}
	app.registerRoutes()
	return &authTestApp{app: app}
}

func (a *authTestApp) login(t *testing.T, deviceID, deviceKey string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body := map[string]any{
		"username": "tester", "password": "secret123",
		"device_id": deviceID, "device_key": deviceKey, "device_label": "Test browser",
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec, payload
}

func (a *authTestApp) session(t *testing.T, cookie *http.Cookie, deviceID, deviceKey string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	req.Header.Set("X-Device-Id", deviceID)
	req.Header.Set("X-Device-Key", deviceKey)
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec, payload
}

func cookieFor(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == auth.CookieName {
			return cookie
		}
	}
	t.Fatalf("login did not set %s: %v", auth.CookieName, rec.Result().Cookies())
	return nil
}

func TestLoginRequiresDeviceProofAndBindsSession(t *testing.T) {
	env := newAuthTestApp(t)
	rec, payload := env.login(t, "device-aaaaaaaaaaaa", "key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if rec.Code != http.StatusOK || payload["authenticated"] != true {
		t.Fatalf("login = %d %+v", rec.Code, payload)
	}
	cookie := cookieFor(t, rec)
	if cookie.Value == "" {
		t.Fatal("empty session token")
	}

	okRec, okPayload := env.session(t, cookie, "device-aaaaaaaaaaaa", "key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if okRec.Code != http.StatusOK || okPayload["authenticated"] != true {
		t.Fatalf("own device session = %d %+v", okRec.Code, okPayload)
	}
	if okPayload["csrf"] == nil || okPayload["csrf"] == "" {
		t.Fatalf("missing csrf: %+v", okPayload)
	}

	badRec, badPayload := env.session(t, cookie, "device-aaaaaaaaaaaa", "key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("copied cookie status = %d, want 401", badRec.Code)
	}
	if code := badPayload["error"].(map[string]any)["code"]; code != "SESSION_DEVICE_MISMATCH" {
		t.Fatalf("copied cookie code = %v", code)
	}
}

func TestThirdLoginEvictsOldestAndReusesSameDeviceSlot(t *testing.T) {
	env := newAuthTestApp(t)
	rec1, _ := env.login(t, "device-111111111111", "key-1111111111111111111111111111111111111111")
	cookie1 := cookieFor(t, rec1)
	rec2, _ := env.login(t, "device-222222222222", "key-2222222222222222222222222222222222222222")
	cookie2 := cookieFor(t, rec2)
	rec3, _ := env.login(t, "device-333333333333", "key-3333333333333333333333333333333333333333")
	cookie3 := cookieFor(t, rec3)

	if rec1.Code != http.StatusOK || rec2.Code != http.StatusOK || rec3.Code != http.StatusOK {
		t.Fatalf("login codes = %d %d %d", rec1.Code, rec2.Code, rec3.Code)
	}
	evicted, evictedPayload := env.session(t, cookie1, "device-111111111111", "key-1111111111111111111111111111111111111111")
	if evicted.Code != http.StatusUnauthorized {
		t.Fatalf("oldest session status = %d, want 401", evicted.Code)
	}
	if code := evictedPayload["error"].(map[string]any)["code"]; code != "SESSION_REVOKED" {
		t.Fatalf("oldest session code = %v", code)
	}
	if got, _ := env.session(t, cookie3, "device-333333333333", "key-3333333333333333333333333333333333333333"); got.Code != http.StatusOK {
		t.Fatalf("newest session status = %d", got.Code)
	}

	// A fourth login from the same device as session 3 replaces its token and
	// must not evict session 2.
	rec4, _ := env.login(t, "device-333333333333", "key-3333333333333333333333333333333333333333")
	cookie4 := cookieFor(t, rec4)
	if got, _ := env.session(t, cookie4, "device-333333333333", "key-3333333333333333333333333333333333333333"); got.Code != http.StatusOK {
		t.Fatalf("replacement session status = %d", got.Code)
	}
	if got, _ := env.session(t, cookie2, "device-222222222222", "key-2222222222222222222222222222222222222222"); got.Code != http.StatusOK {
		t.Fatalf("second device status = %d, want still active", got.Code)
	}
}

func TestAPIV1DoesNotBypassAuthentication(t *testing.T) {
	env := newAuthTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	rec := httptest.NewRecorder()
	env.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/v1/me = %d, want 401", rec.Code)
	}
}

func TestCheckOriginAllowsSameHostWhenPublicOriginPinned(t *testing.T) {
	app := &App{Settings: &config.Settings{PublicOrigin: "https://bot.example.com"}}
	cases := []struct {
		name   string
		host   string
		origin string
		wantOK bool
	}{
		{name: "public origin", host: "bot.example.com", origin: "https://bot.example.com", wantOK: true},
		{name: "local same host", host: "127.0.0.1:3000", origin: "http://127.0.0.1:3000", wantOK: true},
		{name: "cross site", host: "bot.example.com", origin: "https://evil.example", wantOK: false},
		{name: "null origin", host: "bot.example.com", origin: "null", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader("{}"))
			req.Host = tc.host
			req.Header.Set("Origin", tc.origin)
			err := app.checkOrigin(app.Settings.PublicOrigin, req)
			if tc.wantOK && err != nil {
				t.Fatalf("checkOrigin(%q, %q) = %v, want nil", tc.host, tc.origin, err.Spec.Code)
			}
			if !tc.wantOK && (err == nil || err.Spec.Code != "ORIGIN_NOT_ALLOWED") {
				t.Fatalf("checkOrigin(%q, %q) = %v, want ORIGIN_NOT_ALLOWED", tc.host, tc.origin, err)
			}
		})
	}
}

func TestCheckOriginAllowsSameHostWithoutPublicOrigin(t *testing.T) {
	app := &App{Settings: &config.Settings{}}
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader("{}"))
	req.Host = "127.0.0.1:3000"
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	if err := app.checkOrigin("", req); err != nil {
		t.Fatalf("checkOrigin same host = %v, want nil", err.Spec.Code)
	}
	req.Header.Set("Origin", "https://evil.example")
	if err := app.checkOrigin("", req); err == nil || err.Spec.Code != "ORIGIN_NOT_ALLOWED" {
		t.Fatalf("checkOrigin cross site = %v, want ORIGIN_NOT_ALLOWED", err)
	}
}

func TestRegisterLimitsAccountsPerIPPerDay(t *testing.T) {
	env := newAuthTestApp(t)
	post := func(remote, username string) (*httptest.ResponseRecorder, map[string]any) {
		body := map[string]any{
			"username":   username,
			"password":   "Secret-Pass-2026",
			"device_id":  "device-" + username,
			"device_key": "key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/auth/register", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		env.app.ServeHTTP(rec, req)
		var payload map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		return rec, payload
	}

	first, firstBody := post("203.0.113.10:1000", "firstuser")
	if first.Code != http.StatusCreated {
		t.Fatalf("first register = %d %+v", first.Code, firstBody)
	}
	second, secondBody := post("203.0.113.10:1001", "seconduser")
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second register = %d, want 429: %+v", second.Code, secondBody)
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
	if code := secondBody["error"].(map[string]any)["code"]; code != "REGISTRATION_RATE_LIMITED" {
		t.Fatalf("second register code = %v", code)
	}
	other, otherBody := post("203.0.113.11:1002", "thirduser")
	if other.Code != http.StatusCreated {
		t.Fatalf("other IP register = %d %+v", other.Code, otherBody)
	}

	old := time.Now().Add(-25 * time.Hour).UTC().Format("2006-01-02T15:04:05+00:00")
	if _, err := env.app.DB.Exec("UPDATE registration_ip_limits SET created_at = ? WHERE ip = ?", old, "203.0.113.10"); err != nil {
		t.Fatal(err)
	}
	next, nextBody := post("203.0.113.10:1003", "fourthuser")
	if next.Code != http.StatusCreated {
		t.Fatalf("register after window = %d %+v", next.Code, nextBody)
	}
}

func TestLogoutRevokesToken(t *testing.T) {
	env := newAuthTestApp(t)
	rec, _ := env.login(t, "device-logout-aaaaa", "key-logout-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	cookie := cookieFor(t, rec)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "")
	req.AddCookie(cookie)
	req.Header.Set("X-Device-Id", "device-logout-aaaaa")
	req.Header.Set("X-Device-Key", "key-logout-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	// Logout is a safe-ish POST: obtain the CSRF token first.
	sessionReq := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	sessionReq.AddCookie(cookie)
	sessionReq.Header.Set("X-Device-Id", "device-logout-aaaaa")
	sessionReq.Header.Set("X-Device-Key", "key-logout-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	sessionRec := httptest.NewRecorder()
	env.app.ServeHTTP(sessionRec, sessionReq)
	var sessionPayload map[string]any
	_ = json.Unmarshal(sessionRec.Body.Bytes(), &sessionPayload)
	req.Header.Set("X-CSRF-Token", sessionPayload["csrf"].(string))

	logoutRec := httptest.NewRecorder()
	env.app.ServeHTTP(logoutRec, req)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout = %d %s", logoutRec.Code, logoutRec.Body.String())
	}
	after, afterPayload := env.session(t, cookie, "device-logout-aaaaa", "key-logout-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if after.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout = %d, want 401", after.Code)
	}
	if code := afterPayload["error"].(map[string]any)["code"]; code != "SESSION_REVOKED" {
		t.Fatalf("after logout code = %v", code)
	}
}
