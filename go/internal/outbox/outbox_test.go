package outbox

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

func TestRunOnceReplaysAndWorkerAcknowledges(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "outbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := queue.New(nil)
	job := &queue.Job{JobID: "j1", MessageID: "m1", ConversationID: "c1", BotID: "b1", Queue: queue.AIReply}
	if err := db.OutboxEnqueue("ai.reply", "ai:m1", job, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	dispatcher := New(db, q, nil)
	count, err := dispatcher.RunOnce()
	if err != nil || count != 1 {
		t.Fatalf("RunOnce = %d/%v", count, err)
	}
	got := q.Get(queue.AIReply, 200*time.Millisecond)
	if got == nil || got.MessageID != "m1" {
		t.Fatalf("replayed job = %#v", got)
	}
	depth, _ := db.OutboxDepth()
	if depth["processing"] != 1 {
		t.Fatalf("depth after dispatch = %#v, want one processing lease", depth)
	}
	if err := db.OutboxDoneByDedupe("ai:m1"); err != nil {
		t.Fatal(err)
	}
	depth, _ = db.OutboxDepth()
	if depth["done"] != 1 || depth["processing"] != 0 {
		t.Fatalf("depth after ack = %#v", depth)
	}
}

func TestExpiredLeaseBecomesVisibleAgain(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "lease.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.OutboxEnqueue("ai.reply", "ai:m2", &queue.Job{Queue: queue.AIReply},
		time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.OutboxClaim(1, -time.Second)
	if err != nil || len(rows) != 1 {
		t.Fatalf("claim = %d/%v", len(rows), err)
	}
	if err := db.OutboxReleaseExpired(); err != nil {
		t.Fatal(err)
	}
	depth, _ := db.OutboxDepth()
	if depth["pending"] != 1 {
		t.Fatalf("depth = %#v, want pending after lease expiry", depth)
	}
}

func TestHandlerTopicsAreNotAckedBeforeSuccess(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "handler.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := queue.New(nil)
	if err := db.OutboxEnqueue("inbound.guard", "inbound:m1", &queue.Job{MessageID: "m1"},
		time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	dispatcher := New(db, q, nil)
	dispatcher.Handler = func(topic string, payload []byte) error {
		return context.DeadlineExceeded
	}
	count, err := dispatcher.RunOnce()
	if err != nil || count != 0 {
		t.Fatalf("failed handler RunOnce = %d/%v", count, err)
	}
	depth, _ := db.OutboxDepth()
	if depth["pending"] != 1 || depth["done"] != 0 {
		t.Fatalf("failed handler depth = %#v", depth)
	}
	if _, err := db.Exec("UPDATE outbox SET visible_at = ? WHERE dedupe_key = 'inbound:m1'",
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	dispatcher.Handler = func(topic string, payload []byte) error { return nil }
	count, err = dispatcher.RunOnce()
	if err != nil || count != 1 {
		t.Fatalf("successful handler RunOnce = %d/%v", count, err)
	}
	depth, _ = db.OutboxDepth()
	if depth["done"] != 1 || depth["pending"] != 0 {
		t.Fatalf("successful handler depth = %#v", depth)
	}
}
