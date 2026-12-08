package features

import (
	"math"
	"sync"
)

// Token prices are deliberately centralised here so the plugin catalogue, the
// API and the billing worker cannot drift apart. Admins can override the reply
// base and individual AI plugin prices at runtime; the constants below remain
// the defaults used when no override exists.
const (
	// BasicAITokenCost is the fallback price for an AI plugin that does not
	// declare an explicit price. AI helper actions (rewrite, optimisation,
	// price editing) are free: they do not send anything to the customer.
	BasicAITokenCost = 0.7
	// DefaultReplyBaseTokenCost is the built-in price of one automatic AI reply.
	DefaultReplyBaseTokenCost = 1.4
	InboundDisplayTokenCost   = 0.5
)

// pluginTokenCosts overrides the default for AI plugins. Code plugins never
// appear here: they run without an AI call and therefore cost no token.
var pluginTokenCosts = map[string]float64{
	// Light AI prompts: one short classification/instruction pass.
	"smart_chat":       0.7,
	"product_pitch":    0.7,
	"auto_language":    0.7,
	"language_lock":    0.7,
	"language_choice":  0.7,
	"ai_auto_off":      0.7,
	"injection_guard":  0.7,
	"profanity_filter": 0.7,
	"escalation_guard": 0.7,

	// Customer addressing runs one short gender-inference call per contact, not
	// per reply, so it is excluded from the per-reply surcharge.
	"customer_addressing": 0,

	// Auxiliary AI jobs read a conversation and write a summary/label/follow-up.
	"auto_label":   0.9,
	"chat_summary": 0.9,
	"lead_insight": 0.9,
	"followup":     0.9,

	// Web search adds an external call and a larger prompt.
	"web_search": 1.4,

	// Reply suggestions are a separate AI call charged once per customer
	// coalesced turn, not a per-auto-reply surcharge.
	"reply_suggestions": 1.4,

	// Vision sends image bytes to the model and is charged only on a turn that
	// actually contains an image/GIF.
	"image_reader": 1.4,
}

var tokenPriceState = struct {
	sync.RWMutex
	replyBase float64
	plugins   map[string]float64
}{
	replyBase: DefaultReplyBaseTokenCost,
	plugins:   map[string]float64{},
}

// ReplyBaseCost is the current admin-configured price of one automatic AI reply.
func ReplyBaseCost() float64 {
	tokenPriceState.RLock()
	defer tokenPriceState.RUnlock()
	return tokenPriceState.replyBase
}

// InboundDisplayCost is the admin-configured fee for one customer message that
// is processed and shown in the owner's inbox. Without an override it falls
// back to InboundDisplayTokenCost.
func InboundDisplayCost() float64 {
	if cost, ok := pluginOverride("inbound_display"); ok {
		return cost
	}
	return InboundDisplayTokenCost
}

// DefaultPluginTokenCost returns the built-in price for a plugin code.
func DefaultPluginTokenCost(code string) float64 {
	if cost, ok := pluginTokenCosts[code]; ok {
		return cost
	}
	return 0
}

func pluginOverride(code string) (float64, bool) {
	tokenPriceState.RLock()
	defer tokenPriceState.RUnlock()
	cost, ok := tokenPriceState.plugins[code]
	return cost, ok
}

func cleanPrice(value, fallback float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return fallback
	}
	if value > 100 {
		return 100
	}
	return math.Round(value*1000) / 1000
}

// SetTokenPrices applies a persisted admin snapshot. Unknown codes are kept in
// the map so a future plugin with the same code inherits the configured price;
// only AI plugins are ever billed, and ManifestTokenCost enforces that.
func SetTokenPrices(replyBase float64, plugins map[string]float64) {
	next := make(map[string]float64, len(plugins))
	for code, price := range plugins {
		if code == "" {
			continue
		}
		next[code] = cleanPrice(price, 0)
	}
	tokenPriceState.Lock()
	tokenPriceState.replyBase = cleanPrice(replyBase, DefaultReplyBaseTokenCost)
	tokenPriceState.plugins = next
	tokenPriceState.Unlock()
}

// ResetTokenPrices restores the built-in defaults. Used by tests and by a full
// reset from the admin UI.
func ResetTokenPrices() {
	SetTokenPrices(DefaultReplyBaseTokenCost, nil)
}

// IsPricedPlugin reports whether a plugin consumes AI tokens. Code-only
// plugins are free even when their runtime is the Python service.
func IsPricedPlugin(code string) bool {
	if _, ok := pluginOverride(code); ok {
		return true
	}
	_, ok := pluginTokenCosts[code]
	return ok
}

// PluginTokenCost returns the price shown by the UI and used for per-plugin
// charges. Reply suggestions are charged by the worker per customer turn, so
// ResolvedPluginTokenCost deliberately excludes them from the auto-reply bill.
func PluginTokenCost(code string) float64 {
	if cost, ok := pluginOverride(code); ok {
		return cost
	}
	return DefaultPluginTokenCost(code)
}

// DefaultManifestTokenCost returns the built-in price without admin overrides.
func DefaultManifestTokenCost(manifest Manifest) float64 {
	if cost, ok := pluginTokenCosts[manifest.Code]; ok {
		return cost
	}
	if manifest.Kind == "code" {
		return 0
	}
	if manifest.Kind == "ai" || manifest.Runtime == "ai" {
		return BasicAITokenCost
	}
	for _, binding := range manifest.Bindings {
		if binding.Runtime == "ai" {
			return BasicAITokenCost
		}
	}
	return 0
}

// ManifestTokenCost handles future AI manifests without requiring a code
// change in the API layer. Explicit prices always win over the heuristic.
func ManifestTokenCost(manifest Manifest) float64 {
	// Code-only plugins never call the model, so a stray persisted override can
	// never turn them into a paid service.
	if manifest.Kind == "code" {
		return 0
	}
	if cost, ok := pluginOverride(manifest.Code); ok {
		return cost
	}
	return DefaultManifestTokenCost(manifest)
}

// EnabledPluginTokenCost sums the prices of enabled AI plugins for one bot.
// It is used as a per-reply surcharge, so a code-only plugin bundle stays free.
func (r *Registry) EnabledPluginTokenCost(pluginsJSON string) float64 {
	if r == nil {
		return 0
	}
	return r.ResolvedPluginTokenCost(r.ResolveForBot(pluginsJSON), true)
}

// ResolvedPluginTokenCost is the runtime variant: callers pass the already
// entitlement-filtered entries from Worker.resolveFeatures so a suite plugin
// that is disabled for this bot is never charged. image_reader is charged only
// when the customer actually sent an image/GIF on this turn.
func (r *Registry) ResolvedPluginTokenCost(resolved map[string]Entry, hasImage bool) float64 {
	if r == nil {
		return 0
	}
	total := 0.0
	for _, manifest := range r.Load() {
		entry, ok := resolved[manifest.Code]
		if !ok || !entry.Enabled {
			continue
		}
		if manifest.Code == "image_reader" && !hasImage {
			continue
		}
		// Suggestions have their own per-turn charge in the worker; adding
		// them here would bill every automatic reply twice.
		if manifest.Code == "reply_suggestions" {
			continue
		}
		total += ManifestTokenCost(manifest)
	}
	return math.Round(total*1000) / 1000
}
