package timers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

const (
	// followupCounterWindow is followup_worker._COUNTER_WINDOW: a very wide
	// window keeps the counter until the customer replies, which resets it.
	followupCounterWindow = 100000
	// followupCandidateLimit is the `limit=20` passed by Python.
	followupCandidateLimit = 20
)

// FollowupConfig is the resolved `followup` plugin config.
type FollowupConfig struct {
	IdleMinutes   int
	MaxFollowups  int
	MinGapMinutes int
}

// ResolveFollowupConfig mirrors features_engine.followup_config: nil when the
// plugin is disabled or its stored config cannot be parsed. The manifest
// defaults fill missing keys (5 / 1 / 60).
func ResolveFollowupConfig(resolved map[string]features.Entry) *FollowupConfig {
	entry, ok := resolved["followup"]
	if !ok || !entry.Enabled {
		return nil
	}
	idle, ok := followupIntOption(entry.Config, "idle_minutes", 5)
	if !ok {
		return nil
	}
	maxFollowups, ok := followupIntOption(entry.Config, "max_followups", 1)
	if !ok {
		return nil
	}
	minGap, ok := followupIntOption(entry.Config, "min_gap_minutes", 60)
	if !ok {
		return nil
	}
	return &FollowupConfig{
		IdleMinutes:   maxInt(1, idle),
		MaxFollowups:  maxInt(1, maxFollowups),
		MinGapMinutes: maxInt(5, minGap),
	}
}

// followupIntOption differs from intOption: Python uses conf.get(key, default)
// and then int(), so a present-but-nil value is an error (None) rather than the
// default.
func followupIntOption(config map[string]any, key string, fallback int) (int, bool) {
	value, exists := config[key]
	if !exists {
		return fallback, true
	}
	if value == nil {
		return 0, false
	}
	return intValue(value)
}

// FollowupCandidate is the pure eligibility window check on one conversation
// row returned by ListIdleConversations:
//
//   - the latest message must be outbound (an unanswered inbound is a reply job);
//   - it must not be an operator message (the human took over);
//   - the conversation must not have AI blocked;
//   - the latest activity must be at least idleMinutes old.
func FollowupCandidate(conversation store.Row, now time.Time, idleMinutes int) bool {
	if conversation == nil {
		return false
	}
	if asString(conversation["last_direction"]) != "outbound" {
		return false
	}
	if asString(conversation["last_source"]) == "operator" {
		return false
	}
	// A human may have replied and the bot may have already sent a later
	// automatic message. In that case last_source is "bot", but the human
	// still owns the turn: no follow-up may fire until the customer writes
	// again. This is checked against the last inbound, not just the last row.
	lastInbound, hasInbound := jsonx.ParseTime(asString(conversation["latest_inbound_at"]))
	lastOperator, hasOperator := jsonx.ParseTime(asString(conversation["latest_operator_at"]))
	if hasOperator && (!hasInbound || !lastOperator.Before(lastInbound)) {
		return false
	}
	if asBool(conversation["ai_blocked"]) {
		return false
	}
	lastMessageAt := asString(conversation["last_message_at"])
	if lastMessageAt == "" {
		return false
	}
	last, ok := jsonx.ParseTime(lastMessageAt)
	if !ok {
		return false
	}
	if idleMinutes < 1 {
		idleMinutes = 1
	}
	return !last.After(now.Add(-time.Duration(idleMinutes) * time.Minute))
}

// WithinFollowupLimits mirrors FollowupWorker._within_limits: a missing state
// row means no follow-up yet, the counter caps the total, and the last event
// time spaces them apart.
func WithinFollowupLimits(state store.Row, cfg FollowupConfig, now time.Time) bool {
	if state == nil {
		return true
	}
	if asInt(state["counter"]) >= cfg.MaxFollowups {
		return false
	}
	last := asString(state["last_event_at"])
	if last == "" {
		return true
	}
	parsed, ok := jsonx.ParseTime(last)
	if !ok {
		return true
	}
	return now.Sub(parsed) >= time.Duration(cfg.MinGapMinutes)*time.Minute
}

// RunFollowupOnce is one full follow-up pass (FollowupWorker.run_once).
func (t *Timers) RunFollowupOnce() {
	if t.DB == nil || t.Features == nil {
		return
	}
	if !t.aiReady() {
		t.reportAIMissing("followup", "")
		return
	}
	bots, err := t.DB.ListBots(store.BotFilter{})
	if err != nil {
		t.log().Error("feature.followup.error", "error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	now := time.Now().UTC()
	for _, bot := range bots {
		t.processFollowupBot(bot, now)
	}
}

func (t *Timers) processFollowupBot(bot store.Row, now time.Time) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error("feature.followup.error", "bot_id", asString(bot["id"]),
				"error_code", "INTERNAL_ERROR", "detail", truncate(asString(recovered), 300))
		}
	}()
	botID := asString(bot["id"])
	if !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		return
	}
	// Python's AIWorker is the only follow-up generator, and it refuses to work
	// for a bot whose AI switch is off; the timer honours the same switch.
	if !asBool(bot["ai_enabled"]) {
		return
	}
	// Zero-balance owners must not burn provider calls on follow-ups: the
	// plugin is prepaid via the auto-reply surcharge, so without a balance
	// there is nothing to draw from.
	if ownerID := asString(bot["owner_id"]); ownerID != "" {
		if owner, ownerErr := t.DB.GetUserRaw(ownerID); ownerErr == nil && owner != nil &&
			asString(owner["role"]) != "admin" {
			if balance, balanceErr := t.DB.TokenBalance(ownerID); balanceErr == nil &&
				balance < features.PluginTokenCost("followup") {
				return
			}
		}
	}
	resolved := t.Features.ResolveForBot(asString(bot["plugins_json"]))
	var cfg *FollowupConfig
	t.runCode("timer.tick", "followup",
		func(context.Context, features.PlanBinding) (any, error) {
			cfg = ResolveFollowupConfig(resolved)
			return cfg, nil
		})
	if cfg == nil {
		return
	}
	cutoff := now.Add(-time.Duration(cfg.IdleMinutes) * time.Minute).Format(jsonx.TimeFormat)
	candidates, err := t.DB.ListIdleConversations(botID, cutoff, followupCandidateLimit)
	if err != nil {
		t.log().Error("feature.followup.error", "bot_id", botID,
			"error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	for _, conversation := range candidates {
		t.processFollowupCandidate(bot, conversation, resolved, cfg, now)
	}
}

func (t *Timers) processFollowupCandidate(bot store.Row, conversation store.Row,
	resolved map[string]features.Entry, cfg *FollowupConfig, now time.Time) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error("feature.followup.error", "bot_id", asString(bot["id"]),
				"conversation_id", asString(conversation["id"]),
				"error_code", "INTERNAL_ERROR", "detail", truncate(asString(recovered), 300))
		}
	}()
	if !FollowupCandidate(conversation, now, cfg.IdleMinutes) {
		return
	}
	botID := asString(bot["id"])
	conversationID := asString(conversation["id"])
	contactID := asString(conversation["contact_id"])

	// Blocked contacts (profanity / ai_auto_off / any enabled plugin) are never
	// followed up: features_engine.is_contact_blocked checks every enabled code.
	if t.contactBlocked(botID, contactID, resolved) {
		return
	}
	state, err := t.DB.GetFeatureState(botID, contactID, "followup")
	if err != nil {
		t.log().Error("feature.followup.error", "bot_id", botID, "conversation_id", conversationID,
			"error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	if !WithinFollowupLimits(state, *cfg, now) {
		return
	}

	// One logical follow-up slot per (bot, conversation, generation, latest
	// message). Concurrent ticks and a crash-retry cannot call the model or
	// commit two follow-ups for the same slot.
	slotKey := fmt.Sprintf("followup:%s:%s:%d:%s", botID, conversationID,
		asInt(conversation["ai_generation"]), asString(conversation["last_message_at"]))
	leaseToken := jsonx.NewID("timer")
	claimed, err := t.DB.ClaimTimerSlot(botID, "followup", slotKey, leaseToken,
		now.Add(2*time.Minute).UnixMilli(), asString(conversation["last_message_at"]))
	if err != nil {
		t.log().Error("feature.followup.error", "bot_id", botID, "conversation_id", conversationID,
			"error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	if !claimed {
		return
	}

	ctx, cancel := context.WithTimeout(t.baseContext(), t.aiTimeout())
	result, callErr := t.AI.Followup(ctx, botID, conversationID, cfg.IdleMinutes)
	cancel()
	if callErr != nil {
		_ = t.DB.ReleaseTimerSlot(botID, "followup", slotKey, leaseToken)
		t.reportAIFailure(botID, "followup", callErr.Error())
		return
	}
	text := followupReplyText(result)
	if text == "" {
		// An empty reply is a normal "stay quiet" outcome; keep the slot
		// terminal so the same watermark is not re-evaluated every tick.
		_ = t.DB.CompleteTimerSlot(botID, "followup", slotKey, leaseToken, "succeeded")
		return
	}
	if !t.sendFollowup(bot, conversation, contactID, text, cfg) {
		_ = t.DB.ReleaseTimerSlot(botID, "followup", slotKey, leaseToken)
		return
	}
	if err := t.DB.CompleteTimerSlot(botID, "followup", slotKey, leaseToken, "succeeded"); err != nil {
		t.log().Warn("timers.timer_slot_complete_failed", "bot_id", botID,
			"conversation_id", conversationID, "error", err.Error())
	}
}

// contactBlocked mirrors features_engine.is_contact_blocked: any enabled plugin
// with a live block for this contact skips the job.
func (t *Timers) contactBlocked(botID, contactID string, resolved map[string]features.Entry) bool {
	for code, entry := range resolved {
		if !entry.Enabled {
			continue
		}
		blocked, err := t.DB.FeatureStateBlocked(botID, contactID, code)
		if err != nil {
			t.log().Warn("timers.feature_state_failed", "bot_id", botID,
				"contact_id", contactID, "feature", code, "error", err.Error())
			continue
		}
		if blocked {
			return true
		}
	}
	return false
}

// followupReplyText extracts the first non-empty reply body. Python's
// generate_followup returns one string; the internal contract wraps it in
// `replies`. Only the first non-empty body is used, so one follow-up is stored.
func followupReplyText(result map[string]any) string {
	payload, ok := aiResult(result)
	if !ok {
		return ""
	}
	if replies, ok := payload["replies"].([]any); ok {
		for _, item := range replies {
			switch typed := item.(type) {
			case map[string]any:
				if body := strings.TrimSpace(asString(typed["body"])); body != "" {
					return body
				}
			case string:
				if body := strings.TrimSpace(typed); body != "" {
					return body
				}
			}
		}
	}
	for _, key := range []string{"body", "text", "reply"} {
		if body := strings.TrimSpace(asString(payload[key])); body != "" {
			return body
		}
	}
	return ""
}

// sendFollowup mirrors FollowupWorker._send: persist exactly one outbound
// message, touch the conversation, enqueue outbound:send, bump the counter,
// record the event and publish the realtime notifications.
func (t *Timers) sendFollowup(bot store.Row, conversation store.Row, contactID, text string,
	cfg *FollowupConfig) bool {
	botID := asString(bot["id"])
	// The AI call can take seconds; re-check the switches before committing so
	// turning the bot/AI off stops an in-flight follow-up too.
	if fresh, err := t.DB.GetBot(botID); err != nil || fresh == nil ||
		!asBool(fresh["enabled"]) || !asBool(fresh["ai_enabled"]) ||
		asString(fresh["activity_status"]) != "running" || asString(fresh["login_status"]) != "connected" {
		return false
	}
	conversationID := asString(conversation["id"])
	messageID := jsonx.NewID("m")
	body := text
	plan, err := t.DB.CommitReplyPlan(store.ReplyPlanParams{
		BotID:            botID,
		ConversationID:   conversationID,
		SourceGeneration: asInt(conversation["ai_generation"]),
		PlanKind:         "followup",
		ConfigRevision:   asString(bot["plugins_revision"]),
		NoReplyTo:        true,
		Parts:            []store.ReplyPlanPart{{MessageID: messageID, Body: body, ContentType: "text"}},
	})
	if err != nil {
		t.log().Error("feature.followup.error", "bot_id", botID, "conversation_id", conversationID,
			"error_code", "INTERNAL_ERROR", "detail", err.Error())
		t.addEvent(botID, "feature.followup.error", "error",
			"Không lưu được tin nhắc khách "+contactID+".")
		return false
	}
	if !plan.Created {
		return true
	}
	if err := t.DB.TouchConversation(conversationID, false); err != nil {
		t.log().Warn("timers.touch_failed", "conversation_id", conversationID, "error", err.Error())
	}
	if t.Queue != nil {
		t.Queue.Put(&queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      messageID,
			ConversationID: conversationID,
			BotID:          botID,
			ContactID:      contactID,
			Queue:          queue.OutboundSend,
		})
	}
	if _, err := t.DB.BumpFeatureState(botID, contactID, "followup", followupCounterWindow,
		fmt.Sprintf("followup %dm", cfg.IdleMinutes)); err != nil {
		t.log().Warn("timers.feature_bump_failed", "bot_id", botID,
			"contact_id", contactID, "error", err.Error())
	}
	// A bot reply makes the conversation "replied", exactly like the automatic
	// reply path (ai_worker.py sets this after storing its messages).
	if err := t.DB.SetConversationState(conversationID, "replied"); err != nil {
		t.log().Warn("timers.state_failed", "conversation_id", conversationID, "error", err.Error())
	}
	t.addEvent(botID, "feature.followup_sent", "info",
		fmt.Sprintf("Plugin theo đuổi: nhắc lại khách %s sau %d phút im lặng.",
			contactID, cfg.IdleMinutes))
	t.publish("feature.followup_sent", botID, "info", map[string]any{
		"conversation_id": conversationID,
		"contact_id":      contactID,
		"message_id":      messageID,
	})
	t.publish("message.replied", botID, "info", map[string]any{
		"message_id":       messageID,
		"reply_message_id": messageID,
		"conversation_id":  conversationID,
		"contact_id":       contactID,
		"source":           "bot",
		"followup":         true,
	})
	t.log().Info("feature.followup_sent", "bot_id", botID,
		"conversation_id", conversationID, "message_id", messageID)
	return true
}
