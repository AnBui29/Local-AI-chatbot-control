package store

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTimerSlotDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "timer-slots.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestClaimTimerSlotIsUniqueAndTerminal(t *testing.T) {
	db := newTimerSlotDB(t)
	leaseUntil := time.Now().Add(time.Minute).UnixMilli()
	claimed, err := db.ClaimTimerSlot("b1", "followup", "k1", "lease-1", leaseUntil, "wm")
	if err != nil || !claimed {
		t.Fatalf("first claim = %v/%v", claimed, err)
	}
	claimed, err = db.ClaimTimerSlot("b1", "followup", "k1", "lease-2", leaseUntil, "wm")
	if err != nil || claimed {
		t.Fatalf("second claim = %v/%v, want false", claimed, err)
	}
	if err := db.CompleteTimerSlot("b1", "followup", "k1", "lease-2", "succeeded"); err == nil {
		t.Fatal("stale lease completed the slot")
	}
	if err := db.CompleteTimerSlot("b1", "followup", "k1", "lease-1", "succeeded"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	claimed, err = db.ClaimTimerSlot("b1", "followup", "k1", "lease-3", leaseUntil, "wm")
	if err != nil || claimed {
		t.Fatalf("terminal slot re-claimed = %v/%v", claimed, err)
	}
	row, err := db.GetTimerSlot("b1", "followup", "k1")
	if err != nil || row == nil {
		t.Fatalf("get slot = %#v/%v", row, err)
	}
	if asString(row["status"]) != "succeeded" {
		t.Fatalf("status = %q", row["status"])
	}
}

func TestClaimTimerSlotReclaimsExpiredOrReleased(t *testing.T) {
	db := newTimerSlotDB(t)
	past := time.Now().Add(-time.Second).UnixMilli()
	claimed, err := db.ClaimTimerSlot("b1", "followup", "expired", "lease-1", past, "")
	if err != nil || !claimed {
		t.Fatalf("first claim = %v/%v", claimed, err)
	}
	claimed, err = db.ClaimTimerSlot("b1", "followup", "expired", "lease-2",
		time.Now().Add(time.Minute).UnixMilli(), "")
	if err != nil || !claimed {
		t.Fatalf("expired claim = %v/%v", claimed, err)
	}

	claimed, err = db.ClaimTimerSlot("b1", "followup", "released", "lease-3",
		time.Now().Add(time.Minute).UnixMilli(), "")
	if err != nil || !claimed {
		t.Fatalf("released first claim = %v/%v", claimed, err)
	}
	if err := db.ReleaseTimerSlot("b1", "followup", "released", "lease-3"); err != nil {
		t.Fatalf("release: %v", err)
	}
	claimed, err = db.ClaimTimerSlot("b1", "followup", "released", "lease-4",
		time.Now().Add(time.Minute).UnixMilli(), "")
	if err != nil || !claimed {
		t.Fatalf("released reclaim = %v/%v", claimed, err)
	}
}

func TestClaimTimerSlotConcurrentWinner(t *testing.T) {
	db := newTimerSlotDB(t)
	var winners atomic.Int32
	var wg sync.WaitGroup
	for index := 0; index < 8; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			claimed, err := db.ClaimTimerSlot("b1", "followup", "race", "lease",
				time.Now().Add(time.Minute).UnixMilli(), "wm")
			if err != nil {
				t.Errorf("claim %d: %v", index, err)
				return
			}
			if claimed {
				winners.Add(1)
			}
		}(index)
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("winners = %d, want 1", got)
	}
}
