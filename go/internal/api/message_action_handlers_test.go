package api

import (
	"net/http"
	"testing"

	"botcontrolplane/internal/store"
)

func TestHideMessageRemovesItFromTheMessageList(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact-1', 'whatsapp', 'replied')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, created_at, updated_at) VALUES ('m1', 'c1', 'outbound', 'bot', 'text', 'hello', 'sent', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/messages/m1/hide", []byte(`{}`))
	c.R.SetPathValue("message_id", "m1")
	if apiErr := app.hideMessage(c); apiErr != nil {
		t.Fatalf("hideMessage: %v", apiErr)
	}
	row, err := db.GetMessage("m1")
	if err != nil || row == nil || asString(row["hidden_at"]) == "" {
		t.Fatalf("hidden row = %#v/%v", row, err)
	}
	items, err := db.ListMessages("c1", 20, "")
	if err != nil || len(items) != 0 {
		t.Fatalf("ListMessages after hide = %#v/%v", items, err)
	}
}

func TestRevokeRejectsFailedAndReactRejectsMissingPlatformID(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'contact-1', 'whatsapp', 'replied')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"send_status, created_at, updated_at) VALUES ('m_failed', 'c1', 'outbound', 'bot', 'text', 'hello', 'failed', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/messages/m_failed/revoke", []byte(`{}`))
	c.R.SetPathValue("message_id", "m_failed")
	if apiErr := app.revokeMessage(c); apiErr == nil || apiErr.Spec.Code != "MESSAGE_NOT_REVOCABLE" {
		t.Fatalf("revoke failed error = %#v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/messages/m_failed/react", []byte(`{"emoji":"❤️"}`))
	c.R.SetPathValue("message_id", "m_failed")
	if apiErr := app.reactMessage(c); apiErr == nil || apiErr.Spec.Code != "MESSAGE_NOT_REACTABLE" {
		t.Fatalf("react missing platform id error = %#v", apiErr)
	}
}
