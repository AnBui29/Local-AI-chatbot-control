package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"botcontrolplane/internal/store"
)

func createScopeChild(t *testing.T, db *store.DB, id, username, permissions string) store.Row {
	t.Helper()
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	created, err := db.CreateSubAccount(store.SubAccountParams{
		ID:              id,
		Username:        username,
		DisplayName:     username,
		PasswordHash:    "not-used-in-this-test",
		ParentID:        "u_scope_owner",
		PermissionsJSON: permissions,
		ExpiresAt:       expires,
		BotIDs:          []string{"b_scope"},
		CanSend:         true,
	})
	if err != nil {
		t.Fatalf("create sub account: %v", err)
	}
	raw, err := db.GetUserRaw(asString(created["id"]))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestOwnedConversationContactsFiltersPairs(t *testing.T) {
	f := newScopeFixture(t)
	pairs := f.app.ownedConversationContacts("u_scope_owner", []any{
		map[string]any{"bot_id": "b_scope", "contact_id": "contact-scope", "can_send": true},
		map[string]any{"bot_id": "b_scope", "contact_id": "unknown-contact", "can_send": true},
		map[string]any{"bot_id": "b_other", "contact_id": "contact-scope", "can_send": true},
	})
	if len(pairs) != 1 {
		t.Fatalf("owned pairs = %#v, want only the real conversation", pairs)
	}
	if pairs[0].BotID != "b_scope" || pairs[0].ContactID != "contact-scope" || !pairs[0].CanSend {
		t.Fatalf("owned pair = %#v", pairs[0])
	}
	if other := f.app.ownedConversationContacts("u_scope_viewer", []any{
		map[string]any{"bot_id": "b_scope", "contact_id": "contact-scope"},
	}); len(other) != 0 {
		t.Fatalf("non-owner pairs = %#v, want none", other)
	}
}

func TestChildContactScopeHidesOtherConversations(t *testing.T) {
	f := newScopeFixture(t)
	if _, err := f.db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, unread_count, state) " +
		"VALUES ('c_other', 'b_scope', 'contact-other', 'whatsapp', 0, 'needs_reply')"); err != nil {
		t.Fatalf("insert other conversation: %v", err)
	}
	child := createScopeChild(t, f.db, "u_contact_child", "contactchild",
		`{"scope":"selected","bot_ids":["b_scope"],"can_send":true,"can_edit_bots":false,`+
			`"conversation_scope":"selected","contacts":[`+
			`{"bot_id":"b_scope","contact_id":"contact-scope","can_send":true}]}`)

	req := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	rec := httptest.NewRecorder()
	c := &Ctx{App: f.app, W: rec, R: req, User: child}
	if apiErr := f.app.listConversations(c); apiErr != nil {
		t.Fatalf("listConversations: %v", apiErr)
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(payload.Items) != 1 || asString(payload.Items[0]["id"]) != f.convID {
		t.Fatalf("visible conversations = %#v, want only %s", payload.Items, f.convID)
	}
	if payload.Items[0]["can_send"] != true {
		t.Fatalf("selected contact can_send = %#v, want true", payload.Items[0]["can_send"])
	}

	if _, apiErr := f.app.requireConversationAccess(child, "c_other"); apiErr == nil ||
		apiErr.Spec.Code != "CONVERSATION_NOT_FOUND" {
		t.Fatalf("hidden conversation access = %#v, want CONVERSATION_NOT_FOUND", apiErr)
	}
	if _, apiErr := f.app.requireConversationAccess(child, f.convID); apiErr != nil {
		t.Fatalf("selected conversation access: %v", apiErr)
	}

	conversation, err := f.db.GetConversation(f.convID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := f.conversationCtx(t, http.MethodPost, "/api/conversations/"+f.convID+"/send", nil, child)
	if apiErr := f.app.requireConversationSendScope(ctx, conversation); apiErr != nil {
		t.Fatalf("selected contact send scope: %v", apiErr)
	}
}

func TestChildContactScopeReadOnlyContactCannotSend(t *testing.T) {
	f := newScopeFixture(t)
	child := createScopeChild(t, f.db, "u_contact_readonly", "contactreadonly",
		`{"scope":"selected","bot_ids":["b_scope"],"can_send":true,"can_edit_bots":false,`+
			`"conversation_scope":"selected","contacts":[`+
			`{"bot_id":"b_scope","contact_id":"contact-scope","can_send":false}]}`)

	conversation, err := f.db.GetConversation(f.convID)
	if err != nil {
		t.Fatal(err)
	}
	if !f.app.conversationVisible(child, conversation) {
		t.Fatal("read-only selected contact should remain visible")
	}
	if f.app.conversationCanSend(child, conversation) {
		t.Fatal("read-only selected contact must not be able to send")
	}
	ctx := f.conversationCtx(t, http.MethodPost, "/api/conversations/"+f.convID+"/send", nil, child)
	if apiErr := f.app.requireConversationSendScope(ctx, conversation); apiErr == nil ||
		apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("read-only contact send = %#v, want FORBIDDEN_SCOPE", apiErr)
	}

	other := createScopeChild(t, f.db, "u_contact_other", "contactother",
		`{"scope":"selected","bot_ids":["b_scope"],"can_send":true,"can_edit_bots":false,`+
			`"conversation_scope":"selected","contacts":[`+
			`{"bot_id":"b_scope","contact_id":"contact-other","can_send":true}]}`)
	if f.app.conversationVisible(other, conversation) {
		t.Fatal("a different selected contact must not see contact-scope")
	}
}
