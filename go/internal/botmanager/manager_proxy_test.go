package botmanager

import (
	"errors"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

func TestStartBotRequiresProxyForZaloToken(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "token-proxy.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'user', 'active', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
		"instance_id, auth_dir, owner_id, proxy_id, login_mode, created_at, updated_at) "+
		"VALUES ('b_token', 'Token', 'zalo', 'zca-js', 0, 'stopped', 'paused', 'b-token-inst', 'auth', 'u1', '', 'token', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if err := secrets.New(root).SetInstanceSecret("b-token-inst", secrets.ZaloBotTokenField, "123:token"); err != nil {
		t.Fatalf("set token: %v", err)
	}

	manager := New(&config.Settings{Root: root, BotsDir: filepath.Join(root, "bots")}, db, nil)
	_, apiErr := manager.StartBot("b_token")
	if apiErr == nil || apiErr.Spec.Code != "PROXY_REQUIRED" {
		t.Fatalf("StartBot error = %+v, want PROXY_REQUIRED", apiErr)
	}
}

func TestFailProxyStopsZaloTokenBots(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "proxy.db"))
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
		id, platform, mode string
	}{
		{"b_token", "zalo", "token"},
		{"b_qr", "zalo", "qr"},
	} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, owner_id, proxy_id, login_mode, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'zca-js', 1, 'running', 'connected', ?, 'auth', 'u1', 'px1', ?, ?, ?)",
			bot.id, bot.id, bot.platform, bot.id+"-inst", bot.mode, now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot.id, err)
		}
	}

	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	manager.failProxy(store.ProxyRecord{ID: "px1", Label: "Proxy 1"}, errors.New("unreachable"))

	for _, botID := range []string{"b_token", "b_qr"} {
		raw, err := db.GetBotRaw(botID)
		if err != nil || raw == nil {
			t.Fatalf("%s: %v", botID, err)
		}
		if got := asString(raw["activity_status"]); got != "stopped" {
			t.Fatalf("%s activity_status = %q, want stopped", botID, got)
		}
		if got := asString(raw["login_status"]); got != "paused" {
			t.Fatalf("%s login_status = %q, want paused", botID, got)
		}
	}
}
