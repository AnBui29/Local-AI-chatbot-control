package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestBackupIsConsistentAndVerified(t *testing.T) {
	root := t.TempDir()
	db, err := Open(filepath.Join(root, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO auth_events (event, created_at) VALUES ('backup.test', ?)", Now()); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "snapshot.db")
	if err := db.BackupTo(dest); err != nil {
		t.Fatalf("BackupTo: %v", err)
	}
	result, err := IntegrityCheck(dest)
	if err != nil || result != "ok" {
		t.Fatalf("IntegrityCheck = %q/%v", result, err)
	}
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dest)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM auth_events WHERE event = 'backup.test'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("snapshot event count = %d", count)
	}
	if err := db.BackupTo(dest); err == nil {
		t.Fatal("BackupTo overwrote an existing snapshot")
	}
}

func TestBackupFallsBackWhenDestinationCannotBeVacuumedInto(t *testing.T) {
	root := t.TempDir()
	db, err := Open(filepath.Join(root, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO auth_events (event, created_at) VALUES ('backup.fallback', ?)", Now()); err != nil {
		t.Fatal(err)
	}

	targetDir := filepath.Join(root, "unsupported-volume")
	dest := filepath.Join(targetDir, "snapshot.db")
	original := backupVacuumInto
	backupVacuumInto = func(db *DB, path string) error {
		if filepath.Dir(path) == targetDir {
			return errors.New("simulated SQLite cannot open destination on this volume")
		}
		return original(db, path)
	}
	defer func() { backupVacuumInto = original }()

	if err := db.BackupTo(dest); err != nil {
		t.Fatalf("BackupTo fallback: %v", err)
	}
	result, err := IntegrityCheck(dest)
	if err != nil || result != "ok" {
		t.Fatalf("IntegrityCheck = %q/%v", result, err)
	}
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dest)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM auth_events WHERE event = 'backup.fallback'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("fallback snapshot event count = %d", count)
	}
}

func TestSynchronousIsFull(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "durable.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	row, err := db.QueryOne("PRAGMA synchronous")
	if err != nil {
		t.Fatal(err)
	}
	if got := asInt(row["synchronous"]); got != 2 {
		t.Fatalf("synchronous = %d, want 2 (FULL)", got)
	}
}

func TestFullCommitLatencyReport(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "latency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const n = 200
	durations := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		start := time.Now()
		if _, err := db.Exec("INSERT INTO auth_events (event, created_at) VALUES ('latency', ?)", Now()); err != nil {
			t.Fatal(err)
		}
		durations = append(durations, time.Since(start))
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p := func(percent float64) time.Duration {
		index := int(float64(len(durations)-1) * percent)
		return durations[index]
	}
	t.Logf("FULL commit n=%d p50=%s p95=%s p99=%s max=%s",
		n, p(0.50), p(0.95), p(0.99), durations[len(durations)-1])
}

func BenchmarkFullCommit(b *testing.B) {
	db, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.Exec("INSERT INTO auth_events (event, created_at) VALUES ('bench', ?)", Now()); err != nil {
			b.Fatal(err)
		}
	}
}
