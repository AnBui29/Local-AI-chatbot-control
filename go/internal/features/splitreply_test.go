package features

import (
	"strings"
	"testing"
)

func TestSplitReplyDisabled(t *testing.T) {
	text := "Dạ em xin giới thiệu một số dịch vụ bên em ạ."
	if got := SplitReply(map[string]Entry{"multi_send": {Enabled: false}}, text); len(got) != 1 || got[0] != text {
		t.Fatalf("disabled split = %v", got)
	}
}

func TestSplitReplyShortTextUnchanged(t *testing.T) {
	text := "Dạ vâng ạ."
	if got := SplitReply(map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"extra_messages": float64(2)}},
	}, text); len(got) != 1 || got[0] != text {
		t.Fatalf("short split = %v", got)
	}
}

func TestSplitReplyBySentence(t *testing.T) {
	long := strings.Repeat("Xin chào quý khách. ", 20) // > 140 runes
	resolved := map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"extra_messages": float64(2)}},
	}
	got := SplitReply(resolved, long)
	if len(got) == 0 || len(got) > 3 {
		t.Fatalf("split count = %d, want 1..3", len(got))
	}
	for _, segment := range got {
		if strings.TrimSpace(segment) == "" {
			t.Fatalf("empty segment in %v", got)
		}
	}
}

func TestSplitReplyBulletAttached(t *testing.T) {
	text := "Dạ bên em có các lựa chọn sau đây để quý khách tham khảo trước ạ.\n" +
		"- Xe máy Honda Wave: 180.000 VND/ngày\n" +
		"- Phòng đôi: 500.000 VND/đêm\n" +
		"Quý khách muốn đặt xe hay phòng thì cho em biết để em báo giá chi tiết nhé ạ?"
	resolved := map[string]Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"extra_messages": float64(2)}},
	}
	got := SplitReply(resolved, text)
	if len(got) < 2 {
		t.Fatalf("expected at least 2 segments, got %v", got)
	}
	if !strings.Contains(got[0], "- Xe máy Honda Wave") {
		t.Fatalf("bullet should stay attached to first segment: %q", got[0])
	}
}

func TestSplitLongSegment(t *testing.T) {
	short := "Dạ vâng ạ."
	if got := splitLongSegment(short); len(got) != 1 || got[0] != short {
		t.Fatalf("short segment changed: %v", got)
	}

	product := "Dạ tour Hà Giang 3 ngày của bên em gồm xe đưa đón, homestay và easy rider dẫn đoàn. " +
		"Lịch trình đi qua đèo Mã Pí Lèng, sông Nho Quế và cột cờ Lũng Cú, mỗi ngày di chuyển khoảng 100-150km."
	if got := splitLongSegment(product); len(got) != 1 || got[0] != product {
		t.Fatalf("product intro under ceiling must stay one bubble: %v", got)
	}

	long := strings.Repeat("Tour đi qua đèo Mã Pí Lèng, sông Nho Quế, cột cờ Lũng Cú và các bản làng vùng cao, ", 8)
	got := splitLongSegment(long)
	if len(got) < 2 {
		t.Fatalf("long segment was not split: %v", got)
	}
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "Mã Pí Lèng") || !strings.Contains(joined, "bản làng vùng cao") {
		t.Fatalf("content lost while splitting: %v", got)
	}
	for _, part := range got {
		if strings.TrimSpace(part) == "" {
			t.Fatalf("empty fragment: %v", got)
		}
	}

	withBullets := "Dạ bên em có các lựa chọn sau đây để quý khách tham khảo trước ạ, gồm nhiều loại xe và phòng.\n- Xe máy: 180.000 VND/ngày"
	if got := splitLongSegment(withBullets); len(got) != 1 || got[0] != withBullets {
		t.Fatalf("bullet-carrying segment must stay intact: %v", got)
	}
}
