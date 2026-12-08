package worker

import (
	"strings"
	"time"
)

// revokeMessage deletes a sent message for everyone on WhatsApp or Zalo.
func (w *Worker) revokeMessage(payload map[string]any) sendResult {
	messageID := strings.TrimSpace(pyStrOr(payload["platform_message_id"]))
	contactID := strings.TrimSpace(pyStrOr(payload["contact_id"]))
	if messageID == "" || contactID == "" {
		return sendFailure("INVALID_PAYLOAD", "Thiếu mã tin nhắn hoặc mã khách.")
	}
	switch w.st.platform {
	case "whatsapp":
		ctx, cancel := gowaContext(15)
		defer cancel()
		if err := w.gowaClient().RevokeMessage(ctx, messageID, contactID); err != nil {
			return mapGOWASendError(err)
		}
		return sendResult{ok: true}
	case "zalo":
		base := w.st.connectorBaseURL()
		if base == "" {
			return sendFailure("WORKER_UNAVAILABLE", "Connector chưa sẵn sàng.")
		}
		threadID, typeName := zaloThreadTarget(contactID)
		_, err := w.httpJSON(base+"/api/recall", "POST", map[string]any{
			"threadId": threadID,
			"type":     typeName,
			"msgId":    messageID,
		}, 15*time.Second, nil)
		if err != nil {
			return mapSendError("zalo", err)
		}
		return sendResult{ok: true}
	default:
		return sendFailure("ACTION_UNSUPPORTED", "Nền tảng này chưa hỗ trợ thu hồi tin nhắn.")
	}
}

// reactMessage sends (or removes, with an empty emoji) a reaction.
func (w *Worker) reactMessage(payload map[string]any) sendResult {
	messageID := strings.TrimSpace(pyStrOr(payload["platform_message_id"]))
	contactID := strings.TrimSpace(pyStrOr(payload["contact_id"]))
	if messageID == "" || contactID == "" {
		return sendFailure("INVALID_PAYLOAD", "Thiếu mã tin nhắn hoặc mã khách.")
	}
	emoji := pyStrOr(payload["emoji"])
	if _, present := payload["emoji"]; !present {
		emoji = "❤️"
	}
	if len([]rune(emoji)) > 8 {
		return sendFailure("INVALID_PAYLOAD", "Cảm xúc quá dài.")
	}
	switch w.st.platform {
	case "whatsapp":
		ctx, cancel := gowaContext(15)
		defer cancel()
		if err := w.gowaClient().ReactMessage(ctx, messageID, contactID, emoji); err != nil {
			return mapGOWASendError(err)
		}
		return sendResult{ok: true}
	case "zalo":
		base := w.st.connectorBaseURL()
		if base == "" {
			return sendFailure("WORKER_UNAVAILABLE", "Connector chưa sẵn sàng.")
		}
		threadID, typeName := zaloThreadTarget(contactID)
		_, err := w.httpJSON(base+"/api/react", "POST", map[string]any{
			"threadId": threadID,
			"type":     typeName,
			"msgId":    messageID,
			"icon":     emoji,
		}, 15*time.Second, nil)
		if err != nil {
			return mapSendError("zalo", err)
		}
		return sendResult{ok: true}
	default:
		return sendFailure("ACTION_UNSUPPORTED", "Nền tảng này chưa hỗ trợ thả cảm xúc.")
	}
}

// sendTyping tells Zalo that the account is typing. WhatsApp presence is
// handled by the caller's typing delay, so this endpoint is Zalo-only for now.
func (w *Worker) sendTyping(payload map[string]any) sendResult {
	if w.st.platform != "zalo" {
		return sendFailure("ACTION_UNSUPPORTED", "Nền tảng này chưa hỗ trợ trạng thái đang nhập.")
	}
	contactID := strings.TrimSpace(pyStrOr(payload["contact_id"]))
	base := w.st.connectorBaseURL()
	if contactID == "" || base == "" {
		return sendFailure("WORKER_UNAVAILABLE", "Connector chưa sẵn sàng.")
	}
	threadID, typeName := zaloThreadTarget(contactID)
	if _, err := w.httpJSON(base+"/api/typing", "POST", map[string]any{
		"threadId": threadID,
		"type":     typeName,
	}, 10*time.Second, nil); err != nil {
		return mapSendError("zalo", err)
	}
	return sendResult{ok: true}
}

// sendSeen marks a Zalo message as seen by the account.
func (w *Worker) sendSeen(payload map[string]any) sendResult {
	if w.st.platform != "zalo" {
		return sendFailure("ACTION_UNSUPPORTED", "Nền tảng này chưa hỗ trợ trạng thái đã xem.")
	}
	contactID := strings.TrimSpace(pyStrOr(payload["contact_id"]))
	messageID := strings.TrimSpace(pyStrOr(payload["platform_message_id"]))
	base := w.st.connectorBaseURL()
	if contactID == "" || messageID == "" || base == "" {
		return sendFailure("WORKER_UNAVAILABLE", "Connector chưa sẵn sàng.")
	}
	threadID, typeName := zaloThreadTarget(contactID)
	if _, err := w.httpJSON(base+"/api/seen", "POST", map[string]any{
		"threadId": threadID,
		"type":     typeName,
		"msgId":    messageID,
	}, 10*time.Second, nil); err != nil {
		return mapSendError("zalo", err)
	}
	return sendResult{ok: true}
}

func zaloThreadTarget(contactID string) (string, string) {
	threadID := contactID
	typeName := "user"
	if strings.HasPrefix(contactID, "group:") {
		typeName = "group"
	}
	if _, after, found := strings.Cut(contactID, ":"); found {
		threadID = after
	}
	return threadID, typeName
}
