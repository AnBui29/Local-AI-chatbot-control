package sender

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

func TestNormalizeZaloPlatformID(t *testing.T) {
	cases := map[string]string{
		"12345.0": "12345",
		"12345":   "12345",
		"z-1":     "z-1",
		"abc.0":   "abc.0",
	}
	for input, want := range cases {
		if got := normalizeZaloPlatformID(input); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestQuoteTargetFollowsZaloQuotePlugin(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "zalo-quote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, ai_enabled, "+
		"activity_status, login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Zalo', 'zalo', 'zca-js', 1, 1, 'running', 'connected', 'zalo-quote', 'auth', '{}', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'user:1', 'zalo', 'replied')"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, platform_message_id, created_at, updated_at) " +
			"VALUES ('m_target', 'c1', 'outbound', 'bot', 'text', 'hello', 'z-target', '" + now + "', '" + now + "')",
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, quoted_message_id, created_at, updated_at) " +
			"VALUES ('m_in', 'c1', 'inbound', 'contact', 'text', 'how much', 'm_target', '" + now + "', '" + now + "')",
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, reply_to_message_id, created_at, updated_at) " +
			"VALUES ('m_out', 'c1', 'outbound', 'bot', 'text', 'answer', 'm_in', '" + now + "', '" + now + "')",
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at, updated_at) " +
			"VALUES ('m_in_plain', 'c1', 'inbound', 'contact', 'text', 'hello', '" + now + "', '" + now + "')",
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, reply_to_message_id, created_at, updated_at) " +
			"VALUES ('m_out_plain', 'c1', 'outbound', 'bot', 'text', 'hi', 'm_in_plain', '" + now + "', '" + now + "')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	bot, err := db.GetBotRaw("b1")
	if err != nil || bot == nil {
		t.Fatalf("bot = %#v/%v", bot, err)
	}
	reply, _ := db.GetMessage("m_out")
	plain, _ := db.GetMessage("m_out_plain")
	s := &Sender{DB: db, Features: features.New("../../..")}

	if got := s.quoteTarget(bot, reply); got != "m_target" {
		t.Fatalf("auto quoted = %q, want m_target", got)
	}
	if got := s.quoteTarget(bot, plain); got != "" {
		t.Fatalf("plain chat quoted = %q, want no quote", got)
	}

	if _, err := db.Exec("UPDATE bots SET plugins_json = ? WHERE id = 'b1'",
		`{"zalo_quote_reply":{"enabled":true,"config":{"mode":"always"}}}`); err != nil {
		t.Fatal(err)
	}
	bot, _ = db.GetBotRaw("b1")
	if got := s.quoteTarget(bot, plain); got != "m_in_plain" {
		t.Fatalf("always quoted = %q, want m_in_plain", got)
	}

	if _, err := db.Exec("UPDATE bots SET plugins_json = ? WHERE id = 'b1'",
		`{"zalo_quote_reply":{"enabled":false,"config":{"mode":"always"}}}`); err != nil {
		t.Fatal(err)
	}
	bot, _ = db.GetBotRaw("b1")
	if got := s.quoteTarget(bot, reply); got != "" {
		t.Fatalf("disabled plugin quoted = %q, want no quote", got)
	}
}
