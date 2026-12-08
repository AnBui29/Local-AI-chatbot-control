package botmanager

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func TestApplyPlatformIdentityStopsConflictingBot(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "botmanager.db"))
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
	for _, bot := range [][3]string{{"b1", "u1", "Zalo one"}, {"b2", "u2", "Zalo two"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
			"VALUES (?, ?, 'zalo', 'zca-js', 0, 'stopped', 'logged_out', ?, 'auth', ?, ?, ?)",
			bot[0], bot[2], bot[0]+"-inst", bot[1], now, now); err != nil {
			t.Fatalf("insert bot: %v", err)
		}
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}

	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	conflicts := make(chan map[string]any, 1)
	manager.OnIdentityConflict = func(_ string, payload map[string]any) { conflicts <- payload }
	bot, err := db.GetBotRaw("b2")
	if err != nil || bot == nil {
		t.Fatalf("get b2: %#v/%v", bot, err)
	}
	manager.applyPlatformIdentity(&WorkerHandle{BotID: "b2", InstanceID: "b2-inst"}, bot, map[string]any{
		"key": "zalo-user-1", "display_name": "Nguyễn A", "phone": "0909000001",
	})

	select {
	case payload := <-conflicts:
		if payload["holder_bot_id"] != "b1" {
			t.Fatalf("conflict payload = %#v", payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("conflict callback did not run")
	}

	raw, err := db.GetBotRaw("b2")
	if err != nil || raw == nil {
		t.Fatalf("reload b2: %#v/%v", raw, err)
	}
	if got := asString(raw["identity_conflict_json"]); got == "" {
		t.Fatal("b2 conflict was not recorded")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ = db.GetBotRaw("b2")
		if asString(raw["login_status"]) == "auth_error" && asString(raw["activity_status"]) == "stopped" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if asString(raw["login_status"]) != "auth_error" || asString(raw["activity_status"]) != "stopped" {
		t.Fatalf("b2 not stopped: login=%q activity=%q", asString(raw["login_status"]), asString(raw["activity_status"]))
	}
	if active, err := db.ActivePlatformIdentity("b1"); err != nil || active == nil {
		t.Fatalf("b1 lost its identity: %#v/%v", active, err)
	}
}

func TestApplyPlatformIdentityMovesBetweenSameOwnerBots(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "botmanager.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u1', 'owner-one', 'owner-one', 'x', 'user', 'active', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	for _, bot := range [][2]string{{"b1", "Zalo one"}, {"b3", "Zalo three"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
			"VALUES (?, ?, 'zalo', 'zca-js', 1, 'running', 'connected', ?, 'auth', 'u1', ?, ?)",
			bot[0], bot[1], bot[0]+"-inst", now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot[0], err)
		}
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}

	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	conflicts := make(chan map[string]any, 1)
	manager.OnIdentityConflict = func(_ string, payload map[string]any) { conflicts <- payload }
	bot, err := db.GetBotRaw("b3")
	if err != nil || bot == nil {
		t.Fatalf("get b3: %#v/%v", bot, err)
	}
	manager.applyPlatformIdentity(&WorkerHandle{BotID: "b3", InstanceID: "b3-inst"}, bot, map[string]any{
		"key": "zalo-user-1", "display_name": "Nguyễn A", "phone": "0909000001",
	})

	select {
	case payload := <-conflicts:
		t.Fatalf("same-owner move raised a conflict: %#v", payload)
	case <-time.After(300 * time.Millisecond):
	}

	active, err := db.ActivePlatformIdentity("b3")
	if err != nil || active == nil || asString(active["identity_key"]) != "zalo-user-1" {
		t.Fatalf("b3 active identity = %#v/%v", active, err)
	}
	if previous, err := db.ActivePlatformIdentity("b1"); err != nil || previous != nil {
		t.Fatalf("b1 kept the identity: %#v/%v", previous, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := db.GetBotRaw("b1")
		if asString(raw["activity_status"]) == "stopped" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	previousBot, _ := db.GetBotRaw("b1")
	if asString(previousBot["activity_status"]) != "stopped" {
		t.Fatalf("previous holder not stopped: %q", asString(previousBot["activity_status"]))
	}
	moved, _ := db.GetBotRaw("b3")
	if asString(moved["identity_conflict_json"]) != "" {
		t.Fatalf("b3 kept a conflict: %s", asString(moved["identity_conflict_json"]))
	}
}

func TestApplyPlatformIdentityKeepsPreviousMessengerPageBound(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "botmanager.db"))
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
	for _, bot := range [][3]string{{"b1", "u1", "Page one"}, {"b2", "u2", "Page two"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
			"VALUES (?, ?, 'messenger', 'graph', 0, 'stopped', 'logged_out', ?, 'auth', ?, ?, ?)",
			bot[0], bot[2], bot[0]+"-inst", bot[1], now, now); err != nil {
			t.Fatalf("insert bot: %v", err)
		}
	}
	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	bot, err := db.GetBotRaw("b1")
	if err != nil || bot == nil {
		t.Fatalf("get b1: %#v/%v", bot, err)
	}
	handle := &WorkerHandle{BotID: "b1", InstanceID: "b1-inst"}
	manager.applyPlatformIdentity(handle, bot, map[string]any{"key": "old-page", "display_name": "Old Page"})
	manager.applyPlatformIdentity(handle, bot, map[string]any{"key": "new-page", "display_name": "New Page"})

	rows, err := db.Query("SELECT identity_key FROM platform_identities WHERE bot_id = ? AND platform = 'messenger' AND state = 'active'", "b1")
	if err != nil {
		t.Fatalf("list identities: %v", err)
	}
	bound := map[string]bool{}
	for _, row := range rows {
		bound[asString(row["identity_key"])] = true
	}
	if !bound["old-page"] || !bound["new-page"] || len(bound) != 2 {
		t.Fatalf("active messenger identities = %#v, want old-page and new-page", bound)
	}

	_, conflict, err := db.ClaimPlatformIdentity("b2", "messenger", "old-page", "Old Page", "", "{}")
	if err != nil {
		t.Fatalf("claim old page: %v", err)
	}
	if conflict == nil || conflict.HolderBotID != "b1" {
		t.Fatalf("old page not locked to b1: %#v", conflict)
	}
}
