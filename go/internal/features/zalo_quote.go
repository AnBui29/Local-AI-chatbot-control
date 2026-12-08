package features

import (
	"fmt"
	"strings"
)

const (
	ZaloQuoteAuto   = "auto"
	ZaloQuoteAlways = "always"
	ZaloQuoteNever  = "never"
)

// ZaloQuoteReplyMode returns the configured mode for the Zalo quote-reply
// plugin. ok is false when the plugin is missing or disabled, in which case
// automatic replies are sent as normal messages without a quote.
func ZaloQuoteReplyMode(resolved map[string]Entry) (string, bool) {
	entry, found := resolved["zalo_quote_reply"]
	if !found || !entry.Enabled {
		return ZaloQuoteNever, false
	}
	switch strings.ToLower(strings.TrimSpace(fmt.Sprint(entry.Config["mode"]))) {
	case ZaloQuoteAlways:
		return ZaloQuoteAlways, true
	case ZaloQuoteNever:
		return ZaloQuoteNever, true
	default:
		return ZaloQuoteAuto, true
	}
}
