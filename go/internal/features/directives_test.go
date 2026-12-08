package features

import (
	"strings"
	"testing"
)

func TestAutoLanguageConfig(t *testing.T) {
	resolved := map[string]Entry{
		"auto_language": {Enabled: true, Config: map[string]any{"recheck_turns": float64(5), "use_name": false}},
	}
	recheck, useName, ok := AutoLanguageConfig(resolved)
	if !ok || recheck != 5 || useName {
		t.Fatalf("got ok=%v recheck=%d useName=%v", ok, recheck, useName)
	}
	if _, _, ok := AutoLanguageConfig(map[string]Entry{"auto_language": {Enabled: false}}); ok {
		t.Fatal("expected disabled")
	}
}

func TestMultiSendConfig(t *testing.T) {
	resolved := map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"extra_messages": float64(1), "delay_seconds": float64(3)}},
	}
	enabled, extra, delay := MultiSendConfig(resolved)
	if !enabled || extra != 1 || delay != 3 {
		t.Fatalf("got enabled=%v extra=%d delay=%d", enabled, extra, delay)
	}
}

func TestLanguageDirective(t *testing.T) {
	if got := LanguageDirective(""); got != "" {
		t.Fatalf("empty directive = %q", got)
	}
	if got := LanguageDirective("English"); got == "" || !strings.Contains(got, "English") {
		t.Fatalf("directive = %q", got)
	}
}

func TestLanguageChoiceDirectiveForCountry(t *testing.T) {
	if got := LanguageChoiceDirectiveFor("Việt Nam", "Vietnamese"); got != LanguageChoiceDirective() {
		t.Fatalf("Vietnamese country must keep the original directive: %q", got)
	}
	got := LanguageChoiceDirectiveFor("Pháp", "French")
	if !strings.Contains(got, "Pháp") || !strings.Contains(got, "French") {
		t.Fatalf("French directive = %q", got)
	}
}

func TestScriptBucket(t *testing.T) {
	cases := map[string]string{
		"Xin chào":    "vi",
		"Привет":      "cyrillic",
		"שלום":        "hebrew",
		"你好":          "cjk",
		"สวัสดี":      "thai",
		"hello world": "latin",
		"   ":         "",
	}
	for input, want := range cases {
		if got := ScriptBucket(input); got != want {
			t.Fatalf("ScriptBucket(%q) = %q, want %q", input, got, want)
		}
	}
}
