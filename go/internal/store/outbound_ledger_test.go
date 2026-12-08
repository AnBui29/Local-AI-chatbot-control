package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedOutbound(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-ledger', 'auth', ?, ?)",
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
	return db
}

func TestOutboundActionClaimIsSingleWinner(t *testing.T) {
	db := seedOutbound(t)
	action, allowed, err := db.BeginOutboundAction("m1")
	if err != nil || !allowed || action.Status != "started" || action.Attempt != 1 || action.StartToken == "" {
		t.Fatalf("begin = %#v/%v/%v", action, allowed, err)
	}
	if _, allowed, _ := db.BeginOutboundAction("m1"); allowed {
		t.Fatal("second worker claimed the same send")
	}
	if won, err := db.FinishOutboundAction("m1", "succeeded", "provider-1", "", ""); err != nil || !won {
		t.Fatalf("finish succeeded = %v/%v", won, err)
	}
	action, _ = db.OutboundAction("m1")
	if action.Status != "succeeded" || action.PlatformMessageID != "provider-1" {
		t.Fatalf("action = %#v", action)
	}
	if _, allowed, _ := db.BeginOutboundAction("m1"); allowed {
		t.Fatal("succeeded action was reopened")
	}
}

func TestOutboundActionFailedCanRetryButUnknownCannot(t *testing.T) {
	db := seedOutbound(t)
	if _, allowed, _ := db.BeginOutboundAction("m1"); !allowed {
		t.Fatal("first begin failed")
	}
	if won, _ := db.FinishOutboundAction("m1", "failed", "", "SEND_FAILED", "boom"); !won {
		t.Fatal("finish failed")
	}
	if won, _ := db.SetOutboundActionPending("m1"); !won {
		t.Fatal("failed action not reopened")
	}
	if _, allowed, _ := db.BeginOutboundAction("m1"); !allowed {
		t.Fatal("retry did not claim")
	}
	if won, _ := db.FinishOutboundAction("m1", "unknown", "", "SEND_TIMEOUT_UNKNOWN", "unknown"); !won {
		t.Fatal("finish unknown")
	}
	if won, _ := db.SetOutboundActionPending("m1"); won {
		t.Fatal("unknown outcome must not be reopened")
	}
}

func TestOutboundActionStoresReceiptAndAttempts(t *testing.T) {
	db := seedOutbound(t)
	action, _, err := db.BeginOutboundAction("m1")
	if err != nil {
		t.Fatal(err)
	}
	if won, err := db.FinishOutboundAction("m1", "succeeded", "provider-1", "", ""); err != nil || !won {
		t.Fatalf("finish = %v/%v", won, err)
	}
	action, err = db.OutboundAction("m1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(action.AttemptsJSON, `"attempt":1`) ||
		!strings.Contains(action.AttemptsJSON, `"start_token":"`+action.StartToken+`"`) {
		t.Fatalf("attempts = %s", action.AttemptsJSON)
	}
	if !strings.Contains(action.ReceiptJSON, "provider-1") {
		t.Fatalf("receipt = %s", action.ReceiptJSON)
	}
}

func TestLateReceiptResolvesUnknownAndSweepMarksStaleStarted(t *testing.T) {
	db := seedOutbound(t)
	action, _, err := db.BeginOutboundAction("m1")
	if err != nil {
		t.Fatal(err)
	}
	if won, _ := db.FinishOutboundAction("m1", "unknown", "", "SEND_UNKNOWN", "timeout"); !won {
		t.Fatal("unknown finish")
	}
	if _, err := db.Exec("UPDATE messages SET send_status = 'failed', send_error_code = 'SEND_UNKNOWN' WHERE id = 'm1'"); err != nil {
		t.Fatal(err)
	}
	if won, err := db.ResolveOutboundReceipt("m1", action.StartToken, "provider-late",
		map[string]any{"status": "delivered"}); err != nil || !won {
		t.Fatalf("late receipt = %v/%v", won, err)
	}
	var status, code string
	if err := db.QueryRow("SELECT send_status, COALESCE(send_error_code, '') FROM messages WHERE id = 'm1'").Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != "sent" || code != "" {
		t.Fatalf("resolved message = %s/%s", status, code)
	}

	if _, err := db.Exec("UPDATE outbound_actions SET status = 'started', start_token = 'stale', started_at_ms = ? WHERE message_id = 'm1'", time.Now().Add(-10*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE messages SET send_status = 'pending' WHERE id = 'm1'"); err != nil {
		t.Fatal(err)
	}
	swept, err := db.SweepStaleOutboundActions(time.Minute)
	if err != nil || swept != 1 {
		t.Fatalf("sweep = %d/%v", swept, err)
	}
	action, _ = db.OutboundAction("m1")
	if action.Status != "unknown" {
		t.Fatalf("swept action = %#v", action)
	}
	if err := db.QueryRow("SELECT send_status FROM messages WHERE id = 'm1'").Scan(&status); err != nil || status != "failed" {
		t.Fatalf("swept message = %s/%v", status, err)
	}
}

func TestLegacyPendingOutboundBecomesUnknownOnce(t *testing.T) {
	db := seedOutbound(t)
	if _, err := db.Exec("DELETE FROM outbound_actions WHERE message_id = 'm1'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM go_schema_migrations WHERE version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateOutboundLedger(); err != nil {
		t.Fatal(err)
	}
	action, err := db.OutboundAction("m1")
	if err != nil || action.Status != "unknown" || action.ErrorCode != "SEND_LEGACY_UNKNOWN" {
		t.Fatalf("legacy action = %#v/%v", action, err)
	}
	var status, code string
	if err := db.QueryRow("SELECT send_status, send_error_code FROM messages WHERE id = 'm1'").Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || code != "SEND_LEGACY_UNKNOWN" {
		t.Fatalf("legacy message = %s/%s", status, code)
	}
	// The migration marker makes a second run a no-op.
	if _, err := db.Exec("UPDATE messages SET send_status = 'pending' WHERE id = 'm1'"); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateOutboundLedger(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT send_status FROM messages WHERE id = 'm1'").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" {
		t.Fatalf("migration ran twice and changed status to %s", status)
	}
}
