package botmanager

import (
	"os"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func TestSetLoginAnnouncesPersistedConnectedOnce(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "manager-login.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-login', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	manager := New(&config.Settings{}, db, nil)
	var seen []string
	manager.OnLogin = func(botID, status, reason string) {
		seen = append(seen, status)
	}

	// The DB already says connected (as it does after a restart). The first
	// worker report must still announce, because RequeueBacklog hangs off it.
	manager.setLogin("b1", "connected", "worker_report")
	manager.setLogin("b1", "connected", "worker_report")
	manager.setLogin("b1", "logged_out", "worker_report")
	manager.setLogin("b1", "connected", "worker_report")

	if len(seen) != 3 {
		t.Fatalf("announcements = %#v, want connected, logged_out, connected", seen)
	}
	if seen[0] != "connected" || seen[1] != "logged_out" || seen[2] != "connected" {
		t.Fatalf("announcements = %#v", seen)
	}
}

func TestRequestLogoutKeepsOperatorLatch(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "manager-logout.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b_logout', 'Bot', 'zalo', 'zca-js', 0, 'stopped', 'connected', 'zalo-logout', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(root, "bots", "zalo-logout", "auth")
	if err := os.MkdirAll(authDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "zalo_session.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	manager := New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil)
	if _, apiErr := manager.RequestLogout("b_logout"); apiErr != nil {
		t.Fatalf("RequestLogout: %v", apiErr)
	}
	if _, err := os.Stat(filepath.Join(authDir, ".logged_out")); err != nil {
		t.Fatalf("operator latch missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(authDir, "zalo_session.json")); !os.IsNotExist(err) {
		t.Fatalf("session file still present: %v", err)
	}
	raw, err := db.GetBotRaw("b_logout")
	if err != nil {
		t.Fatal(err)
	}
	if asString(raw["login_status"]) != "logged_out" {
		t.Fatalf("login_status = %q, want logged_out", asString(raw["login_status"]))
	}
}
