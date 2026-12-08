package ai

// Part 3: followup, suggestions and insight decisions. These are the Go ports of
// apps/ai_service/handlers.py (ai_followup / ai_suggestions / ai_insight) and the
// matching AIWorker helpers. Go keeps persistence, billing and the timer slots;
// this file only produces the AI decision.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

const defaultFollowupIdleMinutes = 5

// Followup writes one short re-engagement message for a silent customer.
func (b *Brain) Followup(ctx context.Context, botID, conversationID string, idleMinutes int) (map[string]any, error) {
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, fmt.Errorf("Không tìm thấy bot này trong database.")
	}
	if jsonx.AsString(bot["activity_status"]) != "running" || jsonx.AsString(bot["login_status"]) != "connected" {
		return map[string]any{"replies": []any{}, "reason": "bot_not_ready"}, nil
	}
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return nil, fmt.Errorf("Không tìm thấy hội thoại này trong database.")
	}
	if idleMinutes < 1 {
		idleMinutes = defaultFollowupIdleMinutes
	}
	history, _ := b.DB.ListMessages(conversationID, 20, "")
	language := ""
	if value, err := b.DB.GetConversationLanguage(conversationID); err == nil {
		language = value
	}
	resolved := b.resolveFeatures(bot)
	prompt := b.buildPrompt(bot, conversation, history, nil,
		b.buildSystemPrompt(bot, resolved, latestInboundText(history)), language, resolved)
	instruction := "\n\n---\nKhách đã im lặng khoảng " + strconv.Itoa(idleMinutes) + " phút. " +
		"Viết ĐÚNG MỘT tin nhắn ngắn (dưới 240 ký tự), bằng đúng ngôn ngữ khách đang dùng, " +
		"nhắc lại chủ đề đang trao đổi và hỏi một câu khơi gợi sự tò mò để khách tiếp tục trả lời. " +
		"Không chào lại từ đầu, không nói kiểu 'đã lâu không thấy', không xin lỗi vì im lặng.\nBot:"
	text, provider, latency, err := b.callProvider(ctx, prompt+instruction)
	if err != nil {
		return nil, err
	}
	body := followupBody(text)
	if body == "" {
		return nil, fmt.Errorf("Nhà cung cấp AI trả về nội dung rỗng.")
	}
	return map[string]any{
		"replies":      []any{map[string]any{"body": body, "content_type": "text"}},
		"provider":     provider,
		"latency_ms":   latency,
		"idle_minutes": idleMinutes,
	}, nil
}

func followupBody(text string) string {
	body := strings.TrimSpace(text)
	if parsed := features.ParseJSONMessages(body); len(parsed) > 0 {
		body = strings.Join(parsed, " ")
	}
	body, _ = sanitizeProductReply(body)
	return strings.TrimSpace(body)
}

// Suggestions returns up to five operator-facing replies for the current turn.
func (b *Brain) Suggestions(ctx context.Context, botID, conversationID string, count int) (map[string]any, error) {
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, fmt.Errorf("Không tìm thấy bot này trong database.")
	}
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return nil, fmt.Errorf("Không tìm thấy hội thoại này trong database.")
	}
	resolved := b.resolveFeatures(bot)
	if entry, ok := resolved["reply_suggestions"]; !ok || !entry.Enabled {
		return map[string]any{"suggestions": []any{}, "provider": nil, "enabled": false}, nil
	}
	if count < 3 || count > 5 {
		if count < 3 {
			count = 3
		} else {
			count = 5
		}
	}
	history, _ := b.DB.ListMessages(conversationID, 20, "")
	language := ""
	if value, err := b.DB.GetConversationLanguage(conversationID); err == nil {
		language = value
	}
	prompt := b.buildPrompt(bot, conversation, history, nil,
		b.buildSystemPrompt(bot, resolved, latestInboundText(history)), language, resolved)
	prompt = strings.TrimSpace(prompt)
	prompt = strings.TrimSuffix(prompt, "Bot:")
	instruction := "\n\n---\n" +
		"Bạn đang hỗ trợ NHÂN VIÊN chọn câu trả lời tiếp theo cho khách. " +
		"Đề xuất đúng " + strconv.Itoa(count) + " câu trả lời ngắn, tự nhiên, đúng ngôn ngữ khách đang dùng, " +
		"bám sát thông tin/giá/chính sách trong hội thoại; không bịa thông tin, không hứa hẹn thay đổi giá. " +
		"Chỉ trả về " + strconv.Itoa(count) + " dòng, mỗi dòng bắt đầu bằng '1. ', '2. ' ... Không giải thích, không thêm tiêu đề.\n"
	text, provider, latency, err := b.callProvider(ctx, prompt+instruction)
	if err != nil {
		return nil, err
	}
	suggestions := parseSuggestionLines(text, count)
	if suggestions == nil {
		return nil, fmt.Errorf("Không tạo được gợi ý trả lời hợp lệ.")
	}
	return map[string]any{
		"suggestions": toStringAny(suggestions),
		"provider":    provider,
		"latency_ms":  latency,
		"enabled":     true,
		"count":       len(suggestions),
	}, nil
}

// Insight produces lead analysis plus free-form labels for one conversation.
func (b *Brain) Insight(ctx context.Context, conversationID string, force bool) (map[string]any, error) {
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return nil, fmt.Errorf("Không tìm thấy hội thoại này trong database.")
	}
	botID := jsonx.AsString(conversation["bot_id"])
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil || bot == nil {
		return nil, fmt.Errorf("Không tìm thấy bot của hội thoại này.")
	}
	window := 30
	maxLabels := 15
	messages, _ := b.DB.ListMessages(conversationID, window, "")
	ordered := reverseRows(messages)
	hasText := false
	for _, item := range ordered {
		if strings.TrimSpace(jsonx.AsString(item["body"])) != "" {
			hasText = true
			break
		}
	}
	if !hasText {
		return map[string]any{
			"insight": map[string]any{}, "labels": []any{}, "labels_detail": []any{},
			"provider": nil, "message_count": 0,
		}, nil
	}
	var lines []string
	inbound := 0
	for _, item := range ordered {
		body := strings.TrimSpace(jsonx.AsString(item["body"]))
		if body == "" {
			continue
		}
		role := "Bot"
		if jsonx.AsString(item["direction"]) == "inbound" {
			role = "Khách"
			inbound++
		} else if jsonx.AsString(item["source"]) == "operator" {
			role = "Nhân viên"
		}
		lines = append(lines, role+": "+body)
	}
	summary := ""
	if row, err := b.DB.GetConversationSummary(conversationID); err == nil && row != nil {
		summary = strings.TrimSpace(jsonx.AsString(row["summary"]))
	}
	metrics := fmt.Sprintf("tổng %d tin (khách %d, trả lời %d)", len(ordered), inbound, len(ordered)-inbound)
	prompt := "Bạn là chuyên gia phân tích khách hàng của một đơn vị tư vấn/dịch vụ. " +
		"Dựa vào bản tóm tắt và các tin nhắn gần nhất, hãy đánh giá khách hàng này. " +
		"CHỈ trả về DUY NHẤT một đối tượng JSON hợp lệ, không kèm chữ nào khác, theo cấu trúc:\n" +
		`{"analysis":{"group":"...","intent_score":0,"language":"...","tone":"...",` +
		`"attention":"...","behavior":"...","summary":"...","next_action":"...",` +
		`"reasons":["..."]},"labels":["...","..."]}` + "\n" +
		"Trong đó:\n" +
		"- group: một trong: khách nóng, khách ấm, khách lạnh, chỉ nhắn chơi, spam, đối thủ, khác.\n" +
		"- intent_score: số nguyên 0-100 thể hiện khả năng ra đơn.\n" +
		"- language: ngôn ngữ khách đang dùng.\n" +
		"- tone: giọng điệu (thân thiện, hối thúc, dò giá, ...).\n" +
		"- attention: mức độ chú tâm vào cuộc trò chuyện.\n" +
		"- behavior: nhận xét hành vi (số tin, độ dài, nhịp phản hồi, giờ hay nhắn).\n" +
		"- summary: nhận xét tổng quan 2-3 câu.\n" +
		"- next_action: gợi ý hành động cho nhân viên.\n" +
		"- reasons: danh sách lý do ngắn.\n" +
		"- labels: các nhãn ngắn tự do do bạn chọn (tối đa " + strconv.Itoa(maxLabels) + "), bằng tiếng Việt, " +
		"ví dụ 'chỉ nhắn chơi', 'đang so giá', 'hỏi tour gia đình'.\n\n" +
		"TÓM TẮT HỘI THOẠI:\n" + defaultText(summary, "(chưa có)") + "\n\n" +
		"THỐNG KÊ TIN NHẮN: " + metrics + "\n\n" +
		"HỘI THOẠI GẦN NHẤT:\n" + strings.Join(lines, "\n")
	text, provider, latency, err := b.callProvider(ctx, prompt)
	if err != nil {
		return nil, err
	}
	data := parseJSONObject(text)
	if data == nil {
		return nil, fmt.Errorf("AI không trả về JSON hợp lệ.")
	}
	analysis, _ := data["analysis"].(map[string]any)
	if analysis == nil {
		analysis = map[string]any{}
	}
	var labels []string
	if raw, ok := data["labels"].([]any); ok {
		for _, item := range raw {
			value := strings.TrimSpace(jsonx.AsString(item))
			if len([]rune(value)) > 60 {
				value = string([]rune(value)[:60])
			}
			if value != "" && !containsString(labels, value) {
				labels = append(labels, value)
			}
		}
	}
	if len(labels) > maxLabels {
		labels = labels[:maxLabels]
	}
	detail := make([]any, 0, len(labels))
	for _, label := range labels {
		detail = append(detail, map[string]any{"name": label, "confidence": nil})
	}
	insight := map[string]any{
		"analysis":      analysis,
		"labels":        toStringAny(labels),
		"message_count": len(ordered),
	}
	return map[string]any{
		"insight":       insight,
		"labels":        toStringAny(labels),
		"labels_detail": detail,
		"provider":      provider,
		"latency_ms":    latency,
		"message_count": len(ordered),
	}, nil
}

// --- parsing helpers ------------------------------------------------------

var (
	numberedLineRe = regexp.MustCompile(`^\s*(?:\d+[\).:-]|[-*•])\s*`)
	cauLineRe      = regexp.MustCompile(`(?i)^\s*Câu\s*\d+\s*[:.)-]\s*`)
	splitNumberRe  = regexp.MustCompile(`\s+(\d+[.)]\s)`)
)

// parseSuggestionLines ports AIWorker._parse_suggestion_lines.
func parseSuggestionLines(text string, count int) []string {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil
	}
	// Strip a ```json ... ``` fence.
	if strings.HasPrefix(raw, "```") {
		trimmed := strings.Trim(raw, "`")
		trimmed = strings.TrimPrefix(trimmed, "json")
		raw = strings.TrimSpace(trimmed)
	}
	var candidates []string
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
		if obj, ok := decoded.(map[string]any); ok {
			decoded = obj["suggestions"]
			if decoded == nil {
				decoded = obj["replies"]
			}
		}
		if list, ok := decoded.([]any); ok {
			for _, item := range list {
				candidates = append(candidates, jsonx.AsString(item))
			}
		}
	}
	if candidates == nil {
		raw = splitNumberRe.ReplaceAllString(raw, "\n$1")
		candidates = strings.Split(raw, "\n")
	}
	limit := count
	if limit < 1 {
		limit = 5
	}
	if limit > 5 {
		limit = 5
	}
	var out []string
	seen := map[string]bool{}
	for _, candidate := range candidates {
		line := strings.TrimSpace(candidate)
		line = numberedLineRe.ReplaceAllString(line, "")
		line = cauLineRe.ReplaceAllString(line, "")
		line = strings.Trim(line, "\"'“”")
		line = strings.TrimSpace(line)
		if line == "" || len([]rune(line)) > 400 {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "dưới đây") || strings.HasPrefix(lower, "gợi ý") || strings.HasPrefix(lower, "các câu") {
			continue
		}
		key := strings.ToLower(line)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, line)
		if len(out) >= limit {
			break
		}
	}
	if len(out) < 3 {
		return nil
	}
	return out
}

// parseJSONObject ports AIWorker._parse_json_object.
func parseJSONObject(text string) map[string]any {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "```") {
		raw = strings.Trim(raw, "`")
		raw = strings.TrimSpace(raw)
		if len(raw) >= 4 && strings.EqualFold(raw[:4], "json") {
			raw = raw[4:]
		}
	}
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start == -1 || end == -1 || end <= start {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw[start:end+1]), &data); err != nil {
		return nil
	}
	return data
}

func reverseRows(rows []store.Row) []store.Row {
	out := make([]store.Row, len(rows))
	for index, row := range rows {
		out[len(rows)-1-index] = row
	}
	return out
}

func toStringAny(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
