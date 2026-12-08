package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"botcontrolplane/internal/ai"
)

func TestNormalizeBaseURL(t *testing.T) {
	cases := []struct {
		input    string
		expected string
		wantErr  bool
	}{
		{"https://yk.dbgai.xy", "https://yk.dbgai.xy/v1", false},
		{"https://yk.dbgai.xy/", "https://yk.dbgai.xy/v1", false},
		{"https://yk.dbgai.xy/v1", "https://yk.dbgai.xy/v1", false},
		{"https://yk.dbgai.xy/openai/v1/", "https://yk.dbgai.xy/openai/v1", false},
		{"http://insecure.example", "", true},
		{"ftp://files.example", "", true},
		{"https://user:pass@host/v1", "", true},
		// Local providers stay allowed over plain HTTP.
		{"http://127.0.0.1:3199/v1", "http://127.0.0.1:3199/v1", false},
		{"http://localhost:11434", "http://localhost:11434/v1", false},
		{"", "", false},
	}
	for _, testCase := range cases {
		got, err := NormalizeBaseURL(testCase.input)
		if testCase.wantErr {
			if err == nil {
				t.Fatalf("NormalizeBaseURL(%q) accepted an invalid URL: %s", testCase.input, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("NormalizeBaseURL(%q) error: %v", testCase.input, err)
		}
		if got != testCase.expected {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", testCase.input, got, testCase.expected)
		}
	}
}

func TestProviderIDMapping(t *testing.T) {
	if ProviderIDFor(4) != "p_openai" {
		t.Fatalf("slot 4 must be p_openai, got %s", ProviderIDFor(4))
	}
	for slot := 1; slot <= 3; slot++ {
		id := ProviderIDFor(slot)
		back, ok := SlotForID(id)
		if !ok || back != slot {
			t.Fatalf("round trip failed for slot %d: %s -> %d", slot, id, back)
		}
	}
	if _, ok := SlotForID("p_api9"); ok {
		t.Fatal("out-of-range slot accepted")
	}
	if _, ok := SlotForID("p_other"); ok {
		t.Fatal("unknown id accepted")
	}
}

func TestKeyHint(t *testing.T) {
	if got := KeyHint("sk-abcdef123456"); got != "…3456" {
		t.Fatalf("KeyHint = %q", got)
	}
	if got := KeyHint("abc"); got != "…" {
		t.Fatalf("short key hint = %q", got)
	}
	if got := KeyHint(""); got != "…" {
		t.Fatalf("empty key hint = %q", got)
	}
	if got := fingerprint("sk-abcdef123456"); len(got) != 16 {
		t.Fatalf("fingerprint length = %d", len(got))
	}
}

func TestModelIDsFrom(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		expected []string
	}{
		{
			name:     "openai data objects",
			body:     `{"object":"list","data":[{"id":"gpt-5.6-luna"},{"id":"deepseek-v4.1-flash"}]}`,
			expected: []string{"gpt-5.6-luna", "deepseek-v4.1-flash"},
		},
		{
			name:     "data strings and duplicates",
			body:     `{"data":["a","a"," b "]} `,
			expected: []string{"a", "b"},
		},
		{
			name:     "models objects with name fallback",
			body:     `{"models":[{"id":"x"},{"name":"y"},{}]}`,
			expected: []string{"x", "y"},
		},
		{
			name:     "plain array of objects",
			body:     `[{"id":"only"}]`,
			expected: []string{"only"},
		},
		{
			name:     "empty list",
			body:     `{"data":[]}`,
			expected: []string{},
		},
	}
	for _, testCase := range cases {
		got, err := modelIDsFrom([]byte(testCase.body))
		if err != nil {
			t.Fatalf("%s: modelIDsFrom error: %v", testCase.name, err)
		}
		if strings.Join(got, ",") != strings.Join(testCase.expected, ",") {
			t.Fatalf("%s: modelIDsFrom = %v, want %v", testCase.name, got, testCase.expected)
		}
	}
	if _, err := modelIDsFrom([]byte("not json")); err == nil {
		t.Fatal("modelIDsFrom accepted invalid JSON")
	}
}

func newTestService() *Service {
	return &Service{gateway: ai.NewGateway()}
}

func TestTranslateAssistRequiresTextAndLanguage(t *testing.T) {
	service := newTestService()
	if _, err := service.TranslateAssist(context.Background(), "", "English"); err == nil {
		t.Fatal("empty source accepted")
	}
	if _, err := service.TranslateAssist(context.Background(), "Xin chào", ""); err == nil {
		t.Fatal("empty target language accepted")
	}
}

func TestListAssistModels(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data":   []map[string]any{{"id": "deepseek-v4.1-flash"}, {"id": "gpt-5.6-luna"}},
		})
	}))
	defer server.Close()

	models, err := newTestService().ListAssistModels(context.Background(), server.URL, "sk-test")
	if err != nil {
		t.Fatalf("ListAssistModels error: %v", err)
	}
	if gotPath != "/v1/models" {
		t.Fatalf("request path = %q, want /v1/models", gotPath)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if len(models) != 2 || models[0] != "deepseek-v4.1-flash" {
		t.Fatalf("models = %v", models)
	}
}

func TestScanModelsProbesChatModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "working-model"},
					{"id": "broken-model"},
					{"id": "gpt-image-2"},
				},
			})
		case "/v1/responses":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["model"] == "broken-model" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"model unavailable"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"completed","model":"working-model","output_text":"OK"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	scan, err := newTestService().ScanModels(context.Background(), server.URL, "sk-test", "")
	if err != nil {
		t.Fatalf("ScanModels error: %v", err)
	}
	if scan.Count != 2 || scan.WorkingCount != 1 {
		t.Fatalf("scan = %+v, want 2 models with 1 working", scan)
	}
	if scan.Models[0].ID != "working-model" || !scan.Models[0].OK {
		t.Fatalf("first result = %+v, want working-model first", scan.Models[0])
	}
	if scan.Models[1].ID != "broken-model" || scan.Models[1].OK || scan.Models[1].ErrorCode != "bad_request" {
		t.Fatalf("second result = %+v, want broken-model bad_request", scan.Models[1])
	}
}

func TestListAssistModelsSurfacesProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid API key"}}`))
	}))
	defer server.Close()

	_, err := newTestService().ListAssistModels(context.Background(), server.URL, "bad-key")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid API key") {
		t.Fatalf("ListAssistModels error = %v", err)
	}
}

func TestListAssistModelsRequiresBaseURL(t *testing.T) {
	_, err := newTestService().ListAssistModels(context.Background(), "", "sk-test")
	if err == nil || !strings.Contains(err.Error(), "ASSIST_INPUT_INVALID") {
		t.Fatalf("ListAssistModels error = %v", err)
	}
}
