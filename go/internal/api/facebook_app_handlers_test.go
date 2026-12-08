package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

func newFacebookAppTestApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &App{
		Settings: &config.Settings{
			BotsDir:              filepath.Join(root, "bots"),
			PublicWebhookBaseURL: "https://example.test",
		},
		DB:      db,
		Secrets: secrets.New(root),
	}
}

func TestFacebookAppSettingsRoundTrip(t *testing.T) {
	app := newFacebookAppTestApp(t)
	putReq := httptest.NewRequest(http.MethodPut, "/api/admin/facebook-app",
		strings.NewReader(`{"app_id":"123456","app_secret":"app-secret","admin_token":"admin-token"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	putCtx := &Ctx{App: app, W: putRec, R: putReq, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.putFacebookApp(putCtx); apiErr != nil {
		t.Fatalf("putFacebookApp: %v", apiErr)
	}
	var saved map[string]any
	if err := json.Unmarshal(putRec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("decode put: %v", err)
	}
	if saved["app_id"] != "123456" || saved["has_app_secret"] != true || saved["has_admin_token"] != true {
		t.Fatalf("saved view = %v", saved)
	}
	if saved["configured"] != true {
		t.Fatalf("configured = %v", saved["configured"])
	}

	getRec := httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/api/admin/facebook-app", nil)
	getCtx := &Ctx{App: app, W: getRec, R: getReq, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.getFacebookApp(getCtx); apiErr != nil {
		t.Fatalf("getFacebookApp: %v", apiErr)
	}
	var view map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if view["app_id"] != "123456" {
		t.Fatalf("app_id = %v", view["app_id"])
	}
	if view["callback_url"] != "https://example.test/api/webhooks/messenger/app" {
		t.Fatalf("callback_url = %v", view["callback_url"])
	}
	if verify, _ := view["verify_token"].(string); verify == "" {
		t.Fatal("verify token was not generated")
	}
	if view["has_app_secret"] != true || view["has_admin_token"] != true {
		t.Fatalf("secrets missing: %v", view)
	}
}

func TestFacebookAppSettingsRequireAdmin(t *testing.T) {
	app := newFacebookAppTestApp(t)
	req := httptest.NewRequest(http.MethodPut, "/api/admin/facebook-app",
		strings.NewReader(`{"app_id":"1"}`))
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u2", "role": "user"}}
	if apiErr := app.putFacebookApp(c); apiErr == nil {
		t.Fatal("non-admin could save the app settings")
	}
}
