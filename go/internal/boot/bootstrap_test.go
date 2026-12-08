package boot

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func newBootDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "boot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertBootBot(t *testing.T, db *store.DB, id, platform, instance string, port int) {
	t.Helper()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, worker_port, created_at, updated_at) "+
		"VALUES (?, 'Bot', ?, 'graph', 0, 'disabled', 'logged_out', ?, 'auth', ?, ?, ?)",
		id, platform, instance, port, now, now); err != nil {
		t.Fatalf("insert %s: %v", id, err)
	}
}

// Deleting a seeded bot is an explicit choice. Boot must not resurrect it once
// the install already has a bot for that platform, and must not abort on the
// worker_port the replacement bot now owns.
func TestBootstrapDoesNotResurrectDeletedSeedBot(t *testing.T) {
	db := newBootDB(t)
	insertBootBot(t, db, "b_anbq_messenger_01", "messenger", "anbq-messenger-01", 5410)

	if err := BootstrapBots(&config.Settings{BotsDir: t.TempDir()}, db); err != nil {
		t.Fatalf("BootstrapBots: %v", err)
	}
	if row, err := db.QueryOne("SELECT id FROM bots WHERE instance_id = 'messenger-01'"); err != nil {
		t.Fatal(err)
	} else if row != nil {
		t.Fatalf("seeded messenger-01 was resurrected: %v", row)
	}
}

// A seeded bot must still be created when the platform has no bot yet, even if
// another platform already owns its default port.
func TestBootstrapAllocatesFreeWorkerPort(t *testing.T) {
	db := newBootDB(t)
	insertBootBot(t, db, "b_other", "zalo", "zalo-other", 5410)

	if err := BootstrapBots(&config.Settings{BotsDir: t.TempDir()}, db); err != nil {
		t.Fatalf("BootstrapBots: %v", err)
	}
	row, err := db.QueryOne("SELECT id, worker_port FROM bots WHERE instance_id = 'messenger-01'")
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		t.Fatal("messenger seed was not created")
	}
	if port := jsonxAsInt(row["worker_port"]); port == 5410 || port == 0 {
		t.Fatalf("worker_port = %v, want a free port above 5410", row["worker_port"])
	}
}

func jsonxAsInt(value any) int {
	switch typed := value.(type) {
	case int64:
		return int(typed)
	case int:
		return typed
	case float64:
		return int(typed)
	}
	return 0
}
