package ai

// Part 6: in-process inbound guard, replacing the Python
// /internal/v1/features/inbound and /internal/v1/plugins/run endpoints for the
// guard segment (injection_guard, profanity_filter, ai_auto_off).

import (
	"context"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
)

// FeatureInbound runs the full inbound guard (all three plugins).
func (b *Brain) FeatureInbound(ctx context.Context, botID, conversationID, messageID string) (map[string]any, error) {
	return b.guardDecision(ctx, botID, conversationID, messageID, nil)
}

// PluginsRun runs only the guard bindings named by the inbound plan.
func (b *Brain) PluginsRun(ctx context.Context, botID, conversationID, messageID string,
	bindings []features.PlanBinding, planHash string) (map[string]any, error) {

	only := map[string]bool{}
	for _, binding := range bindings {
		if binding.Code != "" {
			only[binding.Code] = true
		}
	}
	if len(only) == 0 {
		only = nil
	}
	return b.guardDecision(ctx, botID, conversationID, messageID, only)
}

func (b *Brain) guardDecision(ctx context.Context, botID, conversationID, messageID string, only map[string]bool) (map[string]any, error) {
	result := map[string]any{
		"block_ai": false, "blocked": false, "reason": nil, "warn": nil, "state": "processing",
	}
	if b.DB == nil || b.Features == nil {
		return result, nil
	}
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil || bot == nil {
		return result, err
	}
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return result, err
	}
	message, err := b.DB.GetMessageRaw(messageID)
	if err != nil || message == nil {
		return result, err
	}
	resolved := b.resolveFeatures(bot)
	if len(resolved) == 0 {
		return result, nil
	}
	contactID := jsonx.AsString(conversation["contact_id"])
	body := jsonx.AsString(message["body"])

	// A contact already blocked by a persistent guard plugin stays blocked until
	// an operator removes the row. injection_guard is deliberately excluded: it
	// only refuses the offending message and never persists a block.
	for _, code := range []string{"profanity_filter", "ai_auto_off"} {
		entry, ok := resolved[code]
		if !ok || !entry.Enabled || !wanted(only, code) {
			continue
		}
		if blocked, _ := b.DB.FeatureStateBlocked(botID, contactID, code); blocked {
			result["block_ai"] = true
			result["blocked"] = true
			result["reason"] = code + "_blocked"
			result["state"] = "blocked"
			return result, nil
		}
	}

	// --- injection_guard --------------------------------------------------
	if entry, ok := resolved["injection_guard"]; ok && entry.Enabled && wanted(only, "injection_guard") {
		if category := features.DetectInjection(body); category != "" {
			action := strings.ToLower(jsonx.AsString(entry.Config["action"]))
			if action == "" {
				action = "refuse"
			}
			result["block_ai"] = true
			result["blocked"] = true
			result["reason"] = "injection:" + category
			if action != "block" {
				result["warn"] = entry.Config["warn_message"]
			}
			result["state"] = "blocked"
			return result, nil
		}
	}

	// --- profanity_filter -------------------------------------------------
	if entry, ok := resolved["profanity_filter"]; ok && entry.Enabled && wanted(only, "profanity_filter") {
		extra := features.ParseExtraWords(jsonx.AsString(entry.Config["extra_words"]))
		if hit := features.HasProfanity(body, extra); hit != "" {
			window := configInt(entry.Config, "window_minutes", 1440)
			count, _ := b.DB.BumpFeatureState(botID, contactID, "profanity_filter", window, "chửi: "+hit)
			threshold := configInt(entry.Config, "threshold", 2)
			if count >= threshold && configBool(entry.Config, "block_on_threshold", true) {
				b.blockFeature(botID, contactID, "profanity_filter", "chửi "+strconv.Itoa(count)+" lần")
				result["block_ai"] = true
				result["blocked"] = true
				result["reason"] = "profanity_block"
				result["warn"] = entry.Config["warn_message"]
				result["state"] = "blocked"
				return result, nil
			}
		}
	}

	// --- ai_auto_off ------------------------------------------------------
	if entry, ok := resolved["ai_auto_off"]; ok && entry.Enabled && wanted(only, "ai_auto_off") {
		if blocked, _ := b.DB.FeatureStateBlocked(botID, contactID, "ai_auto_off"); blocked {
			result["block_ai"] = true
			result["blocked"] = true
			result["reason"] = "ai_auto_off_blocked"
			result["state"] = "blocked"
			return result, nil
		}
		extra := features.ParseExtraWords(jsonx.AsString(entry.Config["extra_words"]))
		offtopic := false
		if configBool(entry.Config, "use_ai_classify", true) {
			// AI owns the judgement; a provider failure fails open so a legitimate
			// customer is never counted as off-topic while the classifier is down.
			if verdict, err := b.classifyOfftopic(ctx, botID, conversationID, messageID, body, extra); err == nil {
				offtopic = verdict
			}
		} else {
			offtopic = features.LooksOfftopic(body, b.productTermSet(botID), extra, nil)
		}
		if offtopic {
			window := configInt(entry.Config, "window_minutes", 60)
			count, _ := b.DB.BumpFeatureState(botID, contactID, "ai_auto_off", window, "linh tinh")
			threshold := configInt(entry.Config, "threshold", 3)
			if count >= threshold {
				b.blockFeature(botID, contactID, "ai_auto_off", "linh tinh "+strconv.Itoa(count)+" lần")
				result["block_ai"] = true
				result["blocked"] = true
				result["reason"] = "ai_auto_off_threshold"
				result["state"] = "blocked"
			}
		}
	}
	return result, nil
}

func (b *Brain) blockFeature(botID, contactID, code, note string) {
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
	_, _ = b.DB.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES (?, ?, ?, 0, ?, ?, ?, ?) "+
		"ON CONFLICT(bot_id, contact_id, feature_code) DO UPDATE SET "+
		"blocked_until = excluded.blocked_until, note = excluded.note, last_event_at = excluded.last_event_at",
		botID, contactID, code, stamp, stamp, "9999-12-31T23:59:59+00:00", note)
}

func (b *Brain) productTermSet(botID string) map[string]bool {
	out := map[string]bool{}
	rows, err := b.DB.ListBotProducts(botID)
	if err != nil {
		return out
	}
	for _, row := range rows {
		for _, field := range []string{"name", "code"} {
			if term := features.Normalize(jsonx.AsString(row[field])); term != "" {
				out[term] = true
			}
		}
	}
	return out
}

func wanted(only map[string]bool, code string) bool {
	return only == nil || only[code]
}

func configInt(config map[string]any, key string, fallback int) int {
	value, ok := config[key]
	if !ok {
		return fallback
	}
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed
		}
	}
	return fallback
}

func configBool(config map[string]any, key string, fallback bool) bool {
	value, ok := config[key]
	if !ok {
		return fallback
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case string:
		return typed == "1" || strings.EqualFold(typed, "true")
	}
	return fallback
}
