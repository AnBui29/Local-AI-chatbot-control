package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOutboxRetryClearsLeaseAndKeepsNewPayload(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "outbox.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().UTC()
	if err := db.OutboxEnqueue("ai.reply", "ai:m1", map[string]any{
		"message_id": "m1", "attempt": 1,
	}, now); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	claimed, err := db.OutboxClaim(1, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %d err=%v", len(claimed), err)
	}
	if err := db.OutboxExtendLeaseByDedupe("ai:m1", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("extend lease: %v", err)
	}
	row, err := db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m1")
	if err != nil || row == nil {
		t.Fatalf("row = %#v err=%v", row, err)
	}
	if state := asString(row["state"]); state != "processing" {
		t.Fatalf("state after extend = %q", state)
	}
	if lease := asString(row["lease_until"]); lease == "" {
		t.Fatal("lease_until was not extended")
	}

	if err := db.OutboxEnqueue("ai.reply", "ai:m1", map[string]any{
		"message_id": "m1", "attempt": 2,
	}, now.Add(2*time.Second)); err != nil {
		t.Fatalf("enqueue retry: %v", err)
	}
	row, err = db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ? AND state = 'pending'", "ai:m1")
	if err != nil || row == nil {
		t.Fatalf("pending retry row = %#v err=%v", row, err)
	}
	if lease := asString(row["lease_until"]); lease != "" {
		t.Fatalf("retry kept lease_until = %q", lease)
	}
	if payload := asString(row["payload_json"]); !strings.Contains(payload, `"attempt":2`) {
		t.Fatalf("retry payload = %s", payload)
	}
}

func TestOutboxResetReopensDoneJob(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "outbox-reset.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.OutboxEnqueue("ai.reply", "ai:m2", map[string]any{"attempt": 1}, time.Now()); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := db.OutboxDoneByDedupe("ai:m2"); err != nil {
		t.Fatalf("done: %v", err)
	}
	if err := db.OutboxReset("ai.reply", "ai:m2", map[string]any{"attempt": 1, "manual": true}, time.Now()); err != nil {
		t.Fatalf("reset: %v", err)
	}
	row, err := db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m2")
	if err != nil || row == nil {
		t.Fatalf("row = %#v err=%v", row, err)
	}
	if state := asString(row["state"]); state != "pending" {
		t.Fatalf("reset state = %q", state)
	}
	if payload := asString(row["payload_json"]); !strings.Contains(payload, `"manual":true`) {
		t.Fatalf("reset payload = %s", payload)
	}
}
