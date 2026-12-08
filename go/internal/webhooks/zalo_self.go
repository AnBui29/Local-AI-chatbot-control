package webhooks

import (
	"strings"

	"botcontrolplane/internal/platform"
)

// intakeZaloSelfMessage records a message the human sent from the Zalo app or
// another Zalo device. The zca-js connector forwards those with
// kind=self_message because selfListen is enabled.
//
// They are not customer turns: they must never enter the inbound guard or
// trigger an AI reply. Recording them keeps the transcript complete and lets
// RecordOperatorOutbound deduplicate the echo of the control plane's own sends
// (that function matches by platform id, or by a recent matching outbound row
// while the sender has not stored the platform id yet).
func (s *Service) intakeZaloSelfMessage(instanceID string, payload map[string]any) map[string]any {
	contactID := strings.TrimSpace(firstString(payload, "contact_id", "sender_id", "from"))
	if contactID == "" || platform.IsSystemContact("zalo", contactID) {
		return map[string]any{"status": "ignored", "reason": "missing_contact"}
	}
	platformMessageID := strings.TrimSpace(firstString(payload, "platform_message_id", "message_id"))
	if platformMessageID == "" {
		return map[string]any{"status": "ignored", "reason": "missing_message_id"}
	}
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return map[string]any{"status": "ignored", "reason": "missing_bot"}
	}
	conversation, err := s.DB.GetConversationByContact(asString(bot["id"]), contactID)
	if err != nil || conversation == nil {
		// The owner may write to a brand-new contact. Do not create a
		// conversation from a self-send.
		return map[string]any{"status": "ignored", "reason": "conversation_not_found"}
	}
	body := strings.TrimSpace(firstString(payload, "body", "text", "message"))
	contentType := strings.TrimSpace(asString(payload["content_type"]))
	if contentType == "" {
		contentType = "text"
	}
	if body == "" && contentType == "text" {
		return map[string]any{"status": "ignored", "reason": "empty"}
	}
	status, message, err := s.Messages.RecordOperatorOutbound(
		asString(conversation["id"]), body, contentType, platformMessageID)
	if err != nil {
		return map[string]any{"status": "ignored", "reason": "store_failed"}
	}
	result := map[string]any{"ok": true, "status": status}
	if message != nil {
		result["message_id"] = asString(message["id"])
		result["conversation_id"] = asString(message["conversation_id"])
	}
	if status == "duplicate" {
		result["duplicate"] = true
	}
	return result
}
