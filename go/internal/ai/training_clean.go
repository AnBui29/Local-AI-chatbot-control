package ai

import (
	"regexp"
	"strings"
	"unicode"

	"botcontrolplane/internal/features"
)

// Training text (persona/knowledge) must not repeat rules that the feature
// plugins already inject at reply time. Duplicated rules were the cause of
// conflicts such as "act like a support agent" while smart_chat was also
// telling the model to sell, or "tell staff to confirm" while the sales stance
// was telling it to keep closing.
type trainingScope struct {
	sales        bool
	language     bool
	formatting   bool
	currency     bool
	productPitch bool
	security     bool
}

func trainingScopeFor(resolved map[string]features.Entry) trainingScope {
	enabled := func(code string) bool {
		entry, ok := resolved[code]
		return ok && entry.Enabled
	}
	return trainingScope{
		sales:        enabled("smart_chat"),
		language:     enabled("auto_language") || enabled("language_lock"),
		formatting:   enabled("no_bold"),
		currency:     enabled("currency_convert"),
		productPitch: enabled("product_pitch"),
		security:     enabled("injection_guard"),
	}
}

// trainingExclusions is sent to the optimizer so it knows what to leave out.
func trainingExclusions(resolved map[string]features.Entry) []string {
	scope := trainingScopeFor(resolved)
	out := []string{}
	if scope.sales {
		out = append(out, "sales role, sales flow/playbook, one-question-at-a-time, closing toward booking/order, availability handling and the sales stance (smart_chat)")
	}
	if scope.language {
		out = append(out, "reply language and language-switching rules (auto_language/language_lock)")
	}
	if scope.formatting {
		out = append(out, "markdown/bold/italic/bullet formatting rules (no_bold)")
	}
	if scope.currency {
		out = append(out, "currency conversion and exchange-rate rules (currency_convert)")
	}
	if scope.productPitch {
		out = append(out, "product-pitch style and catalogue presentation (product_pitch)")
	}
	if scope.security {
		out = append(out, "security/prompt-injection refusal rules (injection_guard)")
	}
	out = append(out, "current chat platform/channel (WhatsApp, Messenger, Zalo) and contact-channel rules")
	return out
}

var (
	supportRoleRe  = regexp.MustCompile(`(?i)(như\s+(một|1|mot)\s+người\s+hỗ\s+trợ|nhân\s+viên\s+hỗ\s+trợ|trợ\s+lý\s+hỗ\s+trợ|support\s+(agent|staff|assistant)|helpful\s+assistant|đóng\s+vai\s+.{0,40}(hỗ\s+trợ|support))`)
	salesFlowRe    = regexp.MustCompile(`(?i)(playbook|quy\s+trình\s+(tư\s+vấn|bán\s+hàng)|luồng\s+tư\s+vấn|các\s+bước\s+(tư\s+vấn|bán|chốt)|hỏi\s+nhu\s+cầu|dẫn\s+dắt\s+khách|chốt\s+(đơn|dần)|giữ\s+chỗ|tạo\s+đơn|sales\s+stance)`)
	staffConfirmRe = regexp.MustCompile(`(?i)(chờ\s+(nhân\s+viên|staff)\s+(xác\s+nhận|confirm)|đợi\s+(nhân\s+viên|staff)\s+(xác\s+nhận|confirm)|nhân\s+viên\s+(sẽ|sé|will)\s+(xác\s+nhận|confirm)|cần\s+nhân\s+viên\s+(xác\s+nhận|confirm)|không\s+thể\s+xác\s+nhận|can'?t\s+confirm|cannot\s+confirm|wait\s+for\s+staff|staff\s+.{0,40}(confirm|xác\s+nhận)|confirm(ed)?\s+by\s+staff|require[sd]?\s+staff\s+confirmation|subject\s+to\s+staff\s+confirmation)`)

	languageRuleRe   = regexp.MustCompile(`(?i)(trả\s+lời\s+(hoàn\s+toàn\s+)?bằng\s+(đúng\s+)?ngôn\s+ngữ|ngôn\s+ngữ\s+của\s+khách|reply\s+in\s+the\s+customer'?s\s+language|switch\s+(to\s+)?(language|english|vietnamese)|đổi\s+ngôn\s+ngữ|100%\s+bằng\s+đúng\s+ngôn\s+ngữ|language\s+rule)`)
	formattingRuleRe = regexp.MustCompile(`(?i)(không\s+dùng\s+(markdown|in\s+đậm|in\s+nghiêng)|no\s+markdown|no\s+bold|không\s+in\s+đậm|avoid\s+markdown|format\s+rule|formatting\s+rule)`)
	currencyRuleRe   = regexp.MustCompile(`(?i)(tỷ\s+giá|quy\s+đổi\s+(usd|vnd)|usd\s*(=|to|sang)\s*vnd|exchange\s+rate|currency\s+rule)`)
	channelRuleRe    = regexp.MustCompile(`(?i)(khách\s+đang\s+nhắn\s+(qua|trên)|nền\s+tảng\s+hiện\s+tại|kênh\s+hiện\s+tại|current\s+(platform|channel)|channel\s+rule)`)
)

// StripPluginDuplicatedTraining removes sentences and headings that belong to
// active plugins. The optimizer is told not to produce them, but this guard is
// deterministic so an old or stubborn model cannot reintroduce the conflict.
func StripPluginDuplicatedTraining(text string, resolved map[string]features.Entry) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	scope := trainingScopeFor(resolved)
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, "")
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if shouldDropTrainingHeading(strings.TrimSpace(strings.TrimLeft(trimmed, "#")), scope) {
				continue
			}
			out = append(out, line)
			continue
		}
		prefix, content := trainingLineParts(line, trimmed)
		kept := dropDuplicateSentences(content, scope)
		if strings.TrimSpace(kept) == "" {
			continue
		}
		if prefix != "" {
			out = append(out, prefix+" "+kept)
		} else {
			out = append(out, kept)
		}
	}
	return collapseTrainingBlankLines(out)
}

func trainingLineParts(line, trimmed string) (string, string) {
	if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "•") {
		indent := line[:strings.Index(line, trimmed)]
		return indent + string([]rune(trimmed)[0]), strings.TrimSpace(strings.TrimLeft(trimmed, "-*•"))
	}
	return "", trimmed
}

func dropDuplicateSentences(content string, scope trainingScope) string {
	sentences := splitTrainingSentences(content)
	kept := make([]string, 0, len(sentences))
	for _, sentence := range sentences {
		value := strings.TrimSpace(sentence)
		if value == "" {
			continue
		}
		if shouldDropTrainingSentence(value, scope) {
			continue
		}
		kept = append(kept, value)
	}
	return strings.Join(kept, " ")
}

func shouldDropTrainingHeading(heading string, scope trainingScope) bool {
	lower := strings.ToLower(heading)
	if containsAnyToken(lower, "kênh", "channel") {
		return true
	}
	if scope.sales && containsAnyToken(lower, "sales", "bán hàng", "playbook",
		"quy trình tư vấn", "xác nhận", "confirmation", "quy tắc trả lời", "reply rules") {
		return true
	}
	if scope.language && containsAnyToken(lower, "ngôn ngữ", "language", "quy tắc trả lời", "reply rules") {
		return true
	}
	if scope.formatting && containsAnyToken(lower, "định dạng", "format") {
		return true
	}
	if scope.security && containsAnyToken(lower, "security", "an toàn thông tin") {
		return true
	}
	return false
}

func containsAnyToken(value string, tokens ...string) bool {
	for _, token := range tokens {
		if strings.Contains(value, token) {
			return true
		}
	}
	return false
}

func shouldDropTrainingSentence(sentence string, scope trainingScope) bool {
	if isLegalOrSafetySentence(sentence) {
		return false
	}
	if scope.sales && (supportRoleRe.MatchString(sentence) ||
		salesFlowRe.MatchString(sentence) || staffConfirmRe.MatchString(sentence)) {
		return true
	}
	if scope.language && languageRuleRe.MatchString(sentence) {
		return true
	}
	if scope.formatting && formattingRuleRe.MatchString(sentence) {
		return true
	}
	if scope.currency && currencyRuleRe.MatchString(sentence) {
		return true
	}
	return channelRuleRe.MatchString(sentence)
}

func isLegalOrSafetySentence(sentence string) bool {
	lower := strings.ToLower(sentence)
	for _, token := range []string{
		"legal", "pháp lý", "idp", "bằng lái", "hộ chiếu", "công ước",
		"allerg", "dị ứng", "an toàn", "safety",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// splitTrainingSentences is deliberately small: it only needs to isolate the
// rule sentences in optimizer output, not to be a full NLP sentence splitter.
func splitTrainingSentences(line string) []string {
	runes := []rune(line)
	if len(runes) == 0 {
		return nil
	}
	out := []string{}
	start := 0
	for index, char := range runes {
		if char != '.' && char != '!' && char != '?' {
			continue
		}
		end := index + 1
		for end < len(runes) && (runes[end] == '"' || runes[end] == '\'' || runes[end] == ')' || runes[end] == ']') {
			end++
		}
		if end < len(runes) && !unicode.IsSpace(runes[end]) {
			continue
		}
		out = append(out, string(runes[start:end]))
		start = end
	}
	if start < len(runes) {
		out = append(out, string(runes[start:]))
	}
	return out
}

func collapseTrainingBlankLines(lines []string) string {
	out := make([]string, 0, len(lines))
	blank := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
