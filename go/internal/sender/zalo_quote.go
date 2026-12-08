package sender

import (
	"strings"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

// normalizeZaloPlatformID undoes the Python-style ".0" suffix that older
// builds stored for numeric Zalo message ids. The connector compares ids
// against the raw numeric string, so a persisted "12345.0" would never match.
func normalizeZaloPlatformID(value string) string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasSuffix(trimmed, ".0") {
		return trimmed
	}
	prefix := strings.TrimSuffix(trimmed, ".0")
	if prefix == "" {
		return trimmed
	}
	for _, char := range prefix {
		if char < '0' || char > '9' {
			return trimmed
		}
	}
	return prefix
}

// isAutomaticAIReply reports whether the outbound row is the automatic answer
// to an inbound customer message. A manual "send with AI" has no reply target
// and an operator message is never governed by the Zalo quote plugin.
func isAutomaticAIReply(message store.Row) bool {
	if asString(message["source"]) != "bot" {
		return false
	}
	if strings.HasPrefix(asString(message["client_token"]), "manual-ai:") {
		return false
	}
	return strings.TrimSpace(asString(message["reply_to_message_id"])) != ""
}

// quoteTarget decides which message (if any) the outbound message should quote.
// A manual composer choice (quoted_message_id) always wins. On Zalo the
// zalo_quote_reply plugin decides the automatic-reply behaviour:
//   - disabled/never: no quote, sent as a normal message
//   - always: quote the customer's triggering message
//   - auto (default): only quote when the customer themselves replied to a
//     specific message, and quote that same message back.
func (s *Sender) quoteTarget(bot, message store.Row) string {
	if quoteID := strings.TrimSpace(asString(message["quoted_message_id"])); quoteID != "" {
		return quoteID
	}
	triggerID := strings.TrimSpace(asString(message["reply_to_message_id"]))
	if triggerID == "" {
		return ""
	}
	if asString(bot["platform"]) != "zalo" || !isAutomaticAIReply(message) {
		return triggerID
	}
	mode, ok := features.ZaloQuoteReplyMode(s.resolved(bot))
	if !ok || mode == features.ZaloQuoteNever {
		return ""
	}
	if mode == features.ZaloQuoteAlways {
		return triggerID
	}
	trigger, err := s.DB.GetMessage(triggerID)
	if err != nil || trigger == nil {
		return ""
	}
	return strings.TrimSpace(asString(trigger["quoted_message_id"]))
}
