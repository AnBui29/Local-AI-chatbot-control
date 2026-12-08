package aiworker

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// fakeAI is a scripted AI service.
type fakeAI struct {
	result *ai.ReplyResult
	err    error
	calls  int

	summaryResult map[string]any
	summaryErr    error
	summaryCalls  int
	summaryDone   chan struct{}

	suggestionResult map[string]any
	suggestionErr    error
	suggestionCalls  int
}

func (f *fakeAI) GenerateReply(ctx context.Context, botID, conversationID, messageID string) (*ai.ReplyResult, error) {
	f.calls++
	return f.result, f.err
}

func (f *fakeAI) Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error) {
	f.summaryCalls++
	if f.summaryDone != nil {
		defer func() { f.summaryDone <- struct{}{} }()
	}
	return f.summaryResult, f.summaryErr
}

func (f *fakeAI) SuggestReplies(ctx context.Context, botID, conversationID string, count int) (map[string]any, error) {
	f.suggestionCalls++
	return f.suggestionResult, f.suggestionErr
}

type secretAI struct {
	fakeAI
	got map[string]string
}

func (f *secretAI) GenerateReplyWithSecrets(ctx context.Context, botID, conversationID, messageID string,
	pluginSecrets map[string]string) (*ai.ReplyResult, error) {
	f.calls++
	f.got = pluginSecrets
	return f.result, f.err
}

func TestGenerateReplyPassesDPAPIPluginSecret(t *testing.T) {
	root := t.TempDir()
	secretStore := secrets.New(root)
	if err := secretStore.SetPluginSecret("b_01", "web_search", "api_key", "dpapi-secret"); err != nil {
		t.Fatal(err)
	}
	client := &secretAI{fakeAI: fakeAI{result: okReply("xin chào")}}
	worker := &Worker{AI: client, Features: features.New("../../.."), Secrets: secretStore}
	result, err := worker.generateReply(context.Background(), "b_01", "c1", "m1")
	if err != nil || result == nil || !result.OK {
		t.Fatalf("generateReply = %#v/%v", result, err)
	}
	if got := client.got["web_search.api_key"]; got != "dpapi-secret" {
		t.Fatalf("plugin secret = %q", got)
	}
}

func okReply(bodies ...string) *ai.ReplyResult {
	replies := make([]any, 0, len(bodies))
	for _, body := range bodies {
		replies = append(replies, map[string]any{"body": body, "content_type": "text"})
	}
	return &ai.ReplyResult{
		OK:        true,
		Provider:  "p_api1",
		LatencyMS: 1200,
		Result: map[string]any{
			"replies":  replies,
			"state":    "replied",
			"language": "vi",
			"provider": "p_api1",
		},
	}
}

type fixture struct {
	db  *store.DB
	job *queue.Job
}

var nowStamp = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")

// newFixture creates a bot, a conversation and one inbound message ready for an
// ai:reply job.
func newFixture(t *testing.T, activity, login string) fixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aiworker.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	statements := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, ai_enabled, " +
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) " +
			"VALUES ('b_01', 'Bot', 'whatsapp', 'gowa', 1, ?, ?, 1, 'whatsapp-01', 'auth', 5110, '[1,2,3,4]', ?, ?)",
			[]any{activity, login, nowStamp, nowStamp}},
		{"INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
			"VALUES ('c_01', 'b_01', 'contact-1', 'Khách', 'zalo', 'processing')", nil},
		{"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) " +
			"VALUES ('m_in_1', 'c_01', 'inbound', 'contact', 'text', 'Xin chào', 1, ?)", []any{nowStamp}},
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement.sql, statement.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	job := &queue.Job{
		JobID: "j_1", MessageID: "m_in_1", ConversationID: "c_01",
		BotID: "b_01", ContactID: "contact-1", Queue: queue.AIReply,
	}
	return fixture{db: db, job: job}
}

func newWorker(db *store.DB, client ReplyClient) *Worker {
	jobs := queue.New(nil)
	worker := New(db, nil, jobs, client, nil)
	return worker
}

func TestProcessPersistsReplyAndEnqueuesSend(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &fakeAI{result: okReply("Dạ em chào anh/chị.", "Em tư vấn thêm ạ.")}
	worker := newWorker(f.db, client)

	worker.process(f.job)

	if client.calls != 1 {
		t.Fatalf("AI called %d times", client.calls)
	}
	rows, err := f.db.Query("SELECT * FROM messages WHERE direction = 'outbound' ORDER BY created_at")
	if err != nil {
		t.Fatalf("query messages: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 outbound messages, got %d", len(rows))
	}
	for index, row := range rows {
		if got := row["send_status"]; got != "pending" {
			t.Fatalf("send_status = %v, want pending", got)
		}
		if got := row["source"]; got != "bot" {
			t.Fatalf("source = %v, want bot", got)
		}
		// Only the first part is linked to the inbound message: the schema
		// allows one automatic reply per inbound message.
		if index == 0 {
			if got := row["reply_to_message_id"]; got != "m_in_1" {
				t.Fatalf("reply_to_message_id = %v", got)
			}
			if got := row["provider_used"]; got != "p_api1" {
				t.Fatalf("provider_used = %v", got)
			}
		} else if got := row["reply_to_message_id"]; got != nil {
			t.Fatalf("follow-up part must not carry reply_to_message_id, got %v", got)
		}
	}
	if depth := worker.Queue.Depth(queue.OutboundSend); depth != 2 {
		t.Fatalf("outbound queue depth = %d, want 2", depth)
	}
	var planID, planHash, configRevision string
	if err := f.db.QueryRow("SELECT plan_id, plan_hash, config_revision FROM reply_plans WHERE conversation_id = 'c_01'").Scan(&planID, &planHash, &configRevision); err != nil {
		t.Fatalf("reply plan: %v", err)
	}
	if planID == "" || planHash == "" || configRevision != "0" {
		t.Fatalf("plan = %q/%q/%q", planID, planHash, configRevision)
	}
	var actions int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM outbound_actions WHERE conversation_id = 'c_01' AND status = 'prepared'").Scan(&actions); err != nil || actions != 2 {
		t.Fatalf("prepared actions = %d/%v", actions, err)
	}
	conversation, err := f.db.GetConversation("c_01")
	if err != nil || conversation == nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got := conversation["state"]; got != "replied" {
		t.Fatalf("state = %v, want replied", got)
	}
	language, _ := f.db.Query("SELECT * FROM conversation_language WHERE conversation_id = 'c_01'")
	if len(language) != 1 || language[0]["language"] != "vi" {
		t.Fatalf("language row = %#v, want vi", language)
	}
}

func TestReplyChargeIncludesAlwaysOnInjectionGuardWithoutSuite(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
		"VALUES ('u_1', 'owner', 'Owner', 'x', 'user', 'active', ?, ?)", nowStamp, nowStamp); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := f.db.Exec("UPDATE bots SET owner_id = 'u_1', plugins_json = '{\"message_coalesce\":{\"enabled\":false}}' WHERE id = 'b_01'"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := f.db.GrantTokens("u_1", 10, "test", "", "", "", ""); err != nil {
		t.Fatalf("GrantTokens: %v", err)
	}
	client := &fakeAI{result: okReply("Dạ em chào anh/chị.")}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	var delta float64
	if err := f.db.QueryRow("SELECT delta FROM token_ledger WHERE user_id = 'u_1' AND reason = 'ai_reply'").Scan(&delta); err != nil {
		t.Fatalf("token ledger: %v", err)
	}
	// Base reply 1.4 + always-on injection_guard 0.7. The owner is on the free
	// plan (no AI suite), so the old suite-only branch skipped the 0.7.
	if math.Abs(delta+2.1) > 0.001 {
		t.Fatalf("ai_reply delta = %v, want -2.1", delta)
	}
}

func TestProcessEmptyRepliesKeepsConversationQuiet(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &fakeAI{result: &ai.ReplyResult{OK: true, Result: map[string]any{
		"replies": []any{},
		"state":   "needs_reply",
	}}}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	rows, _ := f.db.Query("SELECT * FROM messages WHERE direction = 'outbound'")
	if len(rows) != 0 {
		t.Fatalf("no reply expected, got %d outbound messages", len(rows))
	}
	if depth := worker.Queue.Depth(queue.OutboundSend); depth != 0 {
		t.Fatalf("outbound queue depth = %d", depth)
	}
	conversation, _ := f.db.GetConversation("c_01")
	if got := conversation["state"]; got != "needs_reply" {
		t.Fatalf("state = %v, want needs_reply", got)
	}
}

func TestProcessRecordsAIErrorWithoutFailingInbound(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &fakeAI{result: &ai.ReplyResult{
		OK: false, ErrorCode: "ALL_PROVIDERS_FAILED",
		Message: "Không gọi được nhà cung cấp AI.", Retryable: true,
	}}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	message, err := f.db.GetMessageRaw("m_in_1")
	if err != nil || message == nil {
		t.Fatalf("GetMessageRaw: %v", err)
	}
	if got := message["send_status"]; got == "failed" {
		t.Fatalf("inbound send_status = failed; inbound messages must never look like a failed outbound send")
	}
	if got := message["send_error_code"]; got != "ALL_PROVIDERS_FAILED" {
		t.Fatalf("send_error_code = %v", got)
	}
	if depth := worker.Queue.Depth(queue.OutboundSend); depth != 0 {
		t.Fatalf("outbound queue depth = %d", depth)
	}
}

func TestProcessMarksMessageFailedWhenServiceUnreachable(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &fakeAI{err: &ai.Error{Status: 503, Code: "AI_UNAVAILABLE", Retryable: true}}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	message, _ := f.db.GetMessageRaw("m_in_1")
	if got := message["send_error_code"]; got != "AI_UNAVAILABLE" {
		t.Fatalf("send_error_code = %v, want AI_UNAVAILABLE", got)
	}
}

func TestProcessSkipsWhenBotIsOffline(t *testing.T) {
	f := newFixture(t, "running", "logged_out")
	if err := f.db.OutboxEnqueue("ai.reply", "ai:"+f.job.MessageID,
		map[string]any{"message_id": f.job.MessageID}, time.Time{}); err != nil {
		t.Fatalf("enqueue outbox: %v", err)
	}
	client := &fakeAI{result: okReply("không được gửi")}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("AI must not be called while the bot is offline")
	}
	conversation, _ := f.db.GetConversation("c_01")
	if got := conversation["state"]; got != "needs_reply" {
		t.Fatalf("state = %v, want needs_reply", got)
	}
	events, _ := f.db.Query("SELECT * FROM events WHERE type = 'ai.job_skipped'")
	if len(events) != 1 {
		t.Fatalf("expected one ai.job_skipped event, got %d", len(events))
	}
	// The durable hint must be acknowledged: redelivery belongs to the queue
	// retry and RequeueBacklog, otherwise the lease expires and the row replays
	// every minute while the bot is offline.
	rows, err := f.db.Query("SELECT state FROM outbox WHERE dedupe_key = ?", "ai:"+f.job.MessageID)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	if len(rows) != 1 || rows[0]["state"] != "done" {
		t.Fatalf("outbox row = %v, want a single done row", rows)
	}
}

func TestProcessSkipsWhenOperatorRepliedFirst(t *testing.T) {
	f := newFixture(t, "running", "connected")
	later := time.Now().UTC().Add(5 * time.Second).Format("2006-01-02T15:04:05.000000Z")
	if _, err := f.db.Exec(
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) "+
			"VALUES ('m_out_op', 'c_01', 'outbound', 'operator', 'text', 'Em trả lời', 1, ?)", later); err != nil {
		t.Fatalf("seed operator message: %v", err)
	}
	client := &fakeAI{result: okReply("không được gửi")}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("AI must not answer after an operator took over")
	}
	events, _ := f.db.Query("SELECT * FROM events WHERE type = 'ai.yielded_to_operator'")
	if len(events) != 1 {
		t.Fatalf("expected one ai.yielded_to_operator event, got %d", len(events))
	}
}

func TestProcessDoesNotReplyTwice(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec(
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at, reply_to_message_id) "+
			"VALUES ('m_out_1', 'c_01', 'outbound', 'bot', 'text', 'Đã trả lời', 1, ?, 'm_in_1')", nowStamp); err != nil {
		t.Fatalf("seed reply: %v", err)
	}
	client := &fakeAI{result: okReply("trùng")}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("AI must not run when a reply already exists")
	}
}

func TestProcessDrainsInboundQueueWithoutAnswering(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &fakeAI{result: okReply("phải bị bỏ qua")}
	worker := newWorker(f.db, client)
	job := *f.job
	job.Queue = queue.InboundZalo
	worker.process(&job)

	if client.calls != 0 {
		t.Fatalf("inbound jobs must not call the AI service")
	}
	rows, _ := f.db.Query("SELECT * FROM messages WHERE direction = 'outbound'")
	if len(rows) != 0 {
		t.Fatalf("inbound drain must not persist a reply, got %d", len(rows))
	}
}

func TestUnansweredHasImageRequiresStoredAttachment(t *testing.T) {
	cases := []struct {
		name string
		rows []store.Row
		want bool
	}{
		{"text", []store.Row{{"content_type": "text", "body": "hi"}}, false},
		{"failed image has no ref", []store.Row{{"content_type": "image", "media_status": "failed"}}, false},
		{"stored image", []store.Row{{"content_type": "image/jpeg", "media_ref": "chat_media/x.jpg"}}, true},
		{"stored gif", []store.Row{{"content_type": "image/gif", "media_ref": "chat_media/x.gif"}}, true},
		{"sticker", []store.Row{{"content_type": "sticker", "media_ref": "chat_media/x.webp"}}, true},
	}
	for _, testCase := range cases {
		if got := unansweredHasImage(testCase.rows); got != testCase.want {
			t.Fatalf("%s: unansweredHasImage = %v, want %v", testCase.name, got, testCase.want)
		}
	}
}

func TestReplyBodiesParsing(t *testing.T) {
	parts := replyBodies(map[string]any{
		"replies": []any{
			map[string]any{"body": "  một  "},
			map[string]any{"body": ""},
			"hai",
			42,
		},
	})
	if len(parts) != 2 || parts[0].Body != "một" || parts[1].Body != "hai" {
		t.Fatalf("unexpected parts: %#v", parts)
	}
	if parts[0].ContentType != "text" {
		t.Fatalf("default content type = %q", parts[0].ContentType)
	}
}

func TestNextJobReturnsNilWhenQueuesAreEmpty(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	worker := New(db, nil, queue.New(nil), &fakeAI{}, nil)
	worker.Timeout = time.Millisecond
	done := make(chan *queue.Job, 1)
	go func() { done <- worker.nextJob() }()
	select {
	case job := <-done:
		if job != nil {
			t.Fatalf("expected no job, got %#v", job)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nextJob did not return")
	}
}

var _ = errors.New

// enablePlugins stores the plugin map the worker resolves through Features.
func enablePlugins(t *testing.T, db *store.DB, plugins string) {
	t.Helper()
	if _, err := db.Exec("UPDATE bots SET plugins_json = ? WHERE id = 'b_01'", plugins); err != nil {
		t.Fatalf("enable plugins: %v", err)
	}
}

// TestShouldYieldToNewer covers the message_coalesce decision: the worker only
// skips its own AI call when a *different* unanswered inbound is the newest
// one, because that newer job is the one that must answer.
func TestShouldYieldToNewer(t *testing.T) {
	cases := []struct {
		name       string
		job        string
		newest     string
		shouldSkip bool
	}{
		{"no unanswered inbound", "m_1", "", false},
		{"same message", "m_1", "m_1", false},
		{"newer message", "m_1", "m_2", true},
	}
	for _, testCase := range cases {
		if got := shouldYieldToNewer(testCase.job, testCase.newest); got != testCase.shouldSkip {
			t.Fatalf("%s: shouldYieldToNewer(%q, %q) = %v, want %v",
				testCase.name, testCase.job, testCase.newest, got, testCase.shouldSkip)
		}
	}
}

func TestRequeueBacklogIncludesBlockedCustomerCareTurn(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec("UPDATE conversations SET state = 'needs_reply', ai_blocked = 1 WHERE id = 'c_01'"); err != nil {
		t.Fatal(err)
	}
	worker := newWorker(f.db, &fakeAI{})
	worker.RequeueBacklog("b_01")
	if depth := worker.Queue.Depth(queue.AIReply); depth != 1 {
		t.Fatalf("blocked backlog queue depth = %d, want 1", depth)
	}
	job := worker.Queue.Get(queue.AIReply, time.Second)
	if job == nil || job.MessageID != "m_in_1" {
		t.Fatalf("blocked backlog job = %#v", job)
	}
}

func TestBlockedChatStillGeneratesCustomerCareSuggestions(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec("UPDATE bots SET ai_suite_enabled = 1 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":false},"reply_suggestions":{"enabled":true}}`)
	if _, err := f.db.Exec("UPDATE conversations SET ai_blocked = 1 WHERE id = 'c_01'"); err != nil {
		t.Fatal(err)
	}
	client := &fakeAI{
		result: okReply("không được tự động gửi"),
		suggestionResult: map[string]any{
			"enabled": true, "provider": "p_api1",
			"suggestions": []string{"Dạ em chào anh", "Anh cần hỗ trợ gì ạ", "Em kiểm tra giúp anh nhé"},
		},
	}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("blocked chat called GenerateReply %d times", client.calls)
	}
	if client.suggestionCalls != 1 {
		t.Fatalf("suggestion calls = %d, want 1", client.suggestionCalls)
	}
	var outbound int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&outbound); err != nil {
		t.Fatal(err)
	}
	if outbound != 0 {
		t.Fatalf("blocked chat wrote %d outbound messages", outbound)
	}
	suggestions, err := f.db.GetReplySuggestions("c_01")
	if err != nil || suggestions == nil {
		t.Fatalf("suggestions = %#v/%v", suggestions, err)
	}
	conversation, _ := f.db.GetConversation("c_01")
	if got := conversation["state"]; got != "needs_reply" {
		t.Fatalf("state = %v, want needs_reply", got)
	}
}

func TestGuardBlockedChatSkipsCustomerReply(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec("UPDATE bots SET ai_suite_enabled = 1 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":false},"reply_suggestions":{"enabled":true}}`)
	var contactID string
	if err := f.db.QueryRow("SELECT contact_id FROM conversations WHERE id = 'c_01'").Scan(&contactID); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if _, err := f.db.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES ('b_01', ?, 'profanity_filter', 0, ?, ?, '9999-12-31T23:59:59+00:00', 'chửi 2 lần')",
		contactID, now, now); err != nil {
		t.Fatal(err)
	}
	client := &fakeAI{
		result: okReply("không được tự động gửi"),
		suggestionResult: map[string]any{
			"enabled": true, "provider": "p_api1",
			"suggestions": []string{"Dạ em chào anh", "Anh cần hỗ trợ gì ạ", "Em kiểm tra giúp anh nhé"},
		},
	}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("guard-blocked chat called GenerateReply %d times", client.calls)
	}
	var outbound int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&outbound); err != nil {
		t.Fatal(err)
	}
	if outbound != 0 {
		t.Fatalf("guard-blocked chat wrote %d outbound messages", outbound)
	}
}

func TestCoalesceSkipsWhenNewerInboundExists(t *testing.T) {
	f := newFixture(t, "running", "connected")
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":true,"config":{"window_seconds":1}}}`)
	if _, err := f.db.Exec(
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) "+
			"VALUES ('m_in_2', 'c_01', 'inbound', 'contact', 'text', 'Còn tour nào khác không', 1, ?)",
		time.Now().UTC().Add(time.Second).Format("2006-01-02T15:04:05.000000Z")); err != nil {
		t.Fatalf("seed newer inbound: %v", err)
	}
	client := &fakeAI{result: okReply("phải bị bỏ qua")}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("AI must not answer an outdated message, calls = %d", client.calls)
	}
	if depth := worker.Queue.Depth(queue.OutboundSend); depth != 0 {
		t.Fatalf("outbound queue depth = %d, want 0", depth)
	}
	conversation, _ := f.db.GetConversation("c_01")
	if got := conversation["state"]; got != "needs_reply" {
		t.Fatalf("state = %v, want needs_reply", got)
	}
}

// TestBotSemaphoresCapsAndReleases proves ai_concurrency neither over-admits
// nor deadlocks, and that a release is safe to call twice.
func TestBotSemaphoresCapsAndReleases(t *testing.T) {
	var sem botSemaphores
	release, ok := sem.acquire(context.Background(), nil, "b_01", 1)
	if !ok {
		t.Fatal("first slot not acquired")
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, ok := sem.acquire(waitCtx, nil, "b_01", 1); ok {
		t.Fatal("second slot acquired while the first is held")
	}
	release()
	release() // idempotent: the slot cannot be released twice

	release2, ok := sem.acquire(context.Background(), nil, "b_01", 1)
	if !ok {
		t.Fatal("slot was not released")
	}
	release2()

	// A non-positive limit is clamped to the hard ceiling (fail-safe), so it
	// must still hand out an immediate slot, never an unlimited no-op.
	noop, ok := sem.acquire(context.Background(), nil, "b_01", 0)
	if !ok {
		t.Fatal("clamped acquire failed")
	}
	noop()
}

func TestSendImagePersistsProductImagesWithoutReplyTo(t *testing.T) {
	f := newFixture(t, "running", "connected")
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":false},"send_image":{"enabled":true,"config":{"max_images":2,"delay_seconds":0}}}`)
	if _, err := f.db.CreateBotProduct("b_01", store.ProductParams{
		Name: "Tour Hạ Long", Code: "HL", Kind: "tour",
		Images: []any{
			map[string]any{"media_ref": "chat_media/hl-1.webp", "media_preview_ref": "chat_media/hl-1-thumb.webp"},
			map[string]any{"media_ref": "chat_media/hl-2.webp"},
			map[string]any{"media_ref": "chat_media/hl-3.webp"},
		},
	}); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	client := &fakeAI{result: okReply("Dạ em gửi anh/chị ảnh Tour Hạ Long ạ.")}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	rows, err := f.db.Query("SELECT * FROM messages WHERE direction = 'outbound' ORDER BY rowid")
	if err != nil {
		t.Fatalf("query outbound: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("outbound messages = %d, want 1 text + 2 images", len(rows))
	}
	if got := rows[0]["content_type"]; got != "text" {
		t.Fatalf("first part content_type = %v, want text", got)
	}
	if got := rows[0]["reply_to_message_id"]; got != "m_in_1" {
		t.Fatalf("text reply_to_message_id = %v, want m_in_1", got)
	}
	for index, expected := range []string{"chat_media/hl-1.webp", "chat_media/hl-2.webp"} {
		row := rows[index+1]
		if got := row["content_type"]; got != "image" {
			t.Fatalf("image %d content_type = %v, want image", index, got)
		}
		if got := row["media_ref"]; got != expected {
			t.Fatalf("image %d media_ref = %v, want %s", index, got, expected)
		}
		if got := row["reply_to_message_id"]; got != nil {
			t.Fatalf("image %d must not carry reply_to_message_id, got %v", index, got)
		}
	}
	if depth := worker.Queue.Depth(queue.OutboundSend); depth != 3 {
		t.Fatalf("outbound queue depth = %d, want 3", depth)
	}
	var plans, actions int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM reply_plans WHERE conversation_id = 'c_01'").Scan(&plans); err != nil || plans != 1 {
		t.Fatalf("plans = %d/%v", plans, err)
	}
	if err := f.db.QueryRow("SELECT COUNT(*) FROM outbound_actions WHERE conversation_id = 'c_01' AND status = 'prepared'").Scan(&actions); err != nil || actions != 3 {
		t.Fatalf("actions = %d/%v", actions, err)
	}
}

func TestSummaryRunsInBackgroundWhenWindowReached(t *testing.T) {
	f := newFixture(t, "running", "connected")
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":false},"chat_summary":{"enabled":true,"config":{"window":5,"max_chars":800}}}`)
	for index := 2; index <= 5; index++ {
		if _, err := f.db.Exec(
			"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, attempt, created_at) "+
				"VALUES (?, 'c_01', 'inbound', 'contact', 'text', 'tin nhắn', 1, ?)",
			"m_in_"+string(rune('0'+index)), "2026-10-20T00:00:0"+string(rune('0'+index))+".000000Z"); err != nil {
			t.Fatalf("seed message %d: %v", index, err)
		}
	}
	done := make(chan struct{}, 1)
	client := &fakeAI{
		result:        okReply("Dạ vâng ạ."),
		summaryResult: map[string]any{"summary": "- Khách hỏi tour\n- Đã tư vấn"},
		summaryDone:   done,
	}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("chat_summary did not call the AI service")
	}
	var summary store.Row
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		summary, _ = f.db.GetConversationSummary("c_01")
		if summary != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if summary == nil {
		t.Fatal("conversation_summary was not stored")
	}
	if got := summary["summary"]; got != "- Khách hỏi tour\n- Đã tư vấn" {
		t.Fatalf("summary = %v", got)
	}
	if got := summary["summarized_upto"]; got == nil || got == "" {
		t.Fatalf("summarized_upto = %v, want the newest summarised message", got)
	}
	if client.summaryCalls != 1 {
		t.Fatalf("summary calls = %d, want 1", client.summaryCalls)
	}
	// The summary row is persisted just before the terminal slot is written, so
	// poll for the slot instead of racing the background goroutine.
	var slots []store.Row
	var err error
	deadline = time.Now().Add(2 * time.Second)
	for {
		slots, err = f.db.Query("SELECT * FROM timer_slots WHERE kind = 'summary'")
		if err != nil {
			t.Fatal(err)
		}
		if len(slots) == 1 && jsonx.AsString(slots[0]["status"]) == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("summary slots = %#v", slots)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Removing the stored summary makes the window due again, but the terminal
	// slot must stop a second AI call for the same summarised watermark.
	if _, err := f.db.Exec("DELETE FROM conversation_summary WHERE conversation_id = 'c_01'"); err != nil {
		t.Fatal(err)
	}
	bot, err := f.db.GetBotRaw("b_01")
	if err != nil || bot == nil {
		t.Fatalf("bot = %#v/%v", bot, err)
	}
	worker.maybeRefreshSummary("b_01", "c_01",
		worker.Features.ResolveForBot(jsonx.AsString(bot["plugins_json"])))
	worker.summaryWG.Wait()
	if client.summaryCalls != 1 {
		t.Fatalf("terminal summary slot replayed AI: %d", client.summaryCalls)
	}
}

func TestSummaryDoesNotRunBelowWindow(t *testing.T) {
	f := newFixture(t, "running", "connected")
	enablePlugins(t, f.db, `{"message_coalesce":{"enabled":false},"chat_summary":{"enabled":true,"config":{"window":30}}}`)
	done := make(chan struct{}, 1)
	client := &fakeAI{result: okReply("Dạ vâng ạ."), summaryDone: done}
	worker := newWorker(f.db, client)
	worker.Features = features.New("../../..")

	worker.process(f.job)
	select {
	case <-done:
		t.Fatal("chat_summary must not run before the window fills")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestProcessAcknowledgesOutboxOnlyAfterTerminalSuccess(t *testing.T) {
	f := newFixture(t, "running", "connected")
	worker := newWorker(f.db, &fakeAI{result: okReply("Dạ vâng ạ.")})
	if err := f.db.OutboxEnqueue("ai.reply", "ai:m_in_1", f.job, time.Now()); err != nil {
		t.Fatal(err)
	}
	worker.process(f.job)
	depth, _ := f.db.OutboxDepth()
	if depth["done"] != 1 {
		t.Fatalf("successful job depth = %#v, want done", depth)
	}
}

func TestProcessLeavesOutboxPendingAfterAIError(t *testing.T) {
	f := newFixture(t, "running", "connected")
	worker := newWorker(f.db, &fakeAI{err: errors.New("AI down")})
	if err := f.db.OutboxEnqueue("ai.reply", "ai:m_in_1", f.job, time.Now()); err != nil {
		t.Fatal(err)
	}
	worker.process(f.job)
	depth, _ := f.db.OutboxDepth()
	if depth["pending"] != 1 || depth["done"] != 0 {
		t.Fatalf("failed job depth = %#v, want replayable pending row", depth)
	}
}

type blockingAI struct {
	started chan struct{}
	release chan struct{}
	calls   int32
}

func (b *blockingAI) GenerateReply(ctx context.Context, botID, conversationID, messageID string) (*ai.ReplyResult, error) {
	if atomic.AddInt32(&b.calls, 1) == 1 {
		close(b.started)
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return okReply("một câu trả lời duy nhất"), nil
}

func (b *blockingAI) Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error) {
	return map[string]any{"summary": "ok"}, nil
}

func TestTurnLockSerializesDuplicateAIJobs(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &blockingAI{started: make(chan struct{}), release: make(chan struct{})}
	worker := newWorker(f.db, client)
	first := *f.job
	second := *f.job
	second.JobID = "j_2"

	var wait sync.WaitGroup
	wait.Add(2)
	go func() { defer wait.Done(); worker.process(&first) }()
	go func() { defer wait.Done(); worker.process(&second) }()

	select {
	case <-client.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the first AI turn did not start")
	}
	close(client.release)
	wait.Wait()

	if got := atomic.LoadInt32(&client.calls); got != 1 {
		t.Fatalf("AI calls = %d, want exactly 1 for duplicate deliveries", got)
	}
	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 1 {
		t.Fatalf("outbound replies = %d, want 1", replies)
	}
}

func TestRetryableAIFailureSchedulesBoundedRetry(t *testing.T) {
	f := newFixture(t, "running", "connected")
	f.job.Attempt = 1
	worker := newWorker(f.db, &fakeAI{err: &ai.Error{Status: 503, Code: "AI_UNAVAILABLE", Retryable: true}})
	worker.process(f.job)

	row, err := f.db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m_in_1")
	if err != nil || row == nil {
		t.Fatalf("outbox row = %#v err=%v", row, err)
	}
	if state := jsonx.AsString(row["state"]); state != "pending" {
		t.Fatalf("outbox state = %q, want pending", state)
	}
	var retry queue.Job
	if err := json.Unmarshal([]byte(jsonx.AsString(row["payload_json"])), &retry); err != nil {
		t.Fatalf("decode retry payload: %v", err)
	}
	if retry.Attempt != 2 {
		t.Fatalf("retry attempt = %d, want 2", retry.Attempt)
	}
	events, err := f.db.ListEvents(store.EventFilter{Type: "ai.job_retry", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("retry events = %d err=%v", len(events), err)
	}
}

func TestTerminalAIFailureAcksOutbox(t *testing.T) {
	f := newFixture(t, "running", "connected")
	f.job.Attempt = maxAIRetryAttempts
	if err := f.db.OutboxEnqueue("ai.reply", "ai:m_in_1", f.job, time.Now()); err != nil {
		t.Fatal(err)
	}
	worker := newWorker(f.db, &fakeAI{err: &ai.Error{Status: 503, Code: "AI_UNAVAILABLE", Retryable: true}})
	worker.process(f.job)

	row, err := f.db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m_in_1")
	if err != nil || row == nil {
		t.Fatalf("outbox row = %#v err=%v", row, err)
	}
	if state := jsonx.AsString(row["state"]); state != "done" {
		t.Fatalf("terminal outbox state = %q, want done", state)
	}
	events, err := f.db.ListEvents(store.EventFilter{Type: "ai.job_failed", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("terminal events = %d err=%v", len(events), err)
	}
}

func TestNonRetryableAIFailureAcksOutbox(t *testing.T) {
	f := newFixture(t, "running", "connected")
	f.job.Attempt = 1
	if err := f.db.OutboxEnqueue("ai.reply", "ai:m_in_1", f.job, time.Now()); err != nil {
		t.Fatal(err)
	}
	worker := newWorker(f.db, &fakeAI{result: &ai.ReplyResult{
		OK: false, ErrorCode: "PROVIDER_AUTH_FAILED", Message: "bad key", Retryable: false,
	}})
	worker.process(f.job)

	row, err := f.db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m_in_1")
	if err != nil || row == nil {
		t.Fatalf("outbox row = %#v err=%v", row, err)
	}
	if state := jsonx.AsString(row["state"]); state != "done" {
		t.Fatalf("non-retryable outbox state = %q, want done", state)
	}
}

func TestStaleQueueCopyDoesNotCallAI(t *testing.T) {
	f := newFixture(t, "running", "connected")
	retry := *f.job
	retry.Attempt = 2
	retry.JobID = "j_retry"
	if err := f.db.OutboxEnqueue("ai.reply", "ai:m_in_1", &retry, time.Now()); err != nil {
		t.Fatal(err)
	}
	client := &fakeAI{result: okReply("must not be used")}
	worker := newWorker(f.db, client)
	old := *f.job
	old.Attempt = 1
	worker.process(&old)

	if client.calls != 0 {
		t.Fatalf("stale job called AI %d times", client.calls)
	}
	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("stale job wrote %d replies", replies)
	}
	row, err := f.db.QueryOne("SELECT * FROM outbox WHERE dedupe_key = ?", "ai:m_in_1")
	if err != nil || row == nil || jsonx.AsString(row["state"]) != "pending" {
		t.Fatalf("newer outbox row must stay pending: %#v err=%v", row, err)
	}
}

func TestAutoReplyBlockedReadsRawIntFlags(t *testing.T) {
	f := newFixture(t, "running", "connected")
	worker := newWorker(f.db, &fakeAI{})
	conversation, err := f.db.GetConversation("c_01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE bots SET ai_enabled = 0 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	bot, err := f.db.GetBotRaw("b_01")
	if err != nil {
		t.Fatal(err)
	}
	blocked, reason := worker.autoReplyBlocked(bot, conversation)
	if !blocked || reason != "ai_off" {
		t.Fatalf("raw ai_enabled=0 gate = %v/%q, want true/ai_off", blocked, reason)
	}
	if _, err := f.db.Exec("UPDATE bots SET enabled = 0 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	bot, _ = f.db.GetBotRaw("b_01")
	blocked, reason = worker.autoReplyBlocked(bot, conversation)
	if !blocked || reason != "bot_disabled" {
		t.Fatalf("raw enabled=0 gate = %v/%q, want true/bot_disabled", blocked, reason)
	}
}

func TestRequeueBacklogSkipsOldAndDisabled(t *testing.T) {
	t.Run("disabled bot", func(t *testing.T) {
		f := newFixture(t, "running", "connected")
		if _, err := f.db.Exec("UPDATE bots SET ai_enabled = 0 WHERE id = 'b_01'"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec("UPDATE conversations SET state = 'needs_reply' WHERE id = 'c_01'"); err != nil {
			t.Fatal(err)
		}
		worker := newWorker(f.db, &fakeAI{})
		worker.RequeueBacklog("b_01")
		if depth := worker.Queue.Depth(queue.AIReply); depth != 0 {
			t.Fatalf("disabled bot backlog depth = %d, want 0", depth)
		}
	})

	t.Run("stale message", func(t *testing.T) {
		f := newFixture(t, "running", "connected")
		old := time.Now().UTC().Add(-2 * maxReplyAge).Format(time.RFC3339Nano)
		if _, err := f.db.Exec("UPDATE messages SET created_at = ? WHERE id = 'm_in_1'", old); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec("UPDATE conversations SET state = 'needs_reply' WHERE id = 'c_01'"); err != nil {
			t.Fatal(err)
		}
		worker := newWorker(f.db, &fakeAI{})
		worker.RequeueBacklog("b_01")
		if depth := worker.Queue.Depth(queue.AIReply); depth != 0 {
			t.Fatalf("stale backlog depth = %d, want 0", depth)
		}
		events, err := f.db.ListEvents(store.EventFilter{Type: "ai.backlog_skipped", Limit: 10, AllowAll: true})
		if err != nil || len(events) != 1 {
			t.Fatalf("backlog skip events = %d err=%v", len(events), err)
		}
	})

	t.Run("recent message", func(t *testing.T) {
		f := newFixture(t, "running", "connected")
		if _, err := f.db.Exec("UPDATE conversations SET state = 'needs_reply' WHERE id = 'c_01'"); err != nil {
			t.Fatal(err)
		}
		worker := newWorker(f.db, &fakeAI{})
		worker.RequeueBacklog("b_01")
		if depth := worker.Queue.Depth(queue.AIReply); depth != 1 {
			t.Fatalf("recent backlog depth = %d, want 1", depth)
		}
	})
}

func TestReplyDroppedWhenAITurnedOffDuringGeneration(t *testing.T) {
	f := newFixture(t, "running", "connected")
	client := &blockingAI{started: make(chan struct{}), release: make(chan struct{})}
	worker := newWorker(f.db, client)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.process(f.job)
	}()

	select {
	case <-client.started:
	case <-time.After(2 * time.Second):
		t.Fatal("AI turn did not start")
	}
	if _, err := f.db.Exec("UPDATE bots SET ai_enabled = 0 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	close(client.release)
	<-done

	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("outbound replies = %d, want 0 after AI was switched off", replies)
	}
	events, err := f.db.ListEvents(store.EventFilter{Type: "ai.reply_dropped", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("drop events = %d err=%v", len(events), err)
	}
	if !strings.Contains(jsonx.AsString(events[0]["description"]), "AI trả lời đang tắt") {
		t.Fatalf("drop event = %#v", events[0])
	}
}

func TestReplyDroppedWhenTooLong(t *testing.T) {
	f := newFixture(t, "running", "connected")
	worker := newWorker(f.db, &fakeAI{result: okReply(strings.Repeat("x", maxReplyRunes+1))})
	worker.process(f.job)

	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("outbound replies = %d, want 0 for an oversized reply", replies)
	}
	events, err := f.db.ListEvents(store.EventFilter{Type: "ai.reply_dropped", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("drop events = %d err=%v", len(events), err)
	}
	if !strings.Contains(jsonx.AsString(events[0]["description"]), "quá dài") {
		t.Fatalf("drop event = %#v", events[0])
	}
}

func TestStaleReplyDroppedWithoutTokenCharge(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.CreateUser(store.CreateUserParams{
		ID: "u_owner", Username: "owner", DisplayName: "Owner",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE bots SET owner_id = 'u_owner' WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	client := &blockingAI{started: make(chan struct{}), release: make(chan struct{})}
	worker := newWorker(f.db, client)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.process(f.job)
	}()

	select {
	case <-client.started:
	case <-time.After(2 * time.Second):
		t.Fatal("AI turn did not start")
	}
	if _, err := f.db.Exec("UPDATE conversations SET ai_generation = ai_generation + 1 WHERE id = 'c_01'"); err != nil {
		t.Fatal(err)
	}
	close(client.release)
	<-done

	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("outbound replies = %d, want 0 for a stale answer", replies)
	}
	balance, err := f.db.TokenBalance("u_owner")
	if err != nil || balance != 50 {
		t.Fatalf("balance = %v/%v, want 50 (stale reply must not be charged)", balance, err)
	}
	charged, err := f.db.ListEvents(store.EventFilter{Type: "billing.token_charged", Limit: 10, AllowAll: true})
	if err != nil || len(charged) != 0 {
		t.Fatalf("charge events = %d err=%v, want 0", len(charged), err)
	}
	stale, err := f.db.ListEvents(store.EventFilter{Type: "ai.reply_stale", Limit: 10, AllowAll: true})
	if err != nil || len(stale) != 1 {
		t.Fatalf("stale events = %d err=%v, want 1", len(stale), err)
	}
}

func TestAdminWithoutTokensSkipsAI(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.CreateUser(store.CreateUserParams{
		ID: "u_admin", Username: "admin", DisplayName: "Admin",
		PasswordHash: "x", Role: "admin", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE bots SET owner_id = 'u_admin' WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	client := &fakeAI{result: okReply("Dạ em chào anh/chị.")}
	worker := newWorker(f.db, client)
	worker.process(f.job)

	if client.calls != 0 {
		t.Fatalf("AI called %d times for an admin with zero tokens", client.calls)
	}
	var replies int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id = 'c_01' AND direction = 'outbound'").Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("outbound replies = %d, want 0 for a zero-balance admin", replies)
	}
	events, err := f.db.ListEvents(store.EventFilter{Type: "billing.insufficient_tokens", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("insufficient token events = %d err=%v, want 1", len(events), err)
	}
}

func TestServiceProductImagesJoinSendImageCandidates(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.CreateBotProduct("b_01", store.ProductParams{
		Name: "Easy Rider",
		Code: "easy_rider",
		Kind: "service",
		Images: []any{
			map[string]any{"media_ref": "chat_media/service-a.jpg", "media_preview_ref": "chat_media/service-a-preview.jpg"},
		},
	}); err != nil {
		t.Fatalf("create service product: %v", err)
	}
	rows, err := f.db.ListBotProducts("b_01")
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	candidates := productInputs(rows)
	if len(candidates) != 1 {
		t.Fatalf("service candidates = %#v", candidates)
	}
	if candidates[0].Name != "Easy Rider" || len(candidates[0].Images) != 1 {
		t.Fatalf("service candidate = %#v", candidates[0])
	}
	images := features.MatchProductImages("Anh/chị đi Easy Rider nhé", candidates, 3)
	if len(images) != 1 || images[0].MediaRef != "chat_media/service-a.jpg" {
		t.Fatalf("matched images = %#v", images)
	}
	if images := features.MatchProductImages("Anh/chị đi tour khác nhé", candidates, 3); len(images) != 0 {
		t.Fatalf("unmatched images = %#v", images)
	}

	deduped := dedupeProductImages([]features.ProductImage{
		{MediaRef: "chat_media/a.jpg"},
		{MediaRef: "chat_media/a.jpg"},
		{MediaRef: "chat_media/b.jpg"},
	})
	if len(deduped) != 2 || deduped[0].MediaRef != "chat_media/a.jpg" || deduped[1].MediaRef != "chat_media/b.jpg" {
		t.Fatalf("dedupe = %#v", deduped)
	}
}

func TestClampAIConcurrencyToPlanLanes(t *testing.T) {
	cases := []struct {
		limit int
		lanes int
		want  int
	}{
		{4, -1, 4}, // admin: unlimited
		{4, 0, 4},  // missing plan value: keep plugin setting
		{4, 1, 1},  // starter: one lane
		{2, 4, 2},  // plugin below the cap stays as configured
		{4, 4, 4},  // growth/enterprise
	}
	for _, tc := range cases {
		if got := clampAIConcurrency(tc.limit, tc.lanes); got != tc.want {
			t.Fatalf("clampAIConcurrency(%d, %d) = %d, want %d", tc.limit, tc.lanes, got, tc.want)
		}
	}
}
