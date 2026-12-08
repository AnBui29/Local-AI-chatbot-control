package botmanager

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

func newLifecycleManager(t *testing.T, expiresAt, loginStatus string) (*Manager, *store.DB) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "lifecycle.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'user', 'active', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, expires_at, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'zalo', 'zca-js', 1, 'running', ?, 'b1-inst', 'auth', 'u1', ?, ?, ?)",
		loginStatus, expiresAt, now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	return New(&config.Settings{BotsDir: filepath.Join(root, "bots")}, db, nil), db
}

func waitForActivity(t *testing.T, db *store.DB, want string) store.Row {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var raw store.Row
	for time.Now().Before(deadline) {
		row, err := db.GetBotRaw("b1")
		if err == nil && row != nil {
			raw = row
			if asString(row["activity_status"]) == want {
				return row
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("activity_status = %q, want %q (bot=%+v)", asString(raw["activity_status"]), want, raw)
	return nil
}

// TestStartBotCoalescesParallelStarts reproduces the spam-click case: while one
// start is in flight, every duplicate must get a success acknowledgement with
// "starting" instead of an INSTANCE_LOCKED error or a second spawn.
func TestStartBotCoalescesParallelStarts(t *testing.T) {
	future := time.Now().UTC().AddDate(0, 0, store.BotLifetimeDays).Format(jsonx.TimeFormat)
	manager, _ := newLifecycleManager(t, future, "logged_out")

	if !manager.beginStart("b1") {
		t.Fatal("first beginStart must win")
	}
	result, apiErr := manager.StartBot("b1")
	if apiErr != nil {
		t.Fatalf("duplicate StartBot error = %+v", apiErr)
	}
	if got := asString(result["activity_status"]); got != "starting" {
		t.Fatalf("duplicate StartBot activity_status = %q, want starting", got)
	}
	manager.endStart("b1")

	_, apiErr = manager.StartBot("b1")
	if apiErr == nil || apiErr.Spec.Code != "PROXY_REQUIRED" {
		t.Fatalf("StartBot after release = %+v, want PROXY_REQUIRED", apiErr)
	}
}

func TestExpiredBotIsTurnedOff(t *testing.T) {
	past := time.Now().UTC().Add(-time.Minute).Format(jsonx.TimeFormat)
	manager, db := newLifecycleManager(t, past, "auth_error")

	manager.enforceBotExpiry(time.Now())

	raw := waitForActivity(t, db, "disabled")
	if asInt(raw["enabled"]) != 0 {
		t.Fatalf("expired bot still enabled: %+v", raw)
	}
}

func TestFiveLoginFailuresTurnBotOff(t *testing.T) {
	future := time.Now().UTC().AddDate(0, 0, store.BotLifetimeDays).Format(jsonx.TimeFormat)
	manager, db := newLifecycleManager(t, future, "auth_error")

	now := time.Now()
	for i := 0; i < store.BotLoginFailureLimit; i++ {
		manager.noteLoginFailure("b1", now.Add(time.Duration(i)*16*time.Second))
	}

	raw := waitForActivity(t, db, "disabled")
	if asInt(raw["enabled"]) != 0 {
		t.Fatalf("bot still enabled after %d login failures: %+v", store.BotLoginFailureLimit, raw)
	}
}
