package ai

import (
	"context"
	"sort"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

const (
	offtopicAITimeout        = 2 * time.Second
	offtopicContextMessages  = 6
	offtopicContextBodyRunes = 240
	offtopicLatestBodyRunes  = 600
	offtopicProductLimit     = 20
)

// classifyOfftopic asks the configured AI provider whether the latest customer
// message is off-topic for this bot and conversation. Errors are returned so the
// caller can fail open instead of permanently penalising a customer.
func (b *Brain) classifyOfftopic(ctx context.Context, botID, conversationID, messageID, body string,
	extraWords map[string]bool) (bool, error) {
	body = strings.TrimSpace(body)
	if body == "" || b.Source == nil || b.Gateway == nil {
		return false, nil
	}
	prompt := b.offtopicPrompt(botID, conversationID, messageID, body, extraWords)
	ctx, cancel := context.WithTimeout(ctx, offtopicAITimeout)
	defer cancel()
	text, _, _, err := b.oneShot(ctx, prompt)
	if err != nil {
		return false, err
	}
	return parseOfftopicVerdict(text), nil
}

func (b *Brain) offtopicPrompt(botID, conversationID, messageID, body string,
	extraWords map[string]bool) string {
	var builder strings.Builder
	builder.WriteString("Bạn là bộ phân loại tin nhắn cho bot chăm sóc khách hàng.\n\n")
	builder.WriteString("Hãy xác định tin nhắn mới nhất của khách có linh tinh/lạc đề hay không.\n")
	builder.WriteString("Quy tắc:\n")
	builder.WriteString("- YES chỉ khi tin nhắn lạc đề hoàn toàn: spam, quảng cáo, trò chuyện ngoài lề, không liên quan đến sản phẩm/dịch vụ và mạch hội thoại.\n")
	builder.WriteString("- NO khi tin nhắn liên quan đến sản phẩm/dịch vụ, đặt chỗ, giá, lịch trình, thanh toán, địa điểm, ngày giờ, số lượng, hoặc là câu trả lời ngắn, sai chính tả, viết tắt, nhiều ngôn ngữ nhưng vẫn nối tiếp hội thoại.\n")
	builder.WriteString("- Không đánh dấu linh tinh chỉ vì tin ngắn, có số, ngày tháng, teencode hoặc viết hoa.\n")
	builder.WriteString("- Chỉ trả lời duy nhất YES hoặc NO, không giải thích.\n")
	if len(extraWords) > 0 {
		words := make([]string, 0, len(extraWords))
		for word := range extraWords {
			if word != "" {
				words = append(words, word)
			}
		}
		sort.Strings(words)
		builder.WriteString("- Từ khóa do quản trị viên cấu hình là linh tinh (chỉ dùng khi tin thực sự lạc đề): ")
		builder.WriteString(strings.Join(words, ", "))
		builder.WriteString(".\n")
	}
	builder.WriteString("\n")
	builder.WriteString("Sản phẩm/dịch vụ của bot: ")
	builder.WriteString(b.offtopicProducts(botID))
	builder.WriteString("\n\nHội thoại gần đây:\n")
	if history := b.offtopicHistory(conversationID, messageID); history != "" {
		builder.WriteString(history)
	} else {
		builder.WriteString("(chưa có)")
	}
	builder.WriteString("\n\nTin mới nhất của khách:\n")
	builder.WriteString(truncateRunes(body, offtopicLatestBodyRunes))
	builder.WriteString("\n\nChỉ trả lời YES hoặc NO.")
	return builder.String()
}

func (b *Brain) offtopicProducts(botID string) string {
	if b.DB == nil {
		return "(không có danh mục cụ thể)"
	}
	rows, err := b.DB.ListBotProducts(botID)
	if err != nil || len(rows) == 0 {
		return "(không có danh mục cụ thể)"
	}
	labels := make([]string, 0, len(rows))
	for _, row := range rows {
		name := strings.TrimSpace(jsonx.AsString(row["name"]))
		code := strings.TrimSpace(jsonx.AsString(row["code"]))
		switch {
		case name != "" && code != "":
			labels = append(labels, name+" ("+code+")")
		case name != "":
			labels = append(labels, name)
		case code != "":
			labels = append(labels, code)
		}
	}
	sort.Strings(labels)
	if len(labels) > offtopicProductLimit {
		labels = labels[:offtopicProductLimit]
	}
	if len(labels) == 0 {
		return "(không có danh mục cụ thể)"
	}
	return strings.Join(labels, "; ")
}

func (b *Brain) offtopicHistory(conversationID, messageID string) string {
	if b.DB == nil {
		return ""
	}
	rows, err := b.DB.ListMessages(conversationID, offtopicContextMessages+1, "")
	if err != nil {
		return ""
	}
	lines := make([]string, 0, len(rows))
	for index := len(rows) - 1; index >= 0; index-- {
		row := rows[index]
		if jsonx.AsString(row["id"]) == messageID {
			continue
		}
		body := strings.TrimSpace(jsonx.AsString(row["body"]))
		if body == "" {
			continue
		}
		role := "Khách"
		if jsonx.AsString(row["direction"]) == "outbound" {
			role = "Bot"
			if jsonx.AsString(row["source"]) == "operator" {
				role = "Nhân viên"
			}
		}
		lines = append(lines, role+": "+truncateRunes(body, offtopicContextBodyRunes))
	}
	if len(lines) > offtopicContextMessages {
		lines = lines[len(lines)-offtopicContextMessages:]
	}
	return strings.Join(lines, "\n")
}

// parseOfftopicVerdict accepts only an unambiguous YES/NO so a chatty model
// response cannot accidentally block a customer.
func parseOfftopicVerdict(text string) bool {
	answer := strings.Trim(strings.TrimSpace(text), " \t\r\n.,;:!?\"'`*()[]")
	switch strings.ToUpper(answer) {
	case "YES":
		return true
	case "NO":
		return false
	}
	return false
}
