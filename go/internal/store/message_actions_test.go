package store

import (
	"path/filepath"
	"testing"
)

func TestMessageHideRevokeReaction(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "actions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-1', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact-1', 'whatsapp', 'replied')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, platform_message_id, created_at, updated_at) VALUES "+
		"('m_in', 'c1', 'inbound', 'contact', 'text', 'hello', NULL, 'wa-in', ?, ?), "+
		"('m_out', 'c1', 'outbound', 'bot', 'text', 'world', 'sent', 'wa-out', ?, ?)",
		now, now, now, now); err != nil {
		t.Fatal(err)
	}

	if won, err := db.HideMessage("m_in"); err != nil || !won {
		t.Fatalf("HideMessage = %v/%v", won, err)
	}
	hidden, err := db.GetMessage("m_in")
	if err != nil || hidden == nil || asString(hidden["hidden_at"]) == "" {
		t.Fatalf("hidden row = %#v/%v", hidden, err)
	}
	items, err := db.ListMessages("c1", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || asString(items[0]["id"]) != "m_out" {
		t.Fatalf("ListMessages after hide = %#v", items)
	}

	if won, err := db.RevokeMessage("m_out"); err != nil || !won {
		t.Fatalf("RevokeMessage = %v/%v", won, err)
	}
	revoked, err := db.GetMessage("m_out")
	if err != nil || revoked == nil {
		t.Fatalf("revoked row = %#v/%v", revoked, err)
	}
	if asString(revoked["revoked_at"]) == "" {
		t.Fatalf("revoked_at missing: %#v", revoked)
	}
	if asString(revoked["body"]) != "" {
		t.Fatalf("revoked body = %q, want empty", asString(revoked["body"]))
	}

	if won, err := db.SetMessageReaction("m_out", "❤️"); err != nil || !won {
		t.Fatalf("SetMessageReaction = %v/%v", won, err)
	}
	reacted, _ := db.GetMessage("m_out")
	if asString(reacted["reaction_emoji"]) != "❤️" {
		t.Fatalf("reaction = %#v", reacted)
	}
}
