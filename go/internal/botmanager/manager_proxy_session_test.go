package botmanager

import (
	"os"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func TestResetSessionOnProxyChangeOnlyForZaloQR(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "proxy-session.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'user', 'active', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	for _, bot := range []struct {
		id, platform, mode, proxyID, loginProxyID, loginStatus string
	}{
		{"b_qr", "zalo", "qr", "px_new", "px_old", "connected"},
		{"b_same", "zalo", "qr", "px_old", "px_old", "connected"},
		{"b_token", "zalo", "token", "px_new", "px_old", "connected"},
		{"b_backfill", "zalo", "qr", "px_new", "", "connected"},
	} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, owner_id, proxy_id, login_proxy_id, login_mode, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'zca-js', 0, 'stopped', ?, ?, 'auth', 'u1', ?, ?, ?, ?, ?)",
			bot.id, bot.id, bot.platform, bot.loginStatus, bot.id+"-inst", bot.proxyID, bot.loginProxyID, bot.mode, now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot.id, err)
		}
		if bot.id == "b_qr" {
			authDir := filepath.Join(root, "bots", "b_qr-inst", "auth")
			if err := os.MkdirAll(authDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(authDir, "zalo_session.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	reset := func(botID string) bool {
		bot, err := db.GetBotRaw(botID)
		if err != nil || bot == nil {
			t.Fatalf("%s: %v", botID, err)
		}
		return manager.resetSessionOnProxyChange(bot)
	}

	if !reset("b_qr") {
		t.Fatal("zalo QR with a new proxy must require login")
	}
	raw, _ := db.GetBotRaw("b_qr")
	if got := asString(raw["login_status"]); got != "logged_out" {
		t.Fatalf("b_qr login_status = %q, want logged_out", got)
	}
	if got := asString(raw["login_proxy_id"]); got != "" {
		t.Fatalf("b_qr login_proxy_id = %q, want empty", got)
	}
	if _, err := os.Stat(filepath.Join(root, "bots", "b_qr-inst", "auth", "zalo_session.json")); !os.IsNotExist(err) {
		t.Fatalf("b_qr session file still present: %v", err)
	}

	if reset("b_same") {
		t.Fatal("same proxy must keep the session")
	}
	if reset("b_token") {
		t.Fatal("token mode must keep the login")
	}
	raw, _ = db.GetBotRaw("b_token")
	if got := asString(raw["login_status"]); got != "connected" {
		t.Fatalf("b_token login_status = %q, want connected", got)
	}

	if reset("b_backfill") {
		t.Fatal("missing login proxy must only backfill")
	}
	raw, _ = db.GetBotRaw("b_backfill")
	if got := asString(raw["login_proxy_id"]); got != "px_new" {
		t.Fatalf("b_backfill login_proxy_id = %q, want px_new", got)
	}
}
