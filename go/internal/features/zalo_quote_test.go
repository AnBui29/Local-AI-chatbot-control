package features

import "testing"

func TestZaloQuoteReplyMode(t *testing.T) {
	if mode, ok := ZaloQuoteReplyMode(map[string]Entry{
		"zalo_quote_reply": {Enabled: true, Config: map[string]any{}},
	}); !ok || mode != ZaloQuoteAuto {
		t.Fatalf("default mode = %q/%v, want auto/true", mode, ok)
	}
	if mode, ok := ZaloQuoteReplyMode(map[string]Entry{
		"zalo_quote_reply": {Enabled: true, Config: map[string]any{"mode": "always"}},
	}); !ok || mode != ZaloQuoteAlways {
		t.Fatalf("always mode = %q/%v", mode, ok)
	}
	if mode, ok := ZaloQuoteReplyMode(map[string]Entry{
		"zalo_quote_reply": {Enabled: true, Config: map[string]any{"mode": "never"}},
	}); !ok || mode != ZaloQuoteNever {
		t.Fatalf("never mode = %q/%v", mode, ok)
	}
	if _, ok := ZaloQuoteReplyMode(map[string]Entry{
		"zalo_quote_reply": {Enabled: false, Config: map[string]any{"mode": "always"}},
	}); ok {
		t.Fatal("disabled plugin must not enable quoting")
	}
}
