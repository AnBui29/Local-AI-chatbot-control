package features

// Anti-repeat helpers for the repeat_guard plugin, ported from
// shared/features/repeat_rules.py. Compares a freshly generated reply with the
// bot's recent outbound messages in the same conversation and, when it is too
// similar, lightly varies the wording so the customer never receives an
// identical reply twice in a row.

import (
	"regexp"
	"strings"
)

var repeatStopwords = map[string]bool{
	"la": true, "va": true, "cua": true, "cho": true, "voi": true, "thi": true,
	"ma": true, "nhu": true, "de": true, "co": true, "khong": true, "duoc": true,
	"nhe": true, "a": true, "anh": true, "chi": true, "em": true, "minh": true,
	"ben": true, "nay": true, "do": true, "ra": true, "vao": true, "cung": true,
	"se": true, "da": true, "dang": true, "o": true, "tai": true, "the": true,
	"and": true, "you": true,
}

var repeatNonWord = regexp.MustCompile(`[^a-z0-9\s]+`)
var repeatSpaceRun = regexp.MustCompile(`\s+`)

// repeatShrink mirrors repeat_rules._shrink: lowercase, strip accents and
// combining marks, map đ -> d, keep only a-z0-9 and collapse whitespace.
func repeatShrink(text string) string {
	lowered := strings.ToLower(text)
	folded := FoldAccents(lowered)
	var builder strings.Builder
	for _, r := range folded {
		if r >= '\u0300' && r <= '\u036f' {
			continue
		}
		builder.WriteRune(r)
	}
	cleaned := repeatNonWord.ReplaceAllString(builder.String(), " ")
	return strings.TrimSpace(repeatSpaceRun.ReplaceAllString(cleaned, " "))
}

// repeatSignature returns the content words used for similarity (stopwords and
// single letters removed).
func repeatSignature(text string) map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.Fields(repeatShrink(text)) {
		if len([]rune(word)) > 1 && !repeatStopwords[word] {
			words[word] = true
		}
	}
	return words
}

// RepeatSimilarity returns the Jaccard similarity of content words in [0,1].
func RepeatSimilarity(a, b string) float64 {
	setA, setB := repeatSignature(a), repeatSignature(b)
	if len(setA) == 0 || len(setB) == 0 {
		if repeatShrink(a) == repeatShrink(b) {
			return 1.0
		}
		return 0.0
	}
	shared := 0
	for word := range setA {
		if setB[word] {
			shared++
		}
	}
	union := len(setA) + len(setB) - shared
	return float64(shared) / float64(union)
}

// RepeatIsRepeat reports whether reply is too similar to any recent message.
func RepeatIsRepeat(reply string, recent []string, threshold float64) bool {
	if threshold < 0 {
		threshold = 0
	}
	if threshold > 1 {
		threshold = 1
	}
	for _, previous := range recent {
		if previous == "" {
			continue
		}
		if RepeatSimilarity(reply, previous) >= threshold {
			return true
		}
	}
	return false
}

// repeat_guard.action values.
const (
	RepeatActionAppend = "append"
	RepeatActionPrefix = "prefix"
)

// appendConnectors are trailing sentences used by the "append" action.
var appendConnectors = []string{
	"Anh/chị cần em tư vấn thêm phần nào không ạ?",
	"Anh/chị muốn em gợi ý thêm lựa chọn khác không ạ?",
	"Anh/chị cho em biết thêm để em hỗ trợ chính xác hơn nhé.",
}

// prefixOpeners are alternate openings used by the "prefix" action.
var prefixOpeners = []string{
	"Dạ em xin phép trình bày lại ngắn gọn ạ.",
	"Dạ để em nói rõ hơn cho mình nhé.",
	"Dạ em bổ sung thêm thông tin ạ.",
}

// RepeatAddVariation returns reply unchanged, or a varied version when it
// repeats a recent bot message. action selects the strategy:
//   - "prefix": change the opening sentence
//   - anything else (default "append"): append a closing sentence
//
// Each candidate is checked against the recent replies; the first that is no
// longer a repeat is used. If every candidate still repeats, the last one is
// returned so the wording is at least not identical to the original.
func RepeatAddVariation(reply string, recent []string, threshold float64, action string) string {
	if !RepeatIsRepeat(reply, recent, threshold) {
		return reply
	}
	text := ensureSentenceEnd(reply)
	if strings.EqualFold(strings.TrimSpace(action), RepeatActionPrefix) {
		for _, opener := range prefixOpeners {
			varied := opener + " " + text
			if !RepeatIsRepeat(varied, recent, threshold) {
				return varied
			}
		}
		return prefixOpeners[len(prefixOpeners)-1] + " " + text
	}
	for _, connector := range appendConnectors {
		varied := text + " " + connector
		if !RepeatIsRepeat(varied, recent, threshold) {
			return varied
		}
	}
	return text + " " + appendConnectors[len(appendConnectors)-1]
}

// ensureSentenceEnd adds a period when the reply does not already end with
// sentence-ending punctuation, so a trailing sentence reads naturally.
func ensureSentenceEnd(text string) string {
	trimmed := strings.TrimRight(text, " \t")
	if trimmed == "" {
		return trimmed
	}
	runes := []rune(trimmed)
	switch runes[len(runes)-1] {
	case '.', '!', '?', '…':
		return trimmed
	default:
		return trimmed + "."
	}
}
