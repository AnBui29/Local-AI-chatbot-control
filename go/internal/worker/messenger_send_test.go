package worker

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/instancecfg"
)

func TestClassifyMessengerGraphError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "deleted app",
			status: 400,
			body:   `{"error":{"message":"Error validating application. Application has been deleted.","type":"OAuthException","code":190}}`,
			want:   "INVALID_TOKEN",
		},
		{
			name:   "expired session",
			status: 401,
			body:   `{"error":{"message":"Session has expired","code":102}}`,
			want:   "INVALID_TOKEN",
		},
		{
			name:   "no matching user",
			status: 400,
			body:   `{"error":{"message":"(#100) Không tìm thấy người dùng phù hợp","type":"OAuthException","code":100}}`,
			want:   "INVALID_RECIPIENT",
		},
		{
			name:   "no matching user subcode",
			status: 400,
			body:   `{"error":{"message":"No matching user","code":100,"error_subcode":2018108}}`,
			want:   "INVALID_RECIPIENT",
		},
		{
			name:   "missing pages_messaging",
			status: 400,
			body:   `{"error":{"message":"(#10) This action requires pages_messaging permission","code":10}}`,
			want:   "MISSING_PERMISSION",
		},
		{
			name:   "rate limited",
			status: 400,
			body:   `{"error":{"message":"User is performing too many actions","code":613}}`,
			want:   "RATE_LIMITED",
		},
		{
			name:   "outside window",
			status: 400,
			body:   `{"error":{"message":"This message is sent outside of allowed window.","code":10,"error_subcode":2018278}}`,
			want:   "OUTSIDE_24H_WINDOW",
		},
		{
			name:   "upstream error",
			status: 500,
			body:   `{"error":{"message":"unknown","code":2}}`,
			want:   "SEND_INTERRUPTED",
		},
		{
			name:   "plain http error",
			status: 400,
			body:   `{}`,
			want:   "SEND_FAILED",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyMessengerGraphError(tc.status, tc.body)
			if got.errorCode != tc.want {
				t.Fatalf("errorCode = %q, want %q (message %q)", got.errorCode, tc.want, got.message)
			}
			if got.message == "" {
				t.Fatal("message must explain the failure")
			}
			if got.ok {
				t.Fatal("classified failure must not be ok")
			}
		})
	}
}

func TestClassifySendError(t *testing.T) {
	cases := []struct {
		name     string
		platform string
		status   int
		body     string
		want     string
	}{
		{name: "zalo plain http", platform: "zalo", status: 500, body: "{}", want: "SEND_FAILED"},
		{name: "zalo empty body", platform: "zalo", status: 503, body: "", want: "SEND_FAILED"},
		{name: "messenger delegates", platform: "messenger", status: 400, body: `{"error":{"message":"(#100) Không tìm thấy người dùng phù hợp","code":100}}`, want: "INVALID_RECIPIENT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifySendError(tc.platform, tc.status, tc.body)
			if got.errorCode != tc.want {
				t.Fatalf("errorCode = %q, want %q (message %q)", got.errorCode, tc.want, got.message)
			}
			if got.ok {
				t.Fatal("classified failure must not be ok")
			}
		})
	}
}

func TestMessengerSendWithoutPageIDFailsFast(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "messenger-graph.json"), []byte(`{"page_id":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	token := base64.StdEncoding.EncodeToString([]byte("page-token"))
	secret := `{"page_access_token":"plain:` + token + `"}`
	if err := os.WriteFile(filepath.Join(dataDir, ".messenger-graph.dpapi.json"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &instancecfg.Config{
		InstanceID:  "messenger-test",
		Name:        "Messenger test",
		Platform:    "messenger",
		Transport:   "graph",
		InstanceDir: root,
		BotRoot:     root,
	}
	w := &Worker{cfg: cfg, controlPlaneURL: "http://127.0.0.1:1"}
	result := w.sendMessenger("psid-1", "hello", "", "text")
	if result.errorCode != "MISSING_PAGE_ID" {
		t.Fatalf("errorCode = %q, want MISSING_PAGE_ID (message %q)", result.errorCode, result.message)
	}
}
