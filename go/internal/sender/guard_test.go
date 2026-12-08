package sender

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

func TestBotSendBlocked(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Format(time.RFC3339Nano)
	cases := []struct {
		name    string
		bot     store.Row
		message store.Row
		code    string
	}{
		{
			name:    "automatic reply while AI is off",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": false},
			message: store.Row{"source": "bot", "body": "hi", "created_at": fresh, "reply_to_message_id": "m_in"},
			code:    "AI_OFF",
		},
		{
			name:    "automatic reply while bot is off",
			bot:     store.Row{"id": "b1", "enabled": false, "activity_status": "stopped", "login_status": "paused", "ai_enabled": true},
			message: store.Row{"source": "bot", "body": "hi", "created_at": fresh, "reply_to_message_id": "m_in"},
			code:    "BOT_NOT_RUNNING",
		},
		{
			name:    "stale automatic reply",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": true},
			message: store.Row{"source": "bot", "body": "hi", "created_at": now.Add(-time.Hour).Format(time.RFC3339Nano), "reply_to_message_id": "m_in"},
			code:    "SEND_EXPIRED",
		},
		{
			name:    "oversized automatic reply",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": true},
			message: store.Row{"source": "bot", "body": strings.Repeat("x", maxBotReplyRunes+1), "created_at": fresh, "reply_to_message_id": "m_in"},
			code:    "REPLY_TOO_LONG",
		},
		{
			name:    "operator message is blocked while bot is stopped",
			bot:     store.Row{"id": "b1", "enabled": false, "activity_status": "stopped", "login_status": "paused", "ai_enabled": false},
			message: store.Row{"source": "operator", "body": strings.Repeat("x", maxBotReplyRunes+1), "created_at": now.Add(-time.Hour).Format(time.RFC3339Nano)},
			code:    "BOT_NOT_RUNNING",
		},
		{
			name:    "operator message is not length-filtered while bot is running",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": false},
			message: store.Row{"source": "operator", "body": strings.Repeat("x", maxBotReplyRunes+1), "created_at": now.Add(-time.Hour).Format(time.RFC3339Nano)},
		},
		{
			name:    "manual AI send works while auto-reply is off",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": false},
			message: store.Row{"source": "bot", "client_token": "manual-ai:m1", "body": "hi", "created_at": fresh},
		},
		{
			name:    "operational bot message keeps flowing while AI is off",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": false},
			message: store.Row{"source": "bot", "body": "Xác nhận đặt lịch", "created_at": fresh},
		},
		{
			name:    "operational bot message is not aged out",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": false},
			message: store.Row{"source": "bot", "body": "Xác nhận đặt lịch", "created_at": now.Add(-time.Hour).Format(time.RFC3339Nano)},
		},
		{
			name:    "manual AI send still needs a running bot",
			bot:     store.Row{"id": "b1", "enabled": false, "activity_status": "stopped", "login_status": "paused", "ai_enabled": false},
			message: store.Row{"source": "bot", "client_token": "manual-ai:m1", "body": "hi", "created_at": fresh},
			code:    "BOT_NOT_RUNNING",
		},
		{
			name:    "fresh automatic reply",
			bot:     store.Row{"id": "b1", "enabled": true, "activity_status": "running", "login_status": "connected", "ai_enabled": true},
			message: store.Row{"source": "bot", "body": "hi", "created_at": fresh, "reply_to_message_id": "m_in"},
		},
	}
	for _, testCase := range cases {
		code, _ := botSendBlocked(testCase.bot, testCase.message, now)
		if code != testCase.code {
			t.Fatalf("%s: code = %q, want %q", testCase.name, code, testCase.code)
		}
	}
}

func TestHandleJobBlocksAutomaticSendWhenAIOff(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, ai_enabled, "+
		"activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 0, 'running', 'connected', 'wa-guard', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'replied')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, reply_to_message_id, created_at, updated_at) "+
		"VALUES ('m1', 'c1', 'outbound', 'bot', 'text', 'hi', 'pending', 'm_in', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	s := &Sender{DB: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.handleJob(&queue.Job{JobID: "j1", MessageID: "m1", ConversationID: "c1", BotID: "b1", Queue: queue.OutboundSend})

	row, err := db.GetMessageRaw("m1")
	if err != nil || row == nil {
		t.Fatalf("message = %#v err=%v", row, err)
	}
	if got := jsonx.AsString(row["send_status"]); got != "failed" {
		t.Fatalf("send_status = %q, want failed", got)
	}
	if got := jsonx.AsString(row["send_error_code"]); got != "AI_OFF" {
		t.Fatalf("send_error_code = %q, want AI_OFF", got)
	}
	if row["send_lease_until"] != nil {
		t.Fatalf("send_lease_until = %v, want NULL so a retry can claim now", row["send_lease_until"])
	}
}

func TestHandleJobBlocksOversizedAutomaticSend(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "guard-long.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, ai_enabled, "+
		"activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 1, 'running', 'connected', 'wa-guard-long', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact', 'whatsapp', 'replied')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, reply_to_message_id, created_at, updated_at) "+
		"VALUES ('m1', 'c1', 'outbound', 'bot', 'text', ?, 'pending', 'm_in', ?, ?)",
		strings.Repeat("x", maxBotReplyRunes+1), now, now); err != nil {
		t.Fatal(err)
	}
	s := &Sender{DB: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.handleJob(&queue.Job{JobID: "j1", MessageID: "m1", ConversationID: "c1", BotID: "b1", Queue: queue.OutboundSend})

	row, err := db.GetMessageRaw("m1")
	if err != nil || row == nil {
		t.Fatalf("message = %#v err=%v", row, err)
	}
	if got := jsonx.AsString(row["send_error_code"]); got != "REPLY_TOO_LONG" {
		t.Fatalf("send_error_code = %q, want REPLY_TOO_LONG", got)
	}
}
