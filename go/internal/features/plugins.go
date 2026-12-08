package features

// Pure decisions for the plugins the Go control plane now executes itself:
// message_coalesce (wait window before calling the AI service), ai_concurrency
// (per-bot concurrency cap), chat_summary (when to refresh the rolling summary)
// and send_image (which product images a reply should attach).
//
// They mirror shared/features/engine.py but take an already-resolved feature
// map, exactly like ShouldRetrySend/TypingDelayMS in engine.go, so the workers
// can test the decisions without a database or an AI service.

import "strings"

const (
	// MaxCoalesceWindowSeconds caps message_coalesce.window_seconds: a
	// misconfigured bot must never stall every consumer for minutes.
	MaxCoalesceWindowSeconds = 6
	// MaxAIConcurrency is the hard ceiling for ai_concurrency.max_concurrent.
	// Operators may lower the number of simultaneous chats but cannot raise it
	// above four, even by editing the stored JSON by hand.
	MaxAIConcurrency = 4
	// DefaultAIConcurrency is the fallback cap when the manifest registry is
	// unavailable and the manifest default (ai_concurrency.json) when the
	// operator has not chosen a value.
	DefaultAIConcurrency = MaxAIConcurrency
	// DefaultSummaryWindow and DefaultSummaryMaxChars mirror chat_summary.json.
	DefaultSummaryWindow   = 30
	DefaultSummaryMaxChars = 1500
	// DefaultSendImageMaxImages mirrors send_image.json.
	DefaultSendImageMaxImages = 2
)

// CoalesceWindowSeconds returns how long a worker waits for extra customer
// messages before asking the AI service. 0 means "answer immediately".
func CoalesceWindowSeconds(resolved map[string]Entry) int {
	entry, ok := resolved["message_coalesce"]
	if !ok || !entry.Enabled {
		return 0
	}
	seconds := MaxCoalesceWindowSeconds
	if value, ok := toInt(entry.Config["window_seconds"]); ok {
		seconds = value
	}
	if seconds <= 0 {
		return 0
	}
	if seconds > MaxCoalesceWindowSeconds {
		return MaxCoalesceWindowSeconds
	}
	return seconds
}

// AIConcurrencyLimit returns the maximum number of concurrent GenerateReply
// calls for one bot. It is fail-safe: a missing or disabled plugin falls back
// to DefaultAIConcurrency (the hard ceiling), never to "unlimited". There is
// deliberately no way to express "no limit" here — operators may lower the cap
// but can never raise it above MaxAIConcurrency.
func AIConcurrencyLimit(resolved map[string]Entry) int {
	entry, ok := resolved["ai_concurrency"]
	if !ok {
		return DefaultAIConcurrency
	}
	if !entry.Enabled {
		// Fail-safe, not fail-open: disabling the plugin used to return 0, which
		// the semaphore read as "no limit". Fall back to the default cap instead.
		return DefaultAIConcurrency
	}
	limit := DefaultAIConcurrency
	if value, ok := toInt(entry.Config["max_concurrent"]); ok && value > 0 {
		limit = value
	}
	if limit < 1 {
		limit = 1
	}
	// Operators can lower the cap, never raise it above MaxAIConcurrency.
	if limit > MaxAIConcurrency {
		limit = MaxAIConcurrency
	}
	return limit
}

// SummaryConfig returns the rolling-summary chunk size and length cap.
// ok is false when chat_summary is disabled or missing.
func SummaryConfig(resolved map[string]Entry) (window, maxChars int, ok bool) {
	entry, found := resolved["chat_summary"]
	if !found || !entry.Enabled {
		return 0, 0, false
	}
	window, maxChars = DefaultSummaryWindow, DefaultSummaryMaxChars
	if value, ok := toInt(entry.Config["window"]); ok && value > 0 {
		window = value
	}
	if window < 5 {
		window = 5
	}
	if value, ok := toInt(entry.Config["max_chars"]); ok && value > 0 {
		maxChars = value
	}
	if maxChars < 300 {
		maxChars = 300
	}
	return window, maxChars, true
}

// SummaryDue reports whether enough new messages accumulated since the last
// stored summary (conversation_summary.summarized_upto).
func SummaryDue(newMessages, window int) bool {
	return window > 0 && newMessages >= window
}

// ProductImage is one stored image of a product (bot_products.images_json).
type ProductImage struct {
	MediaRef        string
	MediaPreviewRef string
}

// Product is the product shape the image matcher needs.
type Product struct {
	Name   string
	Code   string
	Images []ProductImage
}

// SendImageConfig returns max_images and delay_seconds for send_image.
// ok is false when the plugin is disabled or missing.
func SendImageConfig(resolved map[string]Entry) (maxImages, delaySeconds int, ok bool) {
	entry, found := resolved["send_image"]
	if !found || !entry.Enabled {
		return 0, 0, false
	}
	maxImages, delaySeconds = DefaultSendImageMaxImages, 2
	if value, ok := toInt(entry.Config["max_images"]); ok && value > 0 {
		maxImages = value
	}
	// The manifest schema caps images per product at 6.
	if maxImages > 6 {
		maxImages = 6
	}
	if value, ok := toInt(entry.Config["delay_seconds"]); ok && value >= 0 {
		delaySeconds = value
	}
	return maxImages, delaySeconds, true
}

// MatchProductImages returns the images of the product whose name or code
// appears in replyText. The longest match wins (the most specific product);
// product order breaks ties. At most maxImages references are returned, and no
// image is returned when nothing matches.
func MatchProductImages(replyText string, products []Product, maxImages int) []ProductImage {
	if maxImages < 1 {
		maxImages = 1
	}
	text := strings.ToLower(replyText)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	bestScore := 0
	var best []ProductImage
	for _, product := range products {
		score := 0
		name := strings.ToLower(strings.TrimSpace(product.Name))
		if name != "" && strings.Contains(text, name) && len(name) > score {
			score = len(name)
		}
		code := strings.ToLower(strings.TrimSpace(product.Code))
		if code != "" && strings.Contains(text, code) && len(code) > score {
			score = len(code)
		}
		if score == 0 || score <= bestScore || len(product.Images) == 0 {
			continue
		}
		bestScore = score
		best = product.Images
	}
	if len(best) == 0 {
		return nil
	}
	if len(best) > maxImages {
		best = best[:maxImages]
	}
	out := make([]ProductImage, len(best))
	copy(out, best)
	return out
}

// GroupMentionConfig reports whether group replies are gated on a mention and
// whether the "@" form is mandatory. Disabled by default so existing groups do
// not change behaviour until an operator turns the plugin on.
func GroupMentionConfig(resolved map[string]Entry) (enabled, requireAt bool) {
	entry, ok := resolved["group_mention"]
	if !ok || !entry.Enabled {
		return false, false
	}
	requireAt = true
	if value, exists := entry.Config["require_at"]; exists {
		requireAt = toBool(value)
	}
	return true, requireAt
}

// MessageMentions checks a group message against the bot name/phone. Matching
// is case-insensitive and tolerates the "@" prefix used by WhatsApp and Zalo.
func MessageMentions(body string, requireAt bool, candidates ...string) bool {
	lowered := strings.ToLower(body)
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(strings.ToLower(candidate))
		if candidate == "" {
			continue
		}
		if strings.Contains(lowered, "@"+candidate) {
			return true
		}
		if !requireAt && strings.Contains(lowered, candidate) {
			return true
		}
	}
	return false
}
