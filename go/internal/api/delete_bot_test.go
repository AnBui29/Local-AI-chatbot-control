package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/botmanager"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// TestDeleteBotAlwaysDeletesMessagesAndKeepsIdentity pins the two rules:
// deleting a bot removes its chat history even without ?delete_data=1, and its
// platform identity stays bound so another bot cannot claim it.
func TestDeleteBotAlwaysDeletesMessagesAndKeepsIdentity(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'zalo', 'zca-js', 0, 'stopped', 'logged_out', 'zalo-01', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b2', 'Bot 2', 'zalo', 'zca-js', 0, 'stopped', 'logged_out', 'zalo-02', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot b2: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) VALUES ('c1', 'b1', 'user:1', 'zalo', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	body := "xin chào"
	if _, err := db.InsertMessage(store.InsertMessageParams{
		MessageID: "m1", ConversationID: "c1", Direction: "inbound", Source: "contact",
		ContentType: "text", Body: &body, Now: now,
	}); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim identity: %#v/%v", conflict, err)
	}

	settings := &config.Settings{BotsDir: filepath.Join(root, "bots")}
	app := &App{
		Settings: settings,
		DB:       db,
		Hub:      realtime.NewHub(func(string) string { return "" }),
		Manager:  botmanager.New(settings, db, nil),
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/bots/b1?confirm=Bot%201", nil)
	req.SetPathValue("bot_id", "b1")
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u_admin", "role": "admin"}}
	if apiErr := app.deleteBot(c); apiErr != nil {
		t.Fatalf("deleteBot: %v", apiErr)
	}

	for _, table := range []string{"conversations", "messages"} {
		count, err := db.Count("SELECT COUNT(*) AS c FROM " + table)
		if err != nil || count != 0 {
			t.Fatalf("%s rows = %d/%v, want 0", table, count, err)
		}
	}
	raw, err := db.GetBotRaw("b1")
	if err != nil || raw == nil || asString(raw["deleted_at"]) == "" {
		t.Fatalf("bot not soft-deleted: %#v/%v", raw, err)
	}
	active, err := db.ActivePlatformIdentity("b1")
	if err != nil || active == nil || asString(active["state"]) != "active" {
		t.Fatalf("identity not retained after delete: %#v/%v", active, err)
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b2", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict == nil || conflict.HolderBotID != "b1" {
		t.Fatalf("b2 claim after b1 delete = conflict=%#v err=%v, want conflict with b1", conflict, err)
	}
}
