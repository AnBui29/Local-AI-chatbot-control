package timers

import (
	"context"
	"strings"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// insightCandidateLimit is the `limit=50` Python passes to
// list_conversations_needing_insight.
const insightCandidateLimit = 50

// InsightStale reports whether the stored insight still describes the newest
// message. This is the same freshness marker AIWorker.refresh_insight uses:
// `existing.source_message_at == conversation.last_message_at` means up to date.
func InsightStale(conversation store.Row, existing map[string]any) bool {
	if conversation == nil {
		return false
	}
	marker := asString(conversation["last_message_at"])
	if marker == "" {
		// No activity yet: nothing to analyse.
		return false
	}
	if existing == nil {
		return true
	}
	return asString(existing["source_message_at"]) != marker
}

// RunInsightOnce refreshes the lead analysis of stale conversations.
//
// Python's current insight_worker only keeps escalation scanning; automatic
// insight refresh lives in AIWorker.refresh_insight and the dormant
// store.list_conversations_needing_insight helper. Porting it as a timer keeps
// the original Phase-4 intent: same 15 s cadence, same lead_insight switch and
// the same per-conversation flag. AI labels are intentionally no longer
// generated here; operators use the fixed customer label catalog instead.
func (t *Timers) RunInsightOnce() {
	if t.DB == nil || t.Features == nil {
		return
	}
	if !t.aiReady() {
		t.reportAIMissing("insight", "")
		return
	}
	conversations, err := t.DB.ListConversationsNeedingInsight(insightCandidateLimit)
	if err != nil {
		t.log().Error("feature.insight.error", "error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	for _, conversation := range conversations {
		t.refreshInsight(conversation)
	}
}

func (t *Timers) refreshInsight(conversation store.Row) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error("feature.insight.error", "conversation_id", asString(conversation["id"]),
				"error_code", "INTERNAL_ERROR", "detail", truncate(asString(recovered), 300))
		}
	}()
	conversationID := asString(conversation["id"])
	bot, err := t.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil || bot == nil {
		return
	}
	botID := asString(bot["id"])
	// Same gates as the follow-up timer: a stopped bot, a bot with AI off, an
	// owner without the AI suite or without tokens must never burn a provider
	// call on lead analysis.
	if !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" ||
		!asBool(bot["ai_enabled"]) {
		return
	}
	if ownerID := asString(bot["owner_id"]); ownerID != "" {
		if !t.DB.AISuiteEntitled(ownerID) {
			return
		}
		if owner, ownerErr := t.DB.GetUserRaw(ownerID); ownerErr == nil && owner != nil &&
			asString(owner["role"]) != "admin" {
			if balance, balanceErr := t.DB.TokenBalance(ownerID); balanceErr == nil &&
				balance < features.PluginTokenCost("lead_insight") {
				return
			}
		}
	}
	resolved := t.Features.ResolveForBot(asString(bot["plugins_json"]))
	allowInsight := false
	t.runCode("timer.tick", "lead_insight",
		func(context.Context, features.PlanBinding) (any, error) {
			allowInsight = resolved["lead_insight"].Enabled && asBool(conversation["insight_enabled"])
			return allowInsight, nil
		})
	if !allowInsight {
		return
	}
	existing, err := t.DB.GetConversationInsight(conversationID)
	if err != nil {
		t.log().Warn("timers.insight_read_failed", "conversation_id", conversationID, "error", err.Error())
		return
	}
	if !InsightStale(conversation, existing) {
		return
	}
	slotKey := "insight:" + botID + ":" + conversationID + ":" + asString(conversation["last_message_at"])
	leaseToken := jsonx.NewID("timer")
	claimed, err := t.DB.ClaimTimerSlot(botID, "insight", slotKey, leaseToken,
		time.Now().UTC().Add(2*time.Minute).UnixMilli(), asString(conversation["last_message_at"]))
	if err != nil {
		t.log().Warn("timers.insight_slot_failed", "conversation_id", conversationID, "error", err.Error())
		return
	}
	if !claimed {
		return
	}

	ctx, cancel := context.WithTimeout(t.baseContext(), t.aiTimeout())
	result, callErr := t.AI.Insight(ctx, conversationID, false)
	cancel()
	if callErr != nil {
		_ = t.DB.ReleaseTimerSlot(botID, "insight", slotKey, leaseToken)
		t.reportAIFailure(botID, "insight", callErr.Error())
		return
	}
	if result == nil {
		_ = t.DB.CompleteTimerSlot(botID, "insight", slotKey, leaseToken, "succeeded")
		return
	}
	payload, ok := aiResult(result)
	if !ok {
		_ = t.DB.CompleteTimerSlot(botID, "insight", slotKey, leaseToken, "succeeded")
		return
	}

	patch := map[string]any{
		"generated_at":      jsonx.Now(),
		"source_message_at": conversation["last_message_at"],
	}
	if insight, ok := payload["insight"].(map[string]any); ok {
		for key, value := range insight {
			patch[key] = value
		}
	}
	if _, mergeErr := t.DB.MergeConversationInsightData(conversationID, patch); mergeErr != nil {
		_ = t.DB.ReleaseTimerSlot(botID, "insight", slotKey, leaseToken)
		t.log().Warn("timers.insight_merge_failed", "conversation_id", conversationID,
			"error", mergeErr.Error())
		return
	}
	if err := t.DB.CompleteTimerSlot(botID, "insight", slotKey, leaseToken, "succeeded"); err != nil {
		t.log().Warn("timers.insight_slot_complete_failed", "conversation_id", conversationID,
			"error", err.Error())
	}
	t.publish("conversation.insight_updated", botID, "info", map[string]any{
		"conversation_id": conversationID,
		"insight_enabled": asBool(conversation["insight_enabled"]),
		"label_enabled":   asBool(conversation["label_enabled"]),
	})
	t.log().Info("conversation.insight_updated", "bot_id", botID, "conversation_id", conversationID)
}

// labelNames normalises the contract's label list. It accepts plain strings and
// {"name": ...} objects, drops blanks and duplicates, and preserves order.
func labelNames(value any) []string {
	var items []any
	switch typed := value.(type) {
	case []any:
		items = typed
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	default:
		return nil
	}
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		var name string
		switch typed := item.(type) {
		case string:
			name = strings.TrimSpace(typed)
		case map[string]any:
			name = strings.TrimSpace(asString(typed["name"]))
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// --- escalation timer -------------------------------------------------------

// RunEscalationOnce is insight_worker._run_escalation: for every bot with the
// escalation_guard plugin enabled, scan its 50 most recent conversations.
func (t *Timers) RunEscalationOnce() {
	if t.DB == nil || t.Features == nil {
		return
	}
	bots, err := t.DB.ListBots(store.BotFilter{})
	if err != nil {
		// Database hiccups must not stop the loop.
		t.log().Error("feature.insight.error", "error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	for _, bot := range bots {
		t.processEscalationBot(bot)
	}
}

func (t *Timers) processEscalationBot(bot store.Row) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error("feature.escalation.error", "bot_id", asString(bot["id"]),
				"error_code", "INTERNAL_ERROR", "detail", truncate(asString(recovered), 300))
		}
	}()
	resolved := t.Features.ResolveForBot(asString(bot["plugins_json"]))
	enabled := false
	window, threshold, cooldown := 12, 3, 45
	t.runCode("timer.tick", "escalation_guard",
		func(context.Context, features.PlanBinding) (any, error) {
			plugin, ok := resolved["escalation_guard"]
			if !ok || !plugin.Enabled {
				return false, nil
			}
			enabled = true
			window = intOption(plugin.Config, "window", 12)
			threshold = intOption(plugin.Config, "repeat_threshold", 3)
			cooldown = intOption(plugin.Config, "cooldown_minutes", 45)
			return true, nil
		})
	if !enabled {
		return
	}
	conversations, err := t.DB.ListConversations(store.ConversationFilter{
		BotID: asString(bot["id"]),
		Limit: 50,
	})
	if err != nil {
		t.log().Error("feature.escalation.error", "bot_id", asString(bot["id"]),
			"error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	for _, conversation := range conversations {
		t.checkEscalation(conversation, window, threshold, cooldown)
	}
}

// checkEscalation mirrors InsightWorker._check_escalation: dedupe by latest
// message, honour the cooldown, keep an unresolved escalation until answered,
// then merge the result and notify the operator.
func (t *Timers) checkEscalation(conversation store.Row, window, threshold, cooldown int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error("feature.escalation.error", "conversation_id", asString(conversation["id"]),
				"error_code", "INTERNAL_ERROR", "detail", truncate(asString(recovered), 300))
		}
	}()
	conversationID := asString(conversation["id"])
	marker := asString(conversation["last_message_at"])
	existing, err := t.DB.GetConversationInsight(conversationID)
	if err != nil {
		t.log().Warn("timers.escalation_read_failed", "conversation_id", conversationID,
			"error", err.Error())
		return
	}
	previous := map[string]any{}
	if existing != nil {
		if raw, ok := existing["escalation"].(map[string]any); ok && raw != nil {
			previous = raw
		}
	}
	if asString(previous["source_message_at"]) == marker {
		return // already evaluated for this latest message
	}
	if checkedAt := asString(previous["checked_at"]); checkedAt != "" {
		if last, ok := parseFlexibleTime(checkedAt); ok {
			if time.Since(last) < time.Duration(cooldown)*time.Minute {
				return
			}
		}
	}

	messages, err := t.DB.ListMessages(conversationID, window, "")
	if err != nil {
		t.log().Warn("timers.escalation_messages_failed", "conversation_id", conversationID,
			"error", err.Error())
		return
	}
	detection := Detect(messagesFromRows(messages), window, threshold)

	needsStaff := false
	var severity any
	signals := []any{}
	var reason any
	if detection != nil {
		needsStaff = true
		severity = detection.Severity
		for _, signal := range detection.Signals {
			signals = append(signals, signal)
		}
		reason = detection.Reason
	} else if asBool(previous["needs_staff"]) && !asBool(previous["resolved"]) {
		// Keep an unresolved escalation until an operator answers it.
		needsStaff = true
		severity = previous["severity"]
		signals = anySlice(previous["signals"])
		reason = previous["reason"]
	}
	resolved := asBool(previous["resolved"]) && !needsStaff

	if _, err := t.DB.MergeConversationInsightData(conversationID, map[string]any{
		"escalation": map[string]any{
			"needs_staff":       needsStaff,
			"severity":          severity,
			"signals":           signals,
			"reason":            reason,
			"source_message_at": nullIfEmpty(marker),
			"checked_at":        store.Now(),
			"resolved":          resolved,
		},
	}); err != nil {
		t.log().Warn("timers.escalation_merge_failed", "conversation_id", conversationID,
			"error", err.Error())
		return
	}
	if detection == nil {
		return
	}
	if _, err := t.DB.AddConversationLabel(conversationID, EscalationLabel, "escalation"); err != nil {
		t.log().Warn("timers.escalation_label_failed", "conversation_id", conversationID,
			"error", err.Error())
	}
	t.publish("conversation.escalation", asString(conversation["bot_id"]), "info", map[string]any{
		"conversation_id": conversationID,
		"severity":        severity,
		"reason":          reason,
	})
}

// messagesFromRows adapts newest-first store rows to the pure detector input.
func messagesFromRows(rows []store.Row) []Message {
	out := make([]Message, 0, len(rows))
	for _, row := range rows {
		out = append(out, Message{
			Direction: asString(row["direction"]),
			Body:      asString(row["body"]),
		})
	}
	return out
}

// anySlice normalises a stored JSON list, accepting []any and []string.
func anySlice(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []string:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, item)
		}
		return out
	}
	return []any{}
}

// parseFlexibleTime accepts Python's fromisoformat shapes. A naive timestamp is
// treated as UTC, like Python's `last.replace(tzinfo=timezone.utc)`.
func parseFlexibleTime(value string) (time.Time, bool) {
	if parsed, ok := jsonx.ParseTime(value); ok {
		return parsed, true
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999",
		"2006-01-02T15:04:05.999999-07:00",
		"2006-01-02T15:04:05-07:00",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}
