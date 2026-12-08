package features

import "testing"

func TestCoalesceWindowSeconds(t *testing.T) {
	cases := []struct {
		name     string
		resolved map[string]Entry
		expected int
	}{
		{"disabled", map[string]Entry{"message_coalesce": {Enabled: false}}, 0},
		{"missing", map[string]Entry{}, 0},
		{"default window", map[string]Entry{
			"message_coalesce": {Enabled: true, Config: map[string]any{}},
		}, MaxCoalesceWindowSeconds},
		{"configured", map[string]Entry{
			"message_coalesce": {Enabled: true, Config: map[string]any{"window_seconds": float64(3)}},
		}, 3},
		{"capped at six seconds", map[string]Entry{
			"message_coalesce": {Enabled: true, Config: map[string]any{"window_seconds": float64(120)}},
		}, MaxCoalesceWindowSeconds},
		{"zero means immediate", map[string]Entry{
			"message_coalesce": {Enabled: true, Config: map[string]any{"window_seconds": float64(0)}},
		}, 0},
	}
	for _, testCase := range cases {
		if got := CoalesceWindowSeconds(testCase.resolved); got != testCase.expected {
			t.Fatalf("%s: window = %d, want %d", testCase.name, got, testCase.expected)
		}
	}
}

func TestAIConcurrencyLimit(t *testing.T) {
	// Missing registry data falls back to the manifest default of 4, not to
	// "unlimited".
	if got := AIConcurrencyLimit(nil); got != MaxAIConcurrency {
		t.Fatalf("fallback limit = %d, want %d", got, MaxAIConcurrency)
	}
	if got := AIConcurrencyLimit(map[string]Entry{}); got != MaxAIConcurrency {
		t.Fatalf("missing entry limit = %d, want %d", got, MaxAIConcurrency)
	}
	// A disabled plugin must fail safe to the default cap, never to "unlimited".
	if got := AIConcurrencyLimit(map[string]Entry{"ai_concurrency": {Enabled: false}}); got != DefaultAIConcurrency {
		t.Fatalf("disabled limit = %d, want %d", got, DefaultAIConcurrency)
	}
	if got := AIConcurrencyLimit(map[string]Entry{
		"ai_concurrency": {Enabled: true, Config: map[string]any{"max_concurrent": float64(4)}},
	}); got != 4 {
		t.Fatalf("configured limit = %d, want 4", got)
	}
	// Lower values are allowed.
	if got := AIConcurrencyLimit(map[string]Entry{
		"ai_concurrency": {Enabled: true, Config: map[string]any{"max_concurrent": float64(2)}},
	}); got != 2 {
		t.Fatalf("lower limit = %d, want 2", got)
	}
	// Values above the ceiling are clamped, even when edited by hand.
	if got := AIConcurrencyLimit(map[string]Entry{
		"ai_concurrency": {Enabled: true, Config: map[string]any{"max_concurrent": float64(20)}},
	}); got != MaxAIConcurrency {
		t.Fatalf("clamped limit = %d, want %d", got, MaxAIConcurrency)
	}
	if got := AIConcurrencyLimit(map[string]Entry{
		"ai_concurrency": {Enabled: true, Config: map[string]any{"max_concurrent": float64(0)}},
	}); got != DefaultAIConcurrency {
		t.Fatalf("invalid limit = %d, want %d", got, DefaultAIConcurrency)
	}
}

func TestAIConcurrencyManifestDefaultsEnabledAndCapsAtFour(t *testing.T) {
	registry := New("../../..")
	resolved := registry.ResolveForBot("")
	entry, ok := resolved["ai_concurrency"]
	if !ok || !entry.Enabled {
		t.Fatalf("ai_concurrency default = %#v, want enabled", entry)
	}
	if got := AIConcurrencyLimit(resolved); got != MaxAIConcurrency {
		t.Fatalf("default limit = %d, want %d", got, MaxAIConcurrency)
	}

	// Older bot JSON may have no config_version and still hold 20. Resolution
	// must expose the clamped value, not only clamp it at runtime.
	resolved = registry.ResolveForBot(`{"ai_concurrency":{"enabled":true,"config":{"max_concurrent":20}}}`)
	if value, ok := toInt(resolved["ai_concurrency"].Config["max_concurrent"]); !ok || value != MaxAIConcurrency {
		t.Fatalf("resolved max_concurrent = %#v, want %d", resolved["ai_concurrency"].Config["max_concurrent"], MaxAIConcurrency)
	}

	manifest, ok := registry.Get("ai_concurrency")
	if !ok {
		t.Fatal("ai_concurrency manifest is missing")
	}
	config, version, err := MigrateConfig(manifest, 1, map[string]any{"max_concurrent": 20})
	if err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("migrated version = %d, want 2", version)
	}
	if got, ok := config["max_concurrent"].(int); !ok || got != MaxAIConcurrency {
		t.Fatalf("migrated max_concurrent = %#v, want %d", config["max_concurrent"], MaxAIConcurrency)
	}
}

func TestProtectivePluginsDefaultEnabled(t *testing.T) {
	registry := New("../../..")
	resolved := registry.ResolveForBot("")
	for _, code := range []string{"injection_guard", "ai_concurrency"} {
		entry, ok := resolved[code]
		if !ok || !entry.Enabled {
			t.Fatalf("%s default = %#v, want enabled", code, entry)
		}
	}
}

func TestSummaryConfigAndDue(t *testing.T) {
	if _, _, ok := SummaryConfig(map[string]Entry{"chat_summary": {Enabled: false}}); ok {
		t.Fatal("disabled chat_summary must not be due")
	}
	window, maxChars, ok := SummaryConfig(map[string]Entry{
		"chat_summary": {Enabled: true, Config: map[string]any{
			"window": float64(10), "max_chars": float64(800),
		}},
	})
	if !ok || window != 10 || maxChars != 800 {
		t.Fatalf("config = %d/%d/%v, want 10/800/true", window, maxChars, ok)
	}
	// The manifest minimums are enforced like Python's max(5, ...)/max(300, ...).
	window, maxChars, _ = SummaryConfig(map[string]Entry{
		"chat_summary": {Enabled: true, Config: map[string]any{
			"window": float64(1), "max_chars": float64(10),
		}},
	})
	if window != 5 || maxChars != 300 {
		t.Fatalf("clamped config = %d/%d, want 5/300", window, maxChars)
	}
	if SummaryDue(4, 5) {
		t.Fatal("4 of 5 messages must not trigger a summary")
	}
	if !SummaryDue(5, 5) {
		t.Fatal("5 of 5 messages must trigger a summary")
	}
	if SummaryDue(100, 0) {
		t.Fatal("a zero window must never trigger a summary")
	}
}

func TestMatchProductImagesPicksBestMatch(t *testing.T) {
	products := []Product{
		{Name: "Tour Hạ Long", Code: "HL", Images: []ProductImage{
			{MediaRef: "chat_media/hl-1.webp"}, {MediaRef: "chat_media/hl-2.webp"},
		}},
		{Name: "Tour", Code: "T", Images: []ProductImage{{MediaRef: "chat_media/generic.webp"}}},
	}
	// The most specific product name wins over the generic "Tour".
	images := MatchProductImages("Em gửi anh ảnh Tour Hạ Long ạ", products, 2)
	if len(images) != 2 || images[0].MediaRef != "chat_media/hl-1.webp" {
		t.Fatalf("best match images = %#v", images)
	}
	// max_images caps the list.
	if got := MatchProductImages("tour hạ long", products, 1); len(got) != 1 {
		t.Fatalf("cap not applied: %#v", got)
	}
	// Product code also matches, case-insensitively.
	if got := MatchProductImages("mã hl nhé", products, 2); len(got) != 2 {
		t.Fatalf("code match = %#v", got)
	}
	// Nothing mentioned -> no images.
	if got := MatchProductImages("Dạ vâng ạ", products, 2); len(got) != 0 {
		t.Fatalf("unexpected images: %#v", got)
	}
	// A disabled/missing plugin is handled by SendImageConfig, not the matcher.
	if got := MatchProductImages("", products, 2); len(got) != 0 {
		t.Fatalf("empty text matched: %#v", got)
	}
}

func TestSendImageConfig(t *testing.T) {
	if _, _, ok := SendImageConfig(map[string]Entry{"send_image": {Enabled: false}}); ok {
		t.Fatal("disabled send_image must not send")
	}
	maxImages, delay, ok := SendImageConfig(map[string]Entry{
		"send_image": {Enabled: true, Config: map[string]any{
			"max_images": float64(3), "delay_seconds": float64(5),
		}},
	})
	if !ok || maxImages != 3 || delay != 5 {
		t.Fatalf("config = %d/%d/%v, want 3/5/true", maxImages, delay, ok)
	}
	// The manifest caps images per product at 6.
	maxImages, _, _ = SendImageConfig(map[string]Entry{
		"send_image": {Enabled: true, Config: map[string]any{"max_images": float64(50)}},
	})
	if maxImages != 6 {
		t.Fatalf("max images = %d, want 6", maxImages)
	}
}

func TestGroupMentionConfig(t *testing.T) {
	if enabled, _ := GroupMentionConfig(map[string]Entry{}); enabled {
		t.Fatal("missing plugin must be disabled")
	}
	enabled, requireAt := GroupMentionConfig(map[string]Entry{
		"group_mention": {Enabled: true, Config: map[string]any{}},
	})
	if !enabled || !requireAt {
		t.Fatalf("defaults = %v/%v, want true/true", enabled, requireAt)
	}
	_, requireAt = GroupMentionConfig(map[string]Entry{
		"group_mention": {Enabled: true, Config: map[string]any{"require_at": false}},
	})
	if requireAt {
		t.Fatal("require_at=false was ignored")
	}
}

func TestMessageMentions(t *testing.T) {
	if !MessageMentions("@Shop ơi, còn hàng không?", true, "Shop") {
		t.Fatal("@mention not detected")
	}
	if MessageMentions("Shop ơi, còn hàng không?", true, "Shop") {
		t.Fatal("plain name matched while @ was required")
	}
	if !MessageMentions("Shop ơi", false, "Shop") {
		t.Fatal("plain name should match when require_at=false")
	}
	if MessageMentions("hello", true, "Shop") {
		t.Fatal("unrelated text matched")
	}
}

func TestMessageCoalesceManifestDefaultIsFiveSeconds(t *testing.T) {
	registry := New("../../..")
	resolved := registry.ResolveForBot("")
	entry, ok := resolved["message_coalesce"]
	if !ok || !entry.Enabled {
		t.Fatalf("message_coalesce default = %#v", entry)
	}
	if got := CoalesceWindowSeconds(resolved); got != 5 {
		t.Fatalf("default coalesce window = %d, want 5", got)
	}
}
