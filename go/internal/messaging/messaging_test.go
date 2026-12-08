package messaging

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// fakeGuard is the in-process guard double used by these tests.
type fakeGuard struct {
	calls  int
	path   string
	result map[string]any
	err    error
}

func (f *fakeGuard) FeatureInbound(ctx context.Context, botID, conversationID, messageID string) (map[string]any, error) {
	f.calls++
	f.path = "/internal/v1/features/inbound"
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}

func (f *fakeGuard) PluginsRun(ctx context.Context, botID, conversationID, messageID string,
	bindings []features.PlanBinding, planHash string) (map[string]any, error) {
	f.calls++
	f.path = "/internal/v1/plugins/run"
	if f.err != nil {
		return nil, f.err
	}
	return f.result, nil
}

func newMessagingTestService(t *testing.T) (*Service, *store.DB, *queue.Queue) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "messaging.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-msg', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	q := queue.New(nil)
	hub := realtime.NewHub(func(string) string { return "u1" })
	return New(db, hub, q, t.TempDir(), nil, nil), db, q
}

func TestIntakeInboundWritesMessageAndDurableGuardJob(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	status, message, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-1")
	if err != nil || status != "stored" {
		t.Fatalf("IntakeInbound = %q/%v", status, err)
	}
	if message["id"] == "" {
		t.Fatal("no message returned")
	}
	depth, err := db.OutboxDepth()
	if err != nil {
		t.Fatal(err)
	}
	if depth["done"] != 0 || depth["pending"] != 1 {
		t.Fatalf("outbox depth = %#v, want one pending guard", depth)
	}
	var topic string
	var payload string
	if err := db.QueryRow("SELECT topic, payload_json FROM outbox WHERE state = 'pending'").Scan(&topic, &payload); err != nil {
		t.Fatal(err)
	}
	if topic != "inbound.guard" {
		t.Fatalf("pending topic = %s", topic)
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got != nil {
		t.Fatal("intake ran guard/ai synchronously")
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("HandleOutboxJob: %v", err)
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got == nil || got.MessageID != message["id"] {
		t.Fatalf("ai queue = %#v", got)
	}
	beforeDuplicate, _ := db.OutboxDepth()

	status, duplicate, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-1")
	if err != nil || status != "duplicate" {
		t.Fatalf("duplicate = %q/%v", status, err)
	}
	if duplicate["id"] != message["id"] {
		t.Fatalf("duplicate id = %v, want %v", duplicate["id"], message["id"])
	}
	depth, _ = db.OutboxDepth()
	if depth["done"] != beforeDuplicate["done"] || depth["pending"] != beforeDuplicate["pending"] {
		t.Fatalf("duplicate changed outbox: before=%#v after=%#v", beforeDuplicate, depth)
	}
}

func TestBlockedChatStillQueuesCustomerCareJob(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	if _, err := db.Exec("UPDATE bots SET ai_enabled = 0 WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	status, message, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-blocked")
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("HandleOutboxJob: %v", err)
	}
	job := q.Get(queue.AIReply, time.Second)
	if job == nil || job.MessageID != message["id"] {
		t.Fatalf("blocked chat job = %#v, want message %v", job, message["id"])
	}
}

func TestCheckInboundSpamDropsGuardBlockedContact(t *testing.T) {
	service, db, _ := newMessagingTestService(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES ('b1', 'contact-blocked', 'profanity_filter', 0, ?, ?, '9999-12-31T23:59:59+00:00', 'chửi 2 lần')",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES ('b1', 'contact-expired', 'profanity_filter', 0, ?, ?, '2020-01-01T00:00:00+00:00', 'hết hạn')",
		now, now); err != nil {
		t.Fatal(err)
	}
	decision, err := service.CheckInboundSpam("wa-msg", "contact-blocked", "tin mới", "text")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Status != store.InboundSpamGuardBlocked || !decision.Blocked || decision.Reason != "profanity_filter" {
		t.Fatalf("blocked contact decision = %#v", decision)
	}
	if row, err := db.GetInboundSpamBlock("b1", "contact-blocked"); err != nil || row != nil {
		t.Fatalf("guard drop must not write spam state: %v / %v", row, err)
	}
	for _, contact := range []string{"contact-clean", "contact-expired"} {
		decision, err := service.CheckInboundSpam("wa-msg", contact, "xin chào", "text")
		if err != nil || decision.Status != store.InboundSpamAllowed {
			t.Fatalf("%s decision = %#v / %v", contact, decision, err)
		}
	}
}

func TestIntakeBotMessageMarksManualAIAndQueuesSend(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	if _, err := db.Exec("UPDATE bots SET ai_enabled = 0 WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	status, inbound, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-manual-ai")
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	status, message, apiErr := service.IntakeBotMessage(asString(inbound["conversation_id"]), "câu trả lời tay", "text")
	if apiErr != nil || status != "stored" {
		t.Fatalf("IntakeBotMessage = %q/%v", status, apiErr)
	}
	messageID := asString(message["id"])
	row, err := db.GetMessageRaw(messageID)
	if err != nil || row == nil {
		t.Fatalf("message = %#v err=%v", row, err)
	}
	if token := asString(row["client_token"]); token != "manual-ai:"+messageID {
		t.Fatalf("client_token = %q, want manual marker", token)
	}
	job := q.Get(queue.OutboundSend, time.Second)
	if job == nil || job.MessageID != messageID {
		t.Fatalf("outbound job = %#v, want %s", job, messageID)
	}
	if _, err := db.Exec("UPDATE bots SET enabled = 0 WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	status, _, apiErr = service.IntakeBotMessage(asString(inbound["conversation_id"]), "không được gửi", "text")
	if apiErr != nil || status != "bot_not_ready" {
		t.Fatalf("disabled IntakeBotMessage = %q/%v, want bot_not_ready", status, apiErr)
	}
}

func TestRequeueWaitingAIUsesLatestInboundMessageID(t *testing.T) {
	service, _, q := newMessagingTestService(t)
	status, first, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "tin một", "text", "", "", "wa-requeue-1")
	if err != nil || status != "stored" {
		t.Fatalf("first intake = %q/%v", status, err)
	}
	status, second, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "tin hai", "text", "", "", "wa-requeue-2")
	if err != nil || status != "stored" {
		t.Fatalf("second intake = %q/%v", status, err)
	}
	if first["id"] == second["id"] {
		t.Fatal("expected distinct messages")
	}
	queued, err := service.RequeueWaitingAI("b1", "")
	if err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("queued = %d, want 1", queued)
	}
	job := q.Get(queue.AIReply, time.Second)
	if job == nil || job.MessageID != second["id"] {
		t.Fatalf("requeued job = %#v, want message %v", job, second["id"])
	}
}

func TestHandleOutboxJobReplaysGuard(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-replay"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("HandleOutboxJob: %v", err)
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got == nil {
		t.Fatal("guard replay did not enqueue ai:reply")
	}
}

func TestIntakeInboundWithMediaDefersGuardUntilMediaReady(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	status, message, err := service.IntakeInboundWithMedia("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "ảnh", "image", "wa-media-1", &store.InboundMedia{
			Source: "whatsapp:wa-media-1|contact-1", Kind: "image", MIME: "image/jpeg",
		})
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	if got := message["media_status"]; got != "pending" {
		t.Fatalf("media_status = %#v", got)
	}
	var topic string
	if err := db.QueryRow("SELECT topic FROM outbox WHERE state = 'pending'").Scan(&topic); err != nil {
		t.Fatal(err)
	}
	if topic != "media.ingest" {
		t.Fatalf("topic = %q", topic)
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got != nil {
		t.Fatal("guard/AI ran before media.ready")
	}
}

func TestGuardBindingsUseManifestOrder(t *testing.T) {
	plan := guardBindings(filepath.Join("..", "..", ".."))
	got := make([]string, 0, len(plan))
	for _, binding := range plan {
		got = append(got, binding.Code)
	}
	want := []string{"injection_guard", "profanity_filter", "ai_auto_off"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("guard plan = %v, want %v", got, want)
	}
}

func TestGuardAsyncBotFlagSelectsPlanOrLegacy(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		flags   string
		wantURL string
	}{
		{"default plan", `{}`, "/internal/v1/plugins/run"},
		{"canary legacy", `{"guard_async":false}`, "/internal/v1/features/inbound"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			service, db, _ := newMessagingTestService(t)
			service.BotRoot = filepath.Join("..", "..", "..")
			if _, err := db.Exec("UPDATE bots SET feature_flags_json = ? WHERE id = 'b1'", testCase.flags); err != nil {
				t.Fatal(err)
			}
			fake := &fakeGuard{result: map[string]any{"block_ai": false, "warn": nil, "reason": nil}}
			service.AI = fake
			if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
				"", "xin chào", "text", "", "", "wa-flag"); err != nil || status != "stored" {
				t.Fatalf("intake = %q/%v", status, err)
			}
			var payload string
			if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
				t.Fatal(err)
			}
			if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
				t.Fatalf("guard job: %v", err)
			}
			if fake.path != testCase.wantURL {
				t.Fatalf("guard called %q, want %q", fake.path, testCase.wantURL)
			}
		})
	}
}

func TestGuardVerdictReplayUsesLedgerWithoutCallingPython(t *testing.T) {
	service, db, _ := newMessagingTestService(t)
	fake := &fakeGuard{result: map[string]any{"block_ai": false, "warn": nil, "reason": nil}}
	service.AI = fake
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-ledger"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	if fake.calls != 1 {
		t.Fatalf("guard calls = %d, want 1", fake.calls)
	}
	var runs int
	var status string
	if err := db.QueryRow("SELECT COUNT(*), MAX(status) FROM plugin_runs WHERE run_key LIKE 'guard:inbound:%'").Scan(&runs, &status); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || status != store.PluginRunSucceeded {
		t.Fatalf("guard runs = %d/%s", runs, status)
	}
}

func TestGuardDownHoldsModelAndKeepsInbound(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	fake := &fakeGuard{err: &ai.Error{Status: 503, Code: "AI_DOWN", Retryable: true}}
	service.AI = fake
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-guard-down"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < guardFailureThreshold+1; attempt++ {
		if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err == nil {
			t.Fatal("guard failure was swallowed")
		}
	}
	if fake.calls != guardFailureThreshold {
		t.Fatalf("AI calls = %d, want %d", fake.calls, guardFailureThreshold)
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got != nil {
		t.Fatal("model job was enqueued while guard was down")
	}
	var messages int
	if err := db.QueryRow("SELECT COUNT(*) FROM messages WHERE platform_message_id = 'wa-guard-down'").Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("inbound messages = %d/%v", messages, err)
	}
	depth, _ := db.OutboxDepth()
	if depth["pending"] != 1 {
		t.Fatalf("guard row was not left pending: %#v", depth)
	}
}

func TestGuardCircuitOpensAfterRepeatedFailures(t *testing.T) {
	service, _, _ := newMessagingTestService(t)
	fake := &fakeGuard{err: &ai.Error{Status: 503, Code: "AI_DOWN", Retryable: true}}
	service.AI = fake
	for attempt := 0; attempt < guardFailureThreshold; attempt++ {
		if _, _, _, err := service.featureOnInbound("b1", "c1", "m1"); err == nil {
			t.Fatal("failure was swallowed")
		}
	}
	if _, _, _, err := service.featureOnInbound("b1", "c1", "m1"); err == nil {
		t.Fatal("open circuit did not fail closed")
	}
	if fake.calls != guardFailureThreshold {
		t.Fatalf("AI calls = %d, want %d (circuit did not short-circuit)", fake.calls, guardFailureThreshold)
	}
	var events int
	if err := service.DB.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'feature.guard_unavailable'").Scan(&events); err != nil || events != 1 {
		t.Fatalf("degraded events = %d/%v", events, err)
	}
}

func TestFeatureWarningUsesAtomicPlanOnce(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	status, message, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "tin xấu", "text", "", "", "wa-warning")
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	conversation, err := db.GetConversationByContact("b1", "contact-1")
	if err != nil || conversation == nil {
		t.Fatalf("conversation = %#v/%v", conversation, err)
	}
	bot, err := db.GetBot("b1")
	if err != nil || bot == nil {
		t.Fatalf("bot = %#v/%v", bot, err)
	}
	messageID := asString(message["id"])
	service.recordFeatureBlock(bot, conversation, messageID, "contact-1", "profanity_block", "Giữ lịch sự")
	service.recordFeatureBlock(bot, conversation, messageID, "contact-1", "profanity_block", "Giữ lịch sự")
	if got := q.Depth(queue.OutboundSend); got != 1 {
		t.Fatalf("warning send jobs = %d, want 1", got)
	}
	var planKind, body string
	if err := db.QueryRow("SELECT plan_kind, frozen_parts_json FROM reply_plans WHERE conversation_id = ?",
		conversation["id"]).Scan(&planKind, &body); err != nil {
		t.Fatal(err)
	}
	if planKind != "warning" {
		t.Fatalf("plan_kind = %q", planKind)
	}
	if !strings.Contains(body, "Giữ lịch sự") {
		t.Fatalf("frozen plan = %q", body)
	}
}

func TestBlockedGuardReplayEmitsWarningOnce(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	fake := &fakeGuard{result: map[string]any{"block_ai": true, "warn": "Giữ lịch sự", "reason": "profanity_block"}}
	service.AI = fake
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "tin xấu", "text", "", "", "wa-blocked-ledger"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if fake.calls != 1 {
		t.Fatalf("guard calls = %d, want 1", fake.calls)
	}
	if got := q.Depth(queue.OutboundSend); got != 1 {
		t.Fatalf("warning jobs = %d, want 1", got)
	}
	var plans int
	if err := db.QueryRow("SELECT COUNT(*) FROM reply_plans WHERE plan_kind = 'warning'").Scan(&plans); err != nil || plans != 1 {
		t.Fatalf("warning plans = %d/%v", plans, err)
	}
}

func TestGuardFailureFailsClosedWithoutModelJob(t *testing.T) {
	service, db, q := newMessagingTestService(t)
	fake := &fakeGuard{err: &ai.Error{Status: 503, Code: "AI_DOWN", Retryable: true}}
	service.AI = fake
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-fail-closed"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'inbound.guard'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err == nil {
		t.Fatal("guard failure was swallowed")
	}
	if got := q.Get(queue.AIReply, 50*time.Millisecond); got != nil {
		t.Fatal("model job was enqueued after an unavailable guard")
	}
	depth, _ := db.OutboxDepth()
	if depth["pending"] != 1 {
		t.Fatalf("guard row was not left pending: %#v", depth)
	}
}

func TestInboundDisplayChargesOncePerStoredMessage(t *testing.T) {
	service, db, _ := newMessagingTestService(t)
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_owner", Username: "owner", DisplayName: "Owner",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u_owner' WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	status, message, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-charge-1")
	if err != nil || status != "stored" {
		t.Fatalf("IntakeInbound = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE state = 'pending'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("HandleOutboxJob: %v", err)
	}
	if balance, err := db.TokenBalance("u_owner"); err != nil || balance != 49.5 {
		t.Fatalf("balance = %v/%v, want 49.5", balance, err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if balance, err := db.TokenBalance("u_owner"); err != nil || balance != 49.5 {
		t.Fatalf("balance after replay = %v/%v, want 49.5", balance, err)
	}
	status, duplicate, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-charge-1")
	if err != nil || status != "duplicate" || duplicate["id"] != message["id"] {
		t.Fatalf("duplicate intake = %q/%v", status, err)
	}
	var charges int
	if err := db.QueryRow("SELECT COUNT(*) FROM token_ledger WHERE reason = 'inbound_display'").Scan(&charges); err != nil {
		t.Fatal(err)
	}
	if charges != 1 {
		t.Fatalf("inbound_display ledger rows = %d, want 1", charges)
	}
}

func TestInboundDisplaySkipsAdminOwner(t *testing.T) {
	service, db, _ := newMessagingTestService(t)
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_admin", Username: "admin", DisplayName: "Admin",
		PasswordHash: "x", Role: "admin", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u_admin' WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-admin"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE state = 'pending'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	var charges int
	if err := db.QueryRow("SELECT COUNT(*) FROM token_ledger WHERE reason = 'inbound_display'").Scan(&charges); err != nil {
		t.Fatal(err)
	}
	if charges != 0 {
		t.Fatalf("admin was charged %d times", charges)
	}
}

func TestInboundDisplayUsesAdminPrice(t *testing.T) {
	features.SetTokenPrices(features.DefaultReplyBaseTokenCost, map[string]float64{"inbound_display": 0.2})
	defer features.ResetTokenPrices()
	service, db, _ := newMessagingTestService(t)
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_custom", Username: "custom", DisplayName: "Custom",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u_custom' WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	if status, _, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-custom-price"); err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE state = 'pending'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if balance, err := db.TokenBalance("u_custom"); err != nil || balance != 49.8 {
		t.Fatalf("balance = %v/%v, want 49.8 (admin price 0.2)", balance, err)
	}
}

func TestInboundDisplayZeroBalanceStillShowsMessage(t *testing.T) {
	service, db, _ := newMessagingTestService(t)
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_poor", Username: "poor", DisplayName: "Poor",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConsumeTokens("u_poor", "drain", 50, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u_poor' WHERE id = 'b1'"); err != nil {
		t.Fatal(err)
	}
	status, message, err := service.IntakeInbound("whatsapp", "wa-msg", "contact-1", "Khách",
		"", "xin chào", "text", "", "", "wa-poor")
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	var payload string
	if err := db.QueryRow("SELECT payload_json FROM outbox WHERE state = 'pending'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleOutboxJob("inbound.guard", []byte(payload)); err != nil {
		t.Fatalf("zero balance must not fail the guard job: %v", err)
	}
	if message == nil {
		t.Fatal("message lost")
	}
	if balance, err := db.TokenBalance("u_poor"); err != nil || balance != 0 {
		t.Fatalf("balance = %v/%v, want 0", balance, err)
	}
	events, err := db.ListEvents(store.EventFilter{Type: "billing.inbound_insufficient", Limit: 10, AllowAll: true})
	if err != nil || len(events) != 1 {
		t.Fatalf("warning events = %d/%v, want 1", len(events), err)
	}
}
