package worker

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkerHTTPRejectsBrowserOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/stop", nil)
	req.Host = "127.0.0.1:5001"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	(&Worker{}).handleHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("origin status = %d, want 403", rec.Code)
	}
}

func TestWorkerHTTPRejectsForeignHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/send", nil)
	req.Host = "evil.example:5001"
	rec := httptest.NewRecorder()
	(&Worker{}).handleHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host status = %d, want 403", rec.Code)
	}
}

func TestWorkerHTTPAllowsLoopbackHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/not-found", nil)
	req.Host = "127.0.0.1:5001"
	rec := httptest.NewRecorder()
	(&Worker{}).handleHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("loopback status = %d, want 404 from the route table", rec.Code)
	}
}
