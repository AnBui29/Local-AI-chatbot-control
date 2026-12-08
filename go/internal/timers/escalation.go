package timers

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// EscalationLabel is escalation.ESCALATION_LABEL.
const EscalationLabel = "Cần nhân viên"

// Message is the detector input: the fields escalation._normalize/_detect read.
type Message struct {
	Direction string
	Body      string
}

// Detection is a positive escalation result. Python always sets needs_staff
// when it returns a dict, so a non-nil Detection means "needs staff".
type Detection struct {
	Severity string
	Signals  []string
	Reason   string
}

// Python's regexes use \b, which under re.UNICODE treats Vietnamese letters as
// word characters. Go's RE2 \b is ASCII-only, so the alternatives are matched
// without \b and the boundaries are checked manually below with unicode.IsLetter.
var (
	moneyRE = regexp.MustCompile(`(?i)(?:refund[\p{L}\p{N}_]*|chargeback|deposit|` +
		`cancel[\p{L}\p{N}_]*|scam|ripoff|overcharg[\p{L}\p{N}_]*|` +
		`hoàn tiền|hoan tien|đặt cọc|dat coc|huỷ|hủy|huy|phá giá|pha gia|lừa đảo|lua dao)`)

	angerRE = regexp.MustCompile(`(?i)(?:angry|furious|disappointed|disappointing|` +
		`unacceptable|terrible|awful|worst|urgent|emergency|complaint|` +
		`complain[\p{L}\p{N}_]*|not answer[\p{L}\p{N}_]*|didn'?t answer|no answer|` +
		`wrong|ridiculous|frustrat[\p{L}\p{N}_]*|bức xúc|buc xuc|quá đáng|qua dang|` +
		`không trả lời|khong tra loi|thất vọng|that vong|khiếu nại|khieu nai)`)

	questionWordRE = regexp.MustCompile(`(?i)(?:what|when|how|why|where|which|who|` +
		`can|could|do|does|did|is|are|will|would|should|gì|gi|bao nhiêu|bao nhieu|` +
		`khi nào|khi nao|thế nào|the nao|sao|ở đâu|o dau)`)

	questionMarkRE = regexp.MustCompile(`\?`)

	// stopwords is escalation._STOPWORDS.
	stopwords = map[string]bool{
		"the": true, "and": true, "you": true, "your": true, "for": true,
		"with": true, "this": true, "that": true, "have": true, "has": true,
		"are": true, "was": true, "were": true, "from": true, "our": true,
		"please": true, "would": true, "could": true, "what": true, "when": true,
		"where": true, "which": true, "how": true, "why": true, "can": true,
		"will": true, "about": true, "there": true,
		"và": true, "của": true, "cho": true, "với": true, "thì": true,
		"là": true, "có": true, "không": true, "được": true, "một": true,
	}
)

// Detect mirrors escalation.detect. messages is newest-first, as returned by
// store.ListMessages. nil means "no escalation".
func Detect(messages []Message, window, repeatThreshold int) *Detection {
	if len(messages) == 0 {
		return nil
	}
	if window < 4 {
		window = 4
	}
	ordered := make([]Message, 0, len(messages))
	for index := len(messages) - 1; index >= 0; index-- {
		ordered = append(ordered, messages[index])
	}
	if len(ordered) > window {
		ordered = ordered[len(ordered)-window:]
	}

	customer := make([]string, 0, len(ordered))
	for _, message := range ordered {
		if message.Direction != "inbound" || strings.TrimSpace(message.Body) == "" {
			continue
		}
		customer = append(customer, message.Body)
	}
	if len(customer) == 0 {
		return nil
	}

	moneyHits := 0
	angerHits := 0
	questions := make([]string, 0, len(customer))
	for _, text := range customer {
		if hasWordMatch(moneyRE, text) {
			moneyHits++
		}
		if hasWordMatch(angerRE, text) {
			angerHits++
		}
		if isQuestion(text) {
			questions = append(questions, text)
		}
	}
	repeats := countRepeats(questions)

	signals := make([]string, 0, 3)
	severity := 0
	if moneyHits > 0 {
		signals = append(signals, fmt.Sprintf("nhắc %d lần tới tiền/cọc/hoàn/huỷ", moneyHits))
		severity = maxSeverity(severity, severityFor(moneyHits))
	}
	if angerHits > 0 {
		signals = append(signals, fmt.Sprintf("%d tin bức xúc/khiếu nại", angerHits))
		severity = maxSeverity(severity, severityFor(angerHits))
	}
	threshold := maxInt(2, repeatThreshold)
	if repeats >= threshold {
		signals = append(signals, fmt.Sprintf("câu hỏi lặp lại %d lần", repeats))
		severity = maxSeverity(severity, 2)
	}
	if len(signals) == 0 {
		return nil
	}
	level := "medium"
	if severity >= 2 {
		level = "high"
	}
	return &Detection{
		Severity: level,
		Signals:  signals,
		Reason:   strings.Join(signals, "; "),
	}
}

func severityFor(hits int) int {
	if hits >= 2 {
		return 2
	}
	return 1
}

func maxSeverity(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// isQuestion mirrors _QUESTION_RX: a question mark anywhere, or a question word
// on word boundaries.
func isQuestion(text string) bool {
	if questionMarkRE.MatchString(text) {
		return true
	}
	return hasWordMatch(questionWordRE, text)
}

// hasWordMatch applies Python's \b semantics: the match must not touch another
// word character (Unicode letter/digit or underscore) on either side.
func hasWordMatch(pattern *regexp.Regexp, text string) bool {
	for _, loc := range pattern.FindAllStringIndex(text, -1) {
		if wordBoundary(text, loc[0], loc[1]) {
			return true
		}
	}
	return false
}

func wordBoundary(text string, start, end int) bool {
	if start > 0 {
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		if isWordRune(before) {
			return false
		}
	}
	if end < len(text) {
		after, _ := utf8.DecodeRuneInString(text[end:])
		if isWordRune(after) {
			return false
		}
	}
	return true
}

func isWordRune(char rune) bool {
	return char == '_' || unicode.IsLetter(char) || unicode.IsDigit(char)
}

// normalize mirrors escalation._normalize: lowercase, every non word/space rune
// becomes a space, then collapse whitespace.
func normalize(text string) string {
	lowered := strings.ToLower(text)
	var builder strings.Builder
	builder.Grow(len(lowered))
	for _, char := range lowered {
		if char == '_' || unicode.IsLetter(char) || unicode.IsDigit(char) || unicode.IsSpace(char) {
			builder.WriteRune(char)
		} else {
			builder.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(builder.String()), " ")
}

// signature mirrors escalation._signature: words longer than 3 runes that are
// not stopwords.
func signature(text string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields(normalize(text)) {
		if utf8.RuneCountInString(word) > 3 && !stopwords[word] {
			out[word] = true
		}
	}
	return out
}

// countRepeats mirrors escalation._count_repeats: the largest group of
// near-duplicate questions (Jaccard >= 0.6). Python ignores its threshold
// argument here, so the port does too; the threshold is applied by Detect.
func countRepeats(questions []string) int {
	signatures := make([]map[string]bool, 0, len(questions))
	for _, question := range questions {
		if sig := signature(question); len(sig) > 0 {
			signatures = append(signatures, sig)
		}
	}
	best := 0
	for index, sig := range signatures {
		group := 1
		for other := index + 1; other < len(signatures); other++ {
			union := len(sig) + len(signatures[other])
			for word := range sig {
				if signatures[other][word] {
					union--
				}
			}
			if union == 0 {
				continue
			}
			intersection := 0
			for word := range sig {
				if signatures[other][word] {
					intersection++
				}
			}
			if float64(intersection)/float64(union) >= 0.6 {
				group++
			}
		}
		if group > best {
			best = group
		}
	}
	return best
}
