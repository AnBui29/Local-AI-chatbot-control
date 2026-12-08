package features

import "testing"

func TestTypingDelayMS(t *testing.T) {
	on := map[string]Entry{
		"typing_delay": {Enabled: true, Config: map[string]any{}},
	}
	if got := TypingDelayMS(on, ""); got != 500 {
		t.Fatalf("empty text must clamp to min_ms, got %d", got)
	}
	// 300 + 18*10 = 480 -> clamped up to 500.
	if got := TypingDelayMS(on, "0123456789"); got != 500 {
		t.Fatalf("short text = %d", got)
	}
	// 300 + 18*200 = 3900.
	if got := TypingDelayMS(on, string(make([]rune, 200))); got != 3900 {
		t.Fatalf("long text = %d", got)
	}
	// 300 + 18*400 = 7500 -> clamped to 5000.
	if got := TypingDelayMS(on, string(make([]rune, 400))); got != 5000 {
		t.Fatalf("very long text must clamp to max_ms, got %d", got)
	}
	off := map[string]Entry{"typing_delay": {Enabled: false}}
	if got := TypingDelayMS(off, "hello"); got != 0 {
		t.Fatalf("disabled plugin must return 0, got %d", got)
	}
	if got := TypingDelayMS(nil, "hello"); got != 0 {
		t.Fatalf("missing plugin must return 0, got %d", got)
	}
}

func TestShouldRetrySend(t *testing.T) {
	on := map[string]Entry{
		"retry_failed": {Enabled: true, Config: map[string]any{}},
	}
	ok, delay := ShouldRetrySend(on, "SEND_FAILED", 0)
	if !ok || delay != 3 {
		t.Fatalf("first retry = %v, %v", ok, delay)
	}
	if ok, _ := ShouldRetrySend(on, "SEND_FAILED", 2); ok {
		t.Fatal("max_retries reached but retry allowed")
	}
	if ok, _ := ShouldRetrySend(on, "CONTACT_BLOCKED", 0); ok {
		t.Fatal("permanent error must not retry")
	}
	if ok, _ := ShouldRetrySend(on, "PARTIAL_SEND", 0); ok {
		t.Fatal("partial send must not retry: delivered parts would be duplicated")
	}
	off := map[string]Entry{"retry_failed": {Enabled: false}}
	if ok, _ := ShouldRetrySend(off, "SEND_FAILED", 0); ok {
		t.Fatal("disabled plugin must not retry")
	}
	custom := map[string]Entry{
		"retry_failed": {Enabled: true, Config: map[string]any{
			"max_attempts": float64(3), "delay_seconds": float64(10),
		}},
	}
	if ok, delay := ShouldRetrySend(custom, "SEND_FAILED", 2); !ok || delay != 10 {
		t.Fatalf("custom config = %v, %v", ok, delay)
	}
	newKey := map[string]Entry{
		"retry_failed": {Enabled: true, Config: map[string]any{
			"max_retries": float64(1), "max_attempts": float64(5),
		}},
	}
	if ok, _ := ShouldRetrySend(newKey, "SEND_FAILED", 1); ok {
		t.Fatal("max_retries must win over the legacy alias")
	}
	if ok, _ := ShouldRetrySend(newKey, "SEND_FAILED", 0); !ok {
		t.Fatal("one retry must still be allowed")
	}
}
