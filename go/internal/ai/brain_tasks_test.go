package ai

import "testing"

func TestParseSuggestionLinesNumbered(t *testing.T) {
	text := "1. Dạ anh cho em hỏi ngày đi ạ\n2. Tour 3 ngày 2 đêm giá 1.500.000\n3. Anh đi mấy người ạ\n4. Em gửi lịch trình nhé\n5. Anh cần xe đưa đón không ạ"
	out := parseSuggestionLines(text, 5)
	if len(out) != 5 {
		t.Fatalf("len = %d (%v)", len(out), out)
	}
	if out[0] != "Dạ anh cho em hỏi ngày đi ạ" {
		t.Fatalf("first = %q", out[0])
	}
}

func TestParseSuggestionLinesJSON(t *testing.T) {
	text := "```json\n{\"suggestions\":[\"a\",\"b\",\"c\"]}\n```"
	out := parseSuggestionLines(text, 5)
	if len(out) != 3 {
		t.Fatalf("len = %d (%v)", len(out), out)
	}
}

func TestParseSuggestionLinesOneLine(t *testing.T) {
	text := "1. câu một 2. câu hai 3. câu ba"
	out := parseSuggestionLines(text, 5)
	if len(out) != 3 {
		t.Fatalf("len = %d (%v)", len(out), out)
	}
}

func TestParseSuggestionLinesTooFew(t *testing.T) {
	if out := parseSuggestionLines("1. chỉ một\n2. chỉ hai", 5); out != nil {
		t.Fatalf("expected nil, got %v", out)
	}
}

func TestParseJSONObject(t *testing.T) {
	data := parseJSONObject("```json\n{\"analysis\":{\"group\":\"khách nóng\"},\"labels\":[\"a\"]}\n```")
	if data == nil {
		t.Fatal("expected object")
	}
	if _, ok := data["analysis"].(map[string]any); !ok {
		t.Fatalf("analysis = %v", data["analysis"])
	}
	if parseJSONObject("not json") != nil {
		t.Fatal("expected nil for invalid json")
	}
}
