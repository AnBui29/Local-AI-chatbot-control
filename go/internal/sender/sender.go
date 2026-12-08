// Package sender is the outbound send worker: it takes outbound:send jobs,
// calls the platform worker over internal HTTP and updates send_status with a
// compare-and-set so a message can never be sent twice.
package sender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/botmanager"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/hooks"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// Sender owns the outbound:send consumers.
type Sender struct {
	Settings *config.Settings
	DB       *store.DB
	Hub      *realtime.Hub
	Queue    *queue.Queue
	Manager  *botmanager.Manager
	Features *features.Registry
	Hooks    *hooks.Runner
	Logger   *slog.Logger

	client *http.Client
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	// sweepEvery is 1 minute in production; tests override it. An external
	// action older than 2 minutes can no longer be proven "not sent".
	sweepEvery time.Duration

	orderMu sync.Mutex
	orders  map[string]*orderLock

	// rateMu guards rateStamps, the sliding window of automatic bot sends per
	// (bot, contact).
	rateMu     sync.Mutex
	rateStamps map[string][]time.Time
}

type orderLock struct {
	mu   sync.Mutex
	refs int
}

const (
	// maxBotSendAge bounds crash recovery: an automatic message that waited
	// longer than this is stale and must not be delivered hours later.
	maxBotSendAge = 15 * time.Minute
	// maxBotReplyRunes keeps a runaway AI answer (for example the whole product
	// catalogue) from being sent to a customer verbatim.
	maxBotReplyRunes = 4000
	// outboundBotWindow is the sliding window for automatic bot sends to one
	// contact. A runaway AI loop or a misconfigured multi_send cannot flood a
	// contact without bound.
	outboundBotWindow = 60 * time.Second
	// outboundBotBurst is the maximum number of automatic bot messages one
	// contact may receive per window. multi_send (max 3 parts) plus a follow-up
	// plus a normal reply still fit comfortably.
	outboundBotBurst = 10
	// outboundRateRetryDelay is the backoff before a rate-limited automatic job
	// is retried. Sends are deferred, never silently dropped.
	outboundRateRetryDelay = 5 * time.Second
	// maxOutboundRateRetries caps how many times one automatic send may be
	// deferred before it is marked failed instead of staying pending forever.
	maxOutboundRateRetries = 24
)

func New(settings *config.Settings, db *store.DB, hub *realtime.Hub, q *queue.Queue,
	manager *botmanager.Manager, registry *features.Registry, logger *slog.Logger) *Sender {
	return &Sender{
		Settings: settings, DB: db, Hub: hub, Queue: q, Manager: manager,
		Features: registry, Hooks: hooks.NewRunner(), Logger: logger,
		client: &http.Client{Timeout: time.Duration(settings.OutboundSendTimeoutSeconds+5) * time.Second},
		stop:   make(chan struct{}),
	}
}

// Start recovers pending messages left by a crash, then launches the worker
// goroutines. The messages table is the durable outbox: a job is only a hint,
// while send_status/lease in SQLite decide whether a send still needs work.
func (s *Sender) Start(workers int) {
	s.sweepStale()
	s.RecoverPending()
	s.wg.Add(1)
	go s.sweepLoop()
	for index := 0; index < workers; index++ {
		s.wg.Add(1)
		go s.loop(index)
	}
}

// sweepLoop periodically retires started actions that outlived the 2-minute
// proof window. Without this, a worker panic that left the process alive could
// keep an action "started" forever; unknown is never auto-resent.
func (s *Sender) sweepLoop() {
	defer s.wg.Done()
	every := s.sweepEvery
	if every <= 0 {
		every = time.Minute
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.sweepStale()
		}
	}
}

func (s *Sender) sweepStale() {
	swept, err := s.DB.SweepStaleOutboundActions(2 * time.Minute)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("sender.sweep_failed", "error", err.Error())
		}
		return
	}
	if swept > 0 && s.Logger != nil {
		s.Logger.Warn("sender.sweep_stale_started", "count", swept)
	}
}

// Stop drains the workers.
func (s *Sender) Stop() {
	s.once.Do(func() { close(s.stop) })
	s.wg.Wait()
}

// Depth reports the queue depths (runtime.depth_report).
func (s *Sender) Depth() map[string]int { return s.Queue.TotalDepth() }

func (s *Sender) loop(index int) {
	defer s.wg.Done()
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		job := s.Queue.Get(queue.OutboundSend, 500*time.Millisecond)
		if job == nil {
			continue
		}
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					s.Logger.Error("message.send.panic", "job_id", job.JobID, "detail", fmt.Sprint(recovered))
				}
			}()
			s.handle(job)
		}()
	}
}

// lockConversation serialises sends for one conversation. Two sender workers
// used to deliver consecutive messages of the same chat in parallel, so part 2
// of a multi_send reply could overtake part 1.
func (s *Sender) lockConversation(conversationID string) func() {
	s.orderMu.Lock()
	if s.orders == nil {
		s.orders = map[string]*orderLock{}
	}
	lock := s.orders[conversationID]
	if lock == nil {
		lock = &orderLock{}
		s.orders[conversationID] = lock
	}
	lock.refs++
	s.orderMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.orderMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.orders, conversationID)
		}
		s.orderMu.Unlock()
	}
}

// replyPartGap returns how long the sender must still wait so the pause between
// two multi_send parts matches delay_seconds. The queue only guarantees a part
// is not promoted before commit+delay; a slow typing simulation on the previous
// part can consume that window, so the pause is measured from the previous
// part's finish instead.
func (s *Sender) replyPartGap(job *queue.Job) time.Duration {
	if s.DB == nil || job == nil {
		return 0
	}
	part, ok, err := s.DB.ReplyPlanPartForMessage(job.BotID, job.ConversationID, job.MessageID)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("message.send.plan_lookup_failed", "message_id", job.MessageID, "error", err.Error())
		}
		return 0
	}
	if !ok || part.Index == 0 || part.DelaySeconds <= 0 || part.PreviousMessageID == "" {
		return 0
	}
	finishedAt, found, err := s.DB.OutboundActionFinishedAtMS(part.PreviousMessageID)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("message.send.previous_finish_failed", "message_id", job.MessageID, "error", err.Error())
		}
		return 0
	}
	if !found {
		return 0
	}
	return time.Until(time.UnixMilli(finishedAt).Add(time.Duration(part.DelaySeconds) * time.Second))
}

// waitReplyPartGap blocks until the multi_send pause has elapsed. It reports
// false when the sender is shutting down, so the message stays pending.
func (s *Sender) waitReplyPartGap(job *queue.Job) bool {
	wait := s.replyPartGap(job)
	if wait <= 0 {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var stop <-chan struct{}
	if s.stop != nil {
		stop = s.stop
	}
	select {
	case <-stop:
		return false
	case <-timer.C:
		return true
	}
}

func (s *Sender) handle(job *queue.Job) {
	if job.ConversationID != "" {
		unlock := s.lockConversation(job.ConversationID)
		defer unlock()
	}
	s.handleJob(job)
}

func (s *Sender) handleJob(job *queue.Job) {
	message, err := s.DB.GetMessageRaw(job.MessageID)
	if err != nil || message == nil {
		return
	}
	status := asString(message["send_status"])
	if status == "sent" || status == "delivered" || status == "failed" {
		return
	}
	// multi_send parts arrive as independent jobs. Wait before taking the send
	// lease so a long inter-part pause cannot expire the lease and let a
	// duplicate worker claim the same message.
	if !s.waitReplyPartGap(job) {
		return
	}
	// Outbound rate-limit: defer automatic bot sends that would exceed the
	// per-contact window. Operator sends keep their own ManualSendGuard.
	if s.rateLimitOutbound(job, asString(message["source"])) {
		s.deferRateLimited(job)
		return
	}
	// Lease claim: exactly one sender may work a pending message, and an
	// abandoned lease expires so a crashed worker cannot strand it forever.
	if won, err := s.DB.ClaimOutboundMessage(job.MessageID, 60); err != nil || !won {
		return
	}
	bot, err := s.DB.GetBot(job.BotID)
	if err != nil || bot == nil {
		return
	}
	conversation, err := s.DB.GetConversation(job.ConversationID)
	if err != nil || conversation == nil {
		return
	}
	// Last line of defence: an automatic reply created before the operator
	// switched AI (or the bot) off must not be delivered by crash recovery.
	if code, detail := botSendBlocked(bot, message, time.Now()); code != "" {
		s.reject(job, bot, code, detail)
		return
	}
	action, allowed, err := s.DB.BeginOutboundAction(job.MessageID)
	if err != nil {
		s.Logger.Error("message.send.ledger_failed", "message_id", job.MessageID, "error", err.Error())
		return
	}
	if !allowed {
		switch action.Status {
		case "succeeded":
			if won, _ := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "sent", nil, nil); won {
				s.publishSent(bot, job)
			}
		case "unknown":
			if won, _ := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "failed",
				stringPtr("SEND_UNKNOWN"), stringPtr("Lần gửi trước không rõ kết quả; không tự gửi lại.")); won {
				s.clearLease(job.MessageID)
				s.publishUnknown(bot, job)
			}
		case "failed":
			code := action.ErrorCode
			if code == "" {
				code = "SEND_FAILED"
			}
			if won, _ := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "failed",
				&code, stringPtr(action.ErrorMessage)); won {
				s.clearLease(job.MessageID)
			}
		}
		return
	}
	ok, providerMessageID, errorCode, errorMessage := s.sendToPlatform(bot, conversation, message)
	if ok {
		// Count this delivered message against the per-contact window. Failed
		// attempts and duplicate claims never reach here, so they consume no
		// quota.
		s.recordOutboundSend(job, asString(message["source"]))
		if _, finishErr := s.DB.FinishOutboundAction(job.MessageID, "succeeded", providerMessageID, "", ""); finishErr != nil {
			s.Logger.Error("message.send.ledger_sent_failed", "message_id", job.MessageID, "error", finishErr.Error())
		}
		won, err := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "sent", nil, nil)
		if err == nil && won {
			if providerMessageID != "" {
				_, _ = s.DB.Exec("UPDATE messages SET platform_message_id = ?, updated_at = ? WHERE id = ?",
					providerMessageID, store.Now(), job.MessageID)
			}
			s.publishSent(bot, job)
		}
		return
	}
	outcome := "failed"
	if unknownSendOutcome(errorCode) {
		outcome = "unknown"
		errorCode = "SEND_UNKNOWN"
		errorMessage = "Không xác định được tin đã gửi; không tự gửi lại."
	}
	if _, finishErr := s.DB.FinishOutboundAction(job.MessageID, outcome, "", errorCode, errorMessage); finishErr != nil {
		s.Logger.Error("message.send.ledger_finish_failed", "message_id", job.MessageID, "error", finishErr.Error())
	}
	won, err := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "failed", &errorCode, &errorMessage)
	if err != nil || !won {
		return
	}
	// Release the claim so maybeRetry/Retry can claim the message immediately
	// instead of waiting for the stale lease to expire.
	s.clearLease(job.MessageID)
	botID := asString(bot["id"])
	s.Hub.Publish("message.failed", &botID, "warning", map[string]any{
		"message_id":      job.MessageID,
		"conversation_id": job.ConversationID,
		"error_code":      errorCode,
		"message":         errorMessage,
		"attempts":        job.Attempt,
	})
	s.Logger.Error("message.send.failed", "message_id", job.MessageID, "bot_id", botID, "error_code", errorCode)
	if outcome == "failed" {
		s.maybeRetry(bot, job, errorCode)
	}
}

// rateLimitOutbound reports whether an automatic bot send would exceed the
// sliding-window cap for this (bot, contact). It only reads the window: the
// matching recordOutboundSend call adds a stamp after a message is actually
// delivered, so failed or duplicate attempts never consume quota.
func (s *Sender) rateLimitOutbound(job *queue.Job, source string) bool {
	if source != "bot" || job == nil || job.BotID == "" || job.ContactID == "" {
		return false
	}
	now := time.Now().UTC()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	return len(s.freshRateStamps(job, now)) >= outboundBotBurst
}

// recordOutboundSend stamps a successful automatic send so the sliding window
// reflects delivered messages only, not failed or duplicate attempts.
func (s *Sender) recordOutboundSend(job *queue.Job, source string) {
	if source != "bot" || job == nil || job.BotID == "" || job.ContactID == "" {
		return
	}
	now := time.Now().UTC()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	stamps := s.freshRateStamps(job, now)
	s.rateStamps[job.BotID+":"+job.ContactID] = append(stamps, now)
}

// freshRateStamps prunes stamps outside the window and returns the live slice.
// The caller must hold rateMu.
func (s *Sender) freshRateStamps(job *queue.Job, now time.Time) []time.Time {
	if s.rateStamps == nil {
		s.rateStamps = map[string][]time.Time{}
	}
	key := job.BotID + ":" + job.ContactID
	stamps := s.rateStamps[key]
	cutoff := now.Add(-outboundBotWindow)
	kept := stamps[:0]
	for _, stamp := range stamps {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	s.rateStamps[key] = kept
	return kept
}

// deferRateLimited re-queues a rate-limited automatic job with a short backoff.
// After maxOutboundRateRetries it stops deferring and marks the message failed,
// so a flooded contact cannot leave a job pending (and retrying) forever.
func (s *Sender) deferRateLimited(job *queue.Job) {
	attempt := job.Attempt
	if attempt < 1 {
		attempt = 1
	}
	if attempt >= maxOutboundRateRetries {
		s.rejectRateLimited(job, attempt)
		return
	}
	if s.Queue != nil {
		retry := *job
		retry.JobID = jsonx.NewID("j")
		retry.Attempt = attempt + 1
		s.Queue.PutDelayed(&retry, outboundRateRetryDelay.Seconds())
	}
	if s.Logger != nil {
		s.Logger.Warn("message.send.rate_limited", "message_id", job.MessageID,
			"bot_id", job.BotID, "contact_id", job.ContactID)
	}
	if s.DB != nil {
		_ = s.DB.AddEvent(s.DB.NewEventID(), job.BotID, "feature.send_rate_limited", "warning",
			fmt.Sprintf("Tạm hoãn gửi tin tự động %s cho khách %s vì vượt tần suất cho phép.",
				job.MessageID, job.ContactID))
	}
}

// rejectRateLimited is the terminal outcome after too many rate-limit defers:
// the message is marked failed with a clear code instead of staying pending.
func (s *Sender) rejectRateLimited(job *queue.Job, attempt int) {
	code := "SEND_RATE_LIMITED"
	detail := "Tin tự động vượt tần suất gửi cho khách quá lâu; đã dừng để tránh spam."
	won := false
	if s.DB != nil {
		if updated, err := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "failed", &code, &detail); err == nil {
			won = updated
		}
		if won {
			s.clearLease(job.MessageID)
		}
		_ = s.DB.AddEvent(s.DB.NewEventID(), job.BotID, "feature.send_rate_limited", "error",
			fmt.Sprintf("Dừng gửi tin tự động %s cho khách %s sau %d lần vượt tần suất.",
				job.MessageID, job.ContactID, attempt))
	}
	if won && s.Hub != nil {
		s.Hub.Publish("message.failed", &job.BotID, "warning", map[string]any{
			"message_id":      job.MessageID,
			"conversation_id": job.ConversationID,
			"error_code":      code,
			"message":         detail,
			"attempts":        attempt,
		})
	}
	if s.Logger != nil {
		s.Logger.Warn("message.send.rate_limit_dropped", "message_id", job.MessageID,
			"bot_id", job.BotID, "contact_id", job.ContactID, "attempts", attempt)
	}
}

func (s *Sender) publishSent(bot store.Row, job *queue.Job) {
	botID := asString(bot["id"])
	s.Hub.Publish("message.send_status_changed", &botID, "info", map[string]any{
		"message_id":      job.MessageID,
		"conversation_id": job.ConversationID,
		"send_status":     "sent",
		"send_error_code": nil,
	})
	s.Logger.Info("message.send.sent", "message_id", job.MessageID, "bot_id", botID)
}

func (s *Sender) publishUnknown(bot store.Row, job *queue.Job) {
	botID := asString(bot["id"])
	s.Hub.Publish("message.failed", &botID, "warning", map[string]any{
		"message_id":      job.MessageID,
		"conversation_id": job.ConversationID,
		"error_code":      "SEND_UNKNOWN",
		"message":         "Lần gửi trước không rõ kết quả; không tự gửi lại.",
	})
	s.Logger.Warn("message.send.unknown", "message_id", job.MessageID, "bot_id", botID)
}

func unknownSendOutcome(code string) bool {
	return code == "SEND_TIMEOUT_UNKNOWN" || code == "SEND_INTERRUPTED"
}

// botSendBlocked returns a terminal error code for a message that must not be
// sent. The bot-status guard applies to every source; the remaining filters
// apply only to automatic replies.
func botSendBlocked(bot, message store.Row, now time.Time) (string, string) {
	// A stopped/disabled/paused bot must never send anything, including
	// operator messages and transactional follow-ups. Stop-bot cancels pending
	// rows, and this guard catches races where a job was already leased.
	if !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" ||
		asString(bot["login_status"]) != "connected" {
		return "BOT_NOT_RUNNING", "Bot đang tắt hoặc chưa kết nối; không gửi tin nhắn."
	}
	if asString(message["source"]) != "bot" {
		return "", ""
	}
	// Only an automatic AI chat reply carries the inbound id it answers.
	manualAI := strings.HasPrefix(asString(message["client_token"]), "manual-ai:")
	autoReply := !manualAI && asString(message["reply_to_message_id"]) != ""
	if autoReply && !asBool(bot["ai_enabled"]) {
		return "AI_OFF", "AI trả lời đang tắt; không gửi tin nhắn tự động."
	}
	// Only chat replies (automatic or manual-AI) expire. A pending booking
	// confirmation or warning is transactional and may still be delivered after
	// a crash; the booking row already reports it as sent.
	if autoReply || manualAI {
		if createdAt, err := time.Parse(time.RFC3339Nano, asString(message["created_at"])); err == nil {
			if now.Sub(createdAt) > maxBotSendAge {
				return "SEND_EXPIRED", "Tin nhắn tự động đã quá cũ; không tự gửi lại."
			}
		}
	}
	if len([]rune(asString(message["body"]))) > maxBotReplyRunes {
		return "REPLY_TOO_LONG", "Câu trả lời tự động quá dài; không gửi cho khách."
	}
	return "", ""
}

func (s *Sender) clearLease(messageID string) {
	_, _ = s.DB.Exec("UPDATE messages SET send_lease_until = NULL WHERE id = ?", messageID)
}

func (s *Sender) reject(job *queue.Job, bot store.Row, code, detail string) {
	won, err := s.DB.SetMessageSendStatusCAS(job.MessageID, "pending", "failed", &code, &detail)
	if err != nil || !won {
		return
	}
	s.clearLease(job.MessageID)
	botID := asString(bot["id"])
	if s.Hub != nil {
		s.Hub.Publish("message.failed", &botID, "warning", map[string]any{
			"message_id":      job.MessageID,
			"conversation_id": job.ConversationID,
			"error_code":      code,
			"message":         detail,
			"attempts":        job.Attempt,
		})
	}
	if s.Logger != nil {
		s.Logger.Warn("message.send.blocked", "message_id", job.MessageID,
			"bot_id", botID, "error_code", code)
	}
}

func stringPtr(value string) *string { return &value }

func (s *Sender) resolved(bot store.Row) map[string]features.Entry {
	if s.Features == nil {
		return nil
	}
	return s.Features.ResolveForPlatform(asString(bot["plugins_json"]), asString(bot["platform"]))
}

func (s *Sender) runCode(ctx context.Context, hook, code string, exec hooks.Executor) {
	var manifests []features.Manifest
	if s.Features != nil {
		manifests = s.Features.Load()
	}
	_, _ = s.Hooks.RunCode(ctx, manifests, hook, code, exec)
}

// maybeRetry requeues a transient failure through the retry_failed plugin.
func (s *Sender) maybeRetry(bot store.Row, job *queue.Job, errorCode string) {
	attempt := job.Attempt
	if attempt < 1 {
		attempt = 1
	}
	shouldRetry, delay := false, 0.0
	s.runCode(context.Background(), "outbound.failed", "retry_failed",
		func(context.Context, features.PlanBinding) (any, error) {
			shouldRetry, delay = features.ShouldRetrySend(s.resolved(bot), errorCode, attempt-1)
			return shouldRetry, nil
		})
	if !shouldRetry {
		return
	}
	// Re-open the sender ledger before the message CAS. Unknown outcomes never
	// reach this path (permanentSendErrors), so an operator decision is still
	// required for those.
	if won, err := s.DB.SetOutboundActionPending(job.MessageID); err != nil || !won {
		return
	}
	if won, err := s.DB.SetMessageSendStatusCAS(job.MessageID, "failed", "pending", nil, nil); err != nil || !won {
		return
	}
	s.clearLease(job.MessageID)
	retryJob := &queue.Job{
		JobID:          jsonx.NewID("j"),
		MessageID:      job.MessageID,
		ConversationID: job.ConversationID,
		BotID:          job.BotID,
		ContactID:      job.ContactID,
		Queue:          queue.OutboundSend,
		Attempt:        attempt + 1,
	}
	s.Queue.PutDelayed(retryJob, delay)
	botID := asString(bot["id"])
	description := fmt.Sprintf("Plugin tự gửi lại tin %s sau lỗi %s (lần %d).",
		job.MessageID, errorCode, retryJob.Attempt)
	if err := s.DB.AddEvent(s.DB.NewEventID(), botID, "feature.send_retry", "info", description); err != nil {
		s.Logger.Warn("send retry event failed", "message_id", job.MessageID, "error", err)
	}
	s.Hub.Publish("feature.send_retry", &botID, "info", map[string]any{
		"message_id":      job.MessageID,
		"conversation_id": job.ConversationID,
		"attempt":         retryJob.Attempt,
		"error_code":      errorCode,
		"delay_seconds":   delay,
	})
}

// Retry implements the manual "Gửi lại" path.
func (s *Sender) Retry(messageID string) bool {
	message, err := s.DB.GetMessageRaw(messageID)
	if err != nil || message == nil ||
		asString(message["direction"]) != "outbound" ||
		asString(message["send_status"]) != "failed" {
		return false
	}
	action, err := s.DB.OutboundAction(messageID)
	if err == nil && (action.Status == "unknown" || action.Status == "started") {
		// Unknown may already be delivered; started means another worker
		// still owns the lease. Neither is safe for a blind resend.
		return false
	}
	if action.Status == "failed" {
		if won, actionErr := s.DB.SetOutboundActionPending(messageID); actionErr != nil || !won {
			return false
		}
	}
	won, err := s.DB.SetMessageSendStatusCAS(messageID, "failed", "pending", nil, nil)
	if err != nil || !won {
		return false
	}
	s.clearLease(messageID)
	conversation, err := s.DB.GetConversation(asString(message["conversation_id"]))
	if err != nil || conversation == nil {
		return false
	}
	s.Queue.Put(&queue.Job{
		JobID:          jsonx.NewID("j"),
		MessageID:      messageID,
		ConversationID: asString(message["conversation_id"]),
		BotID:          asString(conversation["bot_id"]),
		ContactID:      asString(conversation["contact_id"]),
		Queue:          queue.OutboundSend,
	})
	return true
}

// sendToPlatform posts to the worker's /send endpoint. The second return value
// is the platform receipt id when the worker provides one.
func (s *Sender) sendToPlatform(bot, conversation, message store.Row) (bool, string, string, string) {
	// Re-read the bot immediately before the network call. StopBot may have
	// flipped the status after this job was queued; a stale running snapshot
	// must not send a message the operator already stopped.
	if fresh, err := s.DB.GetBotRaw(asString(bot["id"])); err != nil || fresh == nil ||
		!asBool(fresh["enabled"]) ||
		asString(fresh["activity_status"]) != "running" ||
		asString(fresh["login_status"]) != "connected" {
		return false, "", "BOT_NOT_RUNNING", "Bot đang tắt hoặc chưa kết nối; không gửi tin nhắn."
	}
	handle, _ := s.Manager.Snapshot()[asString(bot["instance_id"])].(map[string]any)
	if handle == nil || !asBool(handle["alive"]) {
		return false, "", "WORKER_UNAVAILABLE", "Worker không phản hồi."
	}
	payload := map[string]any{
		"message_id":        message["id"],
		"conversation_id":   message["conversation_id"],
		"contact_id":        conversation["contact_id"],
		"content_type":      message["content_type"],
		"body":              message["body"],
		"media_ref":         message["media_ref"],
		"direction":         "outbound",
		"platform":          bot["platform"],
		"window_expires_at": conversation["window_expires_at"],
	}
	// Zalo replies can quote the customer's message. The manual composer stores
	// quoted_message_id so it never collides with the one-automatic-reply index
	// on reply_to_message_id; AI replies use reply_to_message_id. The
	// zalo_quote_reply plugin decides whether an automatic reply should quote,
	// and which message it should quote.
	quoteID := s.quoteTarget(bot, message)
	if quoteID != "" {
		existing := strings.TrimSpace(asString(message["quoted_message_id"]))
		if quoteID != existing && asString(bot["platform"]) == "zalo" && isAutomaticAIReply(message) {
			if err := s.DB.SetMessageQuotedID(asString(message["id"]), quoteID); err != nil {
				if s.Logger != nil {
					s.Logger.Warn("message.quote.persist_failed", "message_id", message["id"], "error", err.Error())
				}
			} else {
				message["quoted_message_id"] = quoteID
			}
		}
		if quoted, quoteErr := s.DB.GetMessage(quoteID); quoteErr == nil && quoted != nil {
			if platformID := strings.TrimSpace(asString(quoted["platform_message_id"])); platformID != "" {
				if asString(bot["platform"]) == "zalo" {
					platformID = normalizeZaloPlatformID(platformID)
				}
				payload["reply_to_platform_message_id"] = platformID
			}
		}
	}
	// A manual "@Tên ..." prefix is the explicit tag request. Zalo gets the
	// mention metadata; the stored body still keeps the visible prefix.
	if asString(bot["platform"]) == "zalo" {
		body := asString(message["body"])
		name := strings.TrimSpace(asString(conversation["contact_name"]))
		if name != "" && strings.HasPrefix(body, "@"+name) {
			payload["tag_name"] = name
		}
	}
	if !strings.HasPrefix(asString(message["content_type"]), "image") {
		typingMS := features.TypingDelayMS(s.resolved(bot), asString(message["body"]))
		s.runCode(context.Background(), "outbound.pre_send", "typing_delay",
			func(context.Context, features.PlanBinding) (any, error) {
				typingMS = features.TypingDelayMS(s.resolved(bot), asString(message["body"]))
				return typingMS, nil
			})
		payload["typing_ms"] = typingMS
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, "", "SEND_FAILED", err.Error()
	}
	port := asInt(handle["port"])
	if port == 0 {
		return false, "", "WORKER_UNAVAILABLE", "Worker không phản hồi."
	}
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(s.Settings.OutboundSendTimeoutSeconds)*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/send", port), bytes.NewReader(raw))
	if err != nil {
		return false, "", "SEND_FAILED", err.Error()
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// The worker may still deliver: report an explicit unknown outcome
			// (marked permanent) instead of a retryable failure.
			return false, "", "SEND_TIMEOUT_UNKNOWN", "Hết thời gian chờ worker; chưa xác định được tin đã gửi."
		}
		return false, "", "SEND_INTERRUPTED", truncate(err.Error(), 200)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if response.StatusCode >= 400 {
		// The worker answers 503 with a structured failure. Keep its error_code
		// so INVALID_TOKEN / MISSING_PERMISSION reach the retry policy instead
		// of collapsing into a generic SEND_FAILED that gets retried forever.
		var failure map[string]any
		if json.Unmarshal(body, &failure) == nil {
			if code := asString(failure["error_code"]); code != "" {
				return false, "", code, asString(failure["message"])
			}
		}
		detail := truncate(strings.TrimSpace(string(body)), 200)
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", response.StatusCode)
		}
		return false, "", "SEND_FAILED", detail
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return false, "", "SEND_INTERRUPTED", truncate(err.Error(), 200)
	}
	if asBool(decoded["ok"]) {
		providerID := asString(decoded["platform_message_id"])
		if providerID == "" {
			providerID = asString(decoded["provider_message_id"])
		}
		return true, providerID, "", ""
	}
	code := asString(decoded["error_code"])
	if code == "" {
		code = "SEND_FAILED"
	}
	return false, "", code, asString(decoded["message"])
}

func truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		parsed := 0
		for _, char := range typed {
			if char < '0' || char > '9' {
				return 0
			}
			parsed = parsed*10 + int(char-'0')
		}
		return parsed
	}
	return 0
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	}
	return false
}

// RecoverPending re-enqueues outbound messages whose send_status is still
// pending and whose lease is free. This closes the crash window between
// inserting a message and the in-process queue receiving the job.
func (s *Sender) RecoverPending() {
	rows, err := s.DB.Query(
		"SELECT m.id, m.conversation_id, m.bot_id, c.contact_id FROM messages m "+
			"JOIN conversations c ON c.id = m.conversation_id "+
			"WHERE m.direction = 'outbound' AND m.send_status = 'pending' "+
			"AND (m.send_lease_until IS NULL OR m.send_lease_until < ?) "+
			"ORDER BY m.created_at LIMIT 500", store.Now())
	if err != nil || len(rows) == 0 {
		return
	}
	for _, row := range rows {
		s.Queue.Put(&queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      asString(row["id"]),
			ConversationID: asString(row["conversation_id"]),
			BotID:          asString(row["bot_id"]),
			ContactID:      asString(row["contact_id"]),
			Queue:          queue.OutboundSend,
		})
	}
	if s.Logger != nil {
		s.Logger.Info("message.send.recovered", "count", len(rows))
	}
}
