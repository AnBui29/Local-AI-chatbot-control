package features

// SplitReply ports shared/features/engine.py::split_reply. Go's regexp has no
// lookbehind, so the sentence split is done with a small scanner that keeps the
// sentence-ending punctuation attached to the preceding segment.

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

const minSplitChars = 140

// maxBubbleChars is the per-bubble ceiling for fallback splitting. Chat turns
// stay short via sentence splits; product/price intros may use longer bubbles
// up to this ceiling before clause splitting kicks in.
const maxBubbleChars = 500

// SplitReply splits one reply into up to extra_messages+1 natural messages when
// multi_send is enabled. Bullet lines stay attached to the sentence that
// introduces them. Short replies and single-paragraph answers are unchanged.
func SplitReply(resolved map[string]Entry, replyText string) []string {
	if strings.TrimSpace(replyText) == "" {
		return []string{replyText}
	}
	enabled, extra, _ := MultiSendConfig(resolved)
	if !enabled {
		return []string{replyText}
	}
	maxTotal := extra + 1
	if maxTotal < 1 {
		maxTotal = 1
	}
	text := strings.TrimSpace(replyText)
	if maxTotal == 1 || len([]rune(text)) < minSplitChars {
		return []string{text}
	}

	segments := []string{}
	for _, block := range strings.Split(text, "\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		if (strings.HasPrefix(block, "-") || strings.HasPrefix(block, "•") ||
			strings.HasPrefix(block, "*")) && len(segments) > 0 {
			segments[len(segments)-1] = segments[len(segments)-1] + "\n" + block
			continue
		}
		parts := splitSentences(block)
		if len(parts) == 0 {
			parts = []string{block}
		}
		for _, part := range parts {
			segments = append(segments, splitLongSegment(part)...)
		}
	}
	if len(segments) <= 1 {
		return []string{text}
	}
	for len(segments) > maxTotal {
		segments[0] = segments[0] + " " + segments[1]
		segments = append(segments[:1], segments[2:]...)
	}
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment != "" {
			out = append(out, segment)
		}
	}
	return out
}

// splitSentences breaks a single block after sentence-ending punctuation
// followed by whitespace, keeping the punctuation on the left segment.
func splitSentences(block string) []string {
	runes := []rune(block)
	out := []string{}
	start := 0
	for index := 0; index < len(runes); index++ {
		char := runes[index]
		if char != '.' && char != '!' && char != '?' && char != '…' {
			continue
		}
		next := index + 1
		for next < len(runes) && isSpaceRune(runes[next]) {
			next++
		}
		if next == index+1 {
			continue
		}
		out = append(out, strings.TrimSpace(string(runes[start:index+1])))
		start = next
		index = next - 1
	}
	if start < len(runes) {
		if part := strings.TrimSpace(string(runes[start:])); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func isSpaceRune(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\u00a0':
		return true
	default:
		return false
	}
}

// splitLongSegment breaks an over-long single-line segment at the comma or
// semicolon nearest its middle so fallback bubbles stay chat-short. Segments
// carrying attached bullet lines are left intact.
func splitLongSegment(segment string) []string {
	runes := []rune(segment)
	if len(runes) <= maxBubbleChars || strings.ContainsRune(segment, '\n') {
		return []string{segment}
	}
	mid := len(runes) / 2
	best := -1
	bestDistance := 0
	for index, char := range runes {
		if char != ',' && char != ';' {
			continue
		}
		if index+1 >= len(runes) || !isSpaceRune(runes[index+1]) {
			continue
		}
		if index < 30 || len(runes)-index-1 < 30 {
			continue
		}
		distance := index - mid
		if distance < 0 {
			distance = -distance
		}
		if best == -1 || distance < bestDistance {
			best = index
			bestDistance = distance
		}
	}
	if best == -1 {
		return []string{segment}
	}
	left := strings.TrimSpace(string(runes[:best+1]))
	right := strings.TrimSpace(string(runes[best+1:]))
	if left == "" || right == "" {
		return []string{segment}
	}
	return append(splitLongSegment(left), splitLongSegment(right)...)
}

// HasTextContent reports whether a message contains at least one letter or
// digit. Emoji-only and punctuation-only fragments are not valid chat bubbles.
func HasTextContent(text string) bool {
	for _, char := range text {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			return true
		}
	}
	return false
}

// MergeEmojiOnlyMessages folds emoji-only fragments into an adjacent text
// bubble. The model may still decorate a sentence with an emoji, but a bare
// emoji must never become its own outgoing message.
func MergeEmojiOnlyMessages(messages []string) []string {
	out := make([]string, 0, len(messages))
	pending := ""
	for _, message := range messages {
		message = strings.TrimSpace(message)
		if message == "" {
			continue
		}
		if !HasTextContent(message) {
			if len(out) == 0 {
				if pending != "" {
					pending += " "
				}
				pending += message
			} else {
				out[len(out)-1] = strings.TrimSpace(out[len(out)-1] + " " + message)
			}
			continue
		}
		if pending != "" {
			message = strings.TrimSpace(pending + " " + message)
			pending = ""
		}
		out = append(out, message)
	}
	if len(out) == 0 && pending != "" {
		return []string{pending}
	}
	return out
}

// ParseJSONMessages extracts {"messages": ["..."]} from a model reply for
// multi_send reply_format=json. It tolerates markdown code fences and chatter
// around the object (it parses the slice between the first "{" and the last
// "}") and returns nil when the reply is not JSON or has no usable messages.
// Ported from the chat playground (server.py::parse_json_messages).
func ParseJSONMessages(replyText string) []string {
	raw := strings.TrimSpace(replyText)
	if raw == "" {
		return nil
	}
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return nil
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw[start:end+1]), &decoded); err != nil {
		return nil
	}
	rawMessages, ok := decoded["messages"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(rawMessages))
	for _, item := range rawMessages {
		text, isText := item.(string)
		if !isText {
			text = fmt.Sprint(item)
		}
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CapMessages merges overflow messages into the first bubble so a reply never
// exceeds max bubbles. max <= 0 means "auto" and leaves the list unchanged.
// Mirrors the cap loop in the chat playground (_chat: while len > cap).
func CapMessages(parts []string, max int) []string {
	if max <= 0 || len(parts) <= max {
		return parts
	}
	out := make([]string, len(parts))
	copy(out, parts)
	for len(out) > max {
		out[0] = out[0] + "\n\n" + out[1]
		out = append(out[:1], out[2:]...)
	}
	return out
}
