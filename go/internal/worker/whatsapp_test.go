package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"botcontrolplane/internal/instancecfg"
)

// tinyPNG is a valid 1x1 PNG, enough for http.DetectContentType.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

type fakeGOWA struct {
	t            *testing.T
	mu           sync.Mutex
	created      bool
	loggedIn     bool
	qrCalls      int
	sends        []map[string]any
	presence     []map[string]any
	webhook      string
	secret       string
	authSeen     string
	missingAs500 bool
}

func (f *fakeGOWA) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("OK"))
	})
	mux.HandleFunc("/statics/qr.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tinyPNG)
	})
	mux.HandleFunc("/devices/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.authSeen = r.Header.Get("Authorization")
		if !f.created {
			if f.missingAs500 {
				// GOWA v9 panics on an unknown device and answers 500.
				writeEnvelope(w, 500, "INTERNAL_SERVER_ERROR", "device whatsapp-01 not found", nil)
				return
			}
			writeEnvelope(w, 404, "NOT_FOUND", "device not found", nil)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			writeEnvelope(w, 200, "SUCCESS", "Device status", map[string]any{
				"device_id": "whatsapp-01", "is_connected": f.loggedIn, "is_logged_in": f.loggedIn,
			})
		case strings.HasSuffix(r.URL.Path, "/login"):
			f.qrCalls++
			writeEnvelope(w, 200, "SUCCESS", "Login success", map[string]any{
				"device_id": "whatsapp-01", "qr_link": "/statics/qr.png", "qr_duration": 30,
			})
		case strings.HasSuffix(r.URL.Path, "/webhook"):
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if url, ok := payload["webhook_url"].(string); ok {
				f.webhook = url
			}
			f.secret, _ = payload["webhook_secret"].(string)
			writeEnvelope(w, 200, "SUCCESS", "Device webhook updated", nil)
		default:
			writeEnvelope(w, 200, "SUCCESS", "Device info", map[string]any{
				"id": "whatsapp-01", "state": "disconnected",
			})
		}
	})
	mux.HandleFunc("/send/chat-presence", func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		f.mu.Lock()
		f.presence = append(f.presence, payload)
		f.mu.Unlock()
		writeEnvelope(w, 200, "SUCCESS", "Presence sent", nil)
	})
	mux.HandleFunc("/send/message", func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		f.mu.Lock()
		f.sends = append(f.sends, payload)
		f.authSeen = r.Header.Get("Authorization")
		f.mu.Unlock()
		if payload["phone"] == "fail@g.us" {
			writeEnvelope(w, 500, "INTERNAL_SERVER_ERROR", "send failed", nil)
			return
		}
		writeEnvelope(w, 200, "SUCCESS", "Success", map[string]any{"message_id": "stub-1"})
	})
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.created = true
		f.mu.Unlock()
		writeEnvelope(w, 200, "SUCCESS", "Device added", map[string]any{"id": "whatsapp-01"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			f.mu.Lock()
			f.webhook = "patched"
			f.mu.Unlock()
			writeEnvelope(w, 200, "SUCCESS", "Device webhook updated", nil)
			return
		}
		http.NotFound(w, r)
	})
	return mux
}

func writeEnvelope(w http.ResponseWriter, status int, code, message string, results any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"code": code, "message": message, "status": status}
	if results != nil {
		body["results"] = results
	}
	_ = json.NewEncoder(w).Encode(body)
}

func newTestWorker(t *testing.T, baseURL string) *Worker {
	t.Helper()
	root := t.TempDir()
	cfg := &instancecfg.Config{
		InstanceID:  "whatsapp-01",
		Name:        "WhatsApp test",
		Platform:    "whatsapp",
		Transport:   "gowa",
		InstanceDir: root,
		BotRoot:     root,
		Paths:       instancecfg.Paths{AuthDir: "auth", MediaDir: "media", LogDir: "logs"},
	}
	worker := &Worker{
		cfg:             cfg,
		st:              newState(cfg, 5111),
		controlPlaneURL: "http://127.0.0.1:1",
	}
	t.Setenv("GOWA_BASE_URL", baseURL)
	t.Setenv("GOWA_BASIC_AUTH", "user:pass")
	t.Setenv("GOWA_DEVICE_ID", "whatsapp-01")
	t.Setenv("GOWA_WEBHOOK_URL", "http://127.0.0.1:3000/api/webhooks/whatsapp/gowa")
	t.Setenv("GOWA_WEBHOOK_SECRET", "secret")
	return worker
}

func TestObserveWhatsAppCreatesDeviceAndFetchesQR(t *testing.T) {
	fake := &fakeGOWA{t: t}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)

	worker.observeWhatsApp()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if worker.st.currentLoginStatus() == "waiting_qr" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := worker.st.currentLoginStatus(); got != "waiting_qr" {
		t.Fatalf("login status = %q, want waiting_qr", got)
	}
	qrPath := filepath.Join(worker.cfg.AuthDir(), "qr.png")
	if data, err := os.ReadFile(qrPath); err != nil || len(data) == 0 {
		t.Fatalf("qr.png not written: %v", err)
	}
	if !worker.st.isConnectorReady() {
		t.Fatal("connector should be ready once GOWA answers")
	}
	if fake.authSeen == "" {
		t.Fatal("basic auth header missing")
	}
}

func TestObserveWhatsAppConnected(t *testing.T) {
	fake := &fakeGOWA{t: t, created: true, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)

	worker.observeWhatsApp()
	if got := worker.st.currentLoginStatus(); got != "connected" {
		t.Fatalf("login status = %q, want connected", got)
	}
}

func TestSendTextThroughGOWA(t *testing.T) {
	fake := &fakeGOWA{t: t, created: true, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)
	worker.st.setLogin("connected", nil)

	result := worker.sendToPlatform(map[string]any{
		"contact_id": "628123@s.whatsapp.net",
		"body":       "Dạ em chào anh",
	})
	if !result.ok {
		t.Fatalf("send failed: %+v", result)
	}
	if result.platformID != "stub-1" {
		t.Fatalf("platform id = %q", result.platformID)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.sends) != 1 || fake.sends[0]["phone"] != "628123@s.whatsapp.net" {
		t.Fatalf("unexpected sends: %+v", fake.sends)
	}
}

func TestTypingDelayShowsPresenceAndWaits(t *testing.T) {
	fake := &fakeGOWA{t: t, created: true, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)
	worker.st.setLogin("connected", nil)

	started := time.Now()
	result := worker.sendToPlatform(map[string]any{
		"contact_id":   "628123@s.whatsapp.net",
		"body":         "Dạ em chào anh",
		"content_type": "text",
		"typing_ms":    float64(80),
	})
	elapsed := time.Since(started)
	if !result.ok {
		t.Fatalf("send failed: %+v", result)
	}
	if elapsed < 70*time.Millisecond {
		t.Fatalf("send returned after %s, want typing delay", elapsed)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.presence) != 2 ||
		fake.presence[0]["action"] != "start" || fake.presence[1]["action"] != "stop" {
		t.Fatalf("presence calls = %+v, want start then stop", fake.presence)
	}
	if len(fake.sends) != 1 {
		t.Fatalf("sends = %+v, want exactly one message", fake.sends)
	}
}

func TestSendThroughGOWAFailure(t *testing.T) {
	fake := &fakeGOWA{t: t, created: true, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)
	worker.st.setLogin("connected", nil)

	result := worker.sendToPlatform(map[string]any{
		"contact_id": "fail@g.us",
		"body":       "test",
	})
	if result.ok || result.errorCode != "SEND_FAILED" {
		t.Fatalf("result = %+v, want SEND_FAILED", result)
	}
}

func TestSendRejectedWhenNotConnected(t *testing.T) {
	worker := newTestWorker(t, "http://127.0.0.1:1")
	result := worker.sendToPlatform(map[string]any{"contact_id": "x@s.whatsapp.net", "body": "hi"})
	if result.ok || result.errorCode != "BOT_NOT_READY" {
		t.Fatalf("result = %+v, want BOT_NOT_READY", result)
	}
}

func TestGOWAUnreachableReportsReconnecting(t *testing.T) {
	worker := newTestWorker(t, "http://127.0.0.1:1")
	worker.st.setConnectorReady(true)
	worker.observeWhatsApp()
	if got := worker.st.currentLoginStatus(); got != "reconnecting" {
		t.Fatalf("login status = %q, want reconnecting", got)
	}
}

func TestGOWADeviceMissingAs500IsCreated(t *testing.T) {
	// GOWA v9 answers 500 "device ... not found" instead of 404; the observer
	// must still create the slot and reach waiting_qr.
	t.Setenv("GOWA_WEBHOOK_URL", "http://127.0.0.1:9/api/webhooks/whatsapp/gowa")
	t.Setenv("GOWA_WEBHOOK_SECRET", "test-secret")
	fake := &fakeGOWA{t: t, missingAs500: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)

	worker.observeWhatsApp()

	// The QR fetch runs in a kicked goroutine, so allow it to land.
	deadline := time.Now().Add(3 * time.Second)
	for worker.st.currentLoginStatus() != "waiting_qr" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := worker.st.currentLoginStatus(); got != "waiting_qr" {
		t.Fatalf("login status = %q, want waiting_qr", got)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !fake.created {
		t.Fatal("device was not created")
	}
	if fake.webhook == "" {
		t.Fatal("webhook was not registered")
	}
}

func TestSendDeduplicatesByMessageID(t *testing.T) {
	fake := &fakeGOWA{t: t, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)
	worker.st.setLogin("connected", nil)

	payload := map[string]any{
		"message_id":   "m-1",
		"contact_id":   "628123456789@s.whatsapp.net",
		"body":         "Xin chào",
		"content_type": "text",
	}
	first := worker.sendToPlatform(payload)
	second := worker.sendToPlatform(payload)
	if !first.ok || !second.ok {
		t.Fatalf("send results = %+v / %+v, want ok", first, second)
	}
	if second.platformID != first.platformID {
		t.Fatalf("platform id = %q, want cached %q", second.platformID, first.platformID)
	}
	fake.mu.Lock()
	sends := len(fake.sends)
	fake.mu.Unlock()
	if sends != 1 {
		t.Fatalf("GOWA sends = %d, want 1 (message_id must be an idempotency key)", sends)
	}
}

func TestLoginOnConnectedBotDoesNotRepair(t *testing.T) {
	fake := &fakeGOWA{t: t, loggedIn: true}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)
	worker.st.setLogin("connected", nil)

	worker.handleLogin()
	if got := worker.st.currentLoginStatus(); got != "connected" {
		t.Fatalf("login status = %q, want connected (guard must run before setLogin)", got)
	}
	time.Sleep(100 * time.Millisecond)
	fake.mu.Lock()
	calls := fake.qrCalls
	fake.mu.Unlock()
	if calls != 0 {
		t.Fatalf("GOWA login calls = %d, want 0 on a connected device", calls)
	}
}

func TestLogoutLatchSurvivesUntilLogin(t *testing.T) {
	fake := &fakeGOWA{t: t}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	worker := newTestWorker(t, server.URL)

	worker.handleLogout()
	if got := worker.st.currentLoginStatus(); got != "logged_out" {
		t.Fatalf("login status = %q, want logged_out", got)
	}
	if !worker.isLoggedOutByOperator() {
		t.Fatal("logout latch missing: observer would re-pair the device")
	}
	worker.handleLogin()
	if worker.isLoggedOutByOperator() {
		t.Fatal("logout latch still set after an explicit login")
	}
}
