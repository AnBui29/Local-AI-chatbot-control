package store

import (
	"path/filepath"
	"testing"
)

func TestMergeConversationInsightDataPreservesOtherWriters(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "insight.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'running', 'connected', 'inst-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state, insight_json) " +
		"VALUES ('c1', 'b1', 'ct1', 'whatsapp', 'open', '{\"summary\":\"cũ\",\"score\":1}')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}

	if _, err := db.MergeConversationInsightData("c1", map[string]any{
		"generated_at": "2026-10-20T10:00:00+00:00", "summary": "mới",
	}); err != nil {
		t.Fatalf("first merge: %v", err)
	}
	got, err := db.GetConversationInsight("c1")
	if err != nil {
		t.Fatalf("GetConversationInsight: %v", err)
	}
	if got["summary"] != "mới" || got["score"] != float64(1) && got["score"] != 1 {
		t.Fatalf("merged insight = %#v, want summary updated and score preserved", got)
	}

	// A stale result (older generated_at) must not overwrite the newer one.
	if _, err := db.MergeConversationInsightData("c1", map[string]any{
		"generated_at": "2026-10-19T10:00:00+00:00", "summary": "cũ hơn",
	}); err != nil {
		t.Fatalf("stale merge: %v", err)
	}
	got, _ = db.GetConversationInsight("c1")
	if got["summary"] != "mới" {
		t.Fatalf("stale merge overwrote insight: %#v", got)
	}
	if got["score"] == nil {
		t.Fatalf("patch dropped score written by another writer: %#v", got)
	}
}

func TestListConversationsLastMessageUsesNewestByCreatedAt(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'inst-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state, last_message_at) "+
		"VALUES ('c1', 'b1', 'ct1', 'whatsapp', 'open', ?)", "2026-10-20T10:00:01+00:00"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}

	older := "xin chào"
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m1", ConversationID: "c1", Direction: "inbound", Source: "contact",
		ContentType: "text", Body: &older, Now: "2026-10-20T10:00:00+00:00",
	}); err != nil {
		t.Fatalf("insert m1: %v", err)
	}
	reply := "chào bạn"
	sent := "sent"
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m2", ConversationID: "c1", Direction: "outbound", Source: "bot",
		ContentType: "text", Body: &reply, SendStatus: &sent, Now: "2026-10-20T10:00:01+00:00",
	}); err != nil {
		t.Fatalf("insert m2: %v", err)
	}
	// A backfilled older message inserted later (higher rowid) must not win.
	backfill := "tin cũ được đồng bộ sau"
	if _, err := db.InsertMessage(InsertMessageParams{
		MessageID: "m3", ConversationID: "c1", Direction: "inbound", Source: "contact",
		ContentType: "text", Body: &backfill, Now: "2026-10-20T09:59:59+00:00",
	}); err != nil {
		t.Fatalf("insert m3: %v", err)
	}

	rows, err := db.ListConversations(ConversationFilter{BotID: "b1", Limit: 10})
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if got := nullString(row, "last_body"); got != "chào bạn" {
		t.Fatalf("last_body = %q, want %q", got, "chào bạn")
	}
	if got := nullString(row, "last_direction"); got != "outbound" {
		t.Fatalf("last_direction = %q, want outbound", got)
	}
	if got := nullString(row, "last_send_status"); got != "sent" {
		t.Fatalf("last_send_status = %q, want sent", got)
	}
}

func TestInboundBumpsGenerationAndCoalesceDeadline(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "generation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'zalo', 'zca-js', 1, 'running', 'connected', 'z1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform) VALUES ('c1', 'b1', 'group:1', 'zalo')"); err != nil {
		t.Fatal(err)
	}
	if generation, _ := db.ConversationAIGeneration("c1"); generation != 0 {
		t.Fatalf("initial generation = %d", generation)
	}
	for want := 1; want <= 2; want++ {
		if err := db.MarkConversationInbound("c1", "zalo", "group", now); err != nil {
			t.Fatal(err)
		}
		if generation, _ := db.ConversationAIGeneration("c1"); generation != want {
			t.Fatalf("generation = %d, want %d", generation, want)
		}
	}
	owned, err := db.SetCoalesceDeadlineIfEmpty("c1", "2026-10-20T13:00:00Z")
	if err != nil || !owned {
		t.Fatalf("deadline claim = %v/%v", owned, err)
	}
	if owned, _ := db.SetCoalesceDeadlineIfEmpty("c1", "2026-10-20T13:00:01Z"); owned {
		t.Fatal("second deadline claim succeeded")
	}
	if err := db.ClearCoalesceDeadline("c1"); err != nil {
		t.Fatal(err)
	}
	if owned, _ := db.SetCoalesceDeadlineIfEmpty("c1", "2026-10-20T13:00:02Z"); !owned {
		t.Fatal("deadline was not released")
	}
}
