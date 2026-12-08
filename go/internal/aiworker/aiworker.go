// Package aiworker consumes the inbound and ai:reply queues and turns one
// inbound message into an automatic reply.
//
// Python used to do this inside AIWorker: read the queue, build the prompt,
// call the provider, persist the reply and enqueue the send. In the Go control
// plane the AI decision is delegated to the Python AI service over loopback
// (AI_SERVICE_CONTRACT.md) and Go keeps every database write: it persists the
// reply messages, enqueues outbound:send and publishes the SSE events.
package aiworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/hooks"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// queues lists the queues in the order a worker polls them. ai:reply first so a
// hand-off from the API never waits behind inbound traffic.
var queues = []string{
	queue.AIReply,
	queue.InboundZalo,
	queue.InboundMessenger,
	queue.InboundWhatsApp,
}

const (
	// maxReplyAge stops an automatic answer to a message that was received long
	// ago while the app/bot was off. Replaying the backlog on every start used
	// to send hour-old replies to customers.
	maxReplyAge = 30 * time.Minute
	// maxReplyRunes is a hard per-message cap: a model that echoes the whole
	// product catalogue must never turn into a 20k-character WhatsApp message.
	maxReplyRunes = 4000
	// maxReplyTotalRunes bounds a multi_send plan without rejecting a legitimate
	// three- or four-part answer whose individual bubbles are short.
	maxReplyTotalRunes = 8000
)

// ReplyClient is the AI service surface the worker needs.
type ReplyClient interface {
	GenerateReply(ctx context.Context, botID, conversationID, messageID string) (*ai.ReplyResult, error)
	Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error)
}

// SecretReplyClient is implemented by clients that can carry server-side
// plugin capabilities in the loopback request without persisting them.
type SecretReplyClient interface {
	GenerateReplyWithSecrets(ctx context.Context, botID, conversationID, messageID string,
		pluginSecrets map[string]string) (*ai.ReplyResult, error)
}

// Worker runs N consumer goroutines.
type Worker struct {
	DB       *store.DB
	Hub      *realtime.Hub
	Queue    *queue.Queue
	AI       ReplyClient
	Features *features.Registry
	Hooks    *hooks.Runner
	Secrets  *secrets.Store
	Logger   *slog.Logger
	Workers  int
	Timeout  time.Duration

	stop      chan struct{}
	stopOnce  sync.Once
	wg        sync.WaitGroup
	summaryWG sync.WaitGroup
	limiter   botSemaphores
	turns     *turnLocks
	turnOnce  sync.Once
}

func (w *Worker) turnLocks() *turnLocks {
	w.turnOnce.Do(func() {
		if w.turns == nil {
			w.turns = newTurnLocks()
		}
	})
	return w.turns
}

// staleAIBatch rejects an older queue copy after a newer retry was written to
// the outbox, or after a terminal outcome acknowledged the row.
func (w *Worker) staleAIBatch(job *queue.Job) (stale, acknowledge bool) {
	row, err := w.DB.OutboxByDedupe("ai:" + job.MessageID)
	if err != nil || row == nil {
		return false, false
	}
	switch jsonx.AsString(row["state"]) {
	case "done":
		return true, true
	case "pending", "processing":
	default:
		return false, false
	}
	var durable queue.Job
	if err := json.Unmarshal([]byte(jsonx.AsString(row["payload_json"])), &durable); err != nil {
		return false, false
	}
	return durable.Attempt > job.Attempt, false
}

// New builds a worker with the Python defaults (two consumer threads, 120 s
// deadline).
func New(db *store.DB, hub *realtime.Hub, jobs *queue.Queue, client ReplyClient, logger *slog.Logger) *Worker {
	return &Worker{
		DB: db, Hub: hub, Queue: jobs, AI: client, Logger: logger,
		Hooks:   hooks.NewRunner(),
		Workers: 2, Timeout: 120 * time.Second, stop: make(chan struct{}),
	}
}

// RequeueBacklog recovers the unanswered inbound messages of a bot that just
// reconnected. Without it, every message received while the bot was offline was
// left at state=needs_reply forever. Only messages newer than maxReplyAge are
// requeued: replaying an hours-old backlog on every app start sent stale
// replies to customers. Blocked conversations are included on purpose: the
// worker skips the customer-facing reply but still refreshes the customer-care
// suggestion batch.
func (w *Worker) RequeueBacklog(botID string) {
	if w.Queue == nil || w.DB == nil {
		return
	}
	bot, err := w.DB.GetBot(botID)
	if err != nil || bot == nil || !boolValue(bot["enabled"]) || !boolValue(bot["ai_enabled"]) {
		return
	}
	rows, err := w.DB.Query(`
		SELECT c.id AS conversation_id, m.id AS message_id, c.contact_id, m.created_at
		FROM conversations c
		JOIN messages m ON m.id = (
			SELECT id FROM messages WHERE conversation_id = c.id
			ORDER BY created_at DESC LIMIT 1
		)
		WHERE c.bot_id = ? AND c.state = 'needs_reply'
		  AND m.direction = 'inbound'`, botID)
	if err != nil {
		return
	}
	cutoff := time.Now().UTC().Add(-maxReplyAge)
	skipped := 0
	for _, row := range rows {
		createdAt, parseErr := time.Parse(time.RFC3339Nano, jsonx.AsString(row["created_at"]))
		if parseErr != nil || createdAt.Before(cutoff) {
			skipped++
			continue
		}
		job := &queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      jsonx.AsString(row["message_id"]),
			ConversationID: jsonx.AsString(row["conversation_id"]),
			BotID:          botID,
			ContactID:      jsonx.AsString(row["contact_id"]),
			Queue:          queue.AIReply,
			Attempt:        1,
		}
		// Re-open the durable hint: a previous terminal failure may have marked
		// it done, but a reconnect is an explicit request to try the backlog.
		if err := w.DB.OutboxReset("ai.reply", "ai:"+job.MessageID, job, time.Now().UTC()); err != nil {
			continue
		}
		w.Queue.Put(job)
	}
	if skipped > 0 {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.backlog_skipped", "info",
			"Bỏ qua "+strconv.Itoa(skipped)+" hội thoại có tin nhắn cũ hơn "+
				strconv.Itoa(int(maxReplyAge.Minutes()))+" phút khi khôi phục kết nối; không tự trả lời tin cũ.")
	}
}

// Start launches the consumer goroutines.
func (w *Worker) Start() {
	if w.AI == nil || w.Queue == nil || w.DB == nil {
		return
	}
	if w.Workers <= 0 {
		w.Workers = 2
	}
	for index := 0; index < w.Workers; index++ {
		w.wg.Add(1)
		go w.loop()
	}
}

// Stop waits for in-flight jobs to finish.
func (w *Worker) Stop() {
	w.stopOnce.Do(func() { close(w.stop) })
	w.wg.Wait()
	// chat_summary runs in the background with its own timeout; give it a
	// bounded grace period so shutdown stays responsive even with a slow
	// provider, but do not close the database under a typical summary write.
	done := make(chan struct{})
	go func() {
		w.summaryWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(summaryShutdownWait):
		w.log().Warn("ai.summary.shutdown_timeout", "wait", summaryShutdownWait.String())
	}
}

func (w *Worker) loop() {
	defer w.wg.Done()
	for {
		select {
		case <-w.stop:
			return
		default:
		}
		job := w.nextJob()
		if job == nil {
			continue
		}
		w.process(job)
	}
}

func (w *Worker) nextJob() *queue.Job {
	for _, name := range queues {
		select {
		case <-w.stop:
			return nil
		default:
		}
		if job := w.Queue.Get(name, 150*time.Millisecond); job != nil {
			return job
		}
	}
	return nil
}

func (w *Worker) runCode(ctx context.Context, hook, code string, exec hooks.Executor) {
	var manifests []features.Manifest
	if w.Features != nil {
		manifests = w.Features.Load()
	}
	_, _ = w.Hooks.RunCode(ctx, manifests, hook, code, exec)
}

func (w *Worker) process(job *queue.Job) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.log().Error("ai.job.panic", "job_id", job.JobID, "error", jsonx.AsString(recovered))
		}
	}()
	// Inbound jobs were already persisted by the messaging service (which also
	// queues the matching ai:reply job); draining them here keeps the queue
	// empty without answering the same message twice.
	if job.Queue != queue.AIReply {
		return
	}
	// Do not acknowledge the durable row up front. A coalesce/requeue/error
	// return must stay replayable; only a terminal outcome or a committed
	// successor job acknowledges the row.
	ack := func() { _ = w.DB.OutboxDoneByDedupe("ai:" + job.MessageID) }
	if stale, acknowledge := w.staleAIBatch(job); stale {
		if acknowledge {
			ack()
		}
		return
	}
	message, err := w.DB.GetMessageRaw(job.MessageID)
	if err != nil || message == nil {
		ack()
		return
	}
	conversationID := jsonx.AsString(message["conversation_id"])
	conversation, err := w.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		ack()
		return
	}
	botID := jsonx.AsString(conversation["bot_id"])
	bot, err := w.DB.GetBotRaw(botID)
	if err != nil || bot == nil {
		ack()
		return
	}
	resolved := w.resolveFeatures(bot)
	coalesceSeconds := features.CoalesceWindowSeconds(resolved)
	generation, _ := w.DB.ConversationAIGeneration(conversationID)

	// A disabled bot must never answer, even if an old job survived in the
	// outbox. Do not schedule a retry: the operator turned it off on purpose.
	if !boolValue(bot["enabled"]) {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_skipped", "info",
			"Bỏ qua job AI cho tin "+job.MessageID+" vì bot đang tắt.")
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		ack()
		return
	}

	// Do not answer a message that waited too long. This is the last line of
	// defence against a restart replaying an hour-old backlog or a provider
	// outage retrying the same message forever.
	if createdAt, parseErr := time.Parse(time.RFC3339Nano, jsonx.AsString(message["created_at"])); parseErr == nil &&
		time.Since(createdAt) > maxReplyAge {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.reply_expired", "info",
			"Bỏ qua trả lời tự động cho tin "+job.MessageID+" vì tin đã cũ hơn "+
				strconv.Itoa(int(maxReplyAge.Minutes()))+" phút.")
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		ack()
		return
	}

	// The bot may have gone offline between the enqueue and this job.
	if state := jsonx.AsString(bot["activity_status"]); state != "running" ||
		jsonx.AsString(bot["login_status"]) != "connected" {
		severity := "info"
		description := "Bỏ qua job AI cho tin " + job.MessageID + " vì bot " + state + "/" +
			jsonx.AsString(bot["login_status"]) + "."
		if state == "running" {
			severity = "warning"
			description += " Bot đang chạy nhưng chưa kết nối nền tảng; sẽ trả lời lại khi kết nối khôi phục."
		}
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_skipped", severity, description)
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		// The durable outbox row is only the crash-recovery hint: the queue
		// retry below and RequeueBacklog after reconnect own redelivery. Leaving
		// it unacknowledged replayed it every 60 seconds for as long as the bot
		// stayed offline (the lease expired each time).
		ack()
		// The previous code promised "sẽ trả lời lại khi kết nối khôi phục"
		// but never retried. Retry with backoff, and RequeueBacklog covers a
		// reconnect that happens after the last retry.
		if job.Attempt < 5 {
			retry := *job
			retry.JobID = jsonx.NewID("j")
			retry.Attempt = job.Attempt + 1
			retry.Queue = queue.AIReply
			w.Queue.PutDelayed(&retry, 30)
		}
		return
	}
	if jsonx.AsString(conversation["thread_type"]) == "group" {
		if enabled, requireAt := features.GroupMentionConfig(resolved); enabled {
			mentioned := false
			w.runCode(context.Background(), "inbound.pre_ai", "group_mention",
				func(context.Context, features.PlanBinding) (any, error) {
					mentioned = features.MessageMentions(jsonx.AsString(message["body"]), requireAt,
						jsonx.AsString(bot["name"]), jsonx.AsString(bot["phone"]))
					return mentioned, nil
				})
			if !mentioned {
				_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.group_no_mention", "info",
					"Bỏ qua tin nhóm vì bot không được nhắc tên.")
				_ = w.DB.SetConversationState(conversationID, "needs_reply")
				ack()
				return
			}
		}
	}
	if jsonx.AsString(bot["platform"]) == "messenger" {
		if deadline, parseErr := time.Parse(time.RFC3339Nano, jsonx.AsString(conversation["window_expires_at"])); parseErr == nil && time.Now().After(deadline) {
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.window_expired", "warning",
				"Bỏ qua trả lời tự động: đã quá 24 giờ kể từ tin cuối của khách Messenger.")
			_ = w.DB.SetConversationState(conversationID, "window_expired")
			ack()
			return
		}
	}
	// One automatic reply per inbound message.
	if existing, err := w.DB.FindOutboundReply(job.MessageID); err == nil && existing != nil {
		_ = w.DB.SetConversationState(conversationID, "replied")
		w.publish(botID, "message.replied", map[string]any{
			"message_id":        job.MessageID,
			"reply_message_id":  jsonx.AsString(existing["id"]),
			"provider_used":     jsonx.AsString(existing["provider_used"]),
			"already_responded": true,
		})
		ack()
		return
	}

	// A human operator replied while the job was queued: stay silent.
	if takenOver(w.DB, conversationID, jsonx.AsString(message["created_at"])) {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.yielded_to_operator", "info",
			"AI nhường cho người vận hành, hủy phản hồi cho tin "+job.MessageID+".")
		ack()
		return
	}

	// message_coalesce: wait min(window_seconds, 6s) so a customer typing
	// several lines gets one answer. If a newer unanswered inbound arrived,
	// that newer job answers and this one just keeps the state retryable.
	coalesced := false
	w.runCode(context.Background(), "inbound.pre_ai", "message_coalesce",
		func(context.Context, features.PlanBinding) (any, error) {
			coalesced = w.coalesce(job, conversationID, resolved)
			return coalesced, nil
		})
	if coalesced {
		return
	}

	// One AI turn per conversation. The outbox and the in-process queue can
	// deliver the same message twice, and a customer can send another line while
	// a slow provider call is running. The loser re-queues instead of calling the
	// provider, so a batch is never answered concurrently.
	turnKey := aiTurnKey(botID, conversationID)
	if wait, ok := w.turnLocks().acquire(turnKey); !ok {
		delay := wait
		if delay <= 0 || delay > 10*time.Second {
			delay = 5 * time.Second
		}
		retry := *job
		retry.JobID = jsonx.NewID("j")
		retry.Queue = queue.AIReply
		w.Queue.PutDelayed(&retry, delay.Seconds())
		return
	}
	defer w.turnLocks().release(turnKey)
	if stale, acknowledge := w.staleAIBatch(job); stale {
		if acknowledge {
			ack()
		}
		return
	}
	// Protect the outbox row from the dispatcher while this worker owns the turn.
	_ = w.DB.OutboxExtendLeaseByDedupe("ai:"+job.MessageID, time.Now().UTC().Add(aiTurnLockTTL))

	// The winning duplicate (or a newer inbound) may have moved the conversation
	// while this job waited for the turn lock. Only yield when coalescing is on;
	// disabling message_coalesce deliberately restores per-message replies.
	if coalesceSeconds > 0 {
		if newest, err := w.DB.NewestUnansweredInbound(conversationID); err == nil && newest != nil {
			if shouldYieldToNewer(job.MessageID, jsonx.AsString(newest["id"])) {
				_ = w.DB.SetConversationState(conversationID, "needs_reply")
				ack()
				return
			}
		}
	}
	if existing, err := w.DB.FindOutboundReply(job.MessageID); err == nil && existing != nil {
		_ = w.DB.SetConversationState(conversationID, "replied")
		w.publish(botID, "message.replied", map[string]any{
			"message_id":        job.MessageID,
			"reply_message_id":  jsonx.AsString(existing["id"]),
			"provider_used":     jsonx.AsString(existing["provider_used"]),
			"already_responded": true,
		})
		ack()
		return
	}
	if takenOver(w.DB, conversationID, jsonx.AsString(message["created_at"])) {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.yielded_to_operator", "info",
			"AI nhường cho người vận hành, hủy phản hồi cho tin "+job.MessageID+".")
		ack()
		return
	}
	// Capture the generation after the wait: a message that arrived during
	// coalescing must make this answer stale instead of answering old context.
	generation, _ = w.DB.ConversationAIGeneration(conversationID)

	// "Chặn AI" is a chat/auto-reply switch, not a customer-care switch. A
	// blocked turn still runs reply_suggestions (one coalesced, token-charged
	// AI call), but never generates or sends a customer-facing reply.
	if blocked, reason := w.autoReplyBlocked(bot, conversation); blocked {
		if entry, ok := resolved["reply_suggestions"]; ok && entry.Enabled {
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.chat_blocked_suggestions", "info",
				"Chat tự động bị chặn ("+autoReplyBlockedLabel(reason)+"); vẫn tạo gợi ý chăm sóc khách hàng cho tin "+job.MessageID+".")
			w.maybeGenerateSuggestions(job, bot, conversation, resolved)
		} else {
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_blocked", "info",
				"Bỏ qua auto-reply cho tin "+job.MessageID+" ("+autoReplyBlockedLabel(reason)+"); plugin gợi ý chưa bật.")
		}
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		ack()
		return
	}

	timeout := w.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// ai_concurrency: cap concurrent GenerateReply calls per bot. The release
	// is deferred so every return path (error, panic, timeout) frees the slot.
	limit := features.AIConcurrencyLimit(resolved)
	w.runCode(ctx, "ai.pre_prompt", "ai_concurrency",
		func(context.Context, features.PlanBinding) (any, error) {
			limit = features.AIConcurrencyLimit(resolved)
			return limit, nil
		})
	// The plan cap is enforced here as well as at save time: a bot can keep an
	// older max_concurrent=4 config after its owner downgrades, and a direct
	// API write must not exceed the plan either.
	if ownerID := jsonx.AsString(bot["owner_id"]); ownerID != "" && w.DB != nil {
		if _, _, planLimits, err := w.DB.PlanForUser(ownerID); err == nil {
			limit = clampAIConcurrency(limit, planLimits.AILanes)
		}
	}
	release, acquired := w.limiter.acquire(ctx, w.stop, botID, limit)
	if !acquired {
		w.log().Warn("ai.concurrency.wait_cancelled", "job_id", job.JobID,
			"bot_id", botID, "message_id", job.MessageID)
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		// Keep the turn retryable instead of dropping it: the slot only stays
		// busy for as long as the provider call in front of it.
		if job.Attempt < 5 {
			retry := *job
			retry.JobID = jsonx.NewID("j")
			retry.Attempt = job.Attempt + 1
			retry.Queue = queue.AIReply
			w.Queue.PutDelayed(&retry, 30)
		}
		return
	}
	defer release()
	ownerID := jsonx.AsString(bot["owner_id"])
	// Price the whole turn before calling the provider so a configured price
	// above the remaining balance never burns an AI call that cannot be billed.
	replyCost := features.ReplyBaseCost()
	hasImage := false
	if rows, listErr := w.DB.ListUnansweredInbound(conversationID); listErr == nil {
		hasImage = unansweredHasImage(rows)
	}
	if w.Features != nil {
		// resolveFeatures already disabled suite plugins for owners without the
		// AI-suite entitlement, so the enabled set contains only plugins that
		// really run. Charge every enabled plugin on every reply, including
		// always-on safety plugins such as injection_guard.
		replyCost += w.Features.ResolvedPluginTokenCost(resolved, hasImage)
	}
	// Admins are billed like every other owner: a zero balance must stop the
	// call before the provider is invoked.
	if ownerID != "" {
		balance, balanceErr := w.DB.TokenBalance(ownerID)
		if balanceErr != nil {
			// Fail closed: an unreadable balance must not turn into a free
			// AI call (e.g. the owner row disappeared mid-flight).
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "billing.balance_read_failed", "warning",
				"Bỏ qua trả lời tự động cho tin "+job.MessageID+" vì không đọc được số dư token.")
			_ = w.DB.SetConversationState(conversationID, "needs_reply")
			ack()
			return
		}
		if replyCost > 0 && balance < replyCost {
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "billing.insufficient_tokens", "warning",
				"Không trả lời tự động vì tài khoản không đủ "+formatTokenBalance(replyCost)+" token cho lượt này.")
			_ = w.DB.SetConversationState(conversationID, "needs_reply")
			ack()
			return
		}
		if conversation, convErr := w.DB.GetConversation(conversationID); convErr == nil {
			blocked, blockErr := w.DB.CustomerBlocked(ownerID, jsonx.AsString(conversation["platform"]), jsonx.AsString(conversation["contact_id"]))
			if blockErr == nil && blocked {
				_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "billing.customer_limit", "warning",
					"Không trả lời tự động vì đã đạt giới hạn tổng số khách của gói.")
				_ = w.DB.SetConversationState(conversationID, "needs_reply")
				ack()
				return
			}
		}
	}
	result, err := w.generateReply(ctx, botID, conversationID, job.MessageID)
	if err != nil {
		code := "AI_UNAVAILABLE"
		var serviceErr *ai.Error
		if asError(err, &serviceErr) && serviceErr.Code != "" {
			code = serviceErr.Code
		}
		w.fail(job, botID, code, err.Error(), aiErrorRetryable(err), ack)
		return
	}
	if result == nil || !result.OK {
		code := "AI_UNAVAILABLE"
		messageText := "AI service không trả về kết quả."
		retryable := result == nil
		if result != nil && result.ErrorCode != "" {
			code = result.ErrorCode
			messageText = result.Message
			retryable = result.Retryable
		}
		w.fail(job, botID, code, messageText, retryable, ack)
		return
	}
	replies := replyBodies(result.Result)
	// Re-check the switch after the provider call: the operator can turn AI (or
	// the whole bot) off while a slow generation is in flight. The bot row read
	// at the start of process() is then stale, and the old code still committed
	// and sent the reply.
	if blocked, reason := w.replyStillBlocked(botID, conversationID); blocked {
		w.dropReply(job, botID, conversationID, reason)
		ack()
		return
	}
	if maxPart, total := replyRuneStats(replies); maxPart > maxReplyRunes || total > maxReplyTotalRunes {
		w.dropReply(job, botID, conversationID, "reply_too_long")
		ack()
		return
	}

	// A later attempt succeeded: clear the transient error left by an earlier
	// retry so operators do not see a stale failure on the inbound message.
	_, _ = w.DB.Exec("UPDATE messages SET send_error_code = NULL, send_error_message = NULL, "+
		"updated_at = ? WHERE id = ?", jsonx.Now(), job.MessageID)

	// A newer inbound message bumped ai_generation while the provider was
	// thinking. Skip this stale answer; the newer job owns the context.
	if current, genErr := w.DB.ConversationAIGeneration(conversationID); genErr == nil && current != generation {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.reply_stale", "info",
			"Bỏ qua câu trả lời cũ vì khách đã gửi tin mới hơn.")
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		ack()
		return
	}

	if len(replies) > 0 && ownerID != "" {
		// replyCost was computed before the provider call with the runtime-resolved
		// entries, so suite/image surcharges match the configuration at intake.
		charge, chargeErr := w.DB.ConsumeTokens(ownerID, "reply:"+job.MessageID, replyCost, "ai_reply")
		if chargeErr == store.ErrInsufficientTokens {
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "billing.insufficient_tokens", "warning",
				"Không gửi câu trả lời vì tài khoản vừa hết token AI.")
			_ = w.DB.SetConversationState(conversationID, "needs_reply")
			ack()
			return
		}
		if chargeErr != nil {
			w.log().Warn("billing.charge_failed", "bot_id", botID, "message_id", job.MessageID,
				"error", chargeErr.Error())
		} else if !charge.Already && replyCost > 0 {
			amount := strings.ReplaceAll(strconv.FormatFloat(replyCost, 'f', -1, 64), ".", ",")
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "billing.token_charged", "info",
				"Đã trừ "+amount+" token cho lượt trả lời AI. Số dư còn "+formatTokenBalance(charge.Balance)+".")
		}
	}

	state := jsonx.AsString(result.Result["state"])
	if len(replies) == 0 {
		// Normal no-reply outcome (ai_off, blocked, operator takeover,
		// already_replied). Trust the service's state, and never invent one.
		if store.ConversationStates[state] {
			_ = w.DB.SetConversationState(conversationID, state)
		}
		if language := jsonx.AsString(result.Result["language"]); language != "" {
			_ = w.DB.SetConversationLanguage(conversationID, language)
		}
		// The operator still needs suggestions when auto-reply is off or the
		// contact is blocked; this path has no customer reply to delay.
		w.maybeGenerateSuggestions(job, bot, conversation, resolved)
		ack()
		return
	}
	if !store.ConversationStates[state] {
		state = "replied"
	}

	provider := result.Provider
	if provider == "" {
		provider = jsonx.AsString(result.Result["provider"])
	}
	latency := result.LatencyMS
	if latency == 0 {
		latency = asInt(result.Result["latency_ms"])
	}
	now := jsonx.Now()
	ids := make([]string, 0, len(replies))
	parts := make([]store.ReplyPlanPart, 0, len(replies))
	for _, reply := range replies {
		messageID := jsonx.NewID("m")
		contentType := reply.ContentType
		if contentType == "" {
			contentType = "text"
		}
		parts = append(parts, store.ReplyPlanPart{
			MessageID:    messageID,
			Body:         reply.Body,
			ContentType:  contentType,
			DelaySeconds: reply.DelaySeconds,
		})
		ids = append(ids, messageID)
	}
	// send_image is part of the same plan: an image failure rolls back the
	// whole reply instead of leaving a text without its product images.
	imageParts := []store.ReplyPlanPart(nil)
	w.runCode(ctx, "ai.post_reply", "send_image",
		func(context.Context, features.PlanBinding) (any, error) {
			imageParts = w.productImageParts(botID, joinReplyBodies(replies), resolved)
			return imageParts, nil
		})
	parts = append(parts, imageParts...)
	plan, err := w.DB.CommitReplyPlan(store.ReplyPlanParams{
		BotID:            botID,
		ConversationID:   conversationID,
		SourceMessageID:  job.MessageID,
		SourceGeneration: generation,
		PlanKind:         "reply",
		ConfigRevision:   jsonx.AsString(bot["plugins_revision"]),
		ProviderUsed:     provider,
		LatencyMS:        latency,
		Parts:            parts,
		Now:              now,
	})
	if errors.Is(err, store.ErrReplyPlanStale) {
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.reply_stale", "info",
			"Bỏ qua câu trả lời cũ vì khách đã gửi tin mới hơn.")
		_ = w.DB.SetConversationState(conversationID, "needs_reply")
		ack()
		return
	}
	if err != nil {
		// Another worker may have answered the same message between our check
		// and this transaction; the unique reply/plan constraint is the fence.
		if existing, lookupErr := w.DB.FindOutboundReply(job.MessageID); lookupErr == nil && existing != nil {
			w.log().Warn("ai.reply.duplicate_ignored", "job_id", job.JobID,
				"message_id", job.MessageID)
			ack()
			return
		}
		w.log().Error("ai.reply.persist_failed", "job_id", job.JobID,
			"conversation_id", conversationID, "error", err.Error())
		w.fail(job, botID, "INTERNAL_ERROR", "Không lưu được câu trả lời của AI.", false, ack)
		return
	}
	if !plan.Created {
		w.log().Warn("ai.reply.plan_duplicate_ignored", "job_id", job.JobID,
			"message_id", job.MessageID, "plan_id", plan.PlanID)
		ack()
		return
	}
	for index, part := range parts {
		body := part.Body
		messageID := part.MessageID
		previewText := truncate(body, 120)
		if part.ContentType == "image" {
			previewText = "[image]"
		}
		w.publish(botID, "message.created_outbound", map[string]any{
			"message_id":      messageID,
			"conversation_id": conversationID,
			"source":          "bot",
			"body_preview":    previewText,
		})
		jobOut := &queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      messageID,
			ConversationID: conversationID,
			BotID:          botID,
			ContactID:      jsonx.AsString(conversation["contact_id"]),
			Queue:          queue.OutboundSend,
		}
		// multi_send computes delay_seconds per part. The sender also measures
		// the pause from the previous part's finish, because typing can make
		// this queued deadline elapse before the previous part is sent.
		if index > 0 && part.DelaySeconds > 0 {
			w.Queue.PutDelayed(jobOut, float64(part.DelaySeconds))
		} else {
			w.Queue.Put(jobOut)
		}
	}
	_ = w.DB.TouchConversation(conversationID, false)
	_ = w.DB.SetConversationState(conversationID, state)
	if language := jsonx.AsString(result.Result["language"]); language != "" {
		_ = w.DB.SetConversationLanguage(conversationID, language)
	}
	w.publish(botID, "message.replied", map[string]any{
		"message_id":        job.MessageID,
		"reply_message_id":  ids[0],
		"reply_message_ids": ids,
		"provider_used":     provider,
		"latency_ms":        latency,
	})
	// text/image parts, their actions and the plan were committed atomically
	// above; send_image no longer inserts after the plan.
	// chat_summary refreshes asynchronously; a provider failure only logs.
	w.maybeRefreshSummary(botID, conversationID, resolved)
	// Suggestions run after the reply was queued, so the customer is not kept
	// waiting. The plugin owns its separate 1-token charge.
	w.maybeGenerateSuggestions(job, bot, conversation, resolved)
	ack()
}

// fail records an AI failure without turning the customer's inbound message
// into a failed outbound send: send_status drives the "Gửi lại" action, which
// only makes sense for a message this bot tried to send.
const maxAIRetryAttempts = 4

// aiRetryDelay returns the backoff for the current attempt. The first failure
// retries after 2s, then 5s, then 15s; the fourth attempt is terminal.
func aiRetryDelay(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 2 * time.Second
	case 2:
		return 5 * time.Second
	case 3:
		return 15 * time.Second
	default:
		return 30 * time.Second
	}
}

func aiErrorRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var serviceErr *ai.Error
	if errors.As(err, &serviceErr) {
		return serviceErr.Retryable
	}
	// Transport errors, timeouts and malformed 5xx replies are transient.
	return true
}

func (w *Worker) fail(job *queue.Job, botID, code, detail string, retryable bool, ack func()) {
	_ = w.DB.SetConversationState(job.ConversationID, "needs_reply")
	now := jsonx.Now()
	storedDetail := detail
	if retryable && job.Attempt < maxAIRetryAttempts {
		storedDetail = detail + " (sẽ thử lại)"
	}
	_, _ = w.DB.Exec(
		"UPDATE messages SET send_status = CASE WHEN direction = 'outbound' THEN 'failed' ELSE send_status END, "+
			"send_error_code = ?, send_error_message = ?, updated_at = ? WHERE id = ?",
		code, truncate(storedDetail, 300), now, job.MessageID)
	if retryable && job.Attempt < maxAIRetryAttempts {
		delay := aiRetryDelay(job.Attempt)
		retry := *job
		retry.JobID = jsonx.NewID("j")
		retry.Attempt = job.Attempt + 1
		retry.Queue = queue.AIReply
		visibleAt := time.Now().UTC().Add(delay)
		if err := w.DB.OutboxEnqueue("ai.reply", "ai:"+job.MessageID, &retry, visibleAt); err != nil {
			// Without a durable successor an outbox row would replay forever.
			ack()
			_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_failed", "error",
				"Không lên lịch được lần thử AI tiếp theo cho tin "+job.MessageID+": "+truncate(err.Error(), 200))
			w.log().Error("ai.job.retry_schedule_failed", "job_id", job.JobID,
				"message_id", job.MessageID, "bot_id", botID, "error", err.Error())
			return
		}
		w.Queue.PutDelayed(&retry, delay.Seconds())
		_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_retry", "warning",
			"AI tạm lỗi với tin "+job.MessageID+" ("+code+"); thử lại sau "+
				strconv.Itoa(int(delay/time.Second))+" giây (lần "+strconv.Itoa(retry.Attempt)+"/"+
				strconv.Itoa(maxAIRetryAttempts)+").")
		w.log().Warn("ai.job.retry_scheduled", "job_id", job.JobID, "message_id", job.MessageID,
			"bot_id", botID, "attempt", retry.Attempt, "delay_seconds", int(delay/time.Second), "error_code", code)
		return
	}
	ack()
	_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.job_failed", "error",
		"AI không trả lời được tin "+job.MessageID+" ("+code+"): "+truncate(detail, 200))
	w.log().Error("ai.job.failed", "job_id", job.JobID, "message_id", job.MessageID,
		"bot_id", botID, "error_code", code)
}

func (w *Worker) publish(botID, event string, data map[string]any) {
	if w.Hub == nil {
		return
	}
	w.Hub.Publish(event, &botID, "info", data)
}

func (w *Worker) log() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

type replyPart struct {
	Body         string
	ContentType  string
	DelaySeconds int
}

// replyBodies reads the contract's `replies` array, tolerating a plain string.
func unansweredHasImage(rows []store.Row) bool {
	for _, row := range rows {
		contentType := strings.ToLower(jsonx.AsString(row["content_type"]))
		hasMedia := strings.TrimSpace(jsonx.AsString(row["media_ref"])) != ""
		if hasMedia && (contentType == "image" || contentType == "sticker" || strings.HasPrefix(contentType, "image/")) {
			return true
		}
	}
	return false
}

func replyBodies(result map[string]any) []replyPart {
	raw, _ := result["replies"].([]any)
	out := make([]replyPart, 0, len(raw))
	for _, item := range raw {
		switch typed := item.(type) {
		case map[string]any:
			body := strings.TrimSpace(jsonx.AsString(typed["body"]))
			if body == "" {
				continue
			}
			out = append(out, replyPart{
				Body:         body,
				ContentType:  defaultString(typed["content_type"], "text"),
				DelaySeconds: asInt(typed["delay_seconds"]),
			})
		case string:
			body := strings.TrimSpace(typed)
			if body != "" {
				out = append(out, replyPart{Body: body, ContentType: "text"})
			}
		}
	}
	return out
}

// clampAIConcurrency applies the owner's plan lane cap on top of the per-bot
// plugin setting. lanes < 0 means unlimited (admin); zero is ignored because
// no plan should turn a bot into "never answer".
func clampAIConcurrency(limit, lanes int) int {
	if lanes > 0 && lanes < limit {
		return lanes
	}
	return limit
}

// takenOver reports whether an operator wrote to the conversation after the
// inbound message was created.
func takenOver(db *store.DB, conversationID, createdAt string) bool {
	if db == nil || conversationID == "" || createdAt == "" {
		return false
	}
	row, err := db.QueryOne(
		"SELECT COUNT(*) AS n FROM messages WHERE conversation_id = ? AND direction = 'outbound' "+
			"AND source = 'operator' AND created_at > ?", conversationID, createdAt)
	if err != nil || row == nil {
		return false
	}
	return asInt(row["n"]) > 0
}

func asError(err error, target **ai.Error) bool {
	for err != nil {
		if typed, ok := err.(*ai.Error); ok {
			*target = typed
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		number := 0
		for _, char := range typed {
			if char < '0' || char > '9' {
				return 0
			}
			number = number*10 + int(char-'0')
		}
		return number
	default:
		return 0
	}
}

// boolValue accepts both mapped rows (bool) and raw SQLite rows (0/1 int64).
// The AI worker loads bots with GetBotRaw, so a plain .(bool) assertion silently
// disabled every gate that relied on it.
func boolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed != "" && typed != "0" && strings.ToLower(typed) != "false"
	default:
		return false
	}
}

func defaultString(value any, fallback string) string {
	if text := strings.TrimSpace(jsonx.AsString(value)); text != "" {
		return text
	}
	return fallback
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

func formatTokenBalance(value float64) string {
	return strings.ReplaceAll(strconv.FormatFloat(value, 'f', -1, 64), ".", ",")
}
