package webhooks

import (
	"strings"

	"botcontrolplane/internal/platform"
)

// intakeGOWAFromMe records an outgoing WhatsApp message that the human sent
// from the linked phone or WhatsApp Web. GOWA marks those deliveries with
// is_from_me=true. They are not customer turns, so they must never enter the
// inbound guard or trigger an AI reply; they are stored as operator messages so
// the transcript is complete and the follow-up timer stops for this silence
// cycle.
//
// A bot/app send may also be echoed with is_from_me=true. messaging
// RecordOperatorOutbound deduplicates that echo by platform id (and by a recent
// matching outbound row before the sender stores the platform id).
func (s *Service) intakeGOWAFromMe(envelope gowaEnvelope) map[string]any {
	payload := envelope.Payload
	contactID := strings.TrimSpace(firstString(payload, "chat_id", "from"))
	if contactID == "" || platform.IsSystemContact("whatsapp", contactID) {
		return gowaIgnored()
	}
	platformMessageID := strings.TrimSpace(asString(payload["id"]))
	if platformMessageID == "" {
		return gowaIgnored()
	}
	bot, err := s.DB.GetBotByInstance(envelope.SessionID)
	if err != nil || bot == nil {
		return gowaIgnored()
	}
	conversation, err := s.DB.GetConversationByContact(asString(bot["id"]), contactID)
	if err != nil || conversation == nil {
		// A message sent by the owner to a brand-new contact has no bot
		// conversation to attach to. Do not create one from a self-send.
		return gowaIgnored()
	}
	body := strings.TrimSpace(firstString(payload, "body", "text", "message"))
	contentType := "text"
	if body == "" {
		for _, kind := range []string{"image", "video", "audio", "document", "sticker"} {
			if _, ok := payload[kind].(map[string]any); ok {
				contentType = kind
				break
			}
		}
	}
	if body == "" && contentType == "text" {
		return gowaIgnored()
	}
	status, message, err := s.Messages.RecordOperatorOutbound(
		asString(conversation["id"]), body, contentType, platformMessageID)
	if err != nil {
		return gowaIgnored()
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
