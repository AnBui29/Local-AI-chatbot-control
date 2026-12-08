package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

func (a *authTestApp) loginAs(t *testing.T, username, password, deviceID, deviceKey string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body := map[string]any{
		"username": username, "password": password,
		"device_id": deviceID, "device_key": deviceKey, "device_label": "Lock test",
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

func (a *authTestApp) postJSON(t *testing.T, path string, body map[string]any, cookie *http.Cookie, csrf, deviceID, deviceKey string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-Id", deviceID)
	req.Header.Set("X-Device-Key", deviceKey)
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	a.app.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec, payload
}

func errorCode(t *testing.T, payload map[string]any) string {
	t.Helper()
	raw, ok := payload["error"].(map[string]any)
	if !ok {
		return ""
	}
	return raw["code"].(string)
}

func TestLoginSoftLockAfterFiveFailuresAndBlocksCorrectPassword(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	deviceID := "device-lock-aaaaaaa"
	deviceKey := "key-lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	for i := 0; i < 4; i++ {
		rec, payload := env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
		if rec.Code != http.StatusUnauthorized || errorCode(t, payload) != "AUTH_INVALID" {
			t.Fatalf("failure %d = %d %+v", i+1, rec.Code, payload)
		}
	}
	rec, payload := env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	if rec.Code != http.StatusLocked || errorCode(t, payload) != "AUTH_LOCKED" {
		t.Fatalf("fifth failure = %d %+v", rec.Code, payload)
	}
	lock, err := env.app.DB.ReadLoginLock("u_auth")
	if err != nil {
		t.Fatal(err)
	}
	if lock.LockLevel != store.LoginLockSoft || lock.LockCount != 1 || lock.FailedAttempts != 0 {
		t.Fatalf("lock state = %+v", lock)
	}

	blocked, blockedPayload := env.loginAs(t, "tester", "secret123", deviceID, deviceKey)
	if blocked.Code != http.StatusLocked || errorCode(t, blockedPayload) != "AUTH_LOCKED" {
		t.Fatalf("correct password while soft-locked = %d %+v", blocked.Code, blockedPayload)
	}
}

func TestSecondLockStaysTemporaryByDefault(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	deviceID := "device-lock-bbbbbbb"
	deviceKey := "key-lock-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	for i := 0; i < 5; i++ {
		rec, _ := env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
		if i == 4 && rec.Code != http.StatusLocked {
			t.Fatalf("first lock = %d, want 423", rec.Code)
		}
	}
	if _, err := env.app.DB.Exec("UPDATE users SET locked_until = ? WHERE id = ?",
		time.Now().Add(-time.Minute).UTC().Format(jsonx.TimeFormat), "u_auth"); err != nil {
		t.Fatal(err)
	}
	var lastRec *httptest.ResponseRecorder
	var last map[string]any
	for i := 0; i < 5; i++ {
		lastRec, last = env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	}
	if lastRec.Code != http.StatusLocked || errorCode(t, last) != "AUTH_LOCKED" {
		t.Fatalf("second lock = %d %+v, want AUTH_LOCKED", lastRec.Code, last)
	}
	lock, err := env.app.DB.ReadLoginLock("u_auth")
	if err != nil {
		t.Fatal(err)
	}
	if lock.LockLevel != store.LoginLockSoft || lock.LockCount != 2 || !lock.Active(time.Now().UTC()) {
		t.Fatalf("second lock state = %+v", lock)
	}
}

func TestLoginLockLastsFiveHours(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	deviceID := "device-lock-ccccccc"
	deviceKey := "key-lock-cccccccccccccccccccccccccccccccc"

	for i := 0; i < 5; i++ {
		env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	}
	lock, err := env.app.DB.ReadLoginLock("u_auth")
	if err != nil {
		t.Fatal(err)
	}
	until, ok := store.ParseTime(lock.LockedUntil)
	if !ok {
		t.Fatalf("locked_until = %q, want a timestamp", lock.LockedUntil)
	}
	remaining := time.Until(until)
	if remaining < 4*time.Hour+59*time.Minute || remaining > 5*time.Hour+time.Minute {
		t.Fatalf("remaining lock = %v, want about 5 hours", remaining)
	}

	blocked, blockedPayload := env.loginAs(t, "tester", "secret123", deviceID, deviceKey)
	if blocked.Code != http.StatusLocked || errorCode(t, blockedPayload) != "AUTH_LOCKED" {
		t.Fatalf("correct password while locked = %d %+v", blocked.Code, blockedPayload)
	}
	message, _ := blockedPayload["error"].(map[string]any)["message"].(string)
	if !strings.Contains(message, "5 giờ") {
		t.Fatalf("lock message = %q, want it to mention 5 giờ", message)
	}
}

func TestAdminUnlockClearsLockAndAllowsLogin(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	if _, err := env.app.DB.CreateUser(store.CreateUserParams{
		ID: "u_target", Username: "target", DisplayName: "Target",
		PasswordHash: auth.HashPassword("targetpass123"), Role: "user",
	}); err != nil {
		t.Fatal(err)
	}
	targetDevice := "device-target-aaaa"
	targetKey := "key-target-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for i := 0; i < 5; i++ {
		env.loginAs(t, "target", "wrong-password", targetDevice, targetKey)
	}
	if lock, _ := env.app.DB.ReadLoginLock("u_target"); !lock.Active(time.Now().UTC()) {
		t.Fatalf("target should be locked: %+v", lock)
	}

	adminRec, _ := env.login(t, "device-admin-aaaa", "key-admin-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	adminCookie := cookieFor(t, adminRec)
	_, sessionPayload := env.session(t, adminCookie, "device-admin-aaaa", "key-admin-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	csrf := sessionPayload["csrf"].(string)

	unlockRec, unlockPayload := env.postJSON(t, "/api/users/u_target/unlock", map[string]any{},
		adminCookie, csrf, "device-admin-aaaa", "key-admin-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if unlockRec.Code != http.StatusOK || unlockPayload["updated"] != true {
		t.Fatalf("unlock = %d %+v", unlockRec.Code, unlockPayload)
	}
	okRec, okPayload := env.loginAs(t, "target", "targetpass123", targetDevice, targetKey)
	if okRec.Code != http.StatusOK || okPayload["authenticated"] != true {
		t.Fatalf("target login after unlock = %d %+v", okRec.Code, okPayload)
	}
}

func TestPasswordResetClearsLoginLock(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	deviceID := "device-reset-aaaaa"
	deviceKey := "key-reset-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for i := 0; i < 5; i++ {
		env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	}
	if err := env.app.DB.SetUserPassword("u_auth", auth.HashPassword("newsecret123")); err != nil {
		t.Fatal(err)
	}
	rec, payload := env.loginAs(t, "tester", "newsecret123", deviceID, deviceKey)
	if rec.Code != http.StatusOK || payload["authenticated"] != true {
		t.Fatalf("login after password reset = %d %+v", rec.Code, payload)
	}
}

func TestFailedAttemptsOutsideWindowDoNotAccumulate(t *testing.T) {
	auth.ResetRateLimits()
	env := newAuthTestApp(t)
	deviceID := "device-window-aaaa"
	deviceKey := "key-window-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for i := 0; i < 4; i++ {
		env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	}
	if _, err := env.app.DB.Exec("UPDATE users SET last_failed_at = ? WHERE id = ?",
		time.Now().Add(-time.Hour).UTC().Format(jsonx.TimeFormat), "u_auth"); err != nil {
		t.Fatal(err)
	}
	rec, payload := env.loginAs(t, "tester", "wrong-password", deviceID, deviceKey)
	if rec.Code != http.StatusUnauthorized || errorCode(t, payload) != "AUTH_INVALID" {
		t.Fatalf("failure after window = %d %+v", rec.Code, payload)
	}
	lock, _ := env.app.DB.ReadLoginLock("u_auth")
	if lock.FailedAttempts != 1 || lock.LockLevel != store.LoginLockNone {
		t.Fatalf("window reset state = %+v", lock)
	}
}
