package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEveryAPIResponseCarriesRequestID(t *testing.T) {
	env := newAuthTestApp(t)
	first := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	env.app.ServeHTTP(first, req)
	if first.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", first.Code)
	}
	if first.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID on auth error")
	}

	second := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	env.app.ServeHTTP(second, req)
	if first.Header().Get("X-Request-ID") == second.Header().Get("X-Request-ID") {
		t.Fatal("request IDs must not repeat across requests")
	}
}
