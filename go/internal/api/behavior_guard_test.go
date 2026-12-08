package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/behavior"
	"botcontrolplane/internal/store"
)

func TestBehaviorGuardCountsDifferentActionsGlobally(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "behavior.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u1", Username: "tester", DisplayName: "Tester",
		PasswordHash: "x", Role: "admin",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	app := &App{DB: db, behavior: behavior.NewDefault()}
	raw := store.Row{"id": "u1", "username": "tester", "role": "admin"}

	warned := false
	for i, path := range []string{
		"/api/bots/start-all",
		"/api/bots/stop-all",
		"/api/bots/start-all",
		"/api/bots/stop-all",
		"/api/bots/start-all",
		"/api/bots/stop-all",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req = req.WithContext(context.WithValue(req.Context(), rawKey, raw))
		rec := httptest.NewRecorder()
		release, apiErr := app.observeBehavior(req, rec)
		if release != nil {
			release()
		}
		if apiErr != nil {
			t.Fatalf("request %d: %#v", i+1, apiErr)
		}
		if rec.Header().Get("X-Behavior-Warning") != "" {
			warned = true
		}
	}
	if !warned {
		t.Fatal("switching between different actions never produced a behavior warning")
	}
	user, err := db.GetUserRaw("u1")
	if err != nil || user == nil {
		t.Fatalf("GetUserRaw: %v %v", user, err)
	}
	if got := asInt(user["click_violations"]); got != 1 {
		t.Fatalf("click_violations = %d, want 1", got)
	}
}
