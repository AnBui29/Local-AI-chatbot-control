package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnnouncementHistoryIsReadable(t *testing.T) {
	f := newScopeFixture(t)
	rec := httptest.NewRecorder()
	c := &Ctx{
		App:  f.app,
		W:    rec,
		R:    httptest.NewRequest(http.MethodGet, "/api/announcements/history", nil),
		User: f.owner,
	}
	if apiErr := f.app.listAnnouncementHistory(c); apiErr != nil {
		t.Fatalf("listAnnouncementHistory: %v", apiErr)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if _, ok := body["items"].([]any); !ok {
		t.Fatalf("history items missing: %s", rec.Body.String())
	}
}
