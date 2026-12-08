package sender

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

func TestRateLimitOutboundCountsSuccessfulBotSends(t *testing.T) {
	job := &queue.Job{BotID: "b1", ContactID: "c1", MessageID: "m1"}
	s := &Sender{}
	for index := 0; index < outboundBotBurst; index++ {
		if s.rateLimitOutbound(job, "bot") {
			t.Fatalf("deferred at send %d, want allowed", index+1)
		}
		s.recordOutboundSend(job, "bot")
	}
	if !s.rateLimitOutbound(job, "bot") {
		t.Fatalf("not deferred after %d successful sends", outboundBotBurst)
	}
	// A different contact has its own window.
	other := &queue.Job{BotID: "b1", ContactID: "c2", MessageID: "m2"}
	if s.rateLimitOutbound(other, "bot") {
		t.Fatal("another contact was limited by c1")
	}
	// Operator sends are exempt and do not consume the bot quota.
	operator := &queue.Job{BotID: "b1", ContactID: "c1", MessageID: "m3"}
	for index := 0; index < outboundBotBurst+2; index++ {
		if s.rateLimitOutbound(operator, "operator") {
			t.Fatal("operator send was limited")
		}
		s.recordOutboundSend(operator, "operator")
	}
	if !s.rateLimitOutbound(job, "bot") {
		t.Fatal("operator sends must not reset the bot window")
	}
}

func TestRateLimitIgnoresFailedAttempts(t *testing.T) {
	// Only recordOutboundSend (success) stamps the window, so a burst of failed
	// attempts must not consume quota.
	job := &queue.Job{BotID: "b1", ContactID: "c1", MessageID: "m1"}
	s := &Sender{}
	for index := 0; index < outboundBotBurst*2; index++ {
		if s.rateLimitOutbound(job, "bot") {
			t.Fatalf("failed attempt %d consumed quota", index+1)
		}
	}
}

func TestDeferRateLimitedMarksFailedAfterCap(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "rate-limit-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-rate', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, created_at, updated_at) VALUES ('m1', 'c1', 'outbound', 'bot', 'text', 'hi', 'pending', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	s := &Sender{DB: db, Queue: queue.New(nil), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	// Below the cap the job is deferred and stays pending.
	s.deferRateLimited(&queue.Job{JobID: "j1", MessageID: "m1", ConversationID: "c1",
		BotID: "b1", ContactID: "contact", Queue: queue.OutboundSend, Attempt: 1})
	row, err := db.GetMessageRaw("m1")
	if err != nil || row == nil {
		t.Fatalf("message = %#v err=%v", row, err)
	}
	if got := asString(row["send_status"]); got != "pending" {
		t.Fatalf("below cap send_status = %q, want pending", got)
	}

	// At the cap the job becomes a terminal SEND_RATE_LIMITED failure.
	s.deferRateLimited(&queue.Job{JobID: "j2", MessageID: "m1", ConversationID: "c1",
		BotID: "b1", ContactID: "contact", Queue: queue.OutboundSend, Attempt: maxOutboundRateRetries})
	row, err = db.GetMessageRaw("m1")
	if err != nil || row == nil {
		t.Fatalf("message = %#v err=%v", row, err)
	}
	if got := asString(row["send_status"]); got != "failed" {
		t.Fatalf("at cap send_status = %q, want failed", got)
	}
	if got := asString(row["send_error_code"]); got != "SEND_RATE_LIMITED" {
		t.Fatalf("send_error_code = %q, want SEND_RATE_LIMITED", got)
	}
	if row["send_lease_until"] != nil {
		t.Fatalf("send_lease_until = %v, want NULL", row["send_lease_until"])
	}

	// Sanity: the window helper does not panic on an empty sender.
	var empty Sender
	if empty.rateLimitOutbound(&queue.Job{BotID: "x", ContactID: "y"}, "bot") {
		t.Fatal("empty window reported limited")
	}
}
