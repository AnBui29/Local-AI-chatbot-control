package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// TestMessengerConfigDoesNotClaimPageWithoutVerifiedToken keeps a typed Page ID
// from reserving another owner's Page. The worker binds the Page only after
// Graph confirms the token belongs to it.
func TestMessengerConfigDoesNotClaimPageWithoutVerifiedToken(t *testing.T) {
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
			t.Fatalf("insert user %s: %v", user[0], err)
		}
	}
	for _, bot := range [][3]string{{"b1", "u1", "Page one"}, {"b2", "u2", "Page two"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
			"VALUES (?, ?, 'messenger', 'graph', 0, 'stopped', 'logged_out', ?, 'auth', ?, ?, ?)",
			bot[0], bot[2], bot[0]+"-inst", bot[1], now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot[0], err)
		}
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "messenger", "123456789", "Page one", "", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim page: %#v/%v", conflict, err)
	}

	app := &App{
		Settings: &config.Settings{BotsDir: filepath.Join(root, "bots")},
		DB:       db,
		Secrets:  secrets.New(root),
	}
	req := httptest.NewRequest(http.MethodPut, "/api/bots/b2/messenger",
		strings.NewReader(`{"page_id":"123456789","page_access_token":"unverified-token"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("bot_id", "b2")
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u2", "role": "user"}}
	if apiErr := app.putMessengerConfig(c); apiErr != nil {
		t.Fatalf("putMessengerConfig: %v", apiErr)
	}
	if active, err := db.ActivePlatformIdentity("b2"); err != nil || active != nil {
		t.Fatalf("b2 claimed an unverified page: %#v/%v", active, err)
	}
	if active, err := db.ActivePlatformIdentity("b1"); err != nil || active == nil {
		t.Fatalf("b1 lost its page: %#v/%v", active, err)
	}
}
