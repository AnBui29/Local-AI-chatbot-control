package store

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
)

func newIntakeBot(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "intake.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-intake', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	return db
}

func intakeParams(messageID, platformMessageID string) IngestInboundParams {
	job := &queue.Job{JobID: "j1", MessageID: messageID, ConversationID: "c1",
		BotID: "b1", ContactID: "contact-1", Queue: queue.AIReply}
	return IngestInboundParams{
		Platform: "whatsapp", InstanceID: "wa-intake", ContactID: "contact-1",
		ContactName: "Khách", Body: "xin chào", ContentType: "text",
		PlatformMessageID: platformMessageID, ConversationID: "c1",
		MessageID: messageID, JobPayload: job, JobDedupeKey: "inbound:" + messageID,
	}
}

func TestIngestInboundResolvesQuotedPlatformMessage(t *testing.T) {
	db := newIntakeBot(t)
	// Legacy builds stored numeric platform ids with a ".0" suffix; the raw
	// Zalo quote id must still resolve to that row.
	target, err := db.IngestInboundAtomic(intakeParams("m-target", "12345.0"))
	if err != nil || target.Status != "stored" {
		t.Fatalf("target ingest = %#v/%v", target, err)
	}
	params := intakeParams("m-quote", "wa-quote")
	params.QuotedPlatformMessageID = "12345"
	result, err := db.IngestInboundAtomic(params)
	if err != nil || result.Status != "stored" {
		t.Fatalf("quote ingest = %#v/%v", result, err)
	}
	if got := jsonx.AsString(result.Message["quoted_message_id"]); got != "m-target" {
		t.Fatalf("quoted_message_id = %q, want m-target", got)
	}
}

func TestIngestInboundStoresDeferredMediaSource(t *testing.T) {
	db := newIntakeBot(t)
	params := intakeParams("m-media", "wa-media-1")
	params.MediaStatus = "pending"
	params.MediaSource = "whatsapp:wa-media-1|contact-1"
	params.JobTopic = "media.ingest"
	params.JobDedupeKey = "media:m-media"
	params.JobPayload = map[string]any{"message_id": "m-media"}
	result, err := db.IngestInboundAtomic(params)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if result.Status != "stored" {
		t.Fatalf("status = %q", result.Status)
	}
	row, err := db.GetMessageRaw("m-media")
	if err != nil || row == nil {
		t.Fatalf("message = %#v/%v", row, err)
	}
	if got := asString(row["media_status"]); got != "pending" {
		t.Fatalf("media_status = %q", got)
	}
	if got := asString(row["media_source"]); got != params.MediaSource {
		t.Fatalf("media_source = %q", got)
	}
	var topic string
	if err := db.QueryRow("SELECT topic FROM outbox WHERE dedupe_key = 'media:m-media'").Scan(&topic); err != nil {
		t.Fatal(err)
	}
	if topic != "media.ingest" {
		t.Fatalf("outbox topic = %q", topic)
	}
}

func TestIngestInboundIsAtomicAndDeduplicated(t *testing.T) {
	db := newIntakeBot(t)
	first, err := db.IngestInboundAtomic(intakeParams("m1", "wa-msg-1"))
	if err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	if first.Status != "stored" || !first.ConversationCreated || first.Message["id"] != "m1" {
		t.Fatalf("first result = %#v", first)
	}
	if got := countRows(t, db, "messages"); got != 1 {
		t.Fatalf("messages = %d", got)
	}
	if got := countRows(t, db, "outbox"); got != 1 {
		t.Fatalf("outbox = %d", got)
	}
	var generation int
	if err := db.QueryRow("SELECT ai_generation FROM conversations WHERE id = 'c1'").Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != 1 {
		t.Fatalf("ai_generation = %d", generation)
	}

	second, err := db.IngestInboundAtomic(intakeParams("m2", "wa-msg-1"))
	if err != nil {
		t.Fatalf("duplicate ingest: %v", err)
	}
	if second.Status != "duplicate" || second.Message["id"] != "m1" {
		t.Fatalf("duplicate result = %#v", second)
	}
	if got := countRows(t, db, "messages"); got != 1 {
		t.Fatalf("duplicate added a message: %d", got)
	}
	if got := countRows(t, db, "outbox"); got != 1 {
		t.Fatalf("duplicate added outbox: %d", got)
	}
	if err := db.QueryRow("SELECT ai_generation FROM conversations WHERE id = 'c1'").Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != 1 {
		t.Fatalf("duplicate bumped ai_generation to %d", generation)
	}
}

func TestIngestInboundRejectsDisabledBot(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.Exec("UPDATE bots SET enabled = 0 WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	result, err := db.IngestInboundAtomic(intakeParams("m-off", "wa-off"))
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if result.Status != "bot_disabled" {
		t.Fatalf("status = %q, want bot_disabled", result.Status)
	}
	if got := countRows(t, db, "messages"); got != 0 {
		t.Fatalf("messages = %d, want 0", got)
	}
	if got := countRows(t, db, "conversations"); got != 0 {
		t.Fatalf("conversations = %d, want 0", got)
	}
	if got := countRows(t, db, "outbox"); got != 0 {
		t.Fatalf("outbox = %d, want 0", got)
	}
}

func TestIngestInboundRollsBackOnJobFailure(t *testing.T) {
	db := newIntakeBot(t)
	params := intakeParams("m-rollback", "wa-rollback")
	params.JobPayload = func() {} // json.Marshal cannot encode a func
	if _, err := db.IngestInboundAtomic(params); err == nil {
		t.Fatal("expected marshal failure")
	}
	if got := countRows(t, db, "messages"); got != 0 {
		t.Fatalf("message survived failed transaction: %d", got)
	}
	if got := countRows(t, db, "conversations"); got != 0 {
		t.Fatalf("conversation survived failed transaction: %d", got)
	}
	if got := countRows(t, db, "outbox"); got != 0 {
		t.Fatalf("outbox survived failed transaction: %d", got)
	}
}

func TestIngestWithoutPlatformIDKeepsEveryMessage(t *testing.T) {
	db := newIntakeBot(t)
	for _, id := range []string{"m-a", "m-b"} {
		result, err := db.IngestInboundAtomic(intakeParams(id, ""))
		if err != nil || result.Status != "stored" {
			t.Fatalf("ingest %s = %#v/%v", id, result, err)
		}
	}
	if got := countRows(t, db, "messages"); got != 2 {
		t.Fatalf("messages = %d", got)
	}
	if got := countRows(t, db, "outbox"); got != 2 {
		t.Fatalf("outbox keys collided: %d", got)
	}
}

func countRows(t *testing.T, db *DB, table string) int {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
