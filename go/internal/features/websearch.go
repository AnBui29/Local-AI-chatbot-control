package features

// Pure helpers for the web_search plugin, ported from
// shared/features/websearch.py. The network calls live in internal/ai so this
// package stays dependency-free and testable.

import "strings"

var searchHints = []string{
	"thời tiết", "dự báo", "tin tức", "mới nhất", "hôm nay", "ngày mai",
	"giá vàng", "tỷ giá", "tỉ giá", "chứng khoán", "bitcoin", "sự kiện",
	"lễ hội", "khai trương", "đang mở", "giờ mở cửa", "khoảng cách",
	"đường đi", "bản đồ", "visa", "quy định", "luật", "hộ chiếu",
	"weather", "news", "latest", "today", "tomorrow", "exchange rate",
	"open now", "opening hours", "how far", "distance", "regulation",
}

// NeedsSearch reports whether a customer question needs fresh external
// information. mode "always" forces a search; "auto" (default) only searches
// when the text carries a question or an explicit lookup signal.
func NeedsSearch(text, mode string) bool {
	if mode == "always" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	question := strings.Contains(low, "?")
	explicit := strings.Contains(low, "hỏi") || strings.Contains(low, "cho biết") ||
		strings.Contains(low, "tra") || strings.Contains(low, "tìm")
	hasHint := false
	for _, hint := range searchHints {
		if strings.Contains(low, hint) {
			hasHint = true
			break
		}
	}
	if !question && !explicit {
		return hasHint
	}
	return hasHint
}

// SearchResult is one normalized web hit.
type SearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// FormatSearchResults renders hits as a prompt-ready block, or "".
func FormatSearchResults(results []SearchResult) string {
	if len(results) == 0 {
		return ""
	}
	lines := []string{"Kết quả tra cứu web (chỉ dùng khi liên quan, có thể trích nguồn):"}
	for _, item := range results {
		line := "- " + item.Title + ": " + item.Snippet
		if item.URL != "" {
			line += " (" + item.URL + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
