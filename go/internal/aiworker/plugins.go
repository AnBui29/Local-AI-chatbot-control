package aiworker

// Plugin execution for the AI worker: message_coalesce (wait for the customer
// to finish typing), ai_concurrency (per-bot cap on GenerateReply calls),
// send_image (attach product images after the text reply) and chat_summary
// (refresh the rolling summary in the background).
//
// The decisions themselves are pure functions in internal/features; this file
// only adapts them to the database, the queue and the AI client.

import (
	"context"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

// summaryTimeout bounds the background chat_summary call: a slow provider must
// never hold the worker or the database open indefinitely.
const summaryTimeout = 30 * time.Second

// summaryShutdownWait bounds how long Stop waits for a running summary.
const summaryShutdownWait = 5 * time.Second

// shouldYieldToNewer reports whether the coalescing window ended with a newer
// unanswered inbound message in the conversation, so that newer job answers and
// this one must not call the AI service.
//
// The caller queries the newest *unanswered* inbound: the current job already
// checked that its own message has no reply, so a different id can only be a
// newer turn from the customer.
func shouldYieldToNewer(jobMessageID, newestInboundID string) bool {
	return newestInboundID != "" && newestInboundID != jobMessageID
}

// resolveFeatures returns the effective plugin state of one bot. A worker
// without a registry (tests, early boot) resolves to "every plugin default",
// which keeps the pre-plugin behaviour: no window, no cap, no images.
func (w *Worker) resolveFeatures(bot store.Row) map[string]features.Entry {
	if w.Features == nil || bot == nil {
		return map[string]features.Entry{}
	}
	resolved := w.Features.ResolveForPlatform(jsonx.AsString(bot["plugins_json"]), jsonx.AsString(bot["platform"]))
	// Entitlement is plan-based: paid plans unlock every suite plugin, the free
	// plan never runs them (even if an older plugins_json still has them on).
	if ownerID := jsonx.AsString(bot["owner_id"]); ownerID != "" && w.DB != nil && !w.DB.AISuiteEntitled(ownerID) {
		for code := range features.SuitePlugins {
			if entry, ok := resolved[code]; ok {
				entry.Enabled = false
				resolved[code] = entry
			}
		}
	}
	return resolved
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed != 0
	case int:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed == "1" || typed == "true"
	default:
		return false
	}
}

// generateReply passes DPAPI plugin capabilities to a secret-aware client. The
// values exist only in the loopback request; plugins_json keeps secret_ref.
func (w *Worker) generateReply(ctx context.Context, botID, conversationID, messageID string) (*ai.ReplyResult, error) {
	client, ok := w.AI.(SecretReplyClient)
	if !ok || w.Secrets == nil || w.Features == nil {
		return w.AI.GenerateReply(ctx, botID, conversationID, messageID)
	}
	values := map[string]string{}
	for _, manifest := range w.Features.Load() {
		for key := range manifest.SecretKeys() {
			if value := w.Secrets.GetPluginSecret(botID, manifest.Code, key); value != "" {
				values[manifest.Code+"."+key] = value
			}
		}
	}
	if len(values) == 0 {
		return w.AI.GenerateReply(ctx, botID, conversationID, messageID)
	}
	return client.GenerateReplyWithSecrets(ctx, botID, conversationID, messageID, values)
}

// coalesce implements message_coalesce without holding a worker slot: the job
// is re-queued with a deadline, so a customer typing several lines gets one
// answer and other conversations keep flowing.
func (w *Worker) coalesce(job *queue.Job, conversationID string, resolved map[string]features.Entry) bool {
	seconds := features.CoalesceWindowSeconds(resolved)
	if seconds <= 0 || w.DB == nil || w.Queue == nil {
		return false
	}
	deferred := job.Payload != nil && job.Payload["coalesce_deferred"] == true
	newest, err := w.DB.NewestUnansweredInbound(conversationID)
	if err != nil {
		return false
	}
	if newest != nil {
		newestID := jsonx.AsString(newest["id"])
		if shouldYieldToNewer(job.MessageID, newestID) {
			if err := w.DB.SetConversationState(conversationID, "needs_reply"); err != nil {
				w.log().Warn("ai.coalesce.state_failed", "conversation_id", conversationID, "error", err.Error())
			}
			// This turn is owned by the newer job. Finish the older durable row,
			// otherwise a replay after the newer turn is answered could answer
			// the stale message (or generate a stale suggestion batch) later.
			if job.MessageID != "" {
				_ = w.DB.OutboxDoneByDedupe("ai:" + job.MessageID)
			}
			w.log().Info("ai.coalesce.yield", "job_id", job.JobID, "message_id", job.MessageID,
				"newest_message_id", newestID)
			return true
		}
	}
	if deferred {
		_ = w.DB.ClearCoalesceDeadline(conversationID)
		return false
	}
	deadline := time.Now().UTC().Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano)
	_, _ = w.DB.SetCoalesceDeadlineIfEmpty(conversationID, deadline)
	clone := *job
	clone.Payload = map[string]any{}
	for key, value := range job.Payload {
		clone.Payload[key] = value
	}
	clone.Payload["coalesce_deferred"] = true
	// The delayed RAM job is only a fast path. Move the durable row to the
	// successor deadline before returning, otherwise a crash loses the turn
	// while the outbox still points at the consumed original job.
	if err := w.DB.OutboxEnqueue("ai.reply", "ai:"+job.MessageID, &clone,
		time.Now().UTC().Add(time.Duration(seconds)*time.Second)); err != nil {
		w.log().Warn("ai.coalesce.outbox_failed", "message_id", job.MessageID, "error", err.Error())
	}
	w.Queue.PutDelayed(&clone, float64(seconds))
	w.log().Info("ai.coalesce.deferred", "job_id", job.JobID, "message_id", job.MessageID,
		"seconds", seconds)
	return true
}

// botSemaphores keeps one counting semaphore per bot for ai_concurrency. A
// changed max_concurrent replaces the channel; in-flight holders release on the
// old one, so there is no deadlock and no lost release.
type botSemaphores struct {
	mu    sync.Mutex
	limit map[string]int
	slots map[string]chan struct{}
}

// acquire waits for a slot for botID and returns the release function. A
// non-positive limit is clamped to the hard ceiling instead of meaning "no cap",
// so a missing/disabled limit can never open the semaphore to unlimited
// parallelism. When ctx ends (job deadline) or stop closes (shutdown) while
// waiting, it returns ok=false and the caller must not call the AI service; the
// release function is always safe to call.
func (s *botSemaphores) acquire(ctx context.Context, stop <-chan struct{}, botID string, limit int) (func(), bool) {
	if limit <= 0 {
		limit = features.MaxAIConcurrency
	}
	s.mu.Lock()
	if s.slots == nil {
		s.slots = map[string]chan struct{}{}
		s.limit = map[string]int{}
	}
	slot := s.slots[botID]
	if slot == nil || s.limit[botID] != limit {
		slot = make(chan struct{}, limit)
		s.slots[botID] = slot
		s.limit[botID] = limit
	}
	s.mu.Unlock()

	select {
	case slot <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slot }) }, true
	case <-ctx.Done():
		return func() {}, false
	case <-stop:
		return func() {}, false
	}
}

// sendProductImages implements send_image: after the text part(s) were
// persisted and queued, attach the images of the product the reply mentions.
//
// The image message never carries reply_to_message_id: the schema allows one
// automatic reply per inbound message and the first text part already owns it.
// productImageParts returns send_image parts for the reply plan. The caller
// commits them with the text in one transaction; nothing is inserted here.
func (w *Worker) productImageParts(botID, replyText string, resolved map[string]features.Entry) []store.ReplyPlanPart {
	maxImages, delay, ok := features.SendImageConfig(resolved)
	if !ok || w.DB == nil {
		return nil
	}
	rows, err := w.DB.ListBotProducts(botID)
	if err != nil {
		w.log().Warn("ai.image.products_failed", "bot_id", botID, "error", err.Error())
		return nil
	}
	candidates := productInputs(rows)
	images := dedupeProductImages(features.MatchProductImages(replyText, candidates, maxImages))
	parts := make([]store.ReplyPlanPart, 0, len(images))
	for index, image := range images {
		mediaRef := strings.TrimSpace(image.MediaRef)
		if mediaRef == "" {
			continue
		}
		parts = append(parts, store.ReplyPlanPart{
			MessageID:    jsonx.NewID("m"),
			ContentType:  "image",
			MediaRef:     mediaRef,
			MediaPreview: strings.TrimSpace(image.MediaPreviewRef),
			DelaySeconds: delay * (index + 1),
		})
	}
	return parts
}

// sendProductImages is kept for the legacy/manual path. The AI reply path uses
// productImageParts and commits images inside the reply plan.
func (w *Worker) sendProductImages(botID, conversationID, contactID, replyText string,
	resolved map[string]features.Entry) {

	maxImages, delay, ok := features.SendImageConfig(resolved)
	if !ok || w.DB == nil || w.Queue == nil {
		return
	}
	rows, err := w.DB.ListBotProducts(botID)
	if err != nil {
		w.log().Warn("ai.image.products_failed", "bot_id", botID, "error", err.Error())
		return
	}
	candidates := productInputs(rows)
	images := dedupeProductImages(features.MatchProductImages(replyText, candidates, maxImages))
	if len(images) == 0 {
		return
	}
	now := jsonx.Now()
	for index, image := range images {
		mediaRef := strings.TrimSpace(image.MediaRef)
		if mediaRef == "" {
			continue
		}
		status := "pending"
		messageID := jsonx.NewID("m")
		params := store.InsertMessageParams{
			MessageID:      messageID,
			ConversationID: conversationID,
			Direction:      "outbound",
			Source:         "bot",
			ContentType:    "image",
			MediaRef:       &mediaRef,
			SendStatus:     &status,
			Now:            now,
		}
		if preview := strings.TrimSpace(image.MediaPreviewRef); preview != "" {
			params.MediaPreviewRef = &preview
		}
		if _, err := w.DB.InsertMessage(params); err != nil {
			w.log().Error("ai.image.persist_failed", "conversation_id", conversationID,
				"media_ref", mediaRef, "error", err.Error())
			continue
		}
		w.publish(botID, "message.created_outbound", map[string]any{
			"message_id":      messageID,
			"conversation_id": conversationID,
			"source":          "bot",
			"body_preview":    "[image]",
		})
		jobOut := &queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      messageID,
			ConversationID: conversationID,
			BotID:          botID,
			ContactID:      contactID,
			Queue:          queue.OutboundSend,
		}
		if delay > 0 {
			w.Queue.PutDelayed(jobOut, float64(delay*(index+1)))
		} else {
			w.Queue.Put(jobOut)
		}
	}
	_ = w.DB.TouchConversation(conversationID, false)
}

// productInputs converts store bot_products rows to the pure matcher input.
func productInputs(rows []store.Row) []features.Product {
	out := make([]features.Product, 0, len(rows))
	for _, row := range rows {
		images := productImages(row["images"])
		if len(images) == 0 {
			continue
		}
		out = append(out, features.Product{
			Name:   jsonx.AsString(row["name"]),
			Code:   jsonx.AsString(row["code"]),
			Images: images,
		})
	}
	return out
}

// dedupeProductImages prevents a media reference from being sent twice when
// several products share the same image.
func dedupeProductImages(images []features.ProductImage) []features.ProductImage {
	if len(images) < 2 {
		return images
	}
	seen := make(map[string]bool, len(images))
	out := make([]features.ProductImage, 0, len(images))
	for _, image := range images {
		reference := strings.TrimSpace(image.MediaRef)
		if reference == "" || seen[reference] {
			continue
		}
		seen[reference] = true
		out = append(out, image)
	}
	return out
}

// productImages normalises bot_products.images_json, accepting the stored
// {media_ref, media_preview_ref} objects and bare reference strings.
func productImages(value any) []features.ProductImage {
	items, _ := value.([]any)
	out := make([]features.ProductImage, 0, len(items))
	for _, item := range items {
		switch typed := item.(type) {
		case map[string]any:
			reference := strings.TrimSpace(jsonx.AsString(typed["media_ref"]))
			if reference == "" {
				continue
			}
			out = append(out, features.ProductImage{
				MediaRef:        reference,
				MediaPreviewRef: jsonx.AsString(typed["media_preview_ref"]),
			})
		case string:
			reference := strings.TrimSpace(typed)
			if reference == "" {
				continue
			}
			out = append(out, features.ProductImage{MediaRef: reference})
		}
	}
	return out
}

// joinReplyBodies is the text send_image matches product names/codes against.
func joinReplyBodies(parts []replyPart) string {
	bodies := make([]string, 0, len(parts))
	for _, part := range parts {
		if body := strings.TrimSpace(part.Body); body != "" {
			bodies = append(bodies, body)
		}
	}
	return strings.Join(bodies, "\n")
}

// maybeRefreshSummary implements chat_summary: once a full window of messages
// accumulated since conversation_summary.summarized_upto, ask the AI service
// for a new rolling summary in the background. Failures are logged and never
// affect the reply that was already persisted.
func (w *Worker) maybeRefreshSummary(botID, conversationID string, resolved map[string]features.Entry) {
	w.summaryWG.Add(1)
	go func() {
		defer w.summaryWG.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				w.log().Error("ai.summary.panic", "conversation_id", conversationID,
					"error", jsonx.AsString(recovered))
			}
		}()
		window, maxChars, ok := 0, 0, false
		w.runCode(context.Background(), "ai.post_reply", "chat_summary",
			func(context.Context, features.PlanBinding) (any, error) {
				window, maxChars, ok = features.SummaryConfig(resolved)
				return ok, nil
			})
		if !ok || w.DB == nil || w.AI == nil {
			return
		}
		previous, err := w.DB.GetConversationSummary(conversationID)
		if err != nil {
			w.log().Warn("ai.summary.read_failed", "conversation_id", conversationID, "error", err.Error())
			return
		}
		upto := ""
		if previous != nil {
			upto = jsonx.AsString(previous["summarized_upto"])
		}
		count, err := w.DB.CountMessagesAfter(conversationID, upto)
		if err != nil {
			w.log().Warn("ai.summary.count_failed", "conversation_id", conversationID, "error", err.Error())
			return
		}
		if !features.SummaryDue(count, window) {
			return
		}
		// The AI service re-reads the batch itself (same query/shape as
		// Python's ai_summary). Only advance the marker to the last message it
		// could have seen, so messages arriving during the call stay pending.
		batch, err := w.DB.ListMessagesAfter(conversationID, upto, window+10)
		if err != nil || len(batch) == 0 {
			return
		}
		summarizedUpto := jsonx.AsString(batch[len(batch)-1]["created_at"])
		if summarizedUpto == "" {
			return
		}
		slotKey := "summary:" + botID + ":" + conversationID + ":" + summarizedUpto
		leaseToken := jsonx.NewID("timer")
		claimed, err := w.DB.ClaimTimerSlot(botID, "summary", slotKey, leaseToken,
			time.Now().UTC().Add(2*time.Minute).UnixMilli(), summarizedUpto)
		if err != nil {
			w.log().Warn("ai.summary.slot_failed", "conversation_id", conversationID, "error", err.Error())
			return
		}
		if !claimed {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), summaryTimeout)
		defer cancel()
		result, err := w.AI.Summary(ctx, botID, conversationID, maxChars)
		if err != nil {
			_ = w.DB.ReleaseTimerSlot(botID, "summary", slotKey, leaseToken)
			w.log().Warn("ai.summary.failed", "bot_id", botID, "conversation_id", conversationID,
				"error", err.Error())
			return
		}
		summary := strings.TrimSpace(jsonx.AsString(result["summary"]))
		if summary == "" {
			_ = w.DB.CompleteTimerSlot(botID, "summary", slotKey, leaseToken, "succeeded")
			return
		}
		if err := w.DB.SetConversationSummary(conversationID, summary, summarizedUpto); err != nil {
			_ = w.DB.ReleaseTimerSlot(botID, "summary", slotKey, leaseToken)
			w.log().Warn("ai.summary.persist_failed", "conversation_id", conversationID,
				"error", err.Error())
			return
		}
		if err := w.DB.CompleteTimerSlot(botID, "summary", slotKey, leaseToken, "succeeded"); err != nil {
			w.log().Warn("ai.summary.slot_complete_failed", "conversation_id", conversationID,
				"error", err.Error())
		}
		w.log().Info("ai.summary.updated", "bot_id", botID, "conversation_id", conversationID)
	}()
}
