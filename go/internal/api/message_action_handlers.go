package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// loadActionableMessage resolves a message and enforces the same write + bot
// access rules as sending. Message IDs are global, so without the bot check a
// child account could act on another owner's conversation by guessing an ID.
func (a *App) loadActionableMessage(c *Ctx) (store.Row, store.Row, store.Row, *apierr.Error) {
	if !a.canSendMessages(c.User) {
		return nil, nil, nil, apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được thay đổi tin nhắn.",
		})
	}
	message, err := a.DB.GetMessage(c.Param("message_id"))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if message == nil {
		return nil, nil, nil, apierr.Raise("MESSAGE_NOT_FOUND", nil)
	}
	conversation, err := a.DB.GetConversation(asString(message["conversation_id"]))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return nil, nil, nil, apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if !a.conversationVisible(c.User, conversation) {
		return nil, nil, nil, apierr.Raise("MESSAGE_NOT_FOUND", nil)
	}
	if !a.conversationCanSend(c.User, conversation) {
		return nil, nil, nil, apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem hội thoại này.",
		})
	}
	bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, nil, nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if apiErr := a.requireBotGrantScope(c.User, asString(bot["id"]), "send_messages"); apiErr != nil {
		return nil, nil, nil, apiErr
	}
	allowed, allowAll := a.allowedBotIDs(c.User)
	if !allowAll && !contains(allowed, asString(bot["id"])) {
		return nil, nil, nil, apierr.Raise("MESSAGE_NOT_FOUND", nil)
	}
	return message, conversation, bot, nil
}

func (a *App) publishMessageAction(bot store.Row, event string, payload map[string]any) {
	if a.Hub == nil {
		return
	}
	botID := asString(bot["id"])
	a.Hub.Publish(event, &botID, "info", payload)
}

// hideMessage deletes a message only for this installation. The customer keeps
// their copy and no WhatsApp request is made, so this also works for a failed
// send that has no platform message id.
func (a *App) hideMessage(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadActionableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	messageID := asString(message["id"])
	if asString(message["hidden_at"]) == "" {
		won, err := a.DB.HideMessage(messageID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if !won {
			return apierr.Raise("MESSAGE_NOT_FOUND", nil)
		}
		a.publishMessageAction(bot, "message.hidden", map[string]any{
			"message_id":      messageID,
			"conversation_id": asString(conversation["id"]),
		})
	}
	return c.respond(map[string]any{"message_id": messageID, "hidden": true})
}

// revokeMessage deletes the message for everyone through the WhatsApp worker.
func (a *App) revokeMessage(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadActionableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	messageID := asString(message["id"])
	if asString(message["direction"]) != "outbound" {
		return apierr.Raise("MESSAGE_NOT_REVOCABLE", map[string]any{
			"reason": "Chỉ thu hồi được tin do tài khoản này gửi.",
		})
	}
	platformID := asString(message["platform_message_id"])
	if platformID == "" || asString(message["send_status"]) == "pending" || asString(message["send_status"]) == "failed" {
		return apierr.Raise("MESSAGE_NOT_REVOCABLE", map[string]any{
			"reason": "Tin chưa gửi được nên không thể thu hồi với khách; hãy xóa ở phía tôi.",
		})
	}
	if asString(message["revoked_at"]) != "" {
		return c.respond(map[string]any{"message_id": messageID, "revoked": true})
	}
	if createdAt, ok := store.ParseTime(asString(message["created_at"])); ok &&
		asString(conversation["platform"]) == "whatsapp" && time.Since(createdAt) > 60*time.Hour {
		return apierr.Raise("REVOKE_WINDOW_EXPIRED", map[string]any{
			"reason": "WhatsApp chỉ cho thu hồi trong khoảng 2 ngày 12 giờ.",
		})
	}
	if _, apiErr := a.callWorkerAction(bot, "/revoke", map[string]any{
		"platform_message_id": platformID,
		"contact_id":          asString(conversation["contact_id"]),
	}); apiErr != nil {
		return apiErr
	}
	if _, err := a.DB.RevokeMessage(messageID); err != nil {
		return apierr.Unexpected(err)
	}
	a.publishMessageAction(bot, "message.revoked", map[string]any{
		"message_id":      messageID,
		"conversation_id": asString(conversation["id"]),
	})
	return c.respond(map[string]any{"message_id": messageID, "revoked": true})
}

// reactMessage sends a heart (or another short emoji) to the customer.
func (a *App) reactMessage(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadActionableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	messageID := asString(message["id"])
	platformID := asString(message["platform_message_id"])
	if platformID == "" || asString(message["revoked_at"]) != "" {
		return apierr.Raise("MESSAGE_NOT_REACTABLE", map[string]any{
			"reason": "Tin này không còn để thả cảm xúc.",
		})
	}
	emoji := jsonx.AsString(c.Body()["emoji"])
	if _, present := c.Body()["emoji"]; !present {
		emoji = "❤️"
	}
	if len([]rune(emoji)) > 8 {
		return apierr.Raise("INVALID_EMOJI", map[string]any{"reason": "Cảm xúc quá dài."})
	}
	if _, apiErr := a.callWorkerAction(bot, "/react", map[string]any{
		"platform_message_id": platformID,
		"contact_id":          asString(conversation["contact_id"]),
		"emoji":               emoji,
	}); apiErr != nil {
		return apiErr
	}
	if _, err := a.DB.SetMessageReaction(messageID, emoji); err != nil {
		return apierr.Unexpected(err)
	}
	a.publishMessageAction(bot, "message.reacted", map[string]any{
		"message_id":      messageID,
		"conversation_id": asString(conversation["id"]),
		"emoji":           emoji,
	})
	return c.respond(map[string]any{"message_id": messageID, "emoji": emoji})
}

// seenMessage marks a Zalo message as read by the account.
func (a *App) seenMessage(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadActionableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	if asString(conversation["platform"]) != "zalo" {
		return apierr.Raise("ACTION_UNSUPPORTED", map[string]any{"reason": "Chỉ Zalo hỗ trợ gửi trạng thái đã xem."})
	}
	platformID := asString(message["platform_message_id"])
	if platformID == "" {
		return apierr.Raise("MESSAGE_NOT_FOUND", map[string]any{"reason": "Tin chưa có mã nền tảng."})
	}
	if _, apiErr := a.callWorkerAction(bot, "/seen", map[string]any{
		"platform_message_id": platformID,
		"contact_id":          asString(conversation["contact_id"]),
	}); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"message_id": asString(message["id"]), "seen": true})
}

// sendTyping shows the "đang nhập..." state to a Zalo customer.
func (a *App) sendTyping(c *Ctx) *apierr.Error {
	conversation, apiErr := a.requireConversationAccess(c.User, c.Param("conversation_id"))
	if apiErr != nil {
		return apiErr
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	if asString(conversation["platform"]) != "zalo" {
		return apierr.Raise("ACTION_UNSUPPORTED", map[string]any{"reason": "Chỉ Zalo hỗ trợ trạng thái đang nhập."})
	}
	bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil || bot == nil {
		return apierr.Unexpected(err)
	}
	if _, apiErr := a.callWorkerAction(bot, "/typing", map[string]any{
		"contact_id": asString(conversation["contact_id"]),
	}); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"typing": true})
}

// callWorkerAction forwards one revoke/react request to the bot's local worker.
func (a *App) callWorkerAction(bot store.Row, actionPath string, payload map[string]any) (map[string]any, *apierr.Error) {
	if a.Manager == nil {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", nil)
	}
	handle, _ := a.Manager.Snapshot()[asString(bot["instance_id"])].(map[string]any)
	if handle == nil || !asBool(handle["alive"]) {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": "Bot chưa chạy."})
	}
	port := asInt(handle["port"])
	if port == 0 {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": "Worker không phản hồi."})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d%s", port, actionPath), bytes.NewReader(raw))
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": err.Error()})
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	var decoded map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &decoded)
	}
	if response.StatusCode >= 400 {
		workerCode := asString(decoded["error_code"])
		detail := strings.TrimSpace(asString(decoded["message"]))
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", response.StatusCode)
		}
		switch workerCode {
		case "BOT_NOT_READY":
			return nil, apierr.Raise("BOT_NOT_READY", map[string]any{"reason": detail})
		case "ACTION_UNSUPPORTED":
			return nil, apierr.Raise("ACTION_UNSUPPORTED", map[string]any{"reason": detail})
		default:
			return nil, apierr.Raise("ACTION_FAILED", map[string]any{
				"reason":      detail,
				"worker_code": workerCode,
			})
		}
	}
	return decoded, nil
}
