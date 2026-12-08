package features

// Part 5: feature helpers used by the in-process Go brain so the reply path
// matches the Python engine (auto_language, multi_send, language directives).

import (
	"regexp"
	"strings"
)

// AutoLanguageConfig returns the auto_language settings when the plugin is on.
func AutoLanguageConfig(resolved map[string]Entry) (recheckTurns int, useName bool, ok bool) {
	entry, found := resolved["auto_language"]
	if !found || !entry.Enabled {
		return 0, false, false
	}
	recheck := 3
	if value, valid := toInt(entry.Config["recheck_turns"]); valid && value >= 1 {
		recheck = value
	}
	useName = true
	if value, exists := entry.Config["use_name"]; exists {
		useName = boolValue(value, true)
	}
	return recheck, useName, true
}

// MultiSendConfig returns the multi_send settings when the plugin is on.
func MultiSendConfig(resolved map[string]Entry) (enabled bool, extraMessages, delaySeconds int) {
	entry, found := resolved["multi_send"]
	if !found || !entry.Enabled {
		return false, 0, 0
	}
	extraMessages = 2
	if value, valid := toInt(entry.Config["extra_messages"]); valid && value >= 0 {
		extraMessages = value
	}
	delaySeconds = 2
	if value, valid := toInt(entry.Config["delay_seconds"]); valid && value >= 0 {
		delaySeconds = value
	}
	return true, extraMessages, delaySeconds
}

// MultiSendMode returns the multi_send settings when the plugin is on. The
// reply format is always "json": the model decides whether one, two or three
// messages are natural, then ParseJSONMessages reads that decision. The Go
// side never splits a reply by punctuation. maxMessages is 0 for "auto";
// otherwise it is the hard bubble cap (1-3) applied after parsing.
func MultiSendMode(resolved map[string]Entry) (replyFormat string, maxMessages int, ok bool) {
	entry, found := resolved["multi_send"]
	if !found || !entry.Enabled {
		return "", 0, false
	}
	replyFormat = "json"
	if value, valid := toInt(entry.Config["max_messages"]); valid && value >= 1 && value <= 3 {
		maxMessages = value
	}
	return replyFormat, maxMessages, true
}

// LanguageDirective tells the model which language to answer in (auto_language).
func LanguageDirective(language string) string {
	lang := strings.TrimSpace(language)
	if lang == "" {
		return ""
	}
	return "LANGUAGE RULE (auto): Luôn trả lời bằng " + lang + " cho hội thoại này. " +
		"Nếu khách chuyển sang ngôn ngữ khác hẳn, giữ theo ngôn ngữ phù hợp nhất với khách."
}

// LanguageChoicePending is the sentinel stored in conversation_language once the
// language_choice plugin has asked the customer to pick a language. The next
// inbound message is treated as the answer and resolved into a real language.
const LanguageChoicePending = "__language_choice_pending__"

// LanguageChoiceDirective is the highest-priority instruction of the
// language_choice plugin: ask the customer to choose a language in Vietnamese
// and English before answering, then honour that choice.
func LanguageChoiceDirective() string {
	return "LANGUAGE CHOICE (quyền cao nhất, làm trước mọi quy tắc khác): " +
		"Nếu hội thoại này CHƯA biết khách muốn dùng ngôn ngữ nào, đừng trả lời nội dung khách hỏi. " +
		"Hãy hỏi ngắn gọn bằng HAI ngôn ngữ để khách chọn, ví dụ: " +
		"\"Xin chào! Bạn muốn mình tư vấn bằng Tiếng Việt hay English? / Hello! Which language would you " +
		"like me to use: Vietnamese or English?\" Sau khi khách chọn, trả lời bằng đúng ngôn ngữ đó và không hỏi lại."
}

// LanguageChoiceDirectiveFor uses the country saved in the CRM profile to pick
// the two languages offered in the first-turn question. Countries whose primary
// language is Vietnamese or English keep the original Vietnamese/English
// question; other countries are asked in their primary language plus English.
func LanguageChoiceDirectiveFor(countryName, languageName string) string {
	countryName = strings.TrimSpace(countryName)
	languageName = strings.TrimSpace(languageName)
	if countryName == "" || languageName == "" ||
		strings.EqualFold(languageName, "Vietnamese") || strings.EqualFold(languageName, "English") {
		return LanguageChoiceDirective()
	}
	return "LANGUAGE CHOICE (quyền cao nhất, làm trước mọi quy tắc khác): " +
		"Hội thoại này CHƯA biết khách muốn dùng ngôn ngữ nào. Khách ở " + countryName +
		", ngôn ngữ chính là " + languageName + ". Đừng trả lời nội dung khách hỏi; hãy hỏi ngắn gọn " +
		"bằng " + languageName + " và English để khách chọn giữa " + languageName + " và English. " +
		"Sau khi khách chọn, trả lời bằng đúng ngôn ngữ đó và không hỏi lại."
}

var scriptPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"vi", regexp.MustCompile(`(?i)[ăâđơưáàảãạếệộợựỳýỷỹ]`)},
	{"cyrillic", regexp.MustCompile(`[\x{0400}-\x{04FF}]`)},
	{"hebrew", regexp.MustCompile(`[\x{0590}-\x{05FF}]`)},
	{"cjk", regexp.MustCompile(`[\x{4E00}-\x{9FFF}\x{3040}-\x{30FF}\x{AC00}-\x{D7AF}]`)},
	{"thai", regexp.MustCompile(`[\x{0E00}-\x{0E7F}]`)},
}

// ScriptBucket is the cheap script guess used to decide when to re-run detection.
func ScriptBucket(text string) string {
	value := strings.TrimSpace(text)
	for _, pattern := range scriptPatterns {
		if pattern.re.MatchString(value) {
			return pattern.name
		}
	}
	if value != "" {
		return "latin"
	}
	return ""
}

func boolValue(value any, fallback bool) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		if typed == "" {
			return fallback
		}
		return typed == "1" || strings.EqualFold(typed, "true")
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return fallback
	}
}
