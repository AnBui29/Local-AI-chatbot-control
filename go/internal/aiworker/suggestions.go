package aiworker

// reply_suggestions: operator-facing next-reply buttons.
//
// The plugin is deliberately not part of the per-reply surcharge in
// features.ResolvedPluginTokenCost. It runs one extra AI call after the
// automatic reply (if any) has been committed, so the customer reply is never
// delayed and the one-token charge cannot race the reply charge.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

const suggestionTimeout = 30 * time.Second

const suggestionTokenReason = "ai_suggestions"

// autoReplyBlocked mirrors messaging.BotAIBlocked. The AI worker must apply the
// same gate itself: inbound jobs for a blocked conversation still reach this
// worker so reply_suggestions (customer care) can run, but they must never fall
// through to an automatic customer-facing reply.
func (w *Worker) autoReplyBlocked(bot, conversation store.Row) (bool, string) {
	if value, ok := bot["enabled"]; ok && !boolValue(value) {
		return true, "bot_disabled"
	}
	if value, ok := bot["ai_enabled"]; ok && !boolValue(value) {
		return true, "ai_off"
	}
	if conversation != nil {
		if value, ok := conversation["ai_blocked"]; ok && boolValue(value) {
			return true, "blocked_contact"
		}
		if _, blocked, err := w.DB.PersistentGuardBlock(jsonx.AsString(bot["id"]), jsonx.AsString(conversation["contact_id"])); err == nil && blocked {
			return true, "blocked_guard"
		}
	}
	switch jsonx.AsString(bot["block_mode"]) {
	case "all":
		return true, "blocked_all"
	case "limit":
		limit := asInt(bot["block_limit"])
		if limit > 0 {
			if count, err := w.DB.CountBotContacts(jsonx.AsString(bot["id"])); err == nil && count >= limit {
				return true, "blocked_limit"
			}
		}
	}
	return false, ""
}

func autoReplyBlockedLabel(reason string) string {
	switch reason {
	case "bot_disabled":
		return "bot đang tắt"
	case "ai_off":
		return "AI trả lời đang tắt cho bot này"
	case "bot_not_running":
		return "bot không chạy"
	case "bot_disconnected":
		return "bot chưa kết nối nền tảng"
	case "reply_too_long":
		return "câu trả lời tự động quá dài"
	case "blocked_all":
		return "bot đang chặn mọi khách"
	case "blocked_limit":
		return "bot đã chạm giới hạn khách"
	case "blocked_contact":
		return "khách này đang bị chặn chat tự động"
	case "blocked_guard":
		return "khách này đang bị plugin bảo vệ chặn"
	default:
		return "chat tự động đang bị chặn"
	}
}

// replyStillBlocked reloads the bot right before a generated reply is committed.
// The bot snapshot read at the start of process() can be seconds old (provider
// latency), so the AI switch must be re-evaluated with fresh state.
func (w *Worker) replyStillBlocked(botID, conversationID string) (bool, string) {
	bot, err := w.DB.GetBotRaw(botID)
	if err != nil || bot == nil {
		return true, "bot_disabled"
	}
	conversation, err := w.DB.GetConversation(conversationID)
	if err != nil {
		conversation = nil
	}
	if blocked, reason := w.autoReplyBlocked(bot, conversation); blocked {
		return true, reason
	}
	if state := jsonx.AsString(bot["activity_status"]); state != "running" {
		return true, "bot_not_running"
	}
	if login := jsonx.AsString(bot["login_status"]); login != "connected" {
		return true, "bot_disconnected"
	}
	return false, ""
}

func (w *Worker) dropReply(job *queue.Job, botID, conversationID, reason string) {
	_ = w.DB.SetConversationState(conversationID, "needs_reply")
	_ = w.DB.AddEvent(jsonx.NewID("e"), botID, "ai.reply_dropped", "info",
		"Hủy câu trả lời cho tin "+job.MessageID+" vì "+autoReplyBlockedLabel(reason)+"; không gửi cho khách.")
	w.log().Warn("ai.reply_dropped", "job_id", job.JobID, "message_id", job.MessageID,
		"bot_id", botID, "reason", reason)
}

func replyRuneStats(parts []replyPart) (maxPart, total int) {
	for _, part := range parts {
		length := len([]rune(part.Body))
		if length > maxPart {
			maxPart = length
		}
		total += length
	}
	return maxPart, total
}

// maybeGenerateSuggestions is called only for a surviving message_coalesce
// turn. It makes one AI call, charges the configured per-turn price once per source message and
// publishes an event so the open inbox can refresh its buttons.
func (w *Worker) maybeGenerateSuggestions(job *queue.Job, bot store.Row, conversation store.Row,
	resolved map[string]features.Entry) {
	if w == nil || w.AI == nil || w.DB == nil || job == nil {
		return
	}
	entry, ok := resolved["reply_suggestions"]
	if !ok || !entry.Enabled {
		return
	}
	conversationID := jsonx.AsString(conversation["id"])
	sourceID := strings.TrimSpace(job.MessageID)
	if conversationID == "" {
		return
	}
	if sourceID == "" {
		if latest, err := w.DB.LatestInboundMessageID(conversationID); err == nil {
			sourceID = latest
		}
	}
	if sourceID == "" {
		return
	}
	// A retry after a crash may already have the same source row; reuse it
	// instead of paying for another provider call.
	if existing, err := w.DB.GetReplySuggestionBySource(conversationID, sourceID); err == nil && existing != nil {
		return
	}

	ownerID := jsonx.AsString(bot["owner_id"])
	suggestionCost := features.PluginTokenCost("reply_suggestions")
	if ownerID != "" && suggestionCost > 0 {
		balance, balanceErr := w.DB.TokenBalance(ownerID)
		// Fail closed: an unreadable balance must not turn into a free
		// suggestion call.
		if balanceErr != nil || balance < suggestionCost {
			return
		}
	}

	suggestionClient, ok := w.AI.(interface {
		SuggestReplies(context.Context, string, string, int) (map[string]any, error)
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), suggestionTimeout)
	defer cancel()
	result, err := suggestionClient.SuggestReplies(ctx, jsonx.AsString(bot["id"]), conversationID, 5)
	if err != nil {
		w.log().Warn("ai.suggestions.failed", "bot_id", jsonx.AsString(bot["id"]),
			"conversation_id", conversationID, "error", err.Error())
		return
	}
	if result == nil || result["enabled"] == false {
		return
	}
	suggestions := normalizeSuggestions(result["suggestions"])
	if len(suggestions) < 3 {
		w.log().Warn("ai.suggestions.empty", "bot_id", jsonx.AsString(bot["id"]),
			"conversation_id", conversationID)
		return
	}

	if ownerID != "" {
		charge, chargeErr := w.DB.ConsumeTokens(ownerID,
			"suggestions:"+conversationID+":"+sourceID,
			suggestionCost, suggestionTokenReason)
		if errors.Is(chargeErr, store.ErrInsufficientTokens) {
			w.log().Warn("ai.suggestions.insufficient_tokens", "owner_id", ownerID,
				"conversation_id", conversationID)
			return
		}
		if chargeErr != nil {
			w.log().Warn("ai.suggestions.charge_failed", "owner_id", ownerID,
				"conversation_id", conversationID, "error", chargeErr.Error())
			return
		}
		if !charge.Already && suggestionCost > 0 {
			_ = w.DB.AddEvent(jsonx.NewID("e"), jsonx.AsString(bot["id"]), "billing.token_charged", "info",
				"Đã trừ "+strconv.FormatFloat(suggestionCost, 'f', -1, 64)+" token cho gợi ý trả lời. Số dư còn "+
					formatTokenBalance(charge.Balance)+".")
		}
	}

	provider := jsonx.AsString(result["provider"])
	if err := w.DB.SetReplySuggestions(conversationID, sourceID, suggestions, provider); err != nil {
		w.log().Warn("ai.suggestions.persist_failed", "conversation_id", conversationID,
			"error", err.Error())
		return
	}
	w.log().Info("ai.suggestions.ready", "bot_id", jsonx.AsString(bot["id"]),
		"conversation_id", conversationID, "count", len(suggestions))
	w.publish(jsonx.AsString(bot["id"]), "conversation.suggestions", map[string]any{
		"conversation_id":   conversationID,
		"source_message_id": sourceID,
		"count":             len(suggestions),
	})
}

func normalizeSuggestions(value any) []string {
	var raw []string
	switch typed := value.(type) {
	case []string:
		raw = typed
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				raw = append(raw, text)
			}
		}
	default:
		return nil
	}
	out := make([]string, 0, 5)
	seen := map[string]bool{}
	for _, item := range raw {
		text := strings.TrimSpace(item)
		if text == "" || len([]rune(text)) > 400 {
			continue
		}
		key := strings.ToLower(text)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, text)
		if len(out) == 5 {
			break
		}
	}
	if len(out) < 3 {
		return nil
	}
	return out
}
