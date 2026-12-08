package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestAcquireInstanceLockStealIsAtomic simulates many restarts racing for the
// same orphaned lock: exactly one may win, otherwise two workers start for one
// bot instance.
func TestAcquireInstanceLockStealIsAtomic(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "locks.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	old := time.Now().UTC().Add(-2 * time.Minute).Format("2006-01-02T15:04:05+00:00")
	if _, err := db.Exec("INSERT INTO instance_locks (instance_id, owner_pid, acquired_at, heartbeat_at) "+
		"VALUES ('inst-1', 999999, ?, ?)", old, old); err != nil {
		t.Fatalf("insert lock: %v", err)
	}

	var mu sync.Mutex
	winners := 0
	var wg sync.WaitGroup
	for index := 0; index < 16; index++ {
		wg.Add(1)
		go func(pid int) {
			defer wg.Done()
			ok, err := db.AcquireInstanceLock("inst-1", pid)
			if err != nil || !ok {
				return
			}
			mu.Lock()
			winners++
			mu.Unlock()
		}(os.Getpid())
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("lock winners = %d, want exactly 1", winners)
	}
}
