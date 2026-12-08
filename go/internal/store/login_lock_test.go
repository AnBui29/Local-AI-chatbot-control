package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newLockTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lock.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_lock", Username: "lockuser", DisplayName: "Lock User",
		PasswordHash: "test-only-hash", Role: "user",
	}); err != nil {
		db.Close()
		t.Fatalf("CreateUser: %v", err)
	}
	return db, path
}

func TestLoginLockPersistsAcrossReopen(t *testing.T) {
	db, path := newLockTestDB(t)
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		if _, err := db.RecordLoginFailure("u_lock", now, 5, 15*time.Minute, 15*time.Minute, 2); err != nil {
			t.Fatalf("failure %d: %v", i+1, err)
		}
	}
	lock, err := db.ReadLoginLock("u_lock")
	if err != nil || lock.LockLevel != LoginLockSoft || lock.LockCount != 1 {
		t.Fatalf("lock before reopen = %+v/%v", lock, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	lock, err = reopened.ReadLoginLock("u_lock")
	if err != nil || !lock.Active(time.Now().UTC()) {
		t.Fatalf("lock after reopen = %+v/%v", lock, err)
	}
}

func TestConcurrentFailuresProduceOneSoftLock(t *testing.T) {
	db, _ := newLockTestDB(t)
	defer db.Close()
	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = db.RecordLoginFailure("u_lock", now, 5, 15*time.Minute, 15*time.Minute, 2)
		}()
	}
	wg.Wait()
	lock, err := db.ReadLoginLock("u_lock")
	if err != nil || lock.LockLevel != LoginLockSoft || lock.LockCount != 1 {
		t.Fatalf("concurrent lock = %+v/%v, want one soft lock", lock, err)
	}
}

func TestZeroPermanentAfterKeepsLocksTemporary(t *testing.T) {
	db, _ := newLockTestDB(t)
	defer db.Close()
	now := time.Now().UTC()
	for round := 0; round < 3; round++ {
		for i := 0; i < 5; i++ {
			if _, err := db.RecordLoginFailure("u_lock", now, 5, 15*time.Minute, 5*time.Hour, 0); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec("UPDATE users SET locked_until = ? WHERE id = ?",
			now.Add(-time.Minute).Format("2006-01-02T15:04:05+00:00"), "u_lock"); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := db.ReadLoginLock("u_lock")
	if err != nil || lock.LockLevel != LoginLockSoft || lock.LockCount != 3 {
		t.Fatalf("locks with permanentAfter=0 = %+v/%v, want three temporary locks", lock, err)
	}
}

func TestSecondLockIsPermanentAndAdminUnlockResetsIt(t *testing.T) {
	db, _ := newLockTestDB(t)
	defer db.Close()
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		if _, err := db.RecordLoginFailure("u_lock", now, 5, 15*time.Minute, 15*time.Minute, 2); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("UPDATE users SET locked_until = ? WHERE id = ?",
		now.Add(-time.Minute).Format("2006-01-02T15:04:05+00:00"), "u_lock"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := db.RecordLoginFailure("u_lock", now, 5, 15*time.Minute, 15*time.Minute, 2); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := db.ReadLoginLock("u_lock")
	if err != nil || lock.LockLevel != LoginLockPermanent || lock.LockCount != 2 {
		t.Fatalf("permanent lock = %+v/%v", lock, err)
	}
	if err := db.UnlockUser("u_lock"); err != nil {
		t.Fatal(err)
	}
	lock, err = db.ReadLoginLock("u_lock")
	if err != nil || lock.LockLevel != LoginLockNone || lock.LockCount != 0 || lock.FailedAttempts != 0 {
		t.Fatalf("after unlock = %+v/%v", lock, err)
	}
}
