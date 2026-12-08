package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/store"
)

type clickTestClient struct {
	app       *App
	cookies   []*http.Cookie
	csrf      string
	deviceID  string
	deviceKey string
}

func loginClickTestClient(t *testing.T, env *emailTestApp, username, password, deviceID, deviceKey string) *clickTestClient {
	t.Helper()
	payload := map[string]any{
		"username":     username,
		"password":     password,
		"device_id":    deviceID,
		"device_key":   deviceKey,
		"device_label": "Click test",
	}
	rec, body := env.post(t, "/api/auth/login", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s = %d %s", username, rec.Code, rec.Body.String())
	}
	csrf, _ := body["csrf"].(string)
	return &clickTestClient{
		app:       env.app,
		cookies:   rec.Result().Cookies(),
		csrf:      csrf,
		deviceID:  deviceID,
		deviceKey: deviceKey,
	}
}

func (c *clickTestClient) do(t *testing.T, method, path string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	raw := []byte("{}")
	if payload != nil {
		raw, _ = json.Marshal(payload)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", c.csrf)
	req.Header.Set("X-Device-Id", c.deviceID)
	req.Header.Set("X-Device-Key", c.deviceKey)
	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	c.app.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func errorDetail(body map[string]any) map[string]any {
	if apiErr, ok := body["error"].(map[string]any); ok {
		if detail, ok := apiErr["detail"].(map[string]any); ok {
			return detail
		}
	}
	return nil
}

func TestClickAbuseWarnsThenBlocksAndAdminUnblocks(t *testing.T) {
	env := newEmailTestApp(t)
	if _, err := env.app.DB.CreateUser(store.CreateUserParams{
		ID:           "u_user",
		Username:     "user1",
		DisplayName:  "User One",
		PasswordHash: auth.HashPassword("secret123"),
		Role:         "user",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	user := loginClickTestClient(t, env, "user1", "secret123",
		"device-user-aaaaaaaaaa", "key-user-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

	for want := 1; want <= 2; want++ {
		status, body := user.do(t, http.MethodPost, "/api/security/click-abuse",
			map[string]any{"action": "Lưu thay đổi"})
		if status != http.StatusOK {
			t.Fatalf("warning %d = %d %s", want, status, body)
		}
		if body["blocked"] == true {
			t.Fatalf("warning %d blocked early: %s", want, body)
		}
		if got := int(body["violations"].(float64)); got != want {
			t.Fatalf("warning %d violations = %d", want, got)
		}
	}

	status, body := user.do(t, http.MethodPost, "/api/security/click-abuse",
		map[string]any{"action": "Lưu thay đổi"})
	if status != http.StatusOK || body["blocked"] != true {
		t.Fatalf("third report = %d %s, want blocked", status, body)
	}
	if got := int(body["violations"].(float64)); got != store.ClickAbuseLimit {
		t.Fatalf("third report violations = %d", got)
	}

	status, body = user.do(t, http.MethodGet, "/api/license", nil)
	if status != http.StatusForbidden || errorCode(t, body) != "USER_BLOCKED" {
		t.Fatalf("blocked API = %d %s", status, body)
	}
	if detail := errorDetail(body); detail == nil || detail["reason"] == "" {
		t.Fatalf("blocked detail missing reason: %s", body)
	}

	status, body = user.do(t, http.MethodGet, "/api/auth/session", nil)
	if status != http.StatusOK || body["blocked"] != true {
		t.Fatalf("blocked session = %d %s", status, body)
	}
	if got := int(body["click_violations"].(float64)); got != store.ClickAbuseLimit {
		t.Fatalf("blocked session violations = %d", got)
	}

	admin := loginClickTestClient(t, env, "tester", "secret123",
		"device-admin-bbbbbbbbb", "key-admin-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	status, body = admin.do(t, http.MethodPost, "/api/users/u_user/unblock-clicks", nil)
	if status != http.StatusOK {
		t.Fatalf("unblock = %d %s", status, body)
	}

	status, body = user.do(t, http.MethodGet, "/api/license", nil)
	if status == http.StatusForbidden || errorCode(t, body) == "USER_BLOCKED" {
		t.Fatalf("unblocked API still blocked: %d %s", status, body)
	}

	status, body = admin.do(t, http.MethodGet, "/api/users", nil)
	if status != http.StatusOK {
		t.Fatalf("list users = %d %s", status, body)
	}
	items, _ := body["items"].([]any)
	found := false
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row["id"] != "u_user" {
			continue
		}
		found = true
		if row["click_blocked"] != false || int(row["click_violations"].(float64)) != 0 {
			t.Fatalf("unblocked row = %s", row)
		}
	}
	if !found {
		t.Fatal("u_user missing from list")
	}
}

func TestAdminClickAbuseIsRecordedButNotBlocked(t *testing.T) {
	env := newEmailTestApp(t)
	admin := loginClickTestClient(t, env, "tester", "secret123",
		"device-admin-cccccccccc", "key-admin-cccccccccccccccccccccccccccccccccc")

	for index := 0; index < store.ClickAbuseLimit; index++ {
		status, body := admin.do(t, http.MethodPost, "/api/security/click-abuse",
			map[string]any{"action": "Lưu thay đổi"})
		if status != http.StatusOK {
			t.Fatalf("admin report %d = %d %s", index+1, status, body)
		}
		if body["blocked"] == true {
			t.Fatalf("admin blocked at report %d: %s", index+1, body)
		}
	}
	status, body := admin.do(t, http.MethodGet, "/api/users", nil)
	if status != http.StatusOK {
		t.Fatalf("admin API after reports = %d %s", status, body)
	}
}
