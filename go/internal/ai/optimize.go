package ai

// Part 3 (goal step 3): the seven Optimize* admin/training endpoints, ported
// from shared/ai_gateway.py. They use only the "cheap" providers (skip the
// builtin slot), exactly like the Python optimize helpers.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"botcontrolplane/internal/features"
)

func (b *Brain) optimizeProviders() ([]Provider, string, error) {
	if b.Source == nil {
		return nil, "", fmt.Errorf("Chua cau hinh API toi uu")
	}
	all, revision, err := b.Source.EnabledProviders()
	if err != nil {
		return nil, "", err
	}
	out := make([]Provider, 0, len(all))
	for _, provider := range all {
		if !provider.Builtin {
			out = append(out, provider)
		}
	}
	return out, revision, nil
}

func (b *Brain) optimizeText(ctx context.Context, prompt string, maxTokens int, reasoning map[string]any) (string, string, error) {
	providers, revision, err := b.optimizeProviders()
	if err != nil {
		return "", "", err
	}
	_ = revision
	if len(providers) == 0 {
		return "", "", fmt.Errorf("Chua cau hinh API toi uu")
	}
	storeFalse := false
	var lastErr error
	for _, provider := range providers {
		result, callErr := b.Gateway.CallOne(ctx, provider, ResponsesRequest{
			Input: prompt, MaxOutputTokens: maxTokens, Reasoning: reasoning, Store: &storeFalse,
		})
		if callErr != nil {
			lastErr = callErr
			continue
		}
		if strings.TrimSpace(result.OutputText) == "" {
			lastErr = fmt.Errorf("empty")
			continue
		}
		return result.OutputText, provider.Name, nil
	}
	if lastErr != nil {
		return "", "", fmt.Errorf("Tat ca API toi uu deu loi")
	}
	return "", "", fmt.Errorf("Chua cau hinh API toi uu")
}

// OptimizeTraining turns rough notes into a persona/knowledge draft.
func (b *Brain) OptimizeTraining(ctx context.Context, text, field, botName string, resolved map[string]features.Entry) (map[string]any, error) {
	source := strings.TrimSpace(text)
	if source == "" {
		return nil, fmt.Errorf("Chua co noi dung de toi uu hoa")
	}
	key := strings.ToLower(strings.TrimSpace(field))
	promptMap := map[string]string{
		"persona": "You write the CONVERSATION STYLE (persona) section for a customer-service " +
			"chatbot. From the rough notes the operator pasted, write a clear, " +
			"well-organised persona in the same language as the notes. Cover only brand " +
			"identity, tone of voice, vocabulary, how to address the customer, and " +
			"personality. Do NOT write sales flow/playbook, closing or booking steps, " +
			"platform/channel rules, language-switching rules, formatting rules, or " +
			"'wait for staff confirmation' rules; active plugins handle those. " +
			"Return ONLY the persona text, no headings like 'Persona:', no markdown " +
			"fences, no explanation.",
		"knowledge": "You write the KNOWLEDGE AND POLICY section for a customer-service chatbot. " +
			"From the rough notes the operator pasted, write a clear, well-organised " +
			"knowledge/policy text in the same language as the notes. Cover business " +
			"facts, policies, legal/safety requirements and operating notes. NEVER include " +
			"specific prices, sales flow/playbook, platform/channel rules, " +
			"language-switching rules, or 'wait for staff confirmation' rules; active " +
			"plugins handle those. Return ONLY the section text, no headings, no markdown " +
			"fences, no explanation.",
	}
	base, ok := promptMap[key]
	if !ok {
		return nil, fmt.Errorf("Truong huan luyen khong hop le")
	}
	exclusionBlock := ""
	if exclusions := trainingExclusions(resolved); len(exclusions) > 0 {
		exclusionBlock = "\n\nACTIVE PLUGIN RULES (DO NOT REPEAT OR CONTRADICT):\n- " +
			strings.Join(exclusions, "\n- ") +
			"\nIf the operator notes contain a rule owned by an active plugin, omit that rule completely."
	}
	prompt := base + exclusionBlock + "\n\nBot: " + botName + "\nOperator notes:\n" + source
	draft, provider, err := b.optimizeText(ctx, prompt, clampInt(256, 2048, len(source)/2+256), nil)
	if err != nil {
		return nil, err
	}
	draft = StripPluginDuplicatedTraining(draft, resolved)
	return map[string]any{"draft": draft, "provider": provider, "field": key}, nil
}

// OptimizeFullTraining splits a structured training file deterministically.
func (b *Brain) OptimizeFullTraining(ctx context.Context, text, botName string, existing, tourCatalog map[string]any,
	resolved map[string]features.Entry) (map[string]any, error) {
	source := strings.TrimSpace(text)
	if source == "" {
		return nil, fmt.Errorf("Chua co noi dung de toi uu hoa")
	}
	sectionRe := regexp.MustCompile(`(?im)^##\s+TOUR:\s*(.+?)\s*$`)
	matches := sectionRe.FindAllStringSubmatchIndex(source, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("Khong tim thay muc ## TOUR: trong file huan luyen")
	}
	codeRe := regexp.MustCompile(`(?im)^-\s*Product code:\s*([^\r\n]+)`)
	tourTypeRe := regexp.MustCompile(`(?im)^-\s*Tour type:\s*`)
	durationRe := regexp.MustCompile(`(?im)^-\s*Duration:\s*`)
	preamble := strings.TrimSpace(source[:matches[0][0]])
	products := []any{}
	for index, match := range matches {
		start := match[1]
		end := len(source)
		if index+1 < len(matches) {
			end = matches[index+1][0]
		}
		block := strings.TrimSpace(source[start:end])
		header := strings.TrimSpace(source[match[2]:match[3]])
		code := ""
		if codeMatch := codeRe.FindStringSubmatch(block); len(codeMatch) > 1 {
			code = strings.TrimSpace(codeMatch[1])
		} else {
			code = strings.TrimSpace(strings.SplitN(header, "|", 2)[0])
		}
		headerParts := strings.Split(header, "|")
		nameParts := []string{}
		for _, part := range headerParts[minInt(1, len(headerParts)):] {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				nameParts = append(nameParts, trimmed)
			}
		}
		name := strings.Join(nameParts, " ")
		if name == "" {
			name = strings.TrimSpace(headerParts[0])
		}
		description := codeRe.ReplaceAllString(block, "")
		description = tourTypeRe.ReplaceAllString(description, "Loại tour: ")
		description = durationRe.ReplaceAllString(description, "Thời lượng: ")
		description = strings.TrimSpace(description)
		catalogName := ""
		var catalogPrice any
		if tourCatalog != nil {
			if entry, ok := tourCatalog[code].(map[string]any); ok {
				catalogName = asString(entry["name"])
				catalogPrice = entry["price"]
			}
		}
		prices := []any{}
		if price, ok := parsePriceNumber(catalogPrice); ok {
			prices = append(prices, map[string]any{
				"label": "Giá tham khảo / khách", "price": price, "unit": "USD/khách",
			})
		}
		displayName := catalogName
		if displayName == "" {
			displayName = name
		}
		products = append(products, map[string]any{
			"name": truncateRunes(displayName, 120), "code": code, "kind": "tour",
			"description": description, "prices": prices,
		})
	}
	prevPersona, prevKnowledge := "", ""
	if existing != nil {
		prevPersona = asString(existing["persona"])
		prevKnowledge = asString(existing["knowledge"])
	}
	knowledge := preamble
	if knowledge == "" {
		if prevKnowledge != "" {
			knowledge = prevKnowledge
		} else {
			knowledge = source
		}
	}
	draft := map[string]any{
		"persona":   StripPluginDuplicatedTraining(prevPersona, resolved),
		"knowledge": StripPluginDuplicatedTraining(knowledge, resolved),
		"products":  products,
	}
	return map[string]any{"draft": draft, "provider": "Phân tích cấu trúc file"}, nil
}

// OptimizeProduct turns a rough description into a structured product draft.
func (b *Brain) OptimizeProduct(ctx context.Context, text, botName string) (map[string]any, error) {
	source := strings.TrimSpace(text)
	if source == "" {
		return nil, fmt.Errorf("Chua co noi dung de toi uu hoa")
	}
	prompt := "You convert a rough travel-product description into structured JSON. " +
		"Return ONLY a JSON object, no markdown fences, no explanation.\n" +
		`Schema: {"name": string, "code": string, "kind": "tour"|"service"|"room"|"vehicle", ` +
		`"description": string, "prices": [{"label": string, "price": number, "unit": string, "currency": "USD"|"VND"}]}` + "\n" +
		"- Write a clear, professional product description in the same language as the input.\n" +
		"- Extract every price into the prices array. If the input gives price tiers by group size, " +
		"use one entry per tier and put the tier in label (e.g. \"3-6 khách\").\n" +
		"- price must be a plain number with no currency symbols or thousands separators.\n" +
		"- Use VND when the input mentions đ, ₫ or VND; otherwise use USD.\n" +
		"- unit describes the basis, e.g. per_guest, per_room, per_car, per_day.\n" +
		"- If no price is given, return an empty prices array. Never invent a price.\n" +
		"- Use an empty string for values you cannot determine.\n" +
		"\nBot: " + botName + "\nProduct input:\n" + source
	output, provider, err := b.optimizeText(ctx, prompt, clampInt(256, 2048, len(source)/2+256), nil)
	if err != nil {
		return nil, err
	}
	draft, err := parseProductDraft(output)
	if err != nil {
		return nil, err
	}
	return map[string]any{"draft": draft, "provider": provider}, nil
}

// OptimizeServiceProducts splits a raw service price list into products.
func (b *Brain) OptimizeServiceProducts(ctx context.Context, text, botName string) (map[string]any, error) {
	source := strings.TrimSpace(text)
	if source == "" {
		return nil, fmt.Errorf("Chua co noi dung de toi uu hoa")
	}
	if table := parsePriceTables(source); len(table["products"].([]any)) > 0 {
		return map[string]any{"draft": table, "provider": "Phân tích bảng giá"}, nil
	}
	prompt := "You split a raw price list of travel ADD-ON services into separate products. " +
		"Return ONLY a JSON object, no markdown fences, no explanation.\n" +
		`Schema: {"products": [{"name": string, "code": string, ` +
		`"kind": "service"|"room"|"vehicle", "description": string, ` +
		`"prices": [{"label": string, "price": number, "unit": string}]}]}` + "\n" +
		"- Create exactly one product per product_code.\n" +
		"- kind: use \"vehicle\" for car/jeep codes (e.g. car_4_seat), \"room\" for " +
		"dorm/room/bungalow/scenic view codes, otherwise \"service\".\n" +
		"- Keep the given unit exactly (e.g. guest, guest_day, guest_night, day).\n" +
		"- If one product_code has different prices for different tour types, keep ONE " +
		"product and add one price row per tour type, putting the tour type in label " +
		"(e.g. \"Easy Rider\", \"Car\").\n" +
		"- price must be a plain number with no currency symbols or thousands separators.\n" +
		"- Never invent a price. Only include external/add-on services; ignore tour base " +
		"prices and tour package tables.\n" +
		"- Write descriptions in the same language as the input.\n" +
		"\nBot: " + botName + "\nPrice list:\n" + source
	output, provider, err := b.optimizeText(ctx, prompt, clampInt(512, 4096, len(source)/2+512), nil)
	if err != nil {
		return nil, err
	}
	draft, err := parseProductsDraft(output)
	if err != nil {
		return nil, err
	}
	if products, _ := draft["products"].([]any); len(products) == 0 {
		return nil, fmt.Errorf("AI khong tach duoc san pham nao")
	}
	return map[string]any{"draft": draft, "provider": provider}, nil
}

// GenerateScenarios creates operator quick-reply drafts from training data.
func (b *Brain) GenerateScenarios(ctx context.Context, trainingText, botName string, count int) (map[string]any, error) {
	source := strings.TrimSpace(trainingText)
	if source == "" {
		return nil, fmt.Errorf("Chua co du lieu huan luyen de tao kich ban")
	}
	want := count
	if want < 1 {
		want = 1
	}
	if want > 20 {
		want = 20
	}
	prompt := "Bạn là chuyên gia xây dựng kịch bản chăm sóc khách cho một đội tư vấn du lịch. " +
		"Hãy đọc TOÀN BỘ dữ liệu huấn luyện bên dưới rồi tạo đúng " +
		strconv.Itoa(want) + " kịch bản tin nhắn nhanh tiếng Việt để nhân viên dùng lại trong ô chat.\n\n" +
		"Thứ tự bắt buộc đi từ đầu đến cuối phễu:\n" +
		"1. Chào khách và giới thiệu thương hiệu.\n" +
		"2. Hỏi nhu cầu chuyến đi (số ngày, số khách, ngày đi, phương tiện).\n" +
		"3. Tư vấn từng nhóm sản phẩm/tour chính, có 2N1Đ, 3N2Đ, 4N3Đ và tour Hà Giang - Cao Bằng nếu dữ liệu có.\n" +
		"4. Giải thích phương tiện: Easy Rider, Car Tour, tự lái xe máy và giấy tờ cần thiết.\n" +
		"5. Lưu ý thực tế: phòng, đón khách, số ghế xe, ăn uống/dị ứng, xe Jeep đã hết nếu dữ liệu nêu.\n" +
		"6. Báo giá tham khảo, xác nhận thông tin và chuyển nhân viên.\n\n" +
		"Quy tắc nội dung:\n" +
		"- Chỉ dùng thông tin có trong dữ liệu huấn luyện; tuyệt đối không bịa tour, giá, ưu đãi hay tình trạng phòng/xe.\n" +
		"- Giá nào cũng gọi là 'giá tham khảo' và nhắc nhân viên kiểm tra, xác nhận lại.\n" +
		"- Mỗi body là 1-3 câu ngắn, tự nhiên, sẵn sàng gửi khách; xưng 'em', gọi khách là 'anh/chị'.\n" +
		"- Không dùng Markdown, không chèn ký hiệu **, không bịa emoji; có thể dùng gạch đầu dòng '- ' khi cần.\n" +
		"- Title ngắn, rõ mục đích, tối đa 60 ký tự.\n" +
		"- Không lặp lại cùng một title hoặc cùng một nội dung.\n\n" +
		"Return ONLY a JSON array, no markdown fences, no explanation. " +
		`Schema: [{"title": string, "body": string}]` + "\n" +
		"\nBot/team: " + botName + "\nTraining data:\n" + source
	output, provider, err := b.optimizeText(ctx, prompt, clampInt(4096, 8000, want*320),
		map[string]any{"effort": "low"})
	if err != nil {
		return nil, err
	}
	drafts, err := parseScenariosDraft(output, want)
	if err != nil {
		return nil, err
	}
	return map[string]any{"scenarios": drafts, "provider": provider, "count": len(drafts)}, nil
}

// BookingMessage drafts one booking reminder template.
func (b *Brain) BookingMessage(ctx context.Context, instruction, botName, trainingText, contactName, date, timeText string) (string, string, error) {
	request := strings.TrimSpace(instruction)
	if request == "" {
		request = "Nhắc khách về lịch hẹn đã đặt, xác nhận lại thời gian và hỏi khách có cần hỗ trợ gì."
	}
	source := strings.TrimSpace(trainingText)
	if len([]rune(source)) > 6000 {
		source = string([]rune(source)[:6000]) + "\n[...rút gọn...]"
	}
	prompt := "Bạn là trợ lý chăm sóc khách của một đội tư vấn du lịch. " +
		"Hãy soạn đúng MỘT tin nhắn tiếng Việt để nhắc khách về lịch hẹn đã đặt.\n\n" +
		"Khách: " + defaultText(contactName, "anh/chị") + "\n" +
		"Ngày hẹn: " + defaultText(date, "(ngày đã đặt)") + "\n" +
		"Giờ hẹn: " + defaultText(timeText, "(giờ đã đặt)") + "\n" +
		"Bot/đội: " + defaultText(botName, "đội tư vấn") + "\n" +
		"Yêu cầu của nhân viên: " + request + "\n\n" +
		"Quy tắc:\n" +
		"- Xưng 'em', gọi khách là 'anh/chị'; giọng tự nhiên, ngắn gọn 1-3 câu.\n" +
		"- Dùng đúng các placeholder {ten}, {ngay}, {gio} để hệ thống thay cho từng khách. " +
		"Không đổi tên placeholder, không thêm placeholder khác.\n" +
		"- Không bịa tour, giá, ưu đãi, tình trạng phòng/xe hay thông tin không có trong dữ liệu.\n" +
		"- Không dùng Markdown, không chèn **, không thêm lời giải thích.\n" +
		"- Chỉ trả về nội dung tin nhắn, không đặt trong dấu ngoặc kép.\n"
	if source != "" {
		prompt += "\nDữ liệu tham khảo của bot:\n" + source + "\n"
	}
	output, provider, err := b.optimizeText(ctx, prompt, 800, map[string]any{"effort": "low"})
	if err != nil {
		return "", "", err
	}
	out := strings.TrimSpace(output)
	if strings.HasPrefix(out, "```") {
		out = stripFence(out)
	}
	out = strings.Trim(out, "\"'")
	out = strings.TrimSpace(out)
	if out == "" {
		return "", "", fmt.Errorf("API soạn tin đặt lịch trả về nội dung rỗng")
	}
	return out, provider, nil
}

// --- parsers --------------------------------------------------------------

func parseAIJSON(output string) (any, error) {
	raw := strings.TrimSpace(output)
	if strings.HasPrefix(raw, "```") {
		raw = stripFence(raw)
	}
	var data any
	if err := json.Unmarshal([]byte(raw), &data); err == nil {
		return data, nil
	}
	if start := strings.Index(raw, "{"); start >= 0 {
		if end := strings.LastIndex(raw, "}"); end > start {
			if json.Unmarshal([]byte(raw[start:end+1]), &data) == nil {
				return data, nil
			}
		}
	}
	if start := strings.Index(raw, "["); start >= 0 {
		if end := strings.LastIndex(raw, "]"); end > start {
			if json.Unmarshal([]byte(raw[start:end+1]), &data) == nil {
				return data, nil
			}
		}
	}
	return nil, fmt.Errorf("AI khong tra ve JSON hop le")
}

func stripFence(text string) string {
	out := strings.TrimSpace(text)
	out = strings.Trim(out, "`")
	out = strings.TrimSpace(out)
	if len(out) >= 4 && strings.EqualFold(out[:4], "json") {
		out = out[4:]
	}
	out = strings.TrimSpace(out)
	// A trailing fence may survive the first Trim.
	if strings.HasSuffix(out, "```") {
		out = strings.TrimSuffix(out, "```")
	}
	return strings.TrimSpace(out)
}

func parseProductDraft(output string) (map[string]any, error) {
	data, err := parseAIJSON(output)
	if err != nil {
		return nil, err
	}
	obj, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("AI khong tra ve JSON hop le")
	}
	kind := strings.ToLower(strings.TrimSpace(asString(obj["kind"])))
	if !validKind(kind) {
		kind = "tour"
	}
	prices := []any{}
	if list, ok := obj["prices"].([]any); ok {
		for _, item := range list {
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			price, ok := parsePriceNumber(row["price"])
			if !ok {
				continue
			}
			currency := strings.ToUpper(strings.TrimSpace(asString(row["currency"])))
			if currency != "VND" {
				currency = "USD"
			}
			prices = append(prices, map[string]any{
				"label": asString(row["label"]), "price": price,
				"unit": asString(row["unit"]), "currency": currency,
			})
		}
	}
	return map[string]any{
		"name": asString(obj["name"]), "code": asString(obj["code"]), "kind": kind,
		"description": asString(obj["description"]), "prices": prices,
	}, nil
}

func parseProductsDraft(output string) (map[string]any, error) {
	data, err := parseAIJSON(output)
	if err != nil {
		return nil, err
	}
	var items []any
	switch typed := data.(type) {
	case map[string]any:
		items, _ = typed["products"].([]any)
	case []any:
		items = typed
	}
	if items == nil {
		return nil, fmt.Errorf("AI khong tra ve JSON hop le")
	}
	products := []any{}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(asString(row["name"]))
		if name == "" {
			continue
		}
		code := strings.TrimSpace(asString(row["code"]))
		kind := strings.ToLower(strings.TrimSpace(asString(row["kind"])))
		if !validKind(kind) {
			kind = classifyServiceKind(code)
		}
		prices := []any{}
		if list, ok := row["prices"].([]any); ok {
			for _, entry := range list {
				priceRow, ok := entry.(map[string]any)
				if !ok {
					continue
				}
				price, ok := parsePriceNumber(priceRow["price"])
				if !ok {
					continue
				}
				currency := strings.ToUpper(strings.TrimSpace(asString(priceRow["currency"])))
				if currency == "" {
					currency = "USD"
				}
				prices = append(prices, map[string]any{
					"label": asString(priceRow["label"]), "price": price,
					"unit": asString(priceRow["unit"]), "currency": currency,
				})
			}
		}
		products = append(products, map[string]any{
			"name": truncateRunes(name, 120), "code": code, "kind": kind,
			"description": asString(row["description"]), "prices": prices,
		})
	}
	return map[string]any{"products": products}, nil
}

func parseScenariosDraft(output string, count int) ([]any, error) {
	data, err := parseAIJSON(output)
	if err != nil {
		return nil, err
	}
	var items []any
	switch typed := data.(type) {
	case map[string]any:
		for _, key := range []string{"scenarios", "items", "quick_replies"} {
			if list, ok := typed[key].([]any); ok {
				items = list
				break
			}
		}
	case []any:
		items = typed
	}
	if items == nil {
		return nil, fmt.Errorf("AI khong tra ve danh sach kich ban")
	}
	if count < 1 {
		count = 20
	}
	drafts := []any{}
	seen := map[string]bool{}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		body := strings.TrimSpace(asString(row["body"]))
		if body == "" {
			continue
		}
		title := strings.Join(strings.Fields(asString(row["title"])), " ")
		if len([]rune(title)) > 90 {
			title = string([]rune(title)[:90])
		}
		if title == "" {
			title = truncateRunes(body, 60)
		}
		key := strings.ToLower(title)
		if seen[key] {
			continue
		}
		seen[key] = true
		drafts = append(drafts, map[string]any{"title": title, "body": truncateRunes(body, 1800)})
		if len(drafts) >= count {
			break
		}
	}
	if len(drafts) < count {
		return nil, fmt.Errorf("AI chi tao duoc %d/%d kich ban hop le", len(drafts), count)
	}
	return drafts, nil
}

var (
	productPricesHeading = regexp.MustCompile(`(?i)^##\s+PRODUCT PRICES:\s*(.+?)\s*$`)
	codeCleaner          = regexp.MustCompile(`[^0-9.\-]`)
)

// parsePriceTables deterministically parses "## PRODUCT PRICES" markdown tables.
func parsePriceTables(source string) map[string]any {
	products := map[string]map[string]any{}
	order := []string{}
	section := ""
	inTable := false
	for _, rawLine := range strings.Split(source, "\n") {
		line := strings.TrimSpace(rawLine)
		if heading := productPricesHeading.FindStringSubmatch(line); heading != nil {
			section = strings.TrimSpace(heading[1])
			inTable = false
			continue
		}
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		cells := []string{}
		for _, cell := range strings.Split(strings.Trim(line, "|"), "|") {
			cells = append(cells, strings.TrimSpace(cell))
		}
		if len(cells) == 0 {
			continue
		}
		allRule := true
		for _, cell := range cells {
			for _, char := range cell {
				if char != '-' && char != ':' {
					allRule = false
					break
				}
			}
			if !allRule {
				break
			}
		}
		if allRule {
			continue
		}
		header := make([]string, len(cells))
		for index, cell := range cells {
			header[index] = strings.ToLower(cell)
		}
		isHeader := false
		for _, cell := range header {
			if cell == "product_code" {
				isHeader = true
				break
			}
		}
		if isHeader {
			inTable = len(header) >= 4 && header[0] == "product_code" && header[1] == "product_name" &&
				header[2] == "price_usd" && header[3] == "unit"
			continue
		}
		if !inTable || len(cells) != 4 {
			continue
		}
		code, name, priceRaw, unit := cells[0], cells[1], cells[2], cells[3]
		if code == "" || name == "" {
			continue
		}
		price, err := strconv.ParseFloat(codeCleaner.ReplaceAllString(priceRaw, ""), 64)
		if err != nil {
			continue
		}
		entry, exists := products[code]
		if !exists {
			entry = map[string]any{
				"name": truncateRunes(name, 120), "code": code,
				"kind": classifyServiceKind(code), "description": "", "prices": []any{},
			}
			products[code] = entry
			order = append(order, code)
		}
		entry["prices"] = append(entry["prices"].([]any), map[string]any{
			"label": sectionLabel(section), "price": price, "unit": unit, "currency": "USD",
		})
	}
	result := []any{}
	for _, code := range order {
		entry := products[code]
		rows := entry["prices"].([]any)
		seen := map[string]bool{}
		unique := []any{}
		for _, row := range rows {
			obj, ok := row.(map[string]any)
			if !ok {
				continue
			}
			signature := fmt.Sprintf("%v|%v", obj["price"], obj["unit"])
			if seen[signature] {
				continue
			}
			seen[signature] = true
			unique = append(unique, row)
		}
		if len(unique) == 1 {
			unique[0].(map[string]any)["label"] = ""
		}
		entry["prices"] = unique
		result = append(result, entry)
	}
	return map[string]any{"products": result}
}

func classifyServiceKind(code string) string {
	value := strings.ToLower(strings.TrimSpace(code))
	if strings.HasPrefix(value, "car_") || value == "car" || value == "jeep" {
		return "vehicle"
	}
	if strings.HasPrefix(value, "room") {
		return "room"
	}
	switch value {
	case "dorm", "room_2_star", "room_3_star", "bungalow", "scenic_view_room":
		return "room"
	}
	return "service"
}

func sectionLabel(section string) string {
	key := strings.ToLower(strings.TrimSpace(section))
	if strings.Contains(key, "easy rider") || strings.Contains(key, "moto") {
		return "Easy Rider"
	}
	if strings.Contains(key, "car") {
		return "Car"
	}
	return strings.TrimSpace(section)
}

func parsePriceNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		cleaned := strings.ReplaceAll(strings.ReplaceAll(typed, ",", ""), " ", "")
		parsed, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

func validKind(kind string) bool {
	switch kind {
	case "tour", "service", "room", "vehicle":
		return true
	}
	return false
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func clampInt(low, high, value int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
