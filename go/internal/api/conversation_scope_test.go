package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

type scopeFixture struct {
	app    *App
	db     *store.DB
	owner  store.Row
	viewer store.Row
	botID  string
	convID string
}

func newScopeFixture(t *testing.T) scopeFixture {
	t.Helper()
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_scope_owner", "scopeowner")
	seedBillingUser(t, db, "u_scope_viewer", "scopeviewer")
	addOwnedBot(t, db, "b_scope", "u_scope_owner")
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, unread_count, state) " +
		"VALUES ('c_scope', 'b_scope', 'contact-scope', 'whatsapp', 0, 'needs_reply')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := db.CreateAccessGrantWithExpiry("g_scope", "b_scope", "scopeviewer", "u_scope_viewer",
		[]string{"view_conversations"}, "", ""); err != nil {
		t.Fatalf("create grant: %v", err)
	}
	owner, err := db.GetUserRaw("u_scope_owner")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := db.GetUserRaw("u_scope_viewer")
	if err != nil {
		t.Fatal(err)
	}
	return scopeFixture{
		app: app, db: db, owner: owner, viewer: viewer,
		botID: "b_scope", convID: "c_scope",
	}
}

func (f scopeFixture) conversationCtx(t *testing.T, method, path string, body []byte, user store.Row) *Ctx {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("conversation_id", f.convID)
	return &Ctx{App: f.app, W: httptest.NewRecorder(), R: req, User: user}
}

func TestViewOnlyGrantCannotWriteConversations(t *testing.T) {
	f := newScopeFixture(t)

	bookingDate := time.Now().Add(24 * time.Hour).Format("2006-01-02")
	booking := []byte(`{"conversation_ids":["c_scope"],"date":"` + bookingDate + `","time":"10:00","message_mode":"manual","message_text":"hello"}`)
	if apiErr := f.app.createBooking(f.conversationCtx(t, http.MethodPost, "/api/bookings", booking, f.viewer)); apiErr == nil ||
		apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("view-only booking = %#v, want FORBIDDEN_SCOPE", apiErr)
	}

	for _, tc := range []struct {
		name string
		body []byte
		path string
		call func(*Ctx) *apierr.Error
	}{
		{"retry-ai", nil, "/api/conversations/c_scope/retry-ai", f.app.retryAI},
		{"state", []byte(`{"state":"replied"}`), "/api/conversations/c_scope/state", f.app.setConversationState},
		{"insight", []byte(`{}`), "/api/conversations/c_scope/insight", f.app.setInsight},
		{"profile", []byte(`{}`), "/api/conversations/c_scope/profile", f.app.patchContactProfile},
		{"typing", []byte(`{}`), "/api/conversations/c_scope/typing", f.app.sendTyping},
		{"summary", []byte(`{}`), "/api/conversations/c_scope/summary", f.app.refreshConversationSummary},
		{"insight-refresh", []byte(`{}`), "/api/conversations/c_scope/insight/refresh", f.app.refreshInsight},
		{"escalation", []byte(`{}`), "/api/conversations/c_scope/escalation/resolve", f.app.resolveEscalation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if apiErr := tc.call(f.conversationCtx(t, http.MethodPost, tc.path, tc.body, f.viewer)); apiErr == nil ||
				apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
				t.Fatalf("view-only %s = %#v, want FORBIDDEN_SCOPE", tc.name, apiErr)
			}
		})
	}
}

func TestOwnerCanChangeConversationState(t *testing.T) {
	f := newScopeFixture(t)
	c := f.conversationCtx(t, http.MethodPost, "/api/conversations/c_scope/state", []byte(`{"state":"replied"}`), f.owner)
	if apiErr := f.app.setConversationState(c); apiErr != nil {
		t.Fatalf("owner state change: %v", apiErr)
	}
	conversation, err := f.db.GetConversation(f.convID)
	if err != nil {
		t.Fatal(err)
	}
	if asString(conversation["state"]) != "replied" {
		t.Fatalf("state = %q, want replied", asString(conversation["state"]))
	}
}

func TestChildWithoutSendCannotCreateBooking(t *testing.T) {
	f := newScopeFixture(t)
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	created, err := f.db.CreateSubAccount(store.SubAccountParams{
		ID:              "u_scope_child",
		Username:        "scopechild",
		DisplayName:     "Scope child",
		PasswordHash:    "not-used-in-this-test",
		ParentID:        "u_scope_owner",
		PermissionsJSON: `{"scope":"selected","bot_ids":["b_scope"],"can_send":false,"can_edit_bots":false}`,
		ExpiresAt:       expires,
		BotIDs:          []string{"b_scope"},
		CanSend:         false,
		CanEdit:         false,
	})
	if err != nil {
		t.Fatalf("create sub account: %v", err)
	}
	child, err := f.db.GetUserRaw(asString(created["id"]))
	if err != nil {
		t.Fatal(err)
	}
	bookingDate := time.Now().Add(24 * time.Hour).Format("2006-01-02")
	booking := []byte(`{"conversation_ids":["c_scope"],"date":"` + bookingDate + `","time":"10:00","message_mode":"manual","message_text":"hello"}`)
	if apiErr := f.app.createBooking(f.conversationCtx(t, http.MethodPost, "/api/bookings", booking, child)); apiErr == nil ||
		apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("read-only child booking = %#v, want FORBIDDEN_SCOPE", apiErr)
	}
}

func TestViewOnlyGrantCannotReadLoginQR(t *testing.T) {
	f := newScopeFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/api/bots/"+f.botID+"/qr", nil)
	req.SetPathValue("bot_id", f.botID)
	c := &Ctx{App: f.app, W: httptest.NewRecorder(), R: req, User: f.viewer}
	if apiErr := f.app.botQR(c); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("view-only QR = %#v, want FORBIDDEN_SCOPE", apiErr)
	}
}
