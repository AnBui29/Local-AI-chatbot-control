package features

// Part 6: text normalisation and profanity matching, ported from
// shared/features/text_rules.py so the Go guard runs without Python.

import (
	"regexp"
	"strings"
)

var profanity = map[string]bool{
	"dm": true, "dmm": true, "dit": true, "ditme": true, "dume": true, "du me": true,
	"cac": true, "lon": true, "buoi": true, "cl": true, "vcl": true, "vl": true,
	"cc": true, "cut": true, "suc vat": true, "do cho": true, "khon nan": true,
	"ngu": true, "do ngu": true, "me may": true, "cha may": true, "oc cho": true,
	"dien": true, "thang cho": true, "con cho": true,
}

var leet = map[rune]rune{
	'0': 'o', '1': 'i', '!': 'i', '3': 'e', '4': 'a', '5': 's',
	'7': 't', '@': 'a', '$': 's', '8': 'b',
}

var accentFold = map[rune]rune{
	'à': 'a', 'á': 'a', 'ả': 'a', 'ã': 'a', 'ạ': 'a', 'ă': 'a', 'ằ': 'a', 'ắ': 'a',
	'ẳ': 'a', 'ẵ': 'a', 'ặ': 'a', 'â': 'a', 'ầ': 'a', 'ấ': 'a', 'ẩ': 'a', 'ẫ': 'a', 'ậ': 'a',
	'è': 'e', 'é': 'e', 'ẻ': 'e', 'ẽ': 'e', 'ẹ': 'e', 'ê': 'e', 'ề': 'e', 'ế': 'e', 'ể': 'e', 'ễ': 'e', 'ệ': 'e',
	'ì': 'i', 'í': 'i', 'ỉ': 'i', 'ĩ': 'i', 'ị': 'i',
	'ò': 'o', 'ó': 'o', 'ỏ': 'o', 'õ': 'o', 'ọ': 'o', 'ô': 'o', 'ồ': 'o', 'ố': 'o', 'ổ': 'o', 'ỗ': 'o', 'ộ': 'o',
	'ơ': 'o', 'ờ': 'o', 'ớ': 'o', 'ở': 'o', 'ỡ': 'o', 'ợ': 'o',
	'ù': 'u', 'ú': 'u', 'ủ': 'u', 'ũ': 'u', 'ụ': 'u', 'ư': 'u', 'ừ': 'u', 'ứ': 'u', 'ử': 'u', 'ữ': 'u', 'ự': 'u',
	'ỳ': 'y', 'ý': 'y', 'ỷ': 'y', 'ỹ': 'y', 'ỵ': 'y', 'đ': 'd',
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9\s]+`)
var spaceRun = regexp.MustCompile(`\s+`)

// FoldAccents maps Vietnamese accented letters to their ASCII base.
func FoldAccents(text string) string {
	var builder strings.Builder
	for _, r := range text {
		if base, ok := accentFold[r]; ok {
			builder.WriteRune(base)
		} else {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// Normalize lowercases, folds leet digits, strips accents, collapses repeated
// characters and reduces punctuation to single spaces. It mirrors text_rules.normalize.
func Normalize(text string) string {
	if text == "" {
		return ""
	}
	var leetBuilder strings.Builder
	for _, r := range strings.ToLower(text) {
		if rep, ok := leet[r]; ok {
			leetBuilder.WriteRune(rep)
		} else {
			leetBuilder.WriteRune(r)
		}
	}
	folded := FoldAccents(leetBuilder.String())
	collapsed := collapseRepeats(folded)
	cleaned := nonAlnum.ReplaceAllString(collapsed, " ")
	return strings.TrimSpace(spaceRun.ReplaceAllString(cleaned, " "))
}

// NormalizeLight lowercases, strips accents and punctuation but keeps repeated
// letters and digits (used by gibberish detection).
func NormalizeLight(text string) string {
	if text == "" {
		return ""
	}
	folded := FoldAccents(strings.ToLower(text))
	cleaned := nonAlnum.ReplaceAllString(folded, " ")
	return strings.TrimSpace(spaceRun.ReplaceAllString(cleaned, " "))
}

func collapseRepeats(text string) string {
	runes := []rune(text)
	if len(runes) < 3 {
		return text
	}
	out := make([]rune, 0, len(runes))
	for index := 0; index < len(runes); {
		next := index + 1
		for next < len(runes) && runes[next] == runes[index] {
			next++
		}
		if next-index >= 3 {
			out = append(out, runes[index])
		} else {
			out = append(out, runes[index:next]...)
		}
		index = next
	}
	return string(out)
}

// ParseExtraWords splits operator-configured extra profanity words.
func ParseExtraWords(raw string) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	for _, part := range regexp.MustCompile(`[,\n;]+`).Split(raw, -1) {
		word := Normalize(part)
		if word != "" {
			out[word] = true
		}
	}
	return out
}

// HasProfanity returns the first matched profanity token, or "".
func HasProfanity(text string, extra map[string]bool) string {
	norm := Normalize(text)
	if norm == "" {
		return ""
	}
	tokens := map[string]bool{}
	for _, token := range strings.Split(norm, " ") {
		tokens[token] = true
	}
	if extra != nil {
		for word := range extra {
			if word == "" {
				continue
			}
			if strings.Contains(word, " ") {
				if strings.Contains(norm, word) {
					return word
				}
			} else if tokens[word] {
				return word
			}
		}
	}
	for word := range profanity {
		if strings.Contains(word, " ") {
			if strings.Contains(norm, word) {
				return word
			}
		} else if tokens[word] {
			return word
		}
	}
	return ""
}

var (
	boldMarkdown  = regexp.MustCompile(`(?s)\*\*(.+?)\*\*|__(.+?)__`)
	boldHTML      = regexp.MustCompile(`(?i)</?(?:b|strong)\s*/?>`)
	richMarkupTag = regexp.MustCompile(`(?s)</?\s*[A-Za-z][^>]*>`)
)

// StripBold removes markdown/HTML emphasis from a reply.
func StripBold(text string) string {
	if text == "" {
		return ""
	}
	result := boldMarkdown.ReplaceAllString(text, "$1$2")
	return boldHTML.ReplaceAllString(result, "")
}

// StripRichMarkup removes structured rich-message tags that some models emit
// for card-style replies (e.g. <text ...>, <title ...>, <AsyncImageGroup .../>).
// The raw tags must never reach a chat customer: paired tags keep their inner
// text, self-closing tags disappear. It runs on every reply regardless of the
// no_bold plugin, because this markup is never a valid customer-facing format.
func StripRichMarkup(text string) string {
	if text == "" {
		return ""
	}
	return strings.TrimSpace(richMarkupTag.ReplaceAllString(text, ""))
}
