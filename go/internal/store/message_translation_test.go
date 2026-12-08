package store

import "testing"

func TestMessageTranslationRoundTrip(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('bt1', 'Translate bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'inst-t1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('ct1', 'bt1', 'contact-t1', 'whatsapp', 'open')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at) "+
		"VALUES ('mt1', 'ct1', 'inbound', 'contact', 'text', 'Xin chào', ?)", now); err != nil {
		t.Fatal(err)
	}

	if err := db.SetMessageTranslation("mt1", "Hello", "English"); err != nil {
		t.Fatal(err)
	}
	message, err := db.GetMessage("mt1")
	if err != nil || message == nil {
		t.Fatalf("GetMessage = %#v, %v", message, err)
	}
	if asString(message["translated_text"]) != "Hello" || asString(message["translated_lang"]) != "English" {
		t.Fatalf("translation = %#v", message)
	}
	if !asBool(message["translation_visible"]) {
		t.Fatal("new translation must be visible")
	}

	updated, err := db.SetMessageTranslationVisible("mt1", false)
	if err != nil || !updated {
		t.Fatalf("hide = %v, %v", updated, err)
	}
	message, _ = db.GetMessage("mt1")
	if asBool(message["translation_visible"]) {
		t.Fatal("translation still visible after hide")
	}

	if ok, err := db.RevokeMessage("mt1"); err != nil || !ok {
		t.Fatalf("revoke = %v, %v", ok, err)
	}
	message, _ = db.GetMessage("mt1")
	if asString(message["translated_text"]) != "" || asBool(message["translation_visible"]) {
		t.Fatalf("revoked message kept translation: %#v", message)
	}

	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at) "+
		"VALUES ('mt2', 'ct1', 'inbound', 'contact', 'text', 'Chưa dịch', ?)", now); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetMessageTranslationVisible("mt2", true); err != nil || ok {
		t.Fatalf("toggle without translation = %v, %v; want false", ok, err)
	}
}
