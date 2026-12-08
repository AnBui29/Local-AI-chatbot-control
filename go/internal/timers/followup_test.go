package timers

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// fakeAI is a provider-free stand-in for internal/ai.Client.
type fakeAI struct {
	followupCalls  []string
	followupIdle   []int
	followupResult map[string]any
	followupErr    error

	insightCalls  []string
	insightForce  []bool
	insightResult map[string]any
	insightErr    error
}

func (f *fakeAI) Followup(ctx context.Context, botID, conversationID string, idleMinutes int) (map[string]any, error) {
	f.followupCalls = append(f.followupCalls, conversationID)
	f.followupIdle = append(f.followupIdle, idleMinutes)
	return f.followupResult, f.followupErr
}

func (f *fakeAI) Insight(ctx context.Context, conversationID string, force bool) (map[string]any, error) {
	f.insightCalls = append(f.insightCalls, conversationID)
	f.insightForce = append(f.insightForce, force)
	return f.insightResult, f.insightErr
}

// testRegistry points at the real manifests, like the scheduler tests do.
func testRegistry(t *testing.T) *features.Registry {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve root: %v", err)
	}
	return features.New(root)
}

func newTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "timers.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertBot(t *testing.T, db *store.DB, botID, plugins, activity, login string) {
	t.Helper()
	now := jsonx.Now()
	if _, err := db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, ai_enabled, "+
			"instance_id, auth_dir, worker_port, provider_priority, plugins_json, created_at, updated_at) "+
			"VALUES (?, ?, 'zalo', 'zca-js', 1, ?, ?, 1, ?, 'auth', NULL, '[]', ?, ?, ?)",
		botID, "Bot "+botID, activity, login, botID, plugins, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
}

func insertConversation(t *testing.T, db *store.DB, conversationID, botID, contactID, lastMessageAt, state string) {
	t.Helper()
	if _, err := db.Exec(
		"INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, last_message_at, "+
			"unread_count, state, ai_blocked, insight_enabled, label_enabled) "+
			"VALUES (?, ?, ?, ?, 'zalo', ?, 0, ?, 0, 0, 0)",
		conversationID, botID, contactID, "Khách "+contactID, lastMessageAt, state,
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
}

func insertMessage(t *testing.T, db *store.DB, messageID, conversationID, direction, source, body, createdAt string) {
	t.Helper()
	status := "sent"
	if direction == "outbound" {
		status = "pending"
	}
	if _, err := db.InsertMessage(store.InsertMessageParams{
		MessageID:      messageID,
		ConversationID: conversationID,
		Direction:      direction,
		Source:         source,
		ContentType:    "text",
		Body:           &body,
		SendStatus:     &status,
		Now:            createdAt,
	}); err != nil {
		t.Fatalf("insert message: %v", err)
	}
}

func idleStamp(minutes int) string {
	return time.Now().UTC().Add(-time.Duration(minutes) * time.Minute).Format(jsonx.TimeFormat)
}

const followupPlugins = `{"followup":{"enabled":true,"config":{"idle_minutes":5,"max_followups":2,"min_gap_minutes":60}}}`

// drainEvents reads the hub channel without blocking.
func drainEvents(sub *realtime.Subscriber) []string {
	out := []string{}
	for {
		select {
		case raw := <-sub.Events():
			out = append(out, string(raw.Data))
		default:
			return out
		}
	}
}

func TestFollowupPersistsOneMessageAndEnqueuesOneJob(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_old", "c_1", "outbound", "bot", "Chào bạn", lastAt)

	hub := realtime.NewHub(nil)
	sub := hub.Subscribe("u_1", true)
	jobs := queue.New(nil)
	fake := &fakeAI{followupResult: map[string]any{"replies": []any{
		map[string]any{"body": "  Bạn còn cần tư vấn không?  "},
		map[string]any{"body": "Tin thứ hai không được lưu"},
	}}}
	timers := New(db, hub, jobs, fake, testRegistry(t), nil)

	timers.RunFollowupOnce()

	if len(fake.followupCalls) != 1 || fake.followupCalls[0] != "c_1" {
		t.Fatalf("expected one AI followup call, got %#v", fake.followupCalls)
	}
	if fake.followupIdle[0] != 5 {
		t.Fatalf("idle minutes = %d, want 5", fake.followupIdle[0])
	}

	rows, err := db.Query("SELECT * FROM messages WHERE conversation_id = ? AND direction = 'outbound' "+
		"AND body != ? ORDER BY rowid ASC", "c_1", "Chào bạn")
	if err != nil {
		t.Fatalf("query messages: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("stored %d follow-up messages, want exactly 1: %#v", len(rows), rows)
	}
	created := rows[0]
	if got := asString(created["source"]); got != "bot" {
		t.Fatalf("source = %q, want bot", got)
	}
	if got := asString(created["content_type"]); got != "text" {
		t.Fatalf("content_type = %q, want text", got)
	}
	if got := asString(created["send_status"]); got != "pending" {
		t.Fatalf("send_status = %q, want pending", got)
	}
	if got := asString(created["body"]); got != "Bạn còn cần tư vấn không?" {
		t.Fatalf("body = %q, want trimmed first reply", got)
	}
	if got := asString(created["reply_to_message_id"]); got != "" {
		t.Fatalf("followup reply_to_message_id = %q, want empty", got)
	}
	var planKind string
	if err := db.QueryRow("SELECT plan_kind FROM reply_plans WHERE conversation_id = 'c_1'").Scan(&planKind); err != nil || planKind != "followup" {
		t.Fatalf("plan_kind = %q/%v", planKind, err)
	}

	if jobs.Depth(queue.OutboundSend) != 1 {
		t.Fatalf("outbound queue depth = %d, want 1", jobs.Depth(queue.OutboundSend))
	}
	job := jobs.Get(queue.OutboundSend, 50*time.Millisecond)
	if job == nil {
		t.Fatal("no outbound:send job enqueued")
	}
	if job.MessageID != asString(created["id"]) || job.ConversationID != "c_1" ||
		job.BotID != "b_1" || job.ContactID != "ct_1" || job.Queue != queue.OutboundSend {
		t.Fatalf("unexpected job: %#v", job)
	}
	if extra := jobs.Get(queue.OutboundSend, 20*time.Millisecond); extra != nil {
		t.Fatalf("more than one job enqueued: %#v", extra)
	}

	conversation, err := db.GetConversation("c_1")
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got := asString(conversation["state"]); got != "replied" {
		t.Fatalf("conversation state = %q, want replied", got)
	}
	state, err := db.GetFeatureState("b_1", "ct_1", "followup")
	if err != nil {
		t.Fatalf("GetFeatureState: %v", err)
	}
	if state == nil || asInt(state["counter"]) != 1 {
		t.Fatalf("follow-up counter = %#v, want 1", state)
	}
	if got := asString(state["note"]); got != "followup 5m" {
		t.Fatalf("counter note = %q, want followup 5m", got)
	}

	events, err := db.ListEvents(store.EventFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	sentEvents := 0
	for _, event := range events {
		if asString(event["type"]) == "feature.followup_sent" {
			sentEvents++
		}
	}
	if sentEvents != 1 {
		t.Fatalf("feature.followup_sent events = %d, want 1", sentEvents)
	}

	published := strings.Join(drainEvents(sub), "\n")
	if !strings.Contains(published, "feature.followup_sent") {
		t.Fatalf("missing feature.followup_sent SSE event: %s", published)
	}
	if !strings.Contains(published, "message.replied") {
		t.Fatalf("missing message.replied SSE event: %s", published)
	}
}

func TestFollowupSkipsOperatorTurnEvenWhenBotRepliedLater(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_in", "c_1", "inbound", "contact", "Tôi cần tư vấn", idleStamp(60))
	insertMessage(t, db, "m_op", "c_1", "outbound", "operator", "Dạ em đây ạ", idleStamp(50))
	insertMessage(t, db, "m_bot", "c_1", "outbound", "bot", "Anh cần tour mấy ngày?", lastAt)

	fake := &fakeAI{followupResult: map[string]any{"replies": []any{
		map[string]any{"body": "Anh còn quan tâm không ạ?"},
	}}}
	timers := New(db, nil, queue.New(nil), fake, testRegistry(t), nil)
	timers.RunFollowupOnce()

	if len(fake.followupCalls) != 0 {
		t.Fatalf("follow-up ran after the operator took over: %#v", fake.followupCalls)
	}
	if count := countMessages(t, db, "c_1"); count != 3 {
		t.Fatalf("messages = %d, want the original 3", count)
	}
	state, err := db.GetFeatureState("b_1", "ct_1", "followup")
	if err != nil {
		t.Fatalf("GetFeatureState: %v", err)
	}
	if state != nil {
		t.Fatalf("follow-up state created after operator turn: %#v", state)
	}
}

func TestFollowupTimerSlotIsTerminalForSameWatermark(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_slot", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_slot", "b_slot", "ct_slot", lastAt, "open")
	insertMessage(t, db, "m_slot", "c_slot", "outbound", "bot", "Chào bạn", lastAt)
	fake := &fakeAI{followupResult: map[string]any{"replies": []any{
		map[string]any{"body": "Bạn còn cần tư vấn không?"},
	}}}
	timers := New(db, realtime.NewHub(nil), queue.New(nil), fake, testRegistry(t), nil)
	timers.RunFollowupOnce()
	if len(fake.followupCalls) != 1 {
		t.Fatalf("followup calls = %d, want 1", len(fake.followupCalls))
	}
	slots, err := db.Query("SELECT * FROM timer_slots WHERE bot_id = 'b_slot' AND kind = 'followup'")
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) != 1 || asString(slots[0]["status"]) != "succeeded" {
		t.Fatalf("timer slots = %#v", slots)
	}
	// Remove the counter so eligibility alone would allow a second pass; the
	// terminal slot must still stop a replay for the same watermark.
	if _, err := db.Exec("DELETE FROM bot_feature_state WHERE bot_id = 'b_slot' AND feature_code = 'followup'"); err != nil {
		t.Fatal(err)
	}
	conversation, err := db.GetConversation("c_slot")
	if err != nil || conversation == nil {
		t.Fatalf("conversation = %#v/%v", conversation, err)
	}
	conversation["last_message_at"] = lastAt
	bot, err := db.GetBotRaw("b_slot")
	if err != nil || bot == nil {
		t.Fatalf("bot = %#v/%v", bot, err)
	}
	resolved := testRegistry(t).ResolveForBot(asString(bot["plugins_json"]))
	timers.processFollowupCandidate(bot, conversation, resolved,
		ResolveFollowupConfig(resolved), time.Now().UTC())
	if len(fake.followupCalls) != 1 {
		t.Fatalf("terminal slot replayed AI call: %d", len(fake.followupCalls))
	}
}

func TestFollowupAfterInboundResetIsNotDelayedByMinGap(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_old", "c_1", "outbound", "bot", "Chào bạn", lastAt)

	// An inbound message resets the follow-up cycle. Python deletes the state
	// row; keeping a zero row with last_event_at=now made min_gap_minutes (60)
	// suppress the first reminder even after idle_minutes (5) had elapsed.
	if err := db.ResetFeatureState("b_1", "ct_1", "followup"); err != nil {
		t.Fatalf("ResetFeatureState: %v", err)
	}
	state, err := db.GetFeatureState("b_1", "ct_1", "followup")
	if err != nil {
		t.Fatalf("GetFeatureState: %v", err)
	}
	if state != nil {
		t.Fatalf("reset left a state row: %#v", state)
	}

	fake := &fakeAI{followupResult: map[string]any{"replies": []any{
		map[string]any{"body": "Anh/chị còn cần tư vấn không ạ?"},
	}}}
	timers := New(db, nil, queue.New(nil), fake, testRegistry(t), nil)

	timers.RunFollowupOnce()

	if len(fake.followupCalls) != 1 {
		t.Fatalf("first follow-up after inbound reset was suppressed: %#v", fake.followupCalls)
	}
	state, err = db.GetFeatureState("b_1", "ct_1", "followup")
	if err != nil {
		t.Fatalf("GetFeatureState after send: %v", err)
	}
	if state == nil || asInt(state["counter"]) != 1 {
		t.Fatalf("follow-up counter = %#v, want 1", state)
	}
}

func TestFollowupEmptyReplyDoesNothing(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_old", "c_1", "outbound", "bot", "Chào bạn", lastAt)

	jobs := queue.New(nil)
	fake := &fakeAI{followupResult: map[string]any{"replies": []any{}}}
	timers := New(db, nil, jobs, fake, testRegistry(t), nil)

	timers.RunFollowupOnce()

	if len(fake.followupCalls) != 1 {
		t.Fatalf("AI should still be asked once, got %#v", fake.followupCalls)
	}
	if count := countMessages(t, db, "c_1"); count != 1 {
		t.Fatalf("messages = %d, want the original 1", count)
	}
	if jobs.Depth(queue.OutboundSend) != 0 {
		t.Fatalf("outbound queue depth = %d, want 0", jobs.Depth(queue.OutboundSend))
	}
	conversation, err := db.GetConversation("c_1")
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got := asString(conversation["state"]); got != "open" {
		t.Fatalf("conversation state = %q, want untouched open", got)
	}
	state, err := db.GetFeatureState("b_1", "ct_1", "followup")
	if err != nil {
		t.Fatalf("GetFeatureState: %v", err)
	}
	if state != nil {
		t.Fatalf("counter created for an empty reply: %#v", state)
	}
	events, err := db.ListEvents(store.EventFilter{Type: "feature.followup_sent", Limit: 10})
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("feature.followup_sent written for an empty reply: %#v", events)
	}
}

func TestFollowupSkipsBlockedContact(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_old", "c_1", "outbound", "bot", "Chào bạn", lastAt)
	now := jsonx.Now()
	if _, err := db.Exec("INSERT INTO bot_feature_state (bot_id, contact_id, feature_code, counter, "+
		"window_start, last_event_at, blocked_until, note) VALUES (?, ?, 'followup', 0, ?, ?, "+
		"'9999-12-31T23:59:59+00:00', 'blocked')", "b_1", "ct_1", now, now); err != nil {
		t.Fatalf("insert feature state: %v", err)
	}

	fake := &fakeAI{followupResult: map[string]any{"replies": []any{map[string]any{"body": "hi"}}}}
	timers := New(db, nil, queue.New(nil), fake, testRegistry(t), nil)
	timers.RunFollowupOnce()

	if len(fake.followupCalls) != 0 {
		t.Fatalf("AI called for a blocked contact: %#v", fake.followupCalls)
	}
	if count := countMessages(t, db, "c_1"); count != 1 {
		t.Fatalf("messages = %d, want 1", count)
	}
}

func TestResolveFollowupConfig(t *testing.T) {
	cases := []struct {
		name   string
		entry  features.Entry
		expect *FollowupConfig
	}{
		{
			name:  "disabled plugin",
			entry: features.Entry{Enabled: false, Config: map[string]any{"idle_minutes": 5}},
		},
		{
			name:   "manifest defaults",
			entry:  features.Entry{Enabled: true, Config: map[string]any{}},
			expect: &FollowupConfig{IdleMinutes: 5, MaxFollowups: 1, MinGapMinutes: 60},
		},
		{
			name: "clamps like python",
			entry: features.Entry{Enabled: true, Config: map[string]any{
				"idle_minutes": 0, "max_followups": 0, "min_gap_minutes": 0,
			}},
			expect: &FollowupConfig{IdleMinutes: 1, MaxFollowups: 1, MinGapMinutes: 5},
		},
		{
			name: "numeric strings",
			entry: features.Entry{Enabled: true, Config: map[string]any{
				"idle_minutes": "12", "max_followups": "3", "min_gap_minutes": "90",
			}},
			expect: &FollowupConfig{IdleMinutes: 12, MaxFollowups: 3, MinGapMinutes: 90},
		},
		{
			name: "invalid value disables follow-up",
			entry: features.Entry{Enabled: true, Config: map[string]any{
				"idle_minutes": "soon", "max_followups": 2, "min_gap_minutes": 60,
			}},
		},
		{
			name:  "wrong type disables follow-up",
			entry: features.Entry{Enabled: true, Config: map[string]any{"idle_minutes": []any{}}},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ResolveFollowupConfig(map[string]features.Entry{"followup": testCase.entry})
			if testCase.expect == nil {
				if got != nil {
					t.Fatalf("config = %#v, want nil", got)
				}
				return
			}
			if got == nil || *got != *testCase.expect {
				t.Fatalf("config = %#v, want %#v", got, testCase.expect)
			}
		})
	}
}

func TestFollowupCandidate(t *testing.T) {
	now := time.Now().UTC()
	base := func() store.Row {
		return store.Row{
			"last_direction":  "outbound",
			"last_source":     "bot",
			"ai_blocked":      false,
			"last_message_at": idleStamp(10),
		}
	}
	cases := []struct {
		name         string
		mutate       func(store.Row)
		idleMinutes  int
		wantEligible bool
	}{
		{name: "idle outbound bot", mutate: func(store.Row) {}, idleMinutes: 5, wantEligible: true},
		{name: "waiting on inbound", mutate: func(row store.Row) {
			row["last_direction"] = "inbound"
		}, idleMinutes: 5},
		{name: "operator took over", mutate: func(row store.Row) {
			row["last_source"] = "operator"
		}, idleMinutes: 5},
		{name: "operator replied before a later bot message", mutate: func(row store.Row) {
			row["latest_inbound_at"] = idleStamp(60)
			row["latest_operator_at"] = idleStamp(50)
		}, idleMinutes: 5},
		{name: "operator replied before the latest inbound", mutate: func(row store.Row) {
			row["latest_inbound_at"] = idleStamp(60)
			row["latest_operator_at"] = idleStamp(70)
		}, idleMinutes: 5, wantEligible: true},
		{name: "ai blocked", mutate: func(row store.Row) {
			row["ai_blocked"] = true
		}, idleMinutes: 5},
		{name: "still inside the window", mutate: func(row store.Row) {
			row["last_message_at"] = idleStamp(1)
		}, idleMinutes: 5},
		{name: "longer window not elapsed", mutate: func(store.Row) {}, idleMinutes: 15},
		{name: "missing marker", mutate: func(row store.Row) {
			row["last_message_at"] = nil
		}, idleMinutes: 5},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := base()
			testCase.mutate(row)
			if got := FollowupCandidate(row, now, testCase.idleMinutes); got != testCase.wantEligible {
				t.Fatalf("FollowupCandidate = %v, want %v", got, testCase.wantEligible)
			}
		})
	}
}

func TestWithinFollowupLimits(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	cfg := FollowupConfig{IdleMinutes: 5, MaxFollowups: 2, MinGapMinutes: 60}
	at := func(minutesAgo int) string {
		return now.Add(-time.Duration(minutesAgo) * time.Minute).Format(jsonx.TimeFormat)
	}
	cases := []struct {
		name  string
		state store.Row
		want  bool
	}{
		{name: "no state", state: nil, want: true},
		{name: "counter below cap", state: store.Row{"counter": int64(1), "last_event_at": at(61)}, want: true},
		{name: "counter at cap", state: store.Row{"counter": int64(2), "last_event_at": at(61)}},
		{name: "counter over cap", state: store.Row{"counter": int64(3), "last_event_at": at(61)}},
		{name: "too soon after last follow-up", state: store.Row{"counter": int64(1), "last_event_at": at(10)}},
		{name: "missing last event", state: store.Row{"counter": int64(1)}, want: true},
		{name: "unparsable last event", state: store.Row{"counter": int64(1), "last_event_at": "never"}, want: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := WithinFollowupLimits(testCase.state, cfg, now); got != testCase.want {
				t.Fatalf("WithinFollowupLimits = %v, want %v", got, testCase.want)
			}
		})
	}
}

func countMessages(t *testing.T, db *store.DB, conversationID string) int {
	t.Helper()
	count, err := db.Count("SELECT COUNT(*) AS c FROM messages WHERE conversation_id = ?", conversationID)
	if err != nil {
		t.Fatalf("count messages: %v", err)
	}
	return count
}

func TestFollowupMissingAIClientDoesNotPanic(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1", followupPlugins, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "open")
	insertMessage(t, db, "m_old", "c_1", "outbound", "bot", "Chào bạn", lastAt)

	for _, testCase := range []struct {
		name   string
		client AI
	}{
		{name: "nil interface", client: nil},
		{name: "typed nil pointer", client: (*fakeAI)(nil)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			timers := New(db, nil, queue.New(nil), testCase.client, testRegistry(t), nil)
			timers.RunFollowupOnce() // must log + event, never panic
			timers.RunInsightOnce()  // same for the insight job
			if count := countMessages(t, db, "c_1"); count != 1 {
				t.Fatalf("messages = %d, want 1", count)
			}
		})
	}
}

func TestFollowupReplyTextShapes(t *testing.T) {
	cases := []struct {
		name   string
		result map[string]any
		want   string
	}{
		{
			name:   "direct replies",
			result: map[string]any{"replies": []any{map[string]any{"body": " chào "}}},
			want:   "chào",
		},
		{
			name: "envelope result",
			result: map[string]any{"ok": true, "result": map[string]any{
				"replies": []any{map[string]any{"body": "trong phong bì"}},
			}},
			want: "trong phong bì",
		},
		{name: "failed envelope", result: map[string]any{"ok": false}},
		{name: "empty replies", result: map[string]any{"replies": []any{}}},
		{name: "legacy body key", result: map[string]any{"body": "nhắc lại"}, want: "nhắc lại"},
		{name: "nil", result: nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := followupReplyText(testCase.result); got != testCase.want {
				t.Fatalf("followupReplyText = %q, want %q", got, testCase.want)
			}
		})
	}
}
