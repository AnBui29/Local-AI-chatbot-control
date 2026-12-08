package features

import (
	"math"
	"path/filepath"
	"testing"
)

func TestPluginTokenPricingKeepsCodePluginsFree(t *testing.T) {
	registry := New(filepath.Join("..", "..", ".."))
	manifests := registry.Load()
	if len(manifests) == 0 {
		t.Fatal("no manifests loaded")
	}
	byCode := map[string]Manifest{}
	for _, manifest := range manifests {
		byCode[manifest.Code] = manifest
	}
	if got := ManifestTokenCost(byCode["smart_chat"]); math.Abs(got-0.7) > 0.0001 {
		t.Fatalf("smart_chat cost = %v", got)
	}
	if got := ManifestTokenCost(byCode["web_search"]); math.Abs(got-1.4) > 0.0001 {
		t.Fatalf("web_search cost = %v", got)
	}
	if got := ManifestTokenCost(byCode["image_reader"]); math.Abs(got-1.4) > 0.0001 {
		t.Fatalf("image_reader cost = %v", got)
	}
	if got := ManifestTokenCost(byCode["message_coalesce"]); got != 0 {
		t.Fatalf("code plugin cost = %v, want 0", got)
	}
	if BasicAITokenCost != 0.7 {
		t.Fatalf("basic AI cost = %v", BasicAITokenCost)
	}
}

func TestAdminTokenPricesOverrideReplyBaseAndPlugins(t *testing.T) {
	registry := New(filepath.Join("..", "..", ".."))
	defer ResetTokenPrices()
	SetTokenPrices(2.5, map[string]float64{"reply_suggestions": 1.8, "smart_chat": 0.75})
	if got := ReplyBaseCost(); got != 2.5 {
		t.Fatalf("reply base = %v, want 2.5", got)
	}
	if got := PluginTokenCost("reply_suggestions"); got != 1.8 {
		t.Fatalf("suggestions = %v, want 1.8", got)
	}
	byCode := map[string]Manifest{}
	for _, manifest := range registry.Load() {
		byCode[manifest.Code] = manifest
	}
	if got := ManifestTokenCost(byCode["smart_chat"]); got != 0.75 {
		t.Fatalf("smart_chat price = %v, want 0.75", got)
	}
	if got := ManifestTokenCost(byCode["message_coalesce"]); got != 0 {
		t.Fatalf("code plugin price = %v, want 0", got)
	}
	ResetTokenPrices()
	if got := ReplyBaseCost(); got != DefaultReplyBaseTokenCost {
		t.Fatalf("reset reply base = %v", got)
	}
}

func TestEnabledPluginTokenCostOnlySumsEnabledAI(t *testing.T) {
	registry := New(filepath.Join("..", "..", ".."))
	plugins := `{"smart_chat":{"enabled":true},"injection_guard":{"enabled":false},"message_coalesce":{"enabled":true},"web_search":{"enabled":false}}`
	got := registry.EnabledPluginTokenCost(plugins)
	// injection_guard is always_on, so a stored enabled:false cannot remove its
	// 0.7 surcharge. smart_chat adds the other 0.7; the rest are free or off.
	if math.Abs(got-1.4) > 0.0001 {
		t.Fatalf("enabled cost = %v, want 1.4 (smart_chat + always-on injection_guard)", got)
	}
}

func TestReplySuggestionsAreChargedSeparatelyPerTurn(t *testing.T) {
	registry := New(filepath.Join("..", "..", ".."))
	manifest := Manifest{}
	for _, candidate := range registry.Load() {
		if candidate.Code == "reply_suggestions" {
			manifest = candidate
			break
		}
	}
	if got := ManifestTokenCost(manifest); math.Abs(got-1.4) > 0.0001 {
		t.Fatalf("reply_suggestions cost = %v, want 1.4", got)
	}
	resolved := registry.ResolveForBot(`{"reply_suggestions":{"enabled":true},"injection_guard":{"enabled":false}}`)
	// Reply suggestions are excluded from the auto-reply surcharge; the only
	// remaining cost is the always-on injection guard.
	if got := registry.ResolvedPluginTokenCost(resolved, false); math.Abs(got-0.7) > 0.0001 {
		t.Fatalf("reply surcharge = %v, want 0.7 (always-on injection_guard only)", got)
	}
}

func TestImageReaderChargesOnlyOnImageTurns(t *testing.T) {
	registry := New(filepath.Join("..", "..", ".."))
	plugins := `{"image_reader":{"enabled":true},"injection_guard":{"enabled":false}}`
	resolved := registry.ResolveForBot(plugins)
	if got := registry.ResolvedPluginTokenCost(resolved, false); math.Abs(got-0.7) > 0.0001 {
		t.Fatalf("text turn cost = %v, want 0.7 (always-on injection_guard)", got)
	}
	if got := registry.ResolvedPluginTokenCost(resolved, true); math.Abs(got-2.1) > 0.0001 {
		t.Fatalf("image turn cost = %v, want 2.1 (image_reader + always-on injection_guard)", got)
	}
}
