package features

import (
	"strings"
	"testing"
)

func TestParseJSONMessagesPlain(t *testing.T) {
	got := ParseJSONMessages(`{"messages": ["Xin chào", "Bạn cần gì ạ?"]}`)
	want := []string{"Xin chào", "Bạn cần gì ạ?"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestParseJSONMessagesToleratesFenceAndProse(t *testing.T) {
	got := ParseJSONMessages("Đây ạ:\n```json\n{\"messages\":[\"a\"]}\n```")
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("got %v, want [a]", got)
	}
}

func TestParseJSONMessagesRejectsNonJSON(t *testing.T) {
	inputs := []string{
		"",
		"Dạ em chào anh/chị ạ.",
		`{"foo": 1}`,
		`{"messages": []}`,
		"```json\nnot json\n```",
	}
	for _, input := range inputs {
		if got := ParseJSONMessages(input); got != nil {
			t.Fatalf("input %q got %v, want nil", input, got)
		}
	}
}

func TestCapMessages(t *testing.T) {
	in := []string{"a", "b", "c", "d"}
	got := CapMessages(in, 2)
	want := []string{"a\n\nb\n\nc", "d"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if out := CapMessages(in, 0); len(out) != len(in) {
		t.Fatalf("auto cap changed the list: %v", out)
	}
	if out := CapMessages(in, 9); len(out) != len(in) {
		t.Fatalf("cap above length changed the list: %v", out)
	}
	if in[0] != "a" {
		t.Fatalf("CapMessages mutated its input: %v", in)
	}
}

func TestMultiSendMode(t *testing.T) {
	resolved := map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{
			"reply_format": "text",
			"max_messages": "2",
		}},
	}
	format, max, ok := MultiSendMode(resolved)
	if !ok || format != "json" || max != 2 {
		t.Fatalf("got (%q, %d, %v), want (json, 2, true)", format, max, ok)
	}

	format, max, ok = MultiSendMode(map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{}},
	})
	if !ok || format != "json" || max != 0 {
		t.Fatalf("defaults got (%q, %d, %v), want (json, 0, true)", format, max, ok)
	}

	if _, _, ok := MultiSendMode(map[string]Entry{"multi_send": {Enabled: false}}); ok {
		t.Fatal("disabled plugin reported ok")
	}
}

func TestMergeEmojiOnlyMessages(t *testing.T) {
	got := MergeEmojiOnlyMessages([]string{
		"Of course, Raphael!",
		"😊",
		"Would you like me to hold the date?",
	})
	want := []string{
		"Of course, Raphael! 😊",
		"Would you like me to hold the date?",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	got = MergeEmojiOnlyMessages([]string{"😊", "Hello"})
	if len(got) != 1 || got[0] != "😊 Hello" {
		t.Fatalf("leading emoji got %v", got)
	}
}

func TestJSONReplyDirectiveMentionsMessages(t *testing.T) {
	if !strings.Contains(JSONReplyDirective, `"messages"`) {
		t.Fatalf("directive is missing the messages key: %s", JSONReplyDirective)
	}
}
