package sender

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

func TestPeriodicSweepMarksStaleStartedUnknown(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "sweep.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-sweep', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, created_at, updated_at) VALUES ('m-sweep', 'c1', 'outbound', 'bot', 'text', 'hi', 'pending', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, allowed, err := db.BeginOutboundAction("m-sweep"); err != nil || !allowed {
		t.Fatalf("begin = %v/%v", allowed, err)
	}
	if _, err := db.Exec("UPDATE outbound_actions SET started_at_ms = ? WHERE message_id = 'm-sweep'",
		time.Now().Add(-3*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	s := &Sender{
		DB:         db,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		stop:       make(chan struct{}),
		sweepEvery: 20 * time.Millisecond,
	}
	s.wg.Add(1)
	go s.sweepLoop()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		action, err := db.OutboundAction("m-sweep")
		if err == nil && action.Status == "unknown" {
			s.Stop()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.Stop()
	t.Fatal("periodic sweep did not mark the stale action unknown")
}

func TestRetryNeverReopensUnknownSend(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "sender.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-sender', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"m-unknown", "m-failed"} {
		if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
			"send_status, created_at, updated_at) VALUES (?, 'c1', 'outbound', 'bot', 'text', 'hi', 'failed', ?, ?)",
			id, now, now); err != nil {
			t.Fatal(err)
		}
		if _, allowed, err := db.BeginOutboundAction(id); err != nil || !allowed {
			t.Fatalf("%s begin = %v/%v", id, allowed, err)
		}
	}
	if won, _ := db.FinishOutboundAction("m-unknown", "unknown", "", "SEND_TIMEOUT_UNKNOWN", "unknown"); !won {
		t.Fatal("unknown finish")
	}
	if won, _ := db.FinishOutboundAction("m-failed", "failed", "", "SEND_FAILED", "boom"); !won {
		t.Fatal("failed finish")
	}
	q := queue.New(nil)
	s := &Sender{DB: db, Queue: q}
	if s.Retry("m-unknown") {
		t.Fatal("unknown send was retried")
	}
	if action, _ := db.OutboundAction("m-unknown"); action.Status != "unknown" {
		t.Fatalf("unknown action changed: %#v", action)
	}
	if !s.Retry("m-failed") {
		t.Fatal("failed send was not retryable")
	}
	if action, _ := db.OutboundAction("m-failed"); action.Status != "prepared" {
		t.Fatalf("failed action = %#v", action)
	}
	job := q.Get(queue.OutboundSend, 50*time.Millisecond)
	if job == nil || job.MessageID != "m-failed" {
		t.Fatalf("retry job = %#v", job)
	}
}

func TestUnknownSendOutcomesAreConservative(t *testing.T) {
	for _, code := range []string{"SEND_TIMEOUT_UNKNOWN", "SEND_INTERRUPTED"} {
		if !unknownSendOutcome(code) {
			t.Fatalf("%s is not unknown", code)
		}
	}
	for _, code := range []string{"SEND_FAILED", "CONTACT_BLOCKED", "WORKER_UNAVAILABLE"} {
		if unknownSendOutcome(code) {
			t.Fatalf("%s should be a known failure", code)
		}
	}
}

func TestPartialSendNeverAutoRetries(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'zalo', 'zca-js', 1, 'running', 'connected', 'zalo-partial', 'auth', "+
		"'{\"retry_failed\":{\"enabled\":true,\"config\":{}}}', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'user:1', 'zalo', 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, created_at, updated_at) VALUES ('m-partial', 'c1', 'outbound', 'bot', 'text', 'hi', 'failed', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, allowed, err := db.BeginOutboundAction("m-partial"); err != nil || !allowed {
		t.Fatalf("begin = %v/%v", allowed, err)
	}
	if won, _ := db.FinishOutboundAction("m-partial", "failed", "", "PARTIAL_SEND", "Đã gửi 1 phần trước khi lỗi."); !won {
		t.Fatal("partial finish")
	}
	q := queue.New(nil)
	s := &Sender{DB: db, Queue: q, Features: features.New("../../..")}
	bot, err := db.GetBotRaw("b1")
	if err != nil || bot == nil {
		t.Fatalf("bot = %#v/%v", bot, err)
	}
	if ok, _ := features.ShouldRetrySend(s.resolved(bot), "SEND_FAILED", 0); !ok {
		t.Fatal("retry_failed must be enabled for this test to be meaningful")
	}
	job := &queue.Job{JobID: "j1", MessageID: "m-partial", ConversationID: "c1", BotID: "b1", Queue: queue.OutboundSend, Attempt: 1}
	s.maybeRetry(bot, job, "PARTIAL_SEND")
	if retry := q.Get(queue.OutboundSend, 50*time.Millisecond); retry != nil {
		t.Fatalf("partial send was requeued: %#v", retry)
	}
	row, err := db.GetMessageRaw("m-partial")
	if err != nil || row == nil {
		t.Fatalf("message = %#v/%v", row, err)
	}
	if status := asString(row["send_status"]); status != "failed" {
		t.Fatalf("send_status = %q, want failed", status)
	}
	action, err := db.OutboundAction("m-partial")
	if err != nil || action.Status != "failed" {
		t.Fatalf("ledger = %#v/%v, want failed", action, err)
	}
}
