package store

import (
	"path/filepath"
	"testing"
)

func newStoreTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestListBotSummaries checks the single-query aggregate that replaced the N+1
// botSummary loop on GET /api/bots.
func TestListBotSummaries(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'running', 'connected', 'bot-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b2', 'Bot 2', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'bot-2', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	for _, conversation := range []struct {
		id     string
		bot    string
		unread int
	}{{"c1", "b1", 3}, {"c2", "b1", 2}} {
		if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, unread_count, state) "+
			"VALUES (?, ?, ?, 'whatsapp', ?, 'needs_reply')",
			conversation.id, conversation.bot, "contact-"+conversation.id, conversation.unread); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}
	body := "xin chào"
	pending := "pending"
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m1", ConversationID: "c1", Direction: "inbound", Source: "contact",
		ContentType: "text", Body: &body, Now: now,
	}); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m2", ConversationID: "c1", Direction: "outbound", Source: "bot",
		ContentType: "text", Body: &body, SendStatus: &pending, Now: now,
	}); err != nil {
		t.Fatalf("insert outbound: %v", err)
	}

	rows, err := db.ListBotSummaries()
	if err != nil {
		t.Fatalf("ListBotSummaries: %v", err)
	}
	first, ok := rows["b1"]
	if !ok {
		t.Fatalf("missing b1 in %#v", rows)
	}
	if first.Conversations != 2 || first.Unread != 5 || first.Pending != 1 {
		t.Fatalf("b1 summary = %+v, want conversations=2 unread=5 pending=1", first)
	}
	if first.LastInboundAt == "" {
		t.Fatalf("b1 last_inbound_at empty, want the inbound timestamp")
	}
	if _, ok := rows["b2"]; ok {
		t.Fatal("b2 has no conversations and must not appear in the aggregate")
	}
}

// TestListBotsHidesDeletedBots guards the soft-delete contract: DELETE /api/bots
// sets deleted_at and the bot must disappear from every listing while history
// (conversations/messages) stays intact.
func TestListBotsHidesDeletedBots(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	for _, id := range []string{"keep", "gone"} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
			"VALUES (?, ?, 'whatsapp', 'gowa', 1, 'running', 'connected', ?, 'auth', ?, ?)", id, id, "inst-"+id, now, now); err != nil {
			t.Fatalf("insert bot: %v", err)
		}
	}
	if _, err := db.Exec("UPDATE bots SET deleted_at = ? WHERE id = 'gone'", now); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	bots, err := db.ListBots(BotFilter{})
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	if len(bots) != 1 || asString(bots[0]["id"]) != "keep" {
		t.Fatalf("ListBots = %#v, want only keep", bots)
	}
}

// TestBotRowsExposeAssignedProxy guards the bot list/detail contract: the
// proxy joined onto a bot must survive MapBot, otherwise the UI shows
// "Chưa gán proxy" for a bot that already runs through one.
func TestBotRowsExposeAssignedProxy(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u1', 'owner-one', 'owner-one', 'x', 'user', 'active', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec("INSERT INTO proxies (id, owner_id, label, status, country_code, created_at, updated_at) "+
		"VALUES ('px1', 'u1', 'Proxy 1', 'verified', 'VN', ?, ?)", now, now); err != nil {
		t.Fatalf("insert proxy: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, proxy_id, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'messenger', 'messenger', 0, 'stopped', 'connected', 'inst-1', 'auth', 'u1', 'px1', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}

	bots, err := db.ListBots(BotFilter{})
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	if len(bots) != 1 {
		t.Fatalf("ListBots returned %d bots, want 1", len(bots))
	}
	checkProxyFields(t, "ListBots", bots[0])

	bot, err := db.GetBot("b1")
	if err != nil || bot == nil {
		t.Fatalf("GetBot: %v, %v", bot, err)
	}
	checkProxyFields(t, "GetBot", bot)
}

func checkProxyFields(t *testing.T, source string, bot Row) {
	t.Helper()
	if got := asString(bot["proxy_id"]); got != "px1" {
		t.Fatalf("%s proxy_id = %q, want px1", source, got)
	}
	if got := asString(bot["proxy_label"]); got != "Proxy 1" {
		t.Fatalf("%s proxy_label = %q, want Proxy 1", source, got)
	}
	if got := asString(bot["proxy_status"]); got != "verified" {
		t.Fatalf("%s proxy_status = %q, want verified", source, got)
	}
	if got := asString(bot["proxy_country"]); got != "VN" {
		t.Fatalf("%s proxy_country = %q, want VN", source, got)
	}
}

// TestDeleteBotChatDataPurgesConversations keeps the bot row (soft delete) but
// removes every conversation-scoped row when the operator chooses "delete data".
func TestDeleteBotChatDataPurgesConversations(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'running', 'connected', 'inst-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c1', 'b1', 'ct1', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	body := "xin chào"
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m1", ConversationID: "c1", Direction: "inbound", Source: "contact",
		ContentType: "text", Body: &body, Now: now,
	}); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversation_summary (conversation_id, summary, updated_at) VALUES ('c1', 'tóm tắt', ?)", now); err != nil {
		t.Fatalf("insert summary: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversation_labels (id, conversation_id, label, source, created_at, updated_at) "+
		"VALUES ('lb1', 'c1', 'vip', 'ai', ?, ?)", now, now); err != nil {
		t.Fatalf("insert label: %v", err)
	}

	if err := db.DeleteBotChatData("b1"); err != nil {
		t.Fatalf("DeleteBotChatData: %v", err)
	}
	for _, table := range []string{"conversations", "messages", "conversation_summary", "conversation_labels"} {
		count, err := db.Count("SELECT COUNT(*) AS c FROM " + table)
		if err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s still has %d rows after purge", table, count)
		}
	}
	if bot, err := db.GetBot("b1"); err != nil || bot == nil {
		t.Fatalf("bot row must stay for audit/soft delete: %v, %v", bot, err)
	}
}
