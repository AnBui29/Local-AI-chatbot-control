package api

import (
	"strings"
	"testing"
)

func TestNormalizeBotName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"plain", "Bot Zalo", "Bot Zalo", true},
		{"outer spaces", "  Bot Zalo  ", "Bot Zalo", true},
		{"newlines collapse", "Bot\nZalo", "Bot Zalo", true},
		{"tabs and blank lines", "Bot\t\tZalo\n\nShop", "Bot Zalo Shop", true},
		{"allowed punctuation", "Bot-01 & Shop.", "Bot-01 & Shop.", true},
		{"vietnamese", "Trợ lý bán hàng", "Trợ lý bán hàng", true},
		{"control bytes removed", "Bot\x00Zalo", "", false},
		{"fancy brackets", "《Trending》", "", false},
		{"superscript letters", "ᵗʳᵉⁿᵈⁱⁿᵍ", "", false},
		{"emoji", "Bot 🔥", "", false},
		{"whitespace only", " \n\t ", "", false},
		{"empty", "", "", false},
		{"too long", strings.Repeat("a", 21), "", false},
		{"max length", strings.Repeat("a", 20), strings.Repeat("a", 20), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeBotName(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("normalizeBotName(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}
