package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newTestProvider(name string, baseURL string, priority int) Provider {
	return Provider{Priority: priority, Name: name, BaseURL: baseURL, APIKey: "test-key", Model: "test-model"}
}

func TestCreateResponseSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Fatalf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"completed","model":"test-model","output":[{"type":"message","content":[{"type":"output_text","text":"Xin chao"}]}]}`))
	}))
	defer server.Close()

	g := NewGateway()
	result, err := g.CreateResponse(context.Background(),
		[]Provider{newTestProvider("API 1", server.URL, 1)},
		ResponsesRequest{Input: "hi"}, "rev")
	if err != nil {
		t.Fatalf("CreateResponse error: %v", err)
	}
	if result.OutputText != "Xin chao" {
		t.Fatalf("OutputText = %q", result.OutputText)
	}
	if result.ProviderName != "API 1" || result.Priority != 1 {
		t.Fatalf("route = %q/%d", result.ProviderName, result.Priority)
	}
}

func TestCreateResponseFailoverOnAuth(t *testing.T) {
	var secondCalled atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalled.Add(1)
		w.Write([]byte(`{"status":"completed","output_text":"OK"}`))
	}))
	defer second.Close()

	g := NewGateway()
	result, err := g.CreateResponse(context.Background(),
		[]Provider{newTestProvider("API 1", first.URL, 1), newTestProvider("API 2", second.URL, 2)},
		ResponsesRequest{Input: "hi"}, "rev")
	if err != nil {
		t.Fatalf("CreateResponse error: %v", err)
	}
	if result.ProviderName != "API 2" {
		t.Fatalf("expected failover to API 2, got %q", result.ProviderName)
	}
	if secondCalled.Load() != 1 {
		t.Fatalf("API 2 called %d times", secondCalled.Load())
	}
}

func TestCreateResponseCircuitOpensAfterAuth(t *testing.T) {
	var firstCalls atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"OK"}`))
	}))
	defer second.Close()

	g := NewGateway()
	providers := []Provider{newTestProvider("API 1", first.URL, 1), newTestProvider("API 2", second.URL, 2)}
	_, err := g.CreateResponse(context.Background(), providers, ResponsesRequest{Input: "hi"}, "rev")
	if err != nil {
		t.Fatalf("first CreateResponse error: %v", err)
	}
	// The auth failure opens API 1's circuit; the second call must skip it.
	_, err = g.CreateResponse(context.Background(), providers, ResponsesRequest{Input: "hi"}, "rev")
	if err != nil {
		t.Fatalf("second CreateResponse error: %v", err)
	}
	if firstCalls.Load() != 1 {
		t.Fatalf("API 1 called %d times, want 1 (circuit must open)", firstCalls.Load())
	}
}

func TestCreateResponseBadRequestDoesNotFailover(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"OK"}`))
	}))
	defer second.Close()

	g := NewGateway()
	_, err := g.CreateResponse(context.Background(),
		[]Provider{newTestProvider("API 1", first.URL, 1), newTestProvider("API 2", second.URL, 2)},
		ResponsesRequest{Input: "hi"}, "rev")
	if err == nil {
		t.Fatal("expected error for bad request")
	}
	if !strings.Contains(err.Error(), "bad request") {
		t.Fatalf("error = %v", err)
	}
}
