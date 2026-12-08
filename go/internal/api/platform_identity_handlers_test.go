package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/botmanager"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func newIdentityAdminFixture(t *testing.T) (*App, *store.DB, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	for _, user := range [][2]string{{"u1", "owner-one"}, {"u2", "owner-two"}} {
		if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'x', 'user', 'active', ?, ?)", user[0], user[1], user[1], now, now); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b1', 'Zalo one', 'zalo', 'zca-js', 1, 'running', 'connected', 'zalo-01', 'auth', 'u1', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	row, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil || conflict != nil || row == nil {
		t.Fatalf("claim: %#v/%#v/%v", row, conflict, err)
	}
	settings := &config.Settings{BotsDir: filepath.Join(root, "bots")}
	app := &App{
		Settings: settings,
		DB:       db,
		Manager:  botmanager.New(settings, db, nil),
	}
	return app, db, asString(row["id"])
}

func TestListPlatformIdentitiesRequiresAdmin(t *testing.T) {
	app, _, _ := newIdentityAdminFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/api/admin/platform-identities", nil)
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "user"}}
	if apiErr := app.listPlatformIdentities(c); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN" {
		t.Fatalf("error = %#v", apiErr)
	}
}

func TestListAndReleasePlatformIdentity(t *testing.T) {
	app, db, identityID := newIdentityAdminFixture(t)

	req := httptest.NewRequest(http.MethodGet, "/api/admin/platform-identities", nil)
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "admin", "role": "admin"}}
	if apiErr := app.listPlatformIdentities(c); apiErr != nil {
		t.Fatalf("list: %v", apiErr)
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(payload.Items) != 1 {
		t.Fatalf("items = %d", len(payload.Items))
	}
	if payload.Items[0]["bot_name"] != "Zalo one" || payload.Items[0]["owner_username"] != "owner-one" {
		t.Fatalf("item = %#v", payload.Items[0])
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/admin/platform-identities/"+identityID, nil)
	req.SetPathValue("identity_id", identityID)
	rec = httptest.NewRecorder()
	c = &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "admin", "username": "admin", "role": "admin"}}
	if apiErr := app.releasePlatformIdentity(c); apiErr != nil {
		t.Fatalf("release: %v", apiErr)
	}
	if active, _ := db.ActivePlatformIdentity("b1"); active != nil {
		t.Fatalf("identity still active: %#v", active)
	}
	raw, _ := db.GetBotRaw("b1")
	if asString(raw["activity_status"]) != "stopped" || asString(raw["login_status"]) != "logged_out" {
		t.Fatalf("bot not stopped: activity=%q login=%q", asString(raw["activity_status"]), asString(raw["login_status"]))
	}

	req = httptest.NewRequest(http.MethodDelete, "/api/admin/platform-identities/"+identityID, nil)
	req.SetPathValue("identity_id", identityID)
	rec = httptest.NewRecorder()
	c = &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "admin", "role": "admin"}}
	if apiErr := app.releasePlatformIdentity(c); apiErr == nil || apiErr.Spec.Code != "PLATFORM_IDENTITY_NOT_FOUND" {
		t.Fatalf("second release = %#v", apiErr)
	}
}
