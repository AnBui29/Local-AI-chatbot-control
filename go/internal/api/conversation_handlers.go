package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/media"
	"botcontrolplane/internal/store"
)

func (a *App) listConversations(c *Ctx) *apierr.Error {
	filter := store.ConversationFilter{
		BotID:    c.Query("bot_id"),
		Platform: c.Query("platform"),
		State:    c.Query("state"),
		Query:    c.Query("q"),
		Limit:    c.Limit(),
	}
	if c.HasQuery("unread") {
		value := asBool(c.Query("unread"))
		filter.Unread = &value
	}
	if !c.IsAdmin() {
		filter.AllowedBotIDs, _ = a.allowedBotIDs(c.User)
		filter.AllowedContacts = a.allowedConversationContacts(c.User)
	}
	items, err := a.DB.ListConversations(filter)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if items == nil {
		items = []store.Row{}
	}
	for _, item := range items {
		item["can_send"] = a.conversationCanSend(c.User, item)
	}
	if len(items) > 0 {
		botIDs := make([]string, 0, len(items))
		seen := make(map[string]bool, len(items))
		for _, item := range items {
			botID := asString(item["bot_id"])
			if botID != "" && !seen[botID] {
				seen[botID] = true
				botIDs = append(botIDs, botID)
			}
		}
		byContact := make(map[string][]string, len(items))
		permanent := make(map[string]bool, len(items))
		for _, botID := range botIDs {
			blockedRows, blockErr := a.DB.ListBlockedContacts(botID, "")
			if blockErr != nil {
				return apierr.Unexpected(blockErr)
			}
			for _, row := range blockedRows {
				contactID := asString(row["contact_id"])
				code := asString(row["feature_code"])
				key := botID + "\x00" + contactID
				byContact[key] = append(byContact[key], code)
				if (code == "profanity_filter" || code == "ai_auto_off") &&
					asString(row["blocked_until"]) == featureBlockForever {
					permanent[key] = true
				}
			}
		}
		for _, item := range items {
			key := asString(item["bot_id"]) + "\x00" + asString(item["contact_id"])
			codes := byContact[key]
			item["feature_blocked"] = len(codes) > 0
			item["blocked_features"] = codes
			item["feature_permanent_blocked"] = permanent[key]
		}
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) getConversation(c *Ctx) *apierr.Error {
	conversation, err := a.DB.GetConversation(c.Param("conversation_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	resolved := map[string]features.Entry{}
	if bot != nil {
		resolved = a.Features.ResolveForBot(asString(bot["plugins_json"]))
	}
	payload := map[string]any{
		"updated_at": jsonx.Now(),
		"contact": map[string]any{
			"id":   conversation["contact_id"],
			"name": conversation["contact_name"],
		},
		"bot":                    a.publicBot(bot, c.IsAdmin()),
		"insight_plugin_enabled": resolved["lead_insight"].Enabled,
		"label_plugin_enabled":   resolved["auto_label"].Enabled,
	}
	for key, value := range conversation {
		payload[key] = value
	}
	payload["can_send"] = a.conversationCanSend(c.User, conversation)
	blockedCodes, blockErr := a.DB.ListActiveFeatureBlocks(asString(conversation["bot_id"]),
		asString(conversation["contact_id"]))
	if blockErr != nil {
		return apierr.Unexpected(blockErr)
	}
	payload["feature_blocked"] = len(blockedCodes) > 0
	payload["blocked_features"] = blockedCodes
	permanent, permErr := a.DB.PermanentGuardBlock(asString(conversation["bot_id"]),
		asString(conversation["contact_id"]))
	if permErr != nil {
		return apierr.Unexpected(permErr)
	}
	payload["feature_permanent_blocked"] = permanent
	return c.respond(payload)
}

func (a *App) listMessages(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	limit := 20
	if c.HasQuery("limit") {
		limit = c.Limit()
	}
	if afterID := strings.TrimSpace(c.Query("after_id")); afterID != "" {
		rows, err := a.DB.ListMessagesAfterID(conversationID, afterID, limit+1)
		if err != nil {
			return apierr.Unexpected(err)
		}
		hasMore := len(rows) > limit
		if hasMore {
			rows = rows[:limit]
		}
		return c.respond(map[string]any{
			"updated_at": jsonx.Now(),
			"items":      rows,
			"has_more":   hasMore,
			"send_guard": a.conversationSendGuard(conversation),
		})
	}
	items, err := a.DB.ListMessages(conversationID, limit, c.Query("cursor"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	cursor := any(nil)
	hasMore := false
	if len(items) > 0 {
		oldest := items[len(items)-1]
		hasMore, err = a.DB.HasMessagesBefore(conversationID, asString(oldest["created_at"]), asString(oldest["id"]))
		if err != nil {
			return apierr.Unexpected(err)
		}
		if hasMore {
			cursor = asString(oldest["created_at"]) + "|" + asString(oldest["id"])
		}
	}
	guardView := a.conversationSendGuard(conversation)
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"items":      items,
		"cursor":     cursor,
		"has_more":   hasMore,
		"send_guard": guardView,
	})
}

// conversationSendGuard returns the throttle view for the composer, or nil
// when the contact is clean.
func (a *App) conversationSendGuard(conversation store.Row) map[string]any {
	if conversation == nil {
		return nil
	}
	botID := asString(conversation["bot_id"])
	contactID := asString(conversation["contact_id"])
	if botID == "" || contactID == "" {
		return nil
	}
	guard, err := a.DB.GetManualSendGuard(botID, contactID)
	if err != nil || guard == nil {
		return nil
	}
	now := time.Now().UTC()
	if guard.State(now) == store.ManualSendStateClean {
		return nil
	}
	return store.ManualSendGuardView(*guard, now)
}

func (a *App) manualSendTarget(conversation store.Row) (ownerID, botID, contactName string) {
	botID = asString(conversation["bot_id"])
	if bot, err := a.DB.GetBotRaw(botID); err == nil && bot != nil {
		ownerID = asString(bot["owner_id"])
	}
	contactName = strings.TrimSpace(asString(conversation["contact_name"]))
	if contactName == "" {
		contactName = asString(conversation["contact_id"])
	}
	return ownerID, botID, contactName
}

// recordManualSendGuard publishes the throttle state to the owner and admins,
// and writes a durable event when a chat is locked so it is not missed while
// no admin is online.
func (a *App) recordManualSendGuard(conversation store.Row, decision store.ManualSendDecision, contactName string) {
	ownerID, botID, _ := a.manualSendTarget(conversation)
	view := store.ManualSendGuardView(decision.Guard, time.Now().UTC())
	if view["id"] != "" {
		view["strikes"] = decision.Strikes
		view["retry_after"] = decision.RetryAfter
		view["state"] = decision.State
	}
	a.Hub.Publish("security.manual_send_guard", &botID, "warning", map[string]any{
		"owner_id": ownerID,
		"guard":    view,
		"state":    decision.State,
	})
	if !decision.JustLocked {
		return
	}
	description := fmt.Sprintf(
		"Tài khoản %s bị khóa gửi tay tới %s (%s) của bot %s sau %d lần gửi quá nhanh.",
		ownerID, contactName, asString(conversation["contact_id"]), botID, decision.Strikes)
	_ = a.DB.AddEvent(a.DB.NewEventID(), botID, "security.manual_send_locked", "warning", description)
}

func (a *App) requireConversationSendScope(c *Ctx, conversation store.Row) *apierr.Error {
	if !a.conversationCanSend(c.User, conversation) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem hội thoại này.",
		})
	}
	return a.requireBotGrantScope(c.User, asString(conversation["bot_id"]), "send_messages")
}

// requireConversationWriteScope gates conversation mutations that change what
// the customer sees or what the bot sends. A read-only grant or a child
// account without can_send must not reach these handlers.
func (a *App) requireConversationWriteScope(c *Ctx, conversation store.Row) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được thay đổi hội thoại.",
		})
	}
	return a.requireConversationSendScope(c, conversation)
}

func (a *App) sendManual(c *Ctx) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được gửi tin.",
		})
	}
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationSendScope(c, conversation); apiErr != nil {
		return apiErr
	}
	if a.Messages.IsSystemContact(asString(conversation["platform"]), asString(conversation["contact_id"])) {
		return apierr.Raise("SEND_UNSUPPORTED_CONTACT", nil)
	}
	if asBool(conversation["chat_blocked"]) {
		return apierr.Raise("CHAT_BLOCKED", nil)
	}
	payload := c.Body()
	body := strings.TrimSpace(firstString(payload, "body"))
	clientToken := strings.TrimSpace(firstString(payload, "client_token"))
	replyToMessageID := strings.TrimSpace(firstString(payload, "reply_to_message_id"))
	tagName := ""
	if value, present := payload["tag_name"]; present {
		switch typed := value.(type) {
		case bool:
			if typed {
				tagName = strings.TrimSpace(asString(conversation["contact_name"]))
			}
		case string:
			tagName = strings.TrimSpace(typed)
		}
	}
	if tagName != "" && body != "" && !strings.HasPrefix(body, "@") {
		body = "@" + tagName + " " + body
	}
	mediaRef := strings.TrimSpace(firstString(payload, "media_ref"))
	mediaPreviewRef := strings.TrimSpace(firstString(payload, "media_preview_ref"))
	contentType := strings.TrimSpace(firstString(payload, "content_type"))
	if contentType == "" {
		if mediaRef != "" {
			contentType = "image"
		} else {
			contentType = "text"
		}
	}
	if inline := strings.TrimSpace(firstString(payload, "media_data")); inline != "" && mediaRef == "" {
		header, encoded, found := strings.Cut(inline, ",")
		if !found {
			return apierr.Raise("MEDIA_INVALID", nil)
		}
		dataType := strings.ToLower(strings.TrimPrefix(strings.SplitN(header, ";", 2)[0], "data:"))
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return apierr.Raise("MEDIA_INVALID", nil)
		}
		stored, err := media.SaveBytes(a.Settings.Root, raw, dataType)
		if err != nil {
			return apierr.Raise("MEDIA_INVALID", map[string]any{"reason": err.Error()})
		}
		mediaRef = stored.MediaRef
		mediaPreviewRef = stored.MediaPreviewRef
		contentType = stored.ContentType
		if err := a.DB.RegisterMedia([]string{stored.MediaRef, stored.MediaPreviewRef}, asString(c.User["id"])); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if mediaRef != "" && (contentType == "" || contentType == "image" || contentType == "video" || contentType == "file") {
		if detected := media.ContentTypeForRef(a.Settings.Root, mediaRef); detected != "" {
			contentType = detected
		}
	}
	if clientToken == "" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "client_token"})
	}
	if len([]rune(body)) > 4000 {
		return apierr.Raise("VALIDATION_BODY_TOO_LONG", nil)
	}
	if replyToMessageID != "" {
		quoted, quoteErr := a.DB.GetMessage(replyToMessageID)
		if quoteErr != nil {
			return apierr.Unexpected(quoteErr)
		}
		if quoted == nil || asString(quoted["conversation_id"]) != conversationID {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "reply_to_message_id"})
		}
	}
	if mediaRef != "" && media.Resolve(a.Settings.Root, mediaRef) == "" {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	if mediaPreviewRef != "" && media.Resolve(a.Settings.Root, mediaPreviewRef) == "" {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	if mediaRef != "" {
		if _, apiErr := a.requireMediaAccess(c.User, mediaRef); apiErr != nil {
			return apiErr
		}
	}
	if mediaPreviewRef != "" {
		if _, apiErr := a.requireMediaAccess(c.User, mediaPreviewRef); apiErr != nil {
			return apiErr
		}
	}
	if body == "" && mediaRef == "" {
		return apierr.Raise("VALIDATION_BODY_EMPTY", nil)
	}
	conversation, err = a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation != nil && jsonx.AsString(conversation["platform"]) == "messenger" {
		if deadline, parseErr := time.Parse(time.RFC3339Nano, jsonx.AsString(conversation["window_expires_at"])); parseErr == nil && time.Now().After(deadline) {
			return apierr.Raise("WINDOW_EXPIRED", nil)
		}
	}
	// A retried request with the same client token is idempotent and must not
	// consume the manual-send quota twice.
	duplicateToken := false
	if tokenRow, tokenErr := a.DB.GetClientToken(clientToken); tokenErr == nil && tokenRow != nil &&
		asString(tokenRow["conversation_id"]) == conversationID {
		duplicateToken = true
	}
	if !duplicateToken {
		ownerID, botID, contactName := a.manualSendTarget(conversation)
		decision, err := a.DB.ReserveManualSend(ownerID, botID, asString(conversation["platform"]),
			asString(conversation["contact_id"]), contactName, time.Now().UTC())
		if err != nil {
			return apierr.Unexpected(err)
		}
		if !decision.Allowed {
			a.recordManualSendGuard(conversation, decision, contactName)
			detail := store.ManualSendGuardView(decision.Guard, time.Now().UTC())
			detail["retry_after"] = decision.RetryAfter
			detail["strikes"] = decision.Strikes
			detail["state"] = decision.State
			if decision.State == store.ManualSendStateLocked {
				return apierr.Raise("SEND_LOCKED", detail)
			}
			return apierr.Raise("SEND_RATE_LIMITED", detail)
		}
	}
	status, message, apiErr := a.Messages.IntakeOperatorMessage(
		conversationID, body, clientToken, contentType, mediaRef, mediaPreviewRef, replyToMessageID)
	if apiErr != nil {
		return apiErr
	}
	switch status {
	case "conversation_not_found":
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	case "bot_not_ready":
		return apierr.Raise("BOT_NOT_READY", nil)
	}
	code := 201
	if status == "duplicate" {
		code = 200
	}
	return c.respondStatus(code, map[string]any{"message": message})
}

// sendAIReply handles the operator's "send with AI" action: the AI reads the
// recent conversation (and the rolling summary injected into the prompt) and
// sends one reply as the bot. It deliberately bypasses the auto-reply gates
// (ai_enabled / block_mode / ai_blocked), so it keeps working when auto-reply
// is turned off.
func (a *App) sendAIReply(c *Ctx) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được gửi tin.",
		})
	}
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationSendScope(c, conversation); apiErr != nil {
		return apiErr
	}
	if a.Messages.IsSystemContact(asString(conversation["platform"]), asString(conversation["contact_id"])) {
		return apierr.Raise("SEND_UNSUPPORTED_CONTACT", nil)
	}
	if asBool(conversation["chat_blocked"]) {
		return apierr.Raise("CHAT_BLOCKED", nil)
	}
	// Fail fast before spending an AI call when the bot cannot send right now.
	bot, botErr := a.DB.GetBot(asString(conversation["bot_id"]))
	if botErr != nil {
		return apierr.Unexpected(botErr)
	}
	if bot == nil || !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		return apierr.Raise("BOT_NOT_READY", nil)
	}
	cost := features.ReplyBaseCost()
	if apiErr := a.checkAITokenBudget(c, cost); apiErr != nil {
		return apiErr
	}
	parts, err := a.AI.DraftReply(c.R.Context(), asString(conversation["bot_id"]), conversationID)
	if err != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": err.Error()})
	}
	var messages []any
	for _, draft := range parts {
		text := strings.TrimSpace(draft)
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > 4000 {
			text = string(runes[:4000])
		}
		status, message, apiErr := a.Messages.IntakeBotMessage(conversationID, text, "text")
		if apiErr != nil {
			return apiErr
		}
		switch status {
		case "conversation_not_found":
			return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
		case "bot_not_ready":
			return apierr.Raise("BOT_NOT_READY", nil)
		}
		messages = append(messages, message)
	}
	if len(messages) == 0 {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": "AI trả về nội dung rỗng."})
	}
	if apiErr := a.chargeAIAction(c, cost, "ai_manual_reply"); apiErr != nil {
		// The replies are already stored and queued for the customer. Returning a
		// 500 here makes the operator press again and send duplicates, so report
		// success and leave a visible billing warning instead.
		_ = a.DB.AddEvent(jsonx.NewID("e"), asString(conversation["bot_id"]),
			"billing.charge_failed", "warning",
			"Đã gửi câu trả lời AI nhưng chưa trừ được token ("+apiErr.Spec.Code+"). Kiểm tra Nhật ký hoạt động và số dư token.")
		return c.respondStatus(201, map[string]any{
			"messages":        messages,
			"token_cost":      0,
			"billing_pending": true,
		})
	}
	return c.respondStatus(201, map[string]any{"messages": messages, "token_cost": cost})
}

func (a *App) markRead(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	if conversation, err := a.DB.GetConversation(conversationID); err != nil || conversation == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if err := a.DB.MarkConversationRead(conversationID); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"unread_count": 0})
}

func (a *App) markUnread(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	if conversation, err := a.DB.GetConversation(conversationID); err != nil || conversation == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	count, err := a.DB.MarkConversationUnread(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"unread_count": count})
}

func (a *App) setConversationAI(c *Ctx) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được thay đổi chặn chat.",
		})
	}
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationSendScope(c, conversation); apiErr != nil {
		return apiErr
	}
	value, present := c.Body()["blocked"]
	blocked, ok := value.(bool)
	if !present || !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "blocked"})
	}
	if !blocked && !c.IsAdmin() {
		permanent, permErr := a.DB.PermanentGuardBlock(asString(conversation["bot_id"]),
			asString(conversation["contact_id"]))
		if permErr != nil {
			return apierr.Unexpected(permErr)
		}
		if permanent {
			return apierr.Raise("PERMANENT_BLOCK_ADMIN_ONLY", map[string]any{
				"reason": "Khách bị plugin chặn vĩnh viễn; chỉ quản trị viên bỏ chặn được ở Quản lý khách hàng.",
			})
		}
	}
	if err := a.DB.SetConversationAIBlocked(conversationID, blocked); err != nil {
		return apierr.Unexpected(err)
	}
	botID := asString(conversation["bot_id"])
	contactID := asString(conversation["contact_id"])
	if !blocked {
		codes, clearErr := a.DB.ClearFeatureStateForContact(botID, contactID)
		if clearErr != nil {
			return apierr.Unexpected(clearErr)
		}
		for _, code := range codes {
			a.Hub.Publish("feature.contact_unblocked", &botID, "info", map[string]any{
				"conversation_id": conversationID,
				"feature_code":    code,
				"contact_id":      contactID,
			})
		}
	}
	a.Hub.Publish("conversation.ai_blocked_changed", &botID, "info", map[string]any{
		"conversation_id": conversationID, "blocked": blocked,
	})
	eventType := "conversation.ai_unblocked"
	description := asString(c.Raw["username"]) + " bỏ chặn chat tự động cho khách "
	if blocked {
		eventType = "conversation.ai_blocked"
		description = asString(c.Raw["username"]) + " chặn chat tự động cho khách "
	}
	contact := defaultString(conversation["contact_name"], asString(conversation["contact_id"]))
	description += contact + "."
	if blocked {
		description += " Plugin gợi ý chăm sóc khách vẫn chạy."
	}
	_ = a.DB.AddEvent(a.DB.NewEventID(), botID, eventType, "info", description)
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "ai_blocked": blocked})
}

func (a *App) setConversationChatBlock(c *Ctx) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được thay đổi chặn chat.",
		})
	}
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationSendScope(c, conversation); apiErr != nil {
		return apiErr
	}
	value, present := c.Body()["blocked"]
	blocked, ok := value.(bool)
	if !present || !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "blocked"})
	}
	if err := a.DB.SetConversationChatBlocked(conversationID, blocked); err != nil {
		return apierr.Unexpected(err)
	}
	botID := asString(conversation["bot_id"])
	a.Hub.Publish("conversation.chat_blocked_changed", &botID, "info", map[string]any{
		"conversation_id": conversationID, "blocked": blocked,
	})
	eventType := "conversation.chat_unblocked"
	description := "Bỏ chặn chat cho khách "
	if blocked {
		eventType = "conversation.chat_blocked"
		description = "Chặn chat cho khách "
	}
	contact := defaultString(conversation["contact_name"], asString(conversation["contact_id"]))
	description += contact + "."
	if blocked {
		description += " Không nhận tin nhắn mới và không gửi tin cho khách này."
	}
	_ = a.DB.AddEvent(a.DB.NewEventID(), botID, eventType, "info", description)
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "chat_blocked": blocked})
}

func (a *App) setConversationState(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	state := firstString(c.Body(), "state")
	if !store.ConversationStates[state] {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "state"})
	}
	if err := a.DB.SetConversationState(conversationID, state); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"state": state})
}

func (a *App) conversationSummary(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	summary, err := a.DB.GetConversationSummary(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	window, _, configured := a.summaryConfigForConversation(conversation)
	payload := map[string]any{
		"updated_at":      jsonx.Now(),
		"conversation_id": conversationID,
		"summary":         "",
		"summarized_upto": nil,
		"language":        "",
		"window":          window,
		"configured":      configured,
	}
	if summary != nil {
		payload["summary"] = summary["summary"]
		payload["summarized_upto"] = summary["summarized_upto"]
		payload["summary_updated_at"] = summary["updated_at"]
	}
	language, err := a.DB.GetConversationLanguage(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	payload["language"] = language
	payload["state"] = conversation["state"]
	payload["unread_count"] = conversation["unread_count"]
	return c.respond(payload)
}

// refreshConversationSummary lets an operator ask for the rolling summary on
// demand. It uses the same Brain.Summary path and conversation_summary table
// as the chat_summary plugin, so the text shown here is exactly the memory the
// AI reads in later prompts (when the plugin is enabled).
func (a *App) refreshConversationSummary(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	if a.AI == nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": "AI chưa sẵn sàng."})
	}
	window, maxChars, configured := a.summaryConfigForConversation(conversation)
	// Freeze the boundary before the AI call. Any message that arrives while
	// the provider is working must stay unsummarized for the next pass.
	previous, err := a.DB.GetConversationSummary(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	previousUpto := ""
	if previous != nil {
		previousUpto = asString(previous["summarized_upto"])
	}
	batch, err := a.DB.ListMessagesAfter(conversationID, previousUpto, 200)
	if err != nil {
		return apierr.Unexpected(err)
	}
	summarizedUpto := ""
	if len(batch) > 0 {
		summarizedUpto = asString(batch[len(batch)-1]["created_at"])
	}
	result, err := a.AI.Summary(c.R.Context(), asString(conversation["bot_id"]), conversationID, maxChars)
	if err != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": err.Error()})
	}
	summaryText := strings.TrimSpace(jsonx.AsString(result["summary"]))
	updated := false
	if summaryText != "" && summarizedUpto != "" {
		if err := a.DB.SetConversationSummary(conversationID, summaryText, summarizedUpto); err != nil {
			return apierr.Unexpected(err)
		}
		updated = true
		if a.Hub != nil {
			botID := asString(conversation["bot_id"])
			a.Hub.Publish("conversation.summary_updated", &botID, "info", map[string]any{
				"conversation_id": conversationID,
				"summary":         summaryText,
				"summarized_upto": summarizedUpto,
			})
		}
	}
	stored, err := a.DB.GetConversationSummary(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	payload := map[string]any{
		"updated_at":      jsonx.Now(),
		"conversation_id": conversationID,
		"summary":         "",
		"summarized_upto": nil,
		"window":          window,
		"configured":      configured,
		"updated":         updated,
		"message_count":   result["message_count"],
	}
	if stored != nil {
		payload["summary"] = stored["summary"]
		payload["summarized_upto"] = stored["summarized_upto"]
		payload["summary_updated_at"] = stored["updated_at"]
	}
	return c.respond(payload)
}

// summaryConfigForConversation returns the configured chat_summary window and
// output cap. When the plugin is off, the same manifest defaults are exposed
// read-only so the header dialog still has a useful label and an on-demand
// refresh keeps producing the shared memory block.
func (a *App) summaryConfigForConversation(conversation store.Row) (window, maxChars int, configured bool) {
	window, maxChars = features.DefaultSummaryWindow, features.DefaultSummaryMaxChars
	if a.Features == nil || conversation == nil {
		return window, maxChars, false
	}
	bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil || bot == nil {
		return window, maxChars, false
	}
	resolved := a.Features.ResolveForBot(asString(bot["plugins_json"]))
	if configuredWindow, configuredChars, ok := features.SummaryConfig(resolved); ok {
		return configuredWindow, configuredChars, true
	}
	return window, maxChars, false
}

func (a *App) retryAI(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	queued, err := a.Messages.RequeueWaitingAI(asString(conversation["bot_id"]), conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"conversation_id": conversationID, "queued": queued})
}

func (a *App) getInsight(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	resolved := map[string]features.Entry{}
	if bot != nil {
		resolved = a.Features.ResolveForBot(asString(bot["plugins_json"]))
	}
	insight, err := a.DB.GetConversationInsight(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	labels, err := a.DB.ListConversationLabels(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"updated_at":             jsonx.Now(),
		"conversation_id":        conversationID,
		"insight_enabled":        conversation["insight_enabled"],
		"label_enabled":          conversation["label_enabled"],
		"insight_plugin_enabled": resolved["lead_insight"].Enabled,
		"label_plugin_enabled":   resolved["auto_label"].Enabled,
		"insight":                insight,
		"labels":                 labels,
	})
}

func (a *App) setInsight(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	payload := c.Body()
	var insightEnabled, labelEnabled *bool
	if value, present := payload["insight_enabled"]; present && value != nil {
		typed, ok := value.(bool)
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "insight_enabled"})
		}
		insightEnabled = &typed
	}
	if value, present := payload["label_enabled"]; present && value != nil {
		typed, ok := value.(bool)
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "label_enabled"})
		}
		labelEnabled = &typed
	}
	if err := a.DB.SetConversationInsightFlags(conversationID, insightEnabled, labelEnabled); err != nil {
		return apierr.Unexpected(err)
	}
	updated, err := a.DB.GetConversation(conversationID)
	if err != nil || updated == nil {
		updated = conversation
	}
	botID := asString(updated["bot_id"])
	a.Hub.Publish("conversation.insight_flags_changed", &botID, "info", map[string]any{
		"conversation_id": conversationID,
		"insight_enabled": asBool(updated["insight_enabled"]),
		"label_enabled":   asBool(updated["label_enabled"]),
	})
	return c.respond(map[string]any{
		"updated_at":      jsonx.Now(),
		"conversation_id": conversationID,
		"insight_enabled": asBool(updated["insight_enabled"]),
		"label_enabled":   asBool(updated["label_enabled"]),
	})
}

func (a *App) refreshInsight(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	// Honour the same master switch as the automatic insight timer: the
	// bot-level lead_insight plugin plus the per-conversation flag.
	resolved := a.resolveBotFeatures(asString(conversation["bot_id"]))
	if !insightRefreshAllowed(conversation, resolved) {
		return c.respond(map[string]any{"conversation_id": conversationID, "refreshing": false})
	}
	if _, err := a.DB.MergeConversationInsightData(conversationID, map[string]any{
		"refreshing": true, "refresh_started_at": jsonx.Now(),
	}); err != nil {
		return apierr.Unexpected(err)
	}
	botID := asString(conversation["bot_id"])
	a.Hub.Publish("conversation.insight_refreshing", &botID, "info", map[string]any{
		"conversation_id": conversationID,
	})
	go a.runInsightRefresh(conversationID, botID)
	return c.respond(map[string]any{"conversation_id": conversationID, "refreshing": true})
}

// resolveBotFeatures loads the effective plugin state of a bot; an unknown bot
// resolves to the manifest defaults so the caller never panics.
func (a *App) resolveBotFeatures(botID string) map[string]features.Entry {
	if a.Features == nil {
		return map[string]features.Entry{}
	}
	bot, err := a.DB.GetBot(botID)
	if err != nil || bot == nil {
		return map[string]features.Entry{}
	}
	return a.Features.ResolveForBot(asString(bot["plugins_json"]))
}

// insightRefreshAllowed mirrors the automatic insight timer: the bot plugin AND
// the per-conversation flag must both allow the analysis. AI labels were
// removed from the chat, so auto_label no longer gates this path.
func insightRefreshAllowed(conversation store.Row, resolved map[string]features.Entry) bool {
	if conversation == nil {
		return false
	}
	return resolved["lead_insight"].Enabled && asBool(conversation["insight_enabled"])
}

// runInsightRefresh mirrors ai_worker.refresh_insight(force=True): analyse the
// transcript, merge the result, then always clear the refreshing flag.
func (a *App) runInsightRefresh(conversationID, botID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	defer func() {
		if _, err := a.DB.MergeConversationInsightData(conversationID, map[string]any{
			"refreshing": false, "refreshed_at": jsonx.Now(),
		}); err != nil {
			a.Logger.Warn("insight refresh finalise failed", "conversation_id", conversationID, "error", err)
		}
		a.Hub.Publish("conversation.insight_updated", &botID, "info", map[string]any{
			"conversation_id": conversationID, "ready": true,
		})
	}()
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return
	}
	// Re-check the master switch: flags may change while the job is queued.
	resolved := a.resolveBotFeatures(botID)
	if !insightRefreshAllowed(conversation, resolved) {
		return
	}
	result, callErr := a.AI.Insight(ctx, conversationID, true)
	if callErr != nil {
		_, _ = a.DB.MergeConversationInsightData(conversationID, map[string]any{
			"error": callErr.Error(),
		})
		return
	}
	// Persist source_message_at like timers/insight.go does: InsightStale
	// compares it with conversation.last_message_at, so without it the timer
	// would immediately re-run the analysis right after a manual refresh.
	patch := map[string]any{
		"generated_at":      jsonx.Now(),
		"source_message_at": asString(conversation["last_message_at"]),
	}
	if result != nil {
		if insight, ok := result["insight"].(map[string]any); ok {
			for key, value := range insight {
				patch[key] = value
			}
		}
	}
	delete(patch, "refreshing")
	if len(patch) > 0 {
		if _, err := a.DB.MergeConversationInsightData(conversationID, patch); err != nil {
			a.Logger.Warn("insight merge failed", "conversation_id", conversationID, "error", err)
		}
	}
}

func (a *App) resolveEscalation(c *Ctx) *apierr.Error {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	data, err := a.DB.GetConversationInsight(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if data == nil {
		data = map[string]any{}
	}
	alert, ok := data["escalation"].(map[string]any)
	if !ok || alert == nil {
		alert = map[string]any{}
	}
	alert["needs_staff"] = false
	alert["resolved"] = true
	alert["resolved_at"] = jsonx.Now()
	if _, err := a.DB.MergeConversationInsightData(conversationID, map[string]any{"escalation": alert}); err != nil {
		return apierr.Unexpected(err)
	}
	labels, err := a.DB.ListConversationLabels(conversationID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	for _, label := range labels {
		if asString(label["source"]) == "escalation" {
			_, _ = a.DB.DeleteConversationLabel(asString(label["id"]))
		}
	}
	botID := asString(conversation["bot_id"])
	a.Hub.Publish("conversation.escalation_resolved", &botID, "info", map[string]any{
		"conversation_id": conversationID,
	})
	return c.respond(map[string]any{"conversation_id": conversationID, "resolved": true})
}

func (a *App) deleteLabel(c *Ctx) *apierr.Error {
	labelID := c.Param("label_id")
	deleted, err := a.DB.DeleteConversationLabel(labelID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !deleted {
		return apierr.Raise("LABEL_NOT_FOUND", nil)
	}
	return c.respond(map[string]any{"deleted": labelID})
}

func (a *App) retryMessage(c *Ctx) *apierr.Error {
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được gửi tin.",
		})
	}
	messageID := c.Param("message_id")
	message, err := a.DB.GetMessage(messageID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if message == nil {
		return apierr.Raise("MESSAGE_NOT_FOUND", nil)
	}
	// Only a failed outbound send can be retried. An inbound row is the
	// customer's message; retrying it would echo their text back to them.
	if asString(message["direction"]) != "outbound" || asString(message["send_status"]) != "failed" {
		return apierr.Raise("MESSAGE_NOT_FAILED", nil)
	}
	conversation, err := a.DB.GetConversation(asString(message["conversation_id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conversation == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if apiErr := a.requireConversationSendScope(c, conversation); apiErr != nil {
		return apiErr
	}
	if a.Messages.IsSystemContact(asString(conversation["platform"]), asString(conversation["contact_id"])) {
		return apierr.Raise("SEND_UNSUPPORTED_CONTACT", nil)
	}
	if a.Sender == nil || !a.Sender.Retry(messageID) {
		return apierr.Raise("MESSAGE_NOT_FAILED", nil)
	}
	return c.respond(map[string]any{"message_id": messageID, "send_status": "pending"})
}
