package ai

// Deterministic customer quote calculator.
//
// The old Python bot never let the model do arithmetic: it exposed strict
// tools (calculate_tour_total / quote_services) and answered every total from
// server-side maths. This file keeps the same contract for the multi-tenant
// app, where each bot owns its own product/service catalogue.
//
// The model picks a catalogue entry, a price tier, a quantity and a number of
// units. The server validates everything against the stored price table and
// returns the exact line items, totals and a formatted quote the model must
// copy. Mixed currencies are totalled per currency instead of being silently
// converted, so a quote can never invent an exchange rate.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

type quotePrice struct {
	Label    string
	Price    float64
	Unit     string
	Currency string
}

type quoteProduct struct {
	ID       string
	Key      string
	Name     string
	Kind     string
	Prices   []quotePrice
	AddonIDs []string
}

type quoteResponseCall struct {
	Name      string
	CallID    string
	Arguments string
}

// buildQuoteCatalog flattens products into a single priced catalogue. Entries
// without a numeric price are ignored: they cannot be quoted deterministically
// and must not reach the calculator.
func buildQuoteCatalog(groups ...[]store.Row) []quoteProduct {
	out := make([]quoteProduct, 0)
	seen := map[string]int{}
	for _, rows := range groups {
		for _, row := range rows {
			name := strings.TrimSpace(jsonx.AsString(row["name"]))
			if name == "" {
				continue
			}
			prices := parseQuotePrices(row)
			if len(prices) == 0 {
				continue
			}
			kind := strings.TrimSpace(jsonx.AsString(row["kind"]))
			if kind == "" {
				kind = "tour"
			}
			addonIDs := parseAddonIDs(row["addons"])
			productID := strings.TrimSpace(jsonx.AsString(row["id"]))
			key := name
			if count := seen[name]; count > 0 {
				// Duplicate names are legal. Disambiguate with a stable
				// suffix so the enum values stay unique across turns.
				label := quoteKindLabel(kind)
				key = fmt.Sprintf("%s (%s)", name, label)
				for seen[key] > 0 {
					seen[name]++
					key = fmt.Sprintf("%s (%s %d)", name, label, seen[name])
				}
			}
			seen[name]++
			seen[key]++
			out = append(out, quoteProduct{ID: productID, Key: key, Name: name, Kind: kind, Prices: prices, AddonIDs: addonIDs})
		}
	}
	return out
}

func parseQuotePrices(row store.Row) []quotePrice {
	raw, ok := row["prices"].([]any)
	if !ok {
		return nil
	}
	out := make([]quotePrice, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		amount, ok := quoteNumber(entry["price"])
		if !ok || amount <= 0 {
			continue
		}
		currency := strings.ToUpper(strings.TrimSpace(jsonx.AsString(entry["currency"])))
		if currency == "" {
			currency = "USD"
		}
		out = append(out, quotePrice{
			Label:    strings.TrimSpace(jsonx.AsString(entry["label"])),
			Price:    amount,
			Unit:     strings.TrimSpace(jsonx.AsString(entry["unit"])),
			Currency: currency,
		})
	}
	return out
}

func parseAddonIDs(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if id := strings.TrimSpace(jsonx.AsString(item)); id != "" {
				out = append(out, id)
			}
		}
		return out
	case string:
		var raw []any
		if err := json.Unmarshal([]byte(typed), &raw); err != nil {
			return nil
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if id := strings.TrimSpace(jsonx.AsString(item)); id != "" {
				out = append(out, id)
			}
		}
		return out
	default:
		return nil
	}
}

func quoteNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		text = strings.ReplaceAll(text, " ", "")
		text = strings.ReplaceAll(text, "_", "")
		if strings.Contains(text, ",") && strings.Contains(text, ".") {
			text = strings.ReplaceAll(text, ".", "")
			text = strings.ReplaceAll(text, ",", ".")
		} else {
			text = strings.ReplaceAll(text, ",", ".")
		}
		parsed, err := strconv.ParseFloat(text, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func quoteKindLabel(kind string) string {
	switch kind {
	case "tour":
		return "tour"
	case "service":
		return "dịch vụ"
	case "room":
		return "phòng"
	case "vehicle":
		return "xe"
	default:
		return kind
	}
}

// quoteToolDefinition mirrors the old bot: strict schema, catalogue names as
// enums, quantity/units required. The calculator refuses to guess.
func quoteToolDefinition(catalog []quoteProduct) map[string]any {
	keys := make([]any, 0, len(catalog))
	for _, product := range catalog {
		keys = append(keys, product.Key)
	}
	return map[string]any{
		"type": "function",
		"name": "calculate_quote",
		"description": "Tính báo giá CHÍNH XÁC bằng máy chủ. BẮT BUỘC dùng cho mọi câu " +
			"hỏi giá, đơn giá, chi phí hoặc tổng tiền; không tự cộng/nhân/nhẩm. " +
			"product: đúng tên trong enum. price_label: đúng nhãn mức giá của sản phẩm đó " +
			"(bỏ trống nếu sản phẩm chỉ có một mức). quantity: số khách/xe/phòng. " +
			"units: số ngày/đêm/lượt; dùng 1 nếu giá đã là trọn gói. " +
			"Sản phẩm đi kèm (addon) của sản phẩm đã chọn được máy chủ cộng tự động; " +
			"không chọn chúng thành dòng riêng. " +
			"Chỉ gọi khi đã đủ dữ liệu; thiếu thì hỏi lại khách trước.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"items": map[string]any{
					"type":     "array",
					"minItems": 1,
					"maxItems": 20,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"product": map[string]any{
								"type": "string",
								"enum": keys,
							},
							"price_label": map[string]any{
								"type":        "string",
								"description": "Đúng nhãn mức giá trong bảng giá của sản phẩm; để trống nếu chỉ có một mức.",
							},
							"quantity": map[string]any{
								"type":        "integer",
								"minimum":     1,
								"maximum":     200,
								"description": "Số khách, xe hoặc phòng.",
							},
							"units": map[string]any{
								"type":        "integer",
								"minimum":     1,
								"maximum":     365,
								"description": "Số ngày/đêm/lượt. Giá trọn gói thì dùng 1.",
							},
						},
						"required":             []any{"product", "price_label", "quantity", "units"},
						"additionalProperties": false,
					},
				},
			},
			"required":             []any{"items"},
			"additionalProperties": false,
		},
		"strict": true,
	}
}

func findQuoteProduct(catalog []quoteProduct, key string) (quoteProduct, error) {
	needle := strings.ToLower(strings.TrimSpace(key))
	if needle != "" {
		for _, product := range catalog {
			if strings.ToLower(product.Key) == needle {
				return product, nil
			}
		}
		// Lenient fallback for providers that trim/alter enum values.
		matches := make([]quoteProduct, 0, 1)
		for _, product := range catalog {
			if strings.Contains(strings.ToLower(product.Key), needle) ||
				strings.Contains(strings.ToLower(product.Name), needle) {
				matches = append(matches, product)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			names := make([]string, 0, len(matches))
			for _, product := range matches {
				names = append(names, product.Key)
			}
			return quoteProduct{}, fmt.Errorf("tên sản phẩm %q không rõ, chọn một trong: %s",
				key, strings.Join(names, ", "))
		}
	}
	names := make([]string, 0, len(catalog))
	for _, product := range catalog {
		names = append(names, product.Key)
	}
	return quoteProduct{}, fmt.Errorf("không có sản phẩm %q trong bảng giá; chỉ dùng: %s",
		key, strings.Join(names, ", "))
}

// rejectAddonStandaloneLine prevents a quote from charging an add-on twice:
// once through its parent (the server adds it automatically) and once as its
// own line item.
func rejectAddonStandaloneLine(catalog []quoteProduct, rawItems []any, current quoteProduct) error {
	if current.ID == "" {
		return nil
	}
	for _, rawItem := range rawItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		other, err := findQuoteProduct(catalog, jsonx.AsString(item["product"]))
		if err != nil || other.ID == current.ID {
			continue
		}
		for _, addonID := range other.AddonIDs {
			if addonID == current.ID {
				return fmt.Errorf("sản phẩm %q là addon của %q nên đã được cộng vào dòng sản phẩm cha; bỏ dòng riêng", current.Name, other.Name)
			}
		}
	}
	return nil
}

func pickQuotePrice(product quoteProduct, label string) (quotePrice, error) {
	needle := strings.ToLower(strings.TrimSpace(label))
	if needle == "" {
		if len(product.Prices) == 1 {
			return product.Prices[0], nil
		}
		return quotePrice{}, fmt.Errorf("sản phẩm %q có %d mức giá, phải chọn price_label: %s",
			product.Name, len(product.Prices), quotePriceLabels(product))
	}
	if index, err := strconv.Atoi(needle); err == nil && index >= 1 && index <= len(product.Prices) {
		return product.Prices[index-1], nil
	}
	for _, price := range product.Prices {
		if strings.ToLower(strings.TrimSpace(price.Label)) == needle {
			return price, nil
		}
	}
	matches := make([]quotePrice, 0, 1)
	for _, price := range product.Prices {
		if strings.Contains(strings.ToLower(strings.TrimSpace(price.Label)), needle) {
			matches = append(matches, price)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return quotePrice{}, fmt.Errorf("mức giá %q không có cho %q; chọn một trong: %s",
		label, product.Name, quotePriceLabels(product))
}

func quotePriceLabels(product quoteProduct) string {
	labels := make([]string, 0, len(product.Prices))
	for _, price := range product.Prices {
		label := strings.TrimSpace(price.Label)
		if label == "" {
			label = "(không nhãn)"
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

func quoteInt(value any, field string, min, max int) (int, error) {
	number, ok := quoteNumber(value)
	if !ok || math.Trunc(number) != number {
		return 0, fmt.Errorf("%s phải là số nguyên", field)
	}
	parsed := int(number)
	if parsed < min || parsed > max {
		return 0, fmt.Errorf("%s phải trong khoảng %d-%d", field, min, max)
	}
	return parsed, nil
}

// calculateQuote is the whole pricing engine: catalogue lookup, tier choice,
// exact multiplication and totals. It never reads the conversation or lets the
// model supply a price.
func calculateQuote(catalog []quoteProduct, arguments map[string]any) (map[string]any, error) {
	rawItems, ok := arguments["items"].([]any)
	if !ok || len(rawItems) == 0 {
		return nil, fmt.Errorf("items phải là danh sách có ít nhất 1 dòng")
	}
	if len(rawItems) > 20 {
		return nil, fmt.Errorf("tối đa 20 dòng báo giá")
	}
	// Build a map of product ID to quoteProduct for quick addon lookup.
	byID := make(map[string]quoteProduct, len(catalog))
	for _, p := range catalog {
		if p.ID != "" {
			byID[p.ID] = p
		}
	}
	lines := make([]any, 0, len(rawItems))
	totals := map[string]float64{}
	for index, rawItem := range rawItems {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("dòng %d không hợp lệ", index+1)
		}
		product, err := findQuoteProduct(catalog, jsonx.AsString(item["product"]))
		if err != nil {
			return nil, fmt.Errorf("dòng %d: %w", index+1, err)
		}
		if err := rejectAddonStandaloneLine(catalog, rawItems, product); err != nil {
			return nil, fmt.Errorf("dòng %d: %w", index+1, err)
		}
		price, err := pickQuotePrice(product, jsonx.AsString(item["price_label"]))
		if err != nil {
			return nil, fmt.Errorf("dòng %d: %w", index+1, err)
		}
		quantity, err := quoteInt(item["quantity"], "quantity", 1, 200)
		if err != nil {
			return nil, fmt.Errorf("dòng %d: %w", index+1, err)
		}
		units, err := quoteInt(item["units"], "units", 1, 365)
		if err != nil {
			return nil, fmt.Errorf("dòng %d: %w", index+1, err)
		}
		subtotal := price.Price * float64(quantity) * float64(units)
		// Add addon prices to the subtotal.
		addonDetails := make([]map[string]any, 0)
		for _, addonID := range product.AddonIDs {
			addon, ok := byID[addonID]
			if !ok || len(addon.Prices) == 0 {
				continue
			}
			// Use the first price of the addon.
			addonPrice := addon.Prices[0]
			if !strings.EqualFold(addonPrice.Currency, price.Currency) {
				return nil, fmt.Errorf("dòng %d: addon %s dùng %s nhưng sản phẩm cha dùng %s; cần cùng loại tiền",
					index+1, addon.Name, addonPrice.Currency, price.Currency)
			}
			addonSubtotal := addonPrice.Price * float64(quantity) * float64(units)
			subtotal += addonSubtotal
			addonDetails = append(addonDetails, map[string]any{
				"name":     addon.Name,
				"price":    addonPrice.Price,
				"currency": addonPrice.Currency,
				"subtotal": addonSubtotal,
			})
		}
		subtotal = roundQuoteAmount(subtotal, price.Currency)
		totals[price.Currency] += subtotal
		line := map[string]any{
			"product":     product.Name,
			"kind":        product.Kind,
			"price_label": price.Label,
			"unit_price":  price.Price,
			"unit":        price.Unit,
			"quantity":    quantity,
			"units":       units,
			"currency":    price.Currency,
			"subtotal":    subtotal,
			"calculation": fmt.Sprintf("%s × %d × %d",
				formatQuoteMoney(price.Price, price.Currency), quantity, units),
		}
		if len(addonDetails) > 0 {
			line["addons"] = addonDetails
		}
		lines = append(lines, line)
	}

	currencies := make([]string, 0, len(totals))
	for currency := range totals {
		currencies = append(currencies, currency)
	}
	sort.SliceStable(currencies, func(i, j int) bool {
		order := map[string]int{"VND": 0, "USD": 1}
		left, leftOK := order[currencies[i]]
		right, rightOK := order[currencies[j]]
		if leftOK != rightOK {
			return leftOK
		}
		if left != right {
			return left < right
		}
		return currencies[i] < currencies[j]
	})
	totalRows := make([]any, 0, len(currencies))
	var formatted strings.Builder
	formatted.WriteString("BÁO GIÁ ĐÃ TÍNH (máy chủ):\n")
	for _, line := range lines {
		row := line.(map[string]any)
		formatted.WriteString("- ")
		formatted.WriteString(jsonx.AsString(row["product"]))
		if label := jsonx.AsString(row["price_label"]); label != "" {
			formatted.WriteString(" (" + label + ")")
		}
		formatted.WriteString(": ")
		formatted.WriteString(jsonx.AsString(row["calculation"]))
		// Include addon breakdown if present.
		if addons, ok := row["addons"].([]map[string]any); ok && len(addons) > 0 {
			formatted.WriteString(" (gồm addon:")
			for i, addon := range addons {
				if i > 0 {
					formatted.WriteString(",")
				}
				formatted.WriteString(" ")
				formatted.WriteString(jsonx.AsString(addon["name"]))
				formatted.WriteString(" ")
				formatted.WriteString(formatQuoteMoney(addon["subtotal"], jsonx.AsString(addon["currency"])))
			}
			formatted.WriteString(")")
		}
		formatted.WriteString(" = ")
		formatted.WriteString(formatQuoteMoney(row["subtotal"].(float64), jsonx.AsString(row["currency"])))
		formatted.WriteString("\n")
	}
	for _, currency := range currencies {
		amount := roundQuoteAmount(totals[currency], currency)
		totalRows = append(totalRows, map[string]any{
			"currency": currency,
			"amount":   amount,
			"text":     formatQuoteMoney(amount, currency),
		})
		if len(currencies) == 1 {
			formatted.WriteString("TỔNG: " + formatQuoteMoney(amount, currency) + "\n")
		} else {
			formatted.WriteString("TỔNG (" + currency + "): " + formatQuoteMoney(amount, currency) + "\n")
		}
	}
	formatted.WriteString("Quy tắc: đơn giá × quantity × units; báo đúng từng dòng và tổng trên.")
	return map[string]any{
		"ok":        true,
		"lines":     lines,
		"totals":    totalRows,
		"formatted": strings.TrimSpace(formatted.String()),
		"rule":      "subtotal = unit_price × quantity × units; totals are per currency",
	}, nil
}

func roundQuoteAmount(amount float64, currency string) float64 {
	if strings.EqualFold(currency, "VND") {
		return math.Round(amount)
	}
	return math.Round(amount*100) / 100
}

func formatQuoteMoney(value any, currency string) string {
	amount, ok := quoteNumber(value)
	if !ok {
		return fmt.Sprintf("%v %s", value, currency)
	}
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "VND":
		return formatThousands(math.Round(amount)) + "đ"
	case "USD":
		if math.Abs(amount-math.Round(amount)) < 0.005 {
			return "$" + formatThousands(math.Round(amount))
		}
		return "$" + strconv.FormatFloat(math.Round(amount*100)/100, 'f', 2, 64)
	default:
		if strings.EqualFold(currency, "") {
			return formatThousands(math.Round(amount))
		}
		return fmt.Sprintf("%s %s", formatThousands(math.Round(amount)), currency)
	}
}

func quoteDirective() string {
	return "# BÁO GIÁ BẮT BUỘC\n" +
		"- Khách hỏi giá, đơn giá, chi phí, tổng tiền hoặc yêu cầu báo giá: BẮT BUỘC gọi tool " +
		"calculate_quote trước khi trả lời. Không tự cộng, nhân hoặc nhẩm.\n" +
		"- Chỉ gọi tool khi đã đủ sản phẩm/dịch vụ, mức giá, số lượng (khách/xe/phòng) và số " +
		"ngày/đêm/lượt. Thiếu dữ liệu thì hỏi lại một câu, không đoán.\n" +
		"- quantity = số khách/xe/phòng; units = số ngày/đêm/lượt; giá trọn gói thì units = 1.\n" +
		"- Sản phẩm có nhiều mức giá mà khách chưa chọn thì hỏi lại mức giá, không tự chọn.\n" +
		"- Giá sản phẩm đi kèm (addon) đã được máy chủ cộng sẵn vào dòng sản phẩm cha; không báo addon thành dòng riêng và không cộng lại.\n" +
		"- Báo từng dòng kèm đơn giá × số lượng × số đơn vị và tổng đúng như tool trả về. " +
		"Không đổi loại tiền, không tự quy đổi ngoài bảng.\n" +
		"- Chỉ nói \"giá tham khảo, em sẽ kiểm tra và xác nhận lại với anh/chị\" một lần ở lần báo giá đầu tiên; " +
		"không lặp lại ở các lượt sau.\n" +
		"- Không bịa giá, không tự giảm giá, không báo giá ngoài bảng."
}

func marshalQuoteResult(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return `{"error":"không tạo được kết quả báo giá"}`
	}
	return string(raw)
}

func quoteErrorOutput(message string) string {
	return marshalQuoteResult(map[string]any{"error": message})
}

func responseFunctionCalls(output []map[string]any) []quoteResponseCall {
	calls := make([]quoteResponseCall, 0, 1)
	for _, item := range output {
		if item == nil || asString(item["type"]) != "function_call" {
			continue
		}
		calls = append(calls, quoteResponseCall{
			Name:      asString(item["name"]),
			CallID:    asString(item["call_id"]),
			Arguments: asString(item["arguments"]),
		})
	}
	return calls
}

func runQuoteTool(call quoteResponseCall, catalog []quoteProduct) string {
	if call.Name != "calculate_quote" {
		return quoteErrorOutput("tool không được hỗ trợ: " + call.Name)
	}
	arguments := map[string]any{}
	if strings.TrimSpace(call.Arguments) != "" {
		if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
			return quoteErrorOutput("tham số tool không hợp lệ: " + err.Error())
		}
	}
	result, err := calculateQuote(catalog, arguments)
	if err != nil {
		return quoteErrorOutput(err.Error())
	}
	return marshalQuoteResult(result)
}

func promptInputItems(input any) []any {
	switch typed := input.(type) {
	case nil:
		return nil
	case []any:
		return typed
	case map[string]any:
		return []any{typed}
	case string:
		return []any{map[string]any{"role": "user", "content": typed}}
	default:
		return []any{typed}
	}
}

// quoteCatalogForBot loads the same catalogue buildSystemPrompt renders, so the
// tool and the prompt can never disagree about names or prices.
func (b *Brain) quoteCatalogForBot(botID string) []quoteProduct {
	if b.DB == nil || strings.TrimSpace(botID) == "" {
		return nil
	}
	products, _ := b.DB.ListBotProducts(botID)
	return buildQuoteCatalog(products)
}

// callProviderWithQuote runs the old bot's tool loop: the model may request
// calculate_quote up to three times, each result is computed server-side, and
// the final answer is the text returned after the last tool output.
func (b *Brain) callProviderWithQuote(ctx context.Context, input any, catalog []quoteProduct) (string, string, int, error) {
	if b.Source == nil || b.Gateway == nil {
		return "", "", 0, fmt.Errorf("AI gateway chưa được cấu hình")
	}
	providers, revision, err := b.Source.EnabledProviders()
	if err != nil {
		return "", "", 0, err
	}
	started := time.Now()
	items := promptInputItems(input)
	tools := []map[string]any{quoteToolDefinition(catalog)}
	storeFalse := false
	var result *ResponsesResult
	for round := 0; round < 4; round++ {
		result, err = b.Gateway.CreateResponse(ctx, providers, ResponsesRequest{
			Input:           items,
			Tools:           tools,
			ToolChoice:      "auto",
			MaxOutputTokens: 400,
			Store:           &storeFalse,
		}, revision)
		if err != nil {
			return "", "", 0, err
		}
		calls := responseFunctionCalls(result.Output)
		if len(calls) == 0 {
			break
		}
		items = append(items, quoteOutputItems(result.Output)...)
		for _, call := range calls {
			items = append(items, map[string]any{
				"type":    "function_call_output",
				"call_id": call.CallID,
				"output":  runQuoteTool(call, catalog),
			})
		}
	}
	if result == nil {
		return "", "", 0, fmt.Errorf("AI không trả về kết quả báo giá")
	}
	latency := int(time.Since(started).Milliseconds())
	if len(responseFunctionCalls(result.Output)) > 0 && strings.TrimSpace(result.OutputText) == "" {
		return "", "", 0, fmt.Errorf("AI chưa hoàn tất báo giá, vui lòng thử lại")
	}
	return result.OutputText, result.ProviderName, latency, nil
}

func quoteOutputItems(output []map[string]any) []any {
	items := make([]any, 0, len(output))
	for _, item := range output {
		items = append(items, item)
	}
	return items
}
