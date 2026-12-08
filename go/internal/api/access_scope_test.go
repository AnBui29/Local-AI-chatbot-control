package api

import (
	"testing"

	"botcontrolplane/internal/store"
)

func addOwnedBot(t *testing.T, db *store.DB, botID, ownerID string) {
	t.Helper()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES (?, ?, 'whatsapp', 'gowa', 1, 'stopped', 'logged_out', ?, 'auth', ?, ?, ?)",
		botID, botID, "inst-"+botID, ownerID, now, now); err != nil {
		t.Fatalf("insert bot %s: %v", botID, err)
	}
}

func TestRequireBotGrantScope(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u1", "owner")
	seedBillingUser(t, db, "u2", "viewer")
	addOwnedBot(t, db, "b2", "u1")

	if _, err := db.CreateAccessGrantWithExpiry("g_view", "b2", "viewer", "u2",
		[]string{"view_conversations"}, "", ""); err != nil {
		t.Fatal(err)
	}
	viewer := store.Row{"id": "u2", "username": "viewer", "role": "user"}
	if apiErr := app.requireBotGrantScope(viewer, "b2", "view_conversations"); apiErr != nil {
		t.Fatalf("view scope: %v", apiErr)
	}
	for _, scope := range []string{"send_messages", "manage_bot", "manage_ai"} {
		if apiErr := app.requireBotGrantScope(viewer, "b2", scope); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
			t.Fatalf("view grant scope %q = %#v, want FORBIDDEN_SCOPE", scope, apiErr)
		}
	}

	if _, err := db.CreateAccessGrantWithExpiry("g_send", "b2", "viewer", "u2",
		[]string{"send_messages"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if apiErr := app.requireBotGrantScope(viewer, "b2", "send_messages"); apiErr != nil {
		t.Fatalf("send scope: %v", apiErr)
	}
	if apiErr := app.requireBotGrantScope(viewer, "b2", "manage_bot"); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("send grant manage_bot = %#v, want FORBIDDEN_SCOPE", apiErr)
	}

	owner := store.Row{"id": "u1", "username": "owner", "role": "user"}
	if apiErr := app.requireBotGrantScope(owner, "b2", "manage_bot"); apiErr != nil {
		t.Fatalf("owner manage_bot: %v", apiErr)
	}
	admin := store.Row{"id": "u_admin", "role": "admin"}
	if apiErr := app.requireBotGrantScope(admin, "b2", "manage_ai"); apiErr != nil {
		t.Fatalf("admin manage_ai: %v", apiErr)
	}
}

func TestRequireMediaAccessFollowsBotGrant(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u1", "owner")
	seedBillingUser(t, db, "u2", "viewer")
	seedBillingUser(t, db, "u3", "stranger")
	addOwnedBot(t, db, "b2", "u1")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, unread_count, state) " +
		"VALUES ('c1', 'b2', 'contact-1', 'whatsapp', 0, 'needs_reply')"); err != nil {
		t.Fatal(err)
	}
	body, ref := "ảnh", "media/scope-test"
	if _, err := db.InsertMessage(store.InsertMessageParams{
		MessageID: "m1", ConversationID: "c1", Direction: "outbound", Source: "bot",
		ContentType: "image", Body: &body, MediaRef: &ref, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateAccessGrantWithExpiry("g_view", "b2", "viewer", "u2",
		[]string{"view_conversations"}, "", ""); err != nil {
		t.Fatal(err)
	}

	owner, apiErr := app.requireMediaAccess(store.Row{"id": "u2", "username": "viewer", "role": "user"}, ref)
	if apiErr != nil {
		t.Fatalf("delegated media access: %v", apiErr)
	}
	if owner != "u1" {
		t.Fatalf("owner = %q, want u1", owner)
	}

	if _, apiErr := app.requireMediaAccess(store.Row{"id": "u3", "username": "stranger", "role": "user"}, ref); apiErr == nil || apiErr.Spec.Code != "MEDIA_NOT_FOUND" {
		t.Fatalf("stranger media access = %#v, want MEDIA_NOT_FOUND", apiErr)
	}
}
