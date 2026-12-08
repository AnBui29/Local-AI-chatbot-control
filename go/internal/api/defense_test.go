package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/ratelimit"
)

func TestDefenseModeBlocksRegister(t *testing.T) {
	env := newAuthTestApp(t)
	mode := defense.New(filepath.Join(t.TempDir(), "defense.mode"))
	if err := mode.Set(true, 0); err != nil {
		t.Fatal(err)
	}
	env.app.Defense = mode

	body := map[string]any{"username": "newbie", "password": "password123", "device_id": "dev-1", "device_key": "k"}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/register", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.app.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	errObj, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error envelope: %s", rec.Body.String())
	}
	if errObj["code"] != "REGISTRATION_DISABLED" {
		t.Fatalf("code = %v, want REGISTRATION_DISABLED", errObj["code"])
	}
}

func TestRateLimitReturns429WithRetryAfter(t *testing.T) {
	env := newAuthTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/bots", nil)
	req.RemoteAddr = "203.0.113.9:1234"

	for i := 0; i < 300; i++ {
		rec := httptest.NewRecorder()
		env.app.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("rate limited too early at request %d", i)
		}
	}
	rec := httptest.NewRecorder()
	env.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header")
	}
}

func TestLoginRequestLimitsRejectBeforeAuth(t *testing.T) {
	env := newAuthTestApp(t)
	env.app.limits.loginIP = ratelimit.NewWindow(time.Minute, 2)
	env.app.limits.loginTotal = ratelimit.NewWindow(time.Minute, 3)
	post := func(addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"username":"  ","password":"  "}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		env.app.ServeHTTP(rec, req)
		return rec
	}
	for _, step := range []struct {
		addr string
		want int
	}{
		{"203.0.113.20:10001", http.StatusBadRequest},
		{"203.0.113.20:10002", http.StatusBadRequest},
		{"203.0.113.20:10003", http.StatusTooManyRequests},
		{"203.0.113.21:10001", http.StatusBadRequest},
		{"203.0.113.22:10001", http.StatusTooManyRequests},
	} {
		rec := post(step.addr)
		if rec.Code != step.want {
			t.Fatalf("%s: got %d, want %d; body=%s", step.addr, rec.Code, step.want, rec.Body.String())
		}
		if step.want == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Fatal("missing Retry-After header")
		}
	}
}

func TestWebhookPathBypassesRateLimit(t *testing.T) {
	env := newAuthTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/webhooks/zalo", nil)
	req.RemoteAddr = "203.0.113.9:1234"

	for i := 0; i < 500; i++ {
		rec := httptest.NewRecorder()
		env.app.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("webhook rate limited at request %d", i)
		}
	}
}

func TestInflightCapReturns503(t *testing.T) {
	env := newAuthTestApp(t)
	env.app.inflight = defense.NewSemaphore(0)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	env.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
