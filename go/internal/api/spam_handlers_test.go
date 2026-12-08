package api

import (
	"net/http"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

func insertSpamTestState(t *testing.T, app *App, botID, contactID string, permanent bool,
	blockedUntil string, strikes int) {
	t.Helper()
	now := jsonx.Now()
	_, err := app.DB.Exec("INSERT OR REPLACE INTO inbound_spam_state "+
		"(bot_id, contact_id, window_start, window_count, last_message_at, last_text_hash, "+
		"last_text, duplicate_window_start, duplicate_count, strike_count, blocked_until, "+
		"permanent, block_reason, blocked_at, last_unblocked_at, updated_at) "+
		"VALUES (?, ?, ?, 0, ?, '', 'tin nhắn thử', '', 0, ?, ?, ?, 'spam', ?, '', ?)",
		botID, contactID, now, now, strikes, blockedUntil, boolToIntTest(permanent), now, now)
	if err != nil {
		t.Fatalf("insert spam state: %v", err)
	}
}

func boolToIntTest(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestSpamHandlersListAndSoftUnlock(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	if _, err := app.DB.CreateUser(store.CreateUserParams{ID: "u_owner", Username: "owner", DisplayName: "Owner", PasswordHash: "x", Role: "user"}); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	now := jsonx.Now()
	if _, err := app.DB.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b_spam_api', 'Spam API', 'whatsapp', 'gowa', 0, 'disabled', 'logged_out', "+
		"'spam-api', 'auth', 'u_owner', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	insertSpamTestState(t, app, "b_spam_api", "628333@s.whatsapp.net", false,
		time.Now().UTC().Add(20*time.Minute).Format(jsonx.TimeFormat), 1)

	rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b_spam_api/spam-blocks", nil)
	c.R.SetPathValue("bot_id", "b_spam_api")
	if apiErr := app.listSpamBlocks(c); apiErr != nil {
		t.Fatalf("list spam blocks: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list payload = %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b_spam_api/spam-blocks/628333@s.whatsapp.net/unlock", []byte(`{}`))
	c.User = store.Row{"id": "u_owner", "username": "owner", "role": "user"}
	c.R.SetPathValue("bot_id", "b_spam_api")
	c.R.SetPathValue("contact_id", "628333@s.whatsapp.net")
	if apiErr := app.unlockSpamBlock(c); apiErr != nil {
		t.Fatalf("soft unlock: %v", apiErr)
	}
	row, err := app.DB.GetInboundSpamBlock("b_spam_api", "628333@s.whatsapp.net")
	if err != nil || row == nil {
		t.Fatalf("load state: %#v err=%v", row, err)
	}
	if asBool(row["permanent"]) || asString(row["blocked_until"]) != "" || asInt(row["strike_count"]) != 1 {
		t.Fatalf("soft unlock state = %#v", row)
	}
}

func TestSpamHandlersPermanentUnlockRequiresAdmin(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	if _, err := app.DB.CreateUser(store.CreateUserParams{ID: "u_owner", Username: "owner", DisplayName: "Owner", PasswordHash: "x", Role: "user"}); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	now := jsonx.Now()
	if _, err := app.DB.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b_spam_admin', 'Spam Admin', 'whatsapp', 'gowa', 0, 'disabled', 'logged_out', "+
		"'spam-admin', 'auth', 'u_owner', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	insertSpamTestState(t, app, "b_spam_admin", "628444@s.whatsapp.net", true,
		store.InboundSpamForever, 2)

	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b_spam_admin/spam-blocks/628444@s.whatsapp.net/unlock", []byte(`{}`))
	c.User = store.Row{"id": "u_owner", "username": "owner", "role": "user"}
	c.R.SetPathValue("bot_id", "b_spam_admin")
	c.R.SetPathValue("contact_id", "628444@s.whatsapp.net")
	if apiErr := app.unlockSpamBlock(c); apiErr == nil || apiErr.Spec.Code != "SPAM_PERMANENT_ADMIN_ONLY" {
		t.Fatalf("owner permanent unlock error = %#v", apiErr)
	}

	rec, c := testCtx(t, app, http.MethodPost, "/api/bots/b_spam_admin/spam-blocks/628444@s.whatsapp.net/unlock", []byte(`{}`))
	c.R.SetPathValue("bot_id", "b_spam_admin")
	c.R.SetPathValue("contact_id", "628444@s.whatsapp.net")
	if apiErr := app.unlockSpamBlock(c); apiErr != nil {
		t.Fatalf("admin permanent unlock: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	if unlocked, _ := payload["unlocked"].(string); unlocked != "628444@s.whatsapp.net" {
		t.Fatalf("permanent unlock payload = %s", rec.Body.String())
	}
	row, err := app.DB.GetInboundSpamBlock("b_spam_admin", "628444@s.whatsapp.net")
	if err != nil || row == nil {
		t.Fatalf("permanent unlock state = %#v err=%v", row, err)
	}
	if asBool(row["permanent"]) || asInt(row["strike_count"]) != 0 {
		t.Fatalf("permanent unlock left state = %#v", row)
	}
}
