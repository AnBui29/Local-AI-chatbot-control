package features

import "testing"

// schedulePowerManifest is the real manifest shape used by ValidateConfig.
func schedulePowerManifest(t *testing.T) Manifest {
	t.Helper()
	registry := New("../../..")
	manifest, ok := registry.Get("schedule_power")
	if !ok {
		t.Fatal("schedule_power manifest missing")
	}
	return manifest
}

func TestResolveForBotReportsEntryConfigVersion(t *testing.T) {
	registry := New("../../..")
	defaults := registry.ResolveForBot("{}")
	if got := defaults["schedule_power"].ConfigVersion; got != 1 {
		t.Fatalf("default config_version = %d", got)
	}
	stored := registry.ResolveForBot(`{"schedule_power":{"enabled":true,"config_version":2}}`)
	if got := stored["schedule_power"].ConfigVersion; got != 2 {
		t.Fatalf("stored config_version = %d", got)
	}
}

func TestValidateConfigTimes(t *testing.T) {
	registry := New("../../..")
	manifest := schedulePowerManifest(t)
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{
		"on_time":  "7:05",
		"off_time": "22:30",
	})
	if len(invalid) != 0 {
		t.Fatalf("valid times rejected: %v", invalid)
	}
	if clean["on_time"] != "07:05" || clean["off_time"] != "22:30" {
		t.Fatalf("times not normalised: %#v", clean)
	}
}

func TestValidateConfigRejectsBadTime(t *testing.T) {
	registry := New("../../..")
	manifest := schedulePowerManifest(t)
	for _, value := range []any{"25:00", "12:60", "noon", "", nil, 730} {
		clean, invalid := registry.ValidateConfig(manifest, map[string]any{"on_time": value})
		if len(invalid) != 1 || invalid[0] != "on_time" {
			t.Fatalf("value %v not rejected: clean=%#v invalid=%v", value, clean, invalid)
		}
		if _, present := clean["on_time"]; present {
			t.Fatalf("invalid value %v was stored", value)
		}
	}
}

func TestValidateConfigRejectsUnknownKeys(t *testing.T) {
	registry := New("../../..")
	manifest := schedulePowerManifest(t)
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{
		"on_time": "08:00",
		"unknown": "x",
	})
	if len(invalid) != 1 || invalid[0] != "unknown" {
		t.Fatalf("unknown key not rejected: %v", invalid)
	}
	if _, present := clean["unknown"]; present {
		t.Fatal("unknown key kept")
	}
}

func TestValidateConfigRejectsWrongTypeAndRange(t *testing.T) {
	registry := New("../../..")
	manifest, ok := registry.Get("ai_concurrency")
	if !ok {
		t.Fatal("ai_concurrency manifest missing")
	}
	for _, value := range []any{"4", 1.5, true} {
		clean, invalid := registry.ValidateConfig(manifest, map[string]any{"max_concurrent": value})
		if len(invalid) != 1 || invalid[0] != "max_concurrent" || clean["max_concurrent"] != nil {
			t.Fatalf("value %v not rejected: clean=%#v invalid=%v", value, clean, invalid)
		}
	}
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{"max_concurrent": 0})
	if len(invalid) != 1 || clean["max_concurrent"] != nil {
		t.Fatalf("out-of-range value not rejected: clean=%#v invalid=%v", clean, invalid)
	}
}

func TestSecretConfigIsMarkedAndRedacted(t *testing.T) {
	registry := New("../../..")
	manifest, ok := registry.Get("web_search")
	if !ok {
		t.Fatal("web_search manifest missing")
	}
	if !manifest.ConfigSchema["api_key"].Secret {
		t.Fatal("web_search.api_key is not marked secret")
	}
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{"api_key": "  secret-value  "})
	if len(invalid) != 0 || clean["api_key"] != "secret-value" {
		t.Fatalf("secret validation = %#v/%v", clean, invalid)
	}
	redacted := RedactConfig(manifest, map[string]any{"provider": "tavily", "api_key": "secret-value"})
	if _, present := redacted["api_key"]; present {
		t.Fatalf("redacted config kept secret: %#v", redacted)
	}
	if redacted["provider"] != "tavily" {
		t.Fatalf("redacted config lost non-secret: %#v", redacted)
	}
	if !SecretConfigured(manifest, map[string]any{"api_key": "secret-value"})["api_key"] {
		t.Fatal("secret not reported configured")
	}
	state := RedactPluginState([]Manifest{manifest}, map[string]any{
		"web_search": map[string]any{"enabled": true, "config": map[string]any{"api_key": "secret-value"}},
	})
	if _, present := state["web_search"].(map[string]any)["config"].(map[string]any)["api_key"]; present {
		t.Fatalf("plugin state kept secret: %#v", state)
	}
}
