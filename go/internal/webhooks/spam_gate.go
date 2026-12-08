package webhooks

import (
	"fmt"
	"strings"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// shouldDropInboundSpam reports whether a decision should stop this webhook
// before media download, message persistence or AI queueing.
func shouldDropInboundSpam(decision store.InboundSpamDecision) bool {
	return decision.Status == store.InboundSpamBlockedTemp ||
		decision.Status == store.InboundSpamBlockedPermanent ||
		decision.Status == store.InboundSpamDuplicateIgnored ||
		decision.Status == store.InboundSpamGuardBlocked
}

func (s *Service) publishSpamDecision(instanceID, contactID string, decision store.InboundSpamDecision) {
	if !decision.Blocked || !decision.NewBlock {
		return
	}
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	botID := asString(bot["id"])
	contactName := contactID
	if conversation, convErr := s.DB.GetConversationByContact(botID, contactID); convErr == nil && conversation != nil {
		if name := strings.TrimSpace(asString(conversation["contact_name"])); name != "" {
			contactName = name
		}
	}
	severity := "warning"
	if decision.Permanent {
		severity = "critical"
	}
	description := fmt.Sprintf("Khách %s đã bị khóa tại bot %s.",
		contactName, asString(bot["name"]))
	_ = s.DB.AddEvent(jsonx.NewID("e"), botID, "spam.blocked", severity, description)
	if s.Hub == nil {
		return
	}
	payload := map[string]any{
		"bot_id":       botID,
		"bot_name":     asString(bot["name"]),
		"contact_id":   contactID,
		"contact_name": contactName,
		"permanent":    decision.Permanent,
	}
	s.Hub.Publish("spam.blocked", &botID, severity, payload)
	if decision.Permanent {
		// A bot-scoped event reaches the owner; this second event is for admins
		// who may not have the affected bot open.
		s.Hub.Publish("spam.permanent_block", nil, "critical", payload)
	}
}
