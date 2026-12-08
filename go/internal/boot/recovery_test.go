package boot

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func TestRecoveryUsesSenderLedgerInsteadOfFailingAllPending(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "recovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-rec', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"m-safe", "m-attempting", "m-sent"} {
		if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
			"send_status, created_at, updated_at) VALUES (?, 'c1', 'outbound', 'bot', 'text', 'hi', 'pending', ?, ?)",
			id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, allowed, err := db.BeginOutboundAction("m-attempting"); err != nil || !allowed {
		t.Fatalf("begin attempting = %v/%v", allowed, err)
	}
	if _, allowed, err := db.BeginOutboundAction("m-sent"); err != nil || !allowed {
		t.Fatalf("begin sent = %v/%v", allowed, err)
	}
	if won, err := db.FinishOutboundAction("m-sent", "succeeded", "receipt-1", "", ""); err != nil || !won {
		t.Fatalf("finish succeeded = %v/%v", won, err)
	}

	summary, err := RecoverAfterRestart(&config.Settings{BotsDir: t.TempDir()}, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.FailedMessages) != 1 || summary.FailedMessages[0] != "m-attempting" {
		t.Fatalf("failed messages = %#v", summary.FailedMessages)
	}
	assertStatus := func(id, wantStatus, wantCode string) {
		t.Helper()
		var status, code string
		if err := db.QueryRow("SELECT send_status, COALESCE(send_error_code, '') FROM messages WHERE id = ?", id).Scan(&status, &code); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus || code != wantCode {
			t.Fatalf("%s = %s/%s, want %s/%s", id, status, code, wantStatus, wantCode)
		}
	}
	assertStatus("m-safe", "pending", "")
	assertStatus("m-attempting", "failed", "SEND_UNKNOWN")
	assertStatus("m-sent", "sent", "")
	action, _ := db.OutboundAction("m-attempting")
	if action.Status != "unknown" {
		t.Fatalf("started action = %#v", action)
	}
}
