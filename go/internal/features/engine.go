package features

// Runtime rules from shared/features/engine.py that the sender needs.

import "strings"

// permanentSendErrors are never retried.
var permanentSendErrors = map[string]bool{
	"SEND_FAILED_PERMANENT": true,
	"INVALID_RECIPIENT":     true,
	"CONTACT_BLOCKED":       true,
	"MEDIA_INVALID":         true,
	"PROVIDER_BAD_REQUEST":  true,
	// The Meta app/token is gone or revoked: every retry fails the same way.
	"INVALID_TOKEN": true,
	// The app lacks pages_messaging; retrying cannot grant the permission.
	"MISSING_PERMISSION": true,
	// Messenger only allows replies inside the 24h customer window.
	"OUTSIDE_24H_WINDOW": true,
	"WINDOW_EXPIRED":     true,
	// No Page ID configured: the send cannot be routed at all.
	"MISSING_PAGE_ID": true,
	// The Control Plane gave up waiting while the worker may still have
	// delivered the message; retrying could duplicate it for the customer.
	"SEND_TIMEOUT_UNKNOWN": true,
	// The process restarted mid-send; the platform may already have delivered it.
	"SEND_INTERRUPTED": true,
	"PARTIAL_SEND":     true,
}

// shouldRetrySend mirrors engine.should_retry_send for an already-resolved
// feature map.
func ShouldRetrySend(resolved map[string]Entry, errorCode string, attempts int) (bool, float64) {
	entry, ok := resolved["retry_failed"]
	if !ok || !entry.Enabled {
		return false, 0
	}
	if permanentSendErrors[errorCode] {
		return false, 0
	}
	config := entry.Config
	maxAttempts := 2
	if value, ok := toInt(config["max_retries"]); ok {
		maxAttempts = value
	} else if value, ok := toInt(config["max_attempts"]); ok {
		// One-release alias for configs not yet migrated.
		maxAttempts = value
	}
	delay := 3
	if value, ok := toInt(config["delay_seconds"]); ok {
		delay = value
	}
	if attempts >= maxAttempts {
		return false, 0
	}
	if delay < 0 {
		delay = 0
	}
	return true, float64(delay)
}

// TypingDelayMS mirrors engine.typing_delay_ms: base + per-char, clamped.
func TypingDelayMS(resolved map[string]Entry, text string) int {
	entry, ok := resolved["typing_delay"]
	if !ok || !entry.Enabled {
		return 0
	}
	config := entry.Config
	base := 300
	if value, ok := toInt(config["base_ms"]); ok {
		base = value
	}
	perChar := 18
	if value, ok := toInt(config["per_char_ms"]); ok {
		perChar = value
	}
	low := 500
	if value, ok := toInt(config["min_ms"]); ok {
		low = value
	}
	high := 5000
	if value, ok := toInt(config["max_ms"]); ok {
		high = value
	}
	value := base + perChar*len([]rune(strings.TrimSpace(text)))
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
