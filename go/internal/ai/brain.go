// Package ai: in-process "brain" that replaces the Python AI service. This file
// ports detect_language (Part 2) and the core reply path (Part 4) from
// brain/ai_worker.py. Feature post-processing (multi_send/typing delay/vision)
// is layered on in later parts; the prompt build, provider call and reply
// envelope are complete here.
package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/countries"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// historyContextLimit is how many recent messages the model sees. Enough to
// judge whether a reply should be one bubble or several, while staying bounded
// so the prompt cannot grow without limit.
const historyContextLimit = 30

// ProviderSource yields the enabled providers (priority order) and the config
// revision used to key the circuit breaker. providers.Service implements it.
type ProviderSource interface {
	EnabledProviders() ([]Provider, string, error)
}

// Brain runs the AI decisions in-process. It owns no queue and no sender: the
// Go aiworker keeps every database write, billing and the outbound send.
type Brain struct {
	DB       *store.DB
	Gateway  *Gateway
	Source   ProviderSource
	Features *features.Registry
	Root     string
}

// DetectLanguage returns the language the bot should answer in (Part 2).
// It is the Go port of AIWorker.detect_language.
func (b *Brain) DetectLanguage(ctx context.Context, bot store.Row, name string, texts []string) (string, error) {
	return b.detectLanguage(ctx, bot, name, "", "", texts)
}

func (b *Brain) detectLanguage(ctx context.Context, bot store.Row, name, countryName, countryLanguage string, texts []string) (string, error) {
	joined := ""
	for _, text := range texts {
		if strings.TrimSpace(text) != "" {
			if joined != "" {
				joined += "\n"
			}
			joined += text
		}
	}
	if joined == "" && strings.TrimSpace(name) == "" && strings.TrimSpace(countryName) == "" {
		return "", nil
	}
	prompt := "Bạn là bộ nhận diện ngôn ngữ. Cho tên khách, quốc gia của khách và các tin nhắn " +
		"của khách, hãy trả về DUY NHẤT tên ngôn ngữ nên dùng để trả lời khách (ví dụ: Vietnamese, " +
		"English, Hebrew, Chinese, Korean, Japanese, French, Spanish, Thai, Russian). " +
		"Nếu tên là tên người Việt (như Bùi Quốc An) nhưng khách viết tiếng Anh thì ưu tiên ngôn " +
		"ngữ của tin nhắn; nếu tin nhắn quá ngắn/mơ hồ (hello, hi, ok) thì ưu tiên ngôn ngữ chính " +
		"của quốc gia, sau đó mới đến ngôn ngữ suy ra từ tên. Nếu khách viết rõ một ngôn ngữ khác " +
		"với ngôn ngữ chính của quốc gia, theo ngôn ngữ khách đang viết. " +
		"Chỉ trả về tên ngôn ngữ, không giải thích.\n\n" +
		"Tên khách: " + defaultText(name, "(không rõ)") + "\n" +
		"Quốc gia khách: " + defaultText(countryName, "(không rõ)") + "\n" +
		"Ngôn ngữ chính của quốc gia: " + defaultText(countryLanguage, "(không rõ)") + "\n" +
		"Tin nhắn khách:\n" + joined
	text, provider, _, err := b.oneShot(ctx, prompt)
	if err != nil {
		return "", err
	}
	_ = provider
	first := strings.TrimSpace(strings.Split(text, "\n")[0])
	if first == "" {
		return "", nil
	}
	runes := []rune(first)
	if len(runes) > 40 {
		first = string(runes[:40])
	}
	return first, nil
}

// contactCountry reads the country saved in the shared CRM profile. It is a
// hint for the language plugins; an empty value keeps the previous behaviour.
func (b *Brain) contactCountry(bot, conversation store.Row) countries.Country {
	if b.DB == nil {
		return countries.Country{}
	}
	ownerID := jsonx.AsString(bot["owner_id"])
	if ownerID == "" {
		return countries.Country{}
	}
	profile, err := b.DB.GetContactProfile(ownerID, jsonx.AsString(conversation["platform"]),
		jsonx.AsString(conversation["contact_id"]))
	if err != nil || profile == nil {
		return countries.Country{}
	}
	code := strings.TrimSpace(jsonx.AsString(profile["country"]))
	if code == "" {
		return countries.Country{}
	}
	country, _ := countries.ByCode(code)
	return country
}

// DetectCountry asks the provider for the customer's country when the CRM
// profile has none. The caller writes the result back to the profile so the
// language plugins can reuse it without another AI call.
func (b *Brain) DetectCountry(ctx context.Context, bot store.Row, name string, texts []string) (string, error) {
	joined := ""
	for _, text := range texts {
		if strings.TrimSpace(text) != "" {
			if joined != "" {
				joined += "\n"
			}
			joined += text
		}
	}
	if joined == "" && strings.TrimSpace(name) == "" {
		return "", nil
	}
	prompt := "Bạn là bộ nhận diện quốc gia. Cho tên khách và tin nhắn, hãy trả về DUY NHẤT " +
		"mã quốc gia ISO 3166-1 alpha-2 (2 chữ cái) của quốc gia khách đang ở hoặc đến từ, " +
		"ví dụ: VN, US, FR, JP. Nếu không đủ thông tin, trả về UNKNOWN. Chỉ trả về mã, " +
		"không giải thích.\n\n" +
		"Tên khách: " + defaultText(name, "(không rõ)") + "\n" +
		"Tin nhắn khách:\n" + joined
	text, _, _, err := b.oneShot(ctx, prompt)
	if err != nil {
		return "", err
	}
	return countryCodeFromText(text), nil
}

var countryCodePattern = regexp.MustCompile(`\b[A-Z]{2}\b`)

var countryAliases = map[string]string{
	"UK": "GB", "USA": "US", "UAE": "AE", "ENGLAND": "GB", "BRITAIN": "GB",
}

func countryCodeFromText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	first := strings.TrimSpace(strings.Split(text, "\n")[0])
	upper := strings.ToUpper(first)
	if alias, ok := countryAliases[upper]; ok {
		return alias
	}
	if _, ok := countries.ByCode(upper); ok {
		return upper
	}
	for _, country := range countries.All() {
		if strings.EqualFold(first, country.Name) || strings.EqualFold(first, country.NameEN) ||
			strings.EqualFold(first, country.Code) {
			return country.Code
		}
	}
	lower := strings.ToLower(first)
	for _, country := range countries.All() {
		if len([]rune(country.Name)) >= 4 && strings.Contains(lower, strings.ToLower(country.Name)) {
			return country.Code
		}
		if len(country.NameEN) >= 4 && strings.Contains(lower, strings.ToLower(country.NameEN)) {
			return country.Code
		}
	}
	for _, token := range countryCodePattern.FindAllString(upper, -1) {
		if _, ok := countries.ByCode(token); ok {
			return token
		}
	}
	return ""
}

// GenerateReply builds the prompt, calls the provider and returns the reply
// envelope the Go aiworker persists (Part 4). It is the Go port of the decision
// half of AIWorker._process.
func (b *Brain) GenerateReply(ctx context.Context, botID, conversationID, messageID string) (*ReplyResult, error) {
	return b.generateReply(ctx, botID, conversationID, messageID, nil)
}

// GenerateReplyWithSecrets is GenerateReply with the server-side plugin secret
// values (for example web_search.api_key) attached for this call only.
func (b *Brain) GenerateReplyWithSecrets(ctx context.Context, botID, conversationID, messageID string,
	pluginSecrets map[string]string) (*ReplyResult, error) {
	return b.generateReply(ctx, botID, conversationID, messageID, pluginSecrets)
}

// multiSendJSONParts reads the model's own 1-3 message decision. When the
// model does not return a usable JSON plan, ok is false and the caller must
// send the text as a single message instead of splitting it by punctuation.
func (b *Brain) multiSendJSONParts(resolved map[string]features.Entry, text string) ([]string, bool) {
	_, maxMessages, enabled := features.MultiSendMode(resolved)
	if !enabled {
		return nil, false
	}
	parsed := features.ParseJSONMessages(text)
	if len(parsed) == 0 {
		return nil, false
	}
	noBold := false
	if entry, ok := resolved["no_bold"]; ok && entry.Enabled {
		noBold = true
	}
	for index, message := range parsed {
		message = strings.TrimSpace(message)
		if noBold {
			message = strings.TrimSpace(features.StripBold(message))
		}
		parsed[index] = features.StripRichMarkup(message)
	}
	parsed = features.MergeEmojiOnlyMessages(parsed)
	if len(parsed) == 0 {
		return nil, false
	}
	limit := maxMessages
	if limit <= 0 {
		limit = 3
	}
	return features.CapMessages(parsed, limit), true
}

// splitReplyFallback turns a plain-text reply into natural bubbles when
// multi_send is enabled but the model ignored the JSON format. It never lets a
// bare emoji become its own bubble and honours max_messages (so a bot set to
// "1 tin" stays at one bubble).
func splitReplyFallback(resolved map[string]features.Entry, text string) []string {
	text = strings.TrimSpace(features.StripRichMarkup(text))
	if text == "" {
		return nil
	}
	_, maxMessages, _ := features.MultiSendMode(resolved)
	limit := maxMessages
	if limit <= 0 {
		limit = 3
	}
	parts := features.MergeEmojiOnlyMessages(features.SplitReply(resolved, text))
	if len(parts) == 0 {
		return []string{text}
	}
	return features.CapMessages(parts, limit)
}

func (b *Brain) generateReply(ctx context.Context, botID, conversationID, messageID string,
	pluginSecrets map[string]string) (*ReplyResult, error) {
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, fmt.Errorf("Không tìm thấy bot này trong database.")
	}
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conversation == nil {
		return nil, fmt.Errorf("Không tìm thấy hội thoại này trong database.")
	}
	resolved := b.resolveFeatures(bot)
	// customer_addressing: fill the shared CRM name/avatar and infer gender
	// once before the prompt is built, so the first reply can use the name.
	b.ensureContactGender(ctx, bot, conversation, resolved)

	unanswered, _ := b.DB.ListUnansweredInbound(conversationID)
	history, _ := b.DB.ListMessages(conversationID, historyContextLimit, "")

	// Language ownership: the country in the CRM profile is the primary signal.
	// On the first turn (or while the language is unknown) we detect the country
	// from the message and write it back to the profile. The language question is
	// only a fallback when neither the country nor the message can be classified.
	country := b.contactCountry(bot, conversation)
	languageChoiceEntry, languageChoiceOn := resolved["language_choice"]
	languageChoiceOn = languageChoiceOn && languageChoiceEntry.Enabled
	_, useName, autoLanguageOn := features.AutoLanguageConfig(resolved)
	if b.DB != nil && country.Code == "" && (languageChoiceOn || autoLanguageOn) {
		name := jsonx.AsString(conversation["contact_name"])
		if code, detectErr := b.DetectCountry(ctx, bot, name, lastBodies(unanswered, 6)); detectErr == nil && code != "" {
			ownerID := jsonx.AsString(bot["owner_id"])
			if ownerID != "" {
				_ = b.DB.SetContactCountry(ownerID, jsonx.AsString(conversation["platform"]),
					jsonx.AsString(conversation["contact_id"]), code, jsonx.AsString(conversation["contact_name"]))
			}
			country, _ = countries.ByCode(code)
		}
	}
	language := ""
	askLanguageChoice := false
	firstAfterLanguageChoice := false
	if languageChoiceOn && b.DB != nil {
		stored, _ := b.DB.GetConversationLanguage(conversationID)
		switch stored {
		case features.LanguageChoicePending, "":
			if country.LanguageName != "" {
				language = country.LanguageName
				firstAfterLanguageChoice = true
				_ = b.DB.SetConversationLanguage(conversationID, language)
			} else {
				name := jsonx.AsString(conversation["contact_name"])
				if detected, detectErr := b.detectLanguage(ctx, bot, name, country.Name, country.LanguageName, lastBodies(unanswered, 6)); detectErr == nil && detected != "" {
					language = detected
					firstAfterLanguageChoice = true
					_ = b.DB.SetConversationLanguage(conversationID, detected)
				} else {
					if stored == "" {
						_ = b.DB.SetConversationLanguage(conversationID, features.LanguageChoicePending)
					}
					askLanguageChoice = true
				}
			}
		default:
			language = stored
		}
	} else if autoLanguageOn && b.DB != nil {
		language, _ = b.DB.GetConversationLanguage(conversationID)
		if language == "" {
			if country.LanguageName != "" {
				language = country.LanguageName
				_ = b.DB.SetConversationLanguage(conversationID, language)
			} else {
				name := ""
				if useName {
					name = jsonx.AsString(conversation["contact_name"])
				}
				if detected, detectErr := b.detectLanguage(ctx, bot, name, country.Name, country.LanguageName, lastBodies(unanswered, 6)); detectErr == nil && detected != "" {
					language = detected
					_ = b.DB.SetConversationLanguage(conversationID, detected)
				}
			}
		}
	}

	query := strings.Join(lastBodies(unanswered, 6), "\n")
	if strings.TrimSpace(query) == "" {
		query = latestInboundText(history)
	}
	systemPrompt := b.buildSystemPrompt(bot, resolved, query)
	if askLanguageChoice {
		systemPrompt = features.LanguageChoiceDirectiveFor(country.Name, country.LanguageName) + "\n\n" + systemPrompt
	}
	prompt := b.buildPrompt(bot, conversation, history, unanswered, systemPrompt, language, resolved)
	if quoted := b.quotedReplyContext(unanswered); quoted != "" {
		prompt = prompt + "\n\n" + quoted
	}

	// web_search: append fresh web results when the customer asks for lookup.
	if entry, ok := resolved["web_search"]; ok && entry.Enabled {
		mode := asString(entry.Config["mode"])
		if mode == "" {
			mode = "auto"
		}
		maxResults := configInt(entry.Config, "max_results", 3)
		provider := asString(entry.Config["provider"])
		if provider == "" {
			provider = "duckduckgo"
		}
		apiKey := ""
		if pluginSecrets != nil {
			apiKey = pluginSecrets["web_search.api_key"]
		}
		latestBody := ""
		if len(unanswered) > 0 {
			latestBody = jsonx.AsString(unanswered[len(unanswered)-1]["body"])
		}
		if features.NeedsSearch(latestBody, mode) {
			if results := b.searchWeb(ctx, latestBody, provider, apiKey, maxResults); len(results) > 0 {
				if block := features.FormatSearchResults(results); block != "" {
					prompt = prompt + "\n\n" + block
				}
			}
		}
	}

	// Vision: attach customer images only when image_reader is on.
	var input any = prompt
	if maxImages, detail, visionOK := b.visionConfig(resolved); visionOK {
		if images := b.collectVisionImages(b.Root, unanswered, maxImages, detail); len(images) > 0 {
			input = visionInput(prompt, images)
		}
	}
	var text, provider string
	var latency int
	if catalog := b.quoteCatalogForBot(botID); len(catalog) > 0 {
		text, provider, latency, err = b.callProviderWithQuote(ctx, input, catalog)
		// A provider/model without tool support must not break normal replies:
		// fall back to a plain call (the prompt still carries the price table
		// and the no-invented-price rules), instead of failing the whole turn.
		if err != nil && ctx.Err() == nil {
			text, provider, latency, err = b.callProviderInput(ctx, input)
		}
	} else {
		text, provider, latency, err = b.callProviderInput(ctx, input)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return &ReplyResult{OK: false, ErrorCode: "ALL_PROVIDERS_FAILED",
			Message: "Nhà cung cấp AI trả về nội dung rỗng.", Retryable: true, Status: 502}, nil
	}
	text = strings.TrimSpace(text)
	replyFormat, maxMessages, multiSendOn := features.MultiSendMode(resolved)

	// multi_send is API-decided: the model already returns {"messages":[...]}.
	// Parse it BEFORE product_pitch/repeat_guard so those text passes never
	// corrupt the JSON body; each parsed bubble only gets the formatting-only
	// no_bold pass afterwards.
	var parts []string
	if multiSendOn && replyFormat == "json" {
		if parsed, ok := b.multiSendJSONParts(resolved, text); ok {
			parts = parsed
		} else {
			// The model ignored the JSON format. Split the plain text naturally
			// (capped by max_messages) instead of forcing one long bubble; the
			// emoji merge keeps a bare "😊" from becoming its own message.
			parts = splitReplyFallback(resolved, text)
		}
	}

	if len(parts) == 0 && !(multiSendOn && replyFormat == "json") {
		// product_pitch: the first reply to a new customer may introduce services.
		// The pitch is a natural sentence; raw catalogue names/codes are never sent.
		text = b.applyProductPitch(bot, conversation, text, resolved, firstAfterLanguageChoice, query, language)
		// repeat_guard: vary the wording so the bot never repeats a recent reply.
		text = b.applyRepeatGuard(jsonx.AsString(conversation["id"]), text, resolved)
		// A follow-up must not greet the customer again. multi_send split the
		// model's greeting into its own bubble, which looked like a duplicate
		// introduction on every turn.
		text = b.stripRepeatedGreeting(jsonx.AsString(conversation["id"]), text)
		// no_bold: strip markdown/HTML emphasis.
		if entry, ok := resolved["no_bold"]; ok && entry.Enabled {
			text = strings.TrimSpace(features.StripBold(text))
		}
		// Strip structured rich-card markup (e.g. <text>, <title>,
		// <AsyncImageGroup>) on every reply; the raw tags must never reach the
		// customer.
		text = features.StripRichMarkup(text)
		// multi_send: split into a few consecutive messages. Runs last so every
		// segment already carries the final wording.
		parts = features.CapMessages(features.SplitReply(resolved, text), maxMessages)
	}

	replies := make([]any, 0, len(parts))
	_, _, delay := features.MultiSendConfig(resolved)
	for index, part := range parts {
		replies = append(replies, map[string]any{
			"body": part, "content_type": "text", "delay_seconds": index * delay,
		})
	}
	result := map[string]any{
		"replies":    replies,
		"state":      "replied",
		"language":   language,
		"provider":   provider,
		"latency_ms": latency,
		"labels":     []any{},
	}
	return &ReplyResult{
		OK:        true,
		Result:    result,
		Provider:  provider,
		LatencyMS: latency,
		Status:    200,
	}, nil
}

// DraftReply generates a reply for an operator-initiated "send with AI" action.
// Unlike GenerateReply it does not require an unanswered inbound message: it
// reads the recent history (and the rolling summary that buildPrompt injects)
// and returns the drafted bubbles. It applies the same cleanup and multi_send
// splitting as the automatic reply, so the result looks identical to an
// auto-reply except that it was triggered by hand.
func (b *Brain) DraftReply(ctx context.Context, botID, conversationID string) ([]string, error) {
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, fmt.Errorf("Không tìm thấy bot này trong database.")
	}
	conversation, err := b.DB.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conversation == nil {
		return nil, fmt.Errorf("Không tìm thấy hội thoại này trong database.")
	}
	resolved := b.resolveFeatures(bot)
	language := ""
	if value, langErr := b.DB.GetConversationLanguage(conversationID); langErr == nil && value != features.LanguageChoicePending {
		language = value
	}
	history, _ := b.DB.ListMessages(conversationID, historyContextLimit, "")
	systemPrompt := b.buildSystemPrompt(bot, resolved, latestInboundText(history))
	prompt := b.buildPrompt(bot, conversation, history, nil, systemPrompt, language, resolved)
	var text string
	if catalog := b.quoteCatalogForBot(botID); len(catalog) > 0 {
		text, _, _, err = b.callProviderWithQuote(ctx, prompt, catalog)
		if err != nil && ctx.Err() == nil {
			text, _, _, err = b.callProvider(ctx, prompt)
		}
	} else {
		text, _, _, err = b.callProvider(ctx, prompt)
	}
	if err != nil {
		return nil, err
	}
	text = strings.TrimSpace(text)
	if parts, ok := b.multiSendJSONParts(resolved, text); ok {
		return parts, nil
	}
	if _, _, ok := features.MultiSendMode(resolved); ok {
		// multi_send is on but the model did not return a JSON plan: split the
		// plain text naturally instead of keeping it as one long bubble.
		return splitReplyFallback(resolved, text), nil
	}
	text, _ = sanitizeProductReply(text)
	text = b.applyRepeatGuard(conversationID, text, resolved)
	text = b.stripRepeatedGreeting(conversationID, text)
	if entry, ok := resolved["no_bold"]; ok && entry.Enabled {
		text = strings.TrimSpace(features.StripBold(text))
	}
	// Strip structured rich-card markup (e.g. <text>, <title>, <AsyncImageGroup>)
	// so a model that emits card-style replies never leaks the raw tags.
	text = strings.TrimSpace(features.StripRichMarkup(text))
	return []string{text}, nil
}

// Summary returns a rolling conversation summary (go port of generate_summary).
func (b *Brain) Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error) {
	bot, err := b.DB.GetBotRaw(botID)
	if err != nil || bot == nil {
		return map[string]any{"summary": ""}, nil
	}
	previous, _ := b.DB.GetConversationSummary(conversationID)
	upto := ""
	if previous != nil {
		upto = jsonx.AsString(previous["summarized_upto"])
	}
	if maxChars <= 0 {
		maxChars = 400
	}
	batch, err := b.DB.ListMessagesAfter(conversationID, upto, 200)
	if err != nil || len(batch) == 0 {
		return map[string]any{"summary": "", "provider": nil, "message_count": 0}, nil
	}
	hasBody := false
	var lines []string
	for _, item := range batch {
		body := strings.TrimSpace(jsonx.AsString(item["body"]))
		if body == "" {
			continue
		}
		hasBody = true
		role := "Bot"
		if jsonx.AsString(item["direction"]) == "inbound" {
			role = "Khách"
		} else if jsonx.AsString(item["source"]) == "operator" {
			role = "Nhân viên"
		}
		lines = append(lines, role+": "+body)
	}
	if !hasBody {
		return map[string]any{"summary": "", "provider": nil, "message_count": 0}, nil
	}
	prev := ""
	if previous != nil {
		prev = strings.TrimSpace(jsonx.AsString(previous["summary"]))
	}
	prompt := "Bạn duy trì bản ghi nhớ nội bộ cho một hội thoại tư vấn tour. " +
		"Hãy GỘP bản tóm tắt cũ và đoạn hội thoại mới thành MỘT bản tóm tắt ngắn gọn, " +
		"giữ các dữ kiện đã chốt: tên, số khách, ngày đi, lộ trình, xe, phòng, điểm đón/trả, " +
		"ăn uống/dị ứng, ngân sách, quyết định, yêu cầu còn dang dở và trạng thái chuyển nhân viên. " +
		"Thông tin mới thay thế thông tin cũ, không giữ cả hai. Không bịa. " +
		fmt.Sprintf("Trả về ĐÚNG bản tóm tắt dạng gạch đầu dòng, tối đa %d ký tự, ", maxChars) +
		"không thêm lời dẫn.\n\n" +
		"Tóm tắt cũ:\n" + defaultText(prev, "(chưa có)") + "\n\n" +
		"Đoạn hội thoại mới:\n" + strings.Join(lines, "\n")
	text, provider, latency, err := b.callProvider(ctx, prompt)
	if err != nil {
		return map[string]any{"summary": ""}, err
	}
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if len(runes) > maxChars {
		trimmed = string(runes[:maxChars])
	}
	return map[string]any{
		"summary":       trimmed,
		"provider":      provider,
		"latency_ms":    latency,
		"message_count": len(batch),
	}, nil
}

// --- provider call --------------------------------------------------------

func (b *Brain) oneShot(ctx context.Context, prompt string) (string, string, int, error) {
	return b.callProvider(ctx, prompt)
}

func (b *Brain) callProvider(ctx context.Context, prompt string) (string, string, int, error) {
	return b.callProviderInput(ctx, prompt)
}

func (b *Brain) callProviderInput(ctx context.Context, input any) (string, string, int, error) {
	if b.Source == nil || b.Gateway == nil {
		return "", "", 0, fmt.Errorf("AI gateway chưa được cấu hình")
	}
	providers, revision, err := b.Source.EnabledProviders()
	if err != nil {
		return "", "", 0, err
	}
	started := time.Now()
	storeTrue := false
	result, err := b.Gateway.CreateResponse(ctx, providers, ResponsesRequest{
		Input: input,
		// The old Python bot capped this at AI_MAX_OUTPUT_TOKENS=400. Keeping
		// the same ceiling stops a provider from turning one chat turn into a
		// multi-page answer even before the Go length guard runs.
		MaxOutputTokens: 400,
		Store:           &storeTrue,
	}, revision)
	if err != nil {
		return "", "", 0, err
	}
	latency := int(time.Since(started).Milliseconds())
	return result.OutputText, result.ProviderName, latency, nil
}

// visionConfig returns the image_reader settings when the plugin is on.
func (b *Brain) visionConfig(resolved map[string]features.Entry) (int, string, bool) {
	entry, ok := resolved["image_reader"]
	if !ok || !entry.Enabled {
		return 0, "", false
	}
	maxImages := configInt(entry.Config, "max_images", 2)
	detail := asString(entry.Config["detail"])
	if detail != "high" && detail != "low" {
		detail = "auto"
	}
	return maxImages, detail, true
}

// --- prompt build ---------------------------------------------------------

func (b *Brain) resolveFeatures(bot store.Row) map[string]features.Entry {
	// A nil registry is tolerated: callers may build a Brain without features.
	if b.Features == nil {
		return map[string]features.Entry{}
	}
	resolved := b.Features.ResolveForPlatform(
		jsonx.AsString(bot["plugins_json"]), jsonx.AsString(bot["platform"]))
	// Entitlement is plan-based, mirroring aiworker.resolveFeatures: the free
	// plan never runs suite plugins even when an older plugins_json still has
	// them on. Without this filter the worker only stopped BILLING them while
	// the brain kept executing web_search / vision / multi_send.
	if ownerID := jsonx.AsString(bot["owner_id"]); ownerID != "" && b.DB != nil && !b.DB.AISuiteEntitled(ownerID) {
		for code := range features.SuitePlugins {
			if entry, ok := resolved[code]; ok {
				entry.Enabled = false
				resolved[code] = entry
			}
		}
	}
	return resolved
}

func (b *Brain) buildSystemPrompt(bot store.Row, resolved map[string]features.Entry, query string) string {
	var persona, knowledge string
	var products []store.Row
	if b.DB != nil {
		if training, err := b.DB.GetBotTraining(jsonx.AsString(bot["id"])); err == nil && training != nil {
			persona = strings.TrimSpace(jsonx.AsString(training["persona"]))
			knowledge = strings.TrimSpace(jsonx.AsString(training["knowledge"]))
			// Older training copied plugin rules into persona/knowledge. Strip
			// those duplicates at runtime so existing bots get the same clean
			// prompt as bots optimized after the plugin-aware optimizer.
			persona = StripPluginDuplicatedTraining(persona, resolved)
			knowledge = StripPluginDuplicatedTraining(knowledge, resolved)
		}
		products, _ = b.DB.ListBotProducts(jsonx.AsString(bot["id"]))
	}
	if persona == "" && knowledge == "" && len(products) == 0 {
		return StripPluginDuplicatedTraining(b.legacyPrompt(bot), resolved)
	}
	usdToVND, showBoth, _ := features.CurrencyConfig(resolved)
	var parts []string
	if persona != "" {
		parts = append(parts, "# CÁCH NÓI CHUYỆN\n"+persona)
	}
	if knowledge != "" {
		parts = append(parts, "# KIẾN THỨC VÀ CHÍNH SÁCH\n"+knowledge)
	}
	if len(products) > 0 {
		// The old Python bot selected only the first general chunk plus 2-3
		// relevant tours. Sending every 2-7k-character itinerary on every turn
		// was both slow and an invitation for the model to echo the whole
		// catalogue. Keep a compact catalogue for every product and full
		// details only for the most relevant ones.
		parts = append(parts, "# DANH MỤC SẢN PHẨM (tóm tắt)\n"+renderProductCatalog(products)+
			"\nChỉ tư vấn 1-3 sản phẩm phù hợp nhất; không liệt kê toàn bộ danh mục và "+
			"không dán lịch trình đầy đủ. Nếu khách hỏi chi tiết, chỉ tóm tắt 2-3 ý chính.")
		if selected := selectRelevantProducts(products, query, 2); len(selected) > 0 {
			parts = append(parts, "# CHI TIẾT SẢN PHẨM LIÊN QUAN\n"+renderProducts(selected, usdToVND, showBoth, products))
		}
		parts = append(parts, "Giá tour/dịch vụ là giá mỗi khách trừ khi đơn vị ghi rõ khác. "+
			"Không tự cộng/nhân/nhẩm giá: mọi câu hỏi về giá hoặc tổng tiền phải gọi tool "+
			"calculate_quote và báo đúng số tool trả về.")
	}
	if len(buildQuoteCatalog(products)) > 0 {
		parts = append(parts, quoteDirective())
	}
	return strings.Join(parts, "\n\n")
}

// legacyPrompt reads the per-instance prompt file when the bot has no structured
// training yet (migration compatibility).
func (b *Brain) legacyPrompt(bot store.Row) string {
	instanceID := jsonx.AsString(bot["instance_id"])
	if instanceID == "" || b.Root == "" {
		return ""
	}
	instanceDir := filepath.Join(b.Root, "data", "bots", instanceID)
	raw, err := os.ReadFile(filepath.Join(instanceDir, "bot.json"))
	if err != nil {
		return ""
	}
	var data struct {
		Paths struct {
			PromptFile string `json:"prompt_file"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &data); err != nil || data.Paths.PromptFile == "" {
		return ""
	}
	target := filepath.Join(instanceDir, filepath.FromSlash(data.Paths.PromptFile))
	content, err := os.ReadFile(target)
	if err != nil {
		return ""
	}
	return string(content)
}

// channelContext tells the model which platform the conversation is actually
// happening on. Without it the model only sees "Khách"/"Bot" and can ask a
// WhatsApp customer for their WhatsApp number, or ask a Messenger customer to
// move to Messenger.
func channelContext(bot, conversation store.Row) string {
	platform := strings.ToLower(strings.TrimSpace(jsonx.AsString(conversation["platform"])))
	if platform == "" {
		platform = strings.ToLower(strings.TrimSpace(jsonx.AsString(bot["platform"])))
	}
	var label, current string
	switch platform {
	case "whatsapp":
		label = "WhatsApp"
		current = "số WhatsApp/điện thoại của khách"
	case "messenger", "facebook":
		label = "Messenger"
		current = "tài khoản Facebook/Messenger của khách"
	case "zalo":
		label = "Zalo"
		current = "tài khoản Zalo của khách"
	case "":
		return ""
	default:
		label = platform
		current = "thông tin liên hệ trên " + label + " của khách"
	}
	return "# KÊNH LIÊN HỆ\n" +
		"Khách đang nhắn trực tiếp với bạn qua " + label + ". Trả lời ngay trong kênh này.\n" +
		"- Không hỏi lại " + current + " vì cuộc trò chuyện đã có sẵn.\n" +
		"- Chỉ hỏi thêm email/địa chỉ hoặc kênh khác khi khách muốn nhận thông tin ở kênh đó và thông tin chưa có.\n" +
		"- Không đề nghị khách chuyển sang " + label + " để tiếp tục; họ đang ở đó rồi."
}

func (b *Brain) buildPrompt(bot store.Row, conversation store.Row, history, messages []store.Row,
	systemPrompt, language string, resolved map[string]features.Entry) string {

	summaryBlock := ""
	if resolved != nil {
		if _, _, ok := features.SummaryConfig(resolved); ok && b.DB != nil {
			if row, err := b.DB.GetConversationSummary(jsonx.AsString(conversation["id"])); err == nil && row != nil {
				if summary := strings.TrimSpace(jsonx.AsString(row["summary"])); summary != "" {
					summaryBlock = "TÓM TẮT HỘI THOẠI TRƯỚC ĐÓ:\n" + summary + "\n\n"
				}
			}
		}
	}
	languageDirective := ""
	if directive := features.LanguageDirective(language); directive != "" {
		languageDirective = directive + "\n\n"
	}

	// AI-plugin directives (language_lock, no_bold, smart_chat, injection_guard,
	// currency_convert) become a mandatory-rules block on the system prompt.
	prompt := systemPrompt
	if channel := channelContext(bot, conversation); channel != "" {
		if strings.TrimSpace(prompt) != "" {
			prompt = prompt + "\n\n" + channel
		} else {
			prompt = channel
		}
	}
	if contact := b.contactAddressingContext(bot, conversation, resolved); contact != "" {
		if strings.TrimSpace(prompt) != "" {
			prompt = prompt + "\n\n" + contact
		} else {
			prompt = contact
		}
	}
	if directives := features.PromptDirectives(resolved); len(directives) > 0 {
		items := make([]string, 0, len(directives))
		for _, directive := range directives {
			items = append(items, "- "+directive)
		}
		block := "# QUY TẮC BẮT BUỘC\n" + strings.Join(items, "\n")
		if strings.TrimSpace(prompt) != "" {
			prompt = prompt + "\n\n" + block
		} else {
			prompt = block
		}
	}

	// multi_send: the model must answer with {"messages":[...]} and decide the
	// bubble count itself. This is its own block because the directive is
	// multi-line (wrapping it as a "- rule" bullet would only prefix line one).
	if _, _, ok := features.MultiSendMode(resolved); ok {
		if strings.TrimSpace(prompt) != "" {
			prompt = prompt + "\n\n" + features.JSONReplyDirective
		} else {
			prompt = features.JSONReplyDirective
		}
	}

	// history is newest-first; render oldest-first (Python joins reversed(history)).
	var turns []string
	for index := len(history) - 1; index >= 0; index-- {
		item := history[index]
		text := messageText(item)
		if text == "" {
			continue
		}
		// Older multi_send runs created bare "😊" bot bubbles. Keep them out of
		// the transcript so the model does not treat them as a pattern to copy.
		if jsonx.AsString(item["direction"]) == "outbound" &&
			jsonx.AsString(item["source"]) == "bot" && !features.HasTextContent(text) {
			continue
		}
		role := "Bot"
		if jsonx.AsString(item["direction"]) == "inbound" {
			role = "Khách"
		} else if jsonx.AsString(item["source"]) == "operator" {
			role = "Nhân viên"
		}
		turns = append(turns, role+": "+text)
	}
	for _, item := range messages {
		text := messageText(item)
		if text == "" {
			continue
		}
		if len(turns) > 0 && strings.HasSuffix(turns[len(turns)-1], text) {
			continue
		}
		turns = append(turns, "Khách: "+text)
	}
	transcript := strings.Join(turns, "\n")
	prefix := summaryBlock + languageDirective
	if strings.TrimSpace(prompt) != "" {
		return prompt + "\n\n---\n" + prefix + "Hội thoại:\n" + transcript + "\nBot:"
	}
	return prefix + "Hội thoại:\n" + transcript + "\nBot:"
}

// renderProducts is the Go port of AIWorker._render_products. When the
// currency_convert plugin is enabled, each price row also carries the converted
// amount in parentheses so the model never does the exchange arithmetic itself.
func renderProducts(products []store.Row, usdToVND int, showBoth bool, catalogs ...[]store.Row) string {
	all := products
	if len(catalogs) > 0 && len(catalogs[0]) > 0 {
		all = catalogs[0]
	}
	addonNames := productNamesByID(all)
	var lines []string
	for _, product := range products {
		// Codes and kinds are internal; leaving them out of the prompt makes it
		// much less likely that the model pastes internal fields into a
		// customer message.
		lines = append(lines, "## "+jsonx.AsString(product["name"]))
		if description := jsonx.AsString(product["description"]); description != "" {
			lines = append(lines, truncateRunesWithEllipsis(description, maxProductDescriptionRunes))
		}
		prices, _ := product["prices"].([]any)
		if len(prices) > 0 {
			lines = append(lines, "Bảng giá:")
			for _, entry := range prices {
				price, ok := entry.(map[string]any)
				if !ok {
					continue
				}
				label := jsonx.AsString(price["label"])
				unit := jsonx.AsString(price["unit"])
				currency := strings.ToUpper(jsonx.AsString(price["currency"]))
				if currency == "" {
					currency = "USD"
				}
				priceText := formatPrice(price["price"])
				unitText := ""
				if unit != "" {
					unitText = " / " + unit
				}
				prefix := ""
				if label != "" {
					prefix = label + ": "
				}
				line := fmt.Sprintf("- %s%s %s%s", prefix, priceText, currency, unitText)
				if showBoth {
					if converted := features.ConvertPriceSuffix(price["price"], currency, usdToVND); converted != "" {
						line += " (" + converted + ")"
					}
				}
				lines = append(lines, line)
			}
		}
		if addons := productAddonNames(product, addonNames); len(addons) > 0 {
			lines = append(lines, "Sản phẩm đi kèm (giá đã cộng khi báo giá): "+strings.Join(addons, ", "))
		}
		lines = append(lines, "")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// productNamesByID resolves add-on IDs to names for prompt rendering. IDs stay
// out of the prompt so the model cannot paste them into a customer message.
func productNamesByID(products []store.Row) map[string]string {
	out := make(map[string]string, len(products))
	for _, product := range products {
		id := strings.TrimSpace(jsonx.AsString(product["id"]))
		if id == "" {
			continue
		}
		out[id] = strings.TrimSpace(jsonx.AsString(product["name"]))
	}
	return out
}

func productAddonNames(product store.Row, names map[string]string) []string {
	ids := parseAddonIDs(product["addons"])
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if name := strings.TrimSpace(names[id]); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func formatPrice(value any) string {
	switch typed := value.(type) {
	case float64:
		return formatThousands(typed)
	case int:
		return formatThousands(float64(typed))
	case int64:
		return formatThousands(float64(typed))
	case string:
		return typed
	default:
		return fmt.Sprintf("%v", value)
	}
}

func formatThousands(value float64) string {
	whole := int64(value)
	negative := whole < 0
	if negative {
		whole = -whole
	}
	digits := fmt.Sprintf("%d", whole)
	var builder strings.Builder
	for index, char := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			builder.WriteByte('.')
		}
		builder.WriteRune(char)
	}
	if negative {
		return "-" + builder.String()
	}
	return builder.String()
}

func messageText(item store.Row) string {
	body := strings.TrimSpace(jsonx.AsString(item["body"]))
	if body != "" {
		return body
	}
	contentType := strings.ToLower(jsonx.AsString(item["content_type"]))
	switch contentType {
	case "image", "sticker":
		return "[ảnh]"
	case "video":
		return "[video]"
	case "audio", "voice":
		return "[tin nhắn thoại]"
	case "document", "file":
		return "[tệp]"
	}
	return ""
}

// quotedReplyContext tells the model which earlier message the customer is
// replying to, so a Zalo quote-reply is answered in the right context even when
// the quoted message is older than the recent-history window.
func (b *Brain) quotedReplyContext(messages []store.Row) string {
	if b.DB == nil {
		return ""
	}
	for index := len(messages) - 1; index >= 0; index-- {
		quotedID := strings.TrimSpace(jsonx.AsString(messages[index]["quoted_message_id"]))
		if quotedID == "" {
			continue
		}
		quoted, err := b.DB.GetMessage(quotedID)
		if err != nil || quoted == nil {
			return ""
		}
		text := truncateRunesWithEllipsis(messageText(quoted), 800)
		if text == "" {
			return ""
		}
		role := "Bot"
		if jsonx.AsString(quoted["direction"]) == "inbound" {
			role = "Khách"
		}
		return "KHÁCH ĐANG TRẢ LỜI TIN NHẮN " + strings.ToUpper(role) + ":\n" + role + ": " + text
	}
	return ""
}

func lastBodies(rows []store.Row, limit int) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if body := jsonx.AsString(row["body"]); strings.TrimSpace(body) != "" {
			out = append(out, body)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// latestInboundText returns the newest customer message. ListMessages returns
// newest-first, so the first inbound row is the latest turn.
func latestInboundText(rows []store.Row) string {
	for _, row := range rows {
		if jsonx.AsString(row["direction"]) != "inbound" {
			continue
		}
		if body := strings.TrimSpace(jsonx.AsString(row["body"])); body != "" {
			return body
		}
	}
	return ""
}

func defaultText(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

// applyProductPitch ports engine.on_first_reply: append the product/service
// list to the first automated reply of a brand-new customer.
func (b *Brain) applyProductPitch(bot, conversation store.Row, replyText string,
	resolved map[string]features.Entry, forceFirst bool, query, language string) string {
	// Never let a raw catalogue block reach the customer, even when the pitch
	// plugin is disabled or this is not the first reply.
	replyText, hadRawBlock := sanitizeProductReply(replyText)
	entry, ok := resolved["product_pitch"]
	if !ok || !entry.Enabled || b.DB == nil {
		return replyText
	}
	// language_choice owns the first turn: never append products to the
	// "choose your language" question.
	if choice, exists := resolved["language_choice"]; exists && choice.Enabled {
		lang, _ := b.DB.GetConversationLanguage(jsonx.AsString(conversation["id"]))
		if lang == "" || lang == features.LanguageChoicePending {
			return replyText
		}
	}
	conversationID := jsonx.AsString(conversation["id"])
	// When language_choice just learned the customer's language, the language
	// question already counted as a bot reply; treat this as the first real
	// reply so the product pitch still fires exactly once.
	firstReply := forceFirst || b.isFirstReply(conversationID)
	if !firstReply && strings.TrimSpace(replyText) != "" {
		return replyText
	}
	if !firstReply && strings.TrimSpace(replyText) == "" && !hadRawBlock {
		return replyText
	}
	// If the model already introduced a service in natural language, keep its
	// wording. The fallback below is only for a reply that never mentions one
	// or that contained a raw catalogue block.
	if !hadRawBlock && replyMentionsServices(replyText) {
		return replyText
	}
	maxProducts := configInt(entry.Config, "max_products", 2)
	if maxProducts > 2 {
		maxProducts = 2
	}
	if maxProducts < 1 {
		maxProducts = 1
	}
	products, _ := b.DB.ListBotProducts(jsonx.AsString(bot["id"]))
	chosen := selectRelevantProducts(products, query, maxProducts)
	sentence := productPitchSentence(chosen, language)
	if sentence == "" {
		return replyText
	}
	if len([]rune(sentence)) > maxProductPitchRunes {
		sentence = truncateRunesWithEllipsis(sentence, maxProductPitchRunes)
	}
	replyText = strings.TrimRight(replyText, " \t")
	if replyText == "" {
		return sentence
	}
	return replyText + "\n\n" + sentence
}

var (
	greetingIdentityRe = regexp.MustCompile(`(?i)^\s*(hi|hello|hey|hi there|hello there)[\s!.,:;-]+(i['’]?m|i am|this is)\b[^.!?\n]*[.!?]?\s*`)
	greetingLeadRe     = regexp.MustCompile(`(?i)^\s*((dạ|vâng)?\s*(em\s+)?(xin\s+)?chào(\s+(anh|chị|bạn|quý khách|anh/chị))?|hi|hello|hey|hi there|hello there)[\s!.,:;-]+`)
)

// stripRepeatedGreeting removes a greeting opener when the conversation
// already has an outbound message. multi_send turns the model's "Hi!" into its
// own bubble, so without this guard every follow-up looked like a new visitor.
func (b *Brain) stripRepeatedGreeting(conversationID, text string) string {
	if b.DB == nil || strings.TrimSpace(text) == "" {
		return text
	}
	count, err := b.DB.Count("SELECT COUNT(*) AS c FROM messages WHERE conversation_id = ? AND direction = 'outbound'",
		conversationID)
	if err != nil || count == 0 {
		return text
	}
	cleaned := stripGreetingPrefix(text)
	if strings.TrimSpace(cleaned) == "" {
		return text
	}
	return cleaned
}

func stripGreetingPrefix(text string) string {
	clean := strings.TrimSpace(text)
	clean = greetingIdentityRe.ReplaceAllString(clean, "")
	clean = greetingLeadRe.ReplaceAllString(clean, "")
	return strings.TrimSpace(clean)
}

var rawProductCodeRe = regexp.MustCompile(`\s*\[[a-zA-Z0-9_-]{2,}\]`)

// sanitizeProductReply removes a pasted catalogue block: headings, metadata
// labels, itinerary lines and internal codes. It returns whether anything was
// removed so the caller can replace it with a natural pitch.
func sanitizeProductReply(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	hadRaw := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(trimmed, "###") || strings.HasPrefix(trimmed, "##") {
			hadRaw = true
			break
		}
		if strings.Contains(lower, "giới thiệu một số dịch vụ bên em") {
			hadRaw = true
			continue
		}
		if strings.HasPrefix(trimmed, "- ") &&
			(strings.Contains(lower, "loại tour:") || strings.Contains(lower, "thời lượng:") ||
				strings.Contains(lower, "[") || strings.Contains(lower, "tour level") ||
				strings.Contains(lower, "destination")) {
			hadRaw = true
			continue
		}
		if strings.HasPrefix(lower, "loại tour:") || strings.HasPrefix(lower, "thời lượng:") ||
			strings.HasPrefix(lower, "tour level") || strings.HasPrefix(lower, "destination") ||
			strings.HasPrefix(lower, "pickup from") || strings.HasPrefix(lower, "suitable bikes") {
			hadRaw = true
			continue
		}
		kept = append(kept, line)
	}
	clean := strings.TrimSpace(strings.Join(kept, "\n"))
	clean = rawProductCodeRe.ReplaceAllString(clean, "")
	return strings.TrimSpace(clean), hadRaw
}

// replyMentionsServices reports whether the model already introduced a
// service. "Hà Giang" alone is not enough because the brand name contains it.
func replyMentionsServices(text string) bool {
	lower := strings.ToLower(text)
	return containsAny(lower, "tour", "dịch vụ", "dich vu", "xe máy", "xe may",
		"ô tô", "o to", "easy rider", "lịch trình", "lich trinh", "hành trình", "hanh trinh")
}

type productPitchInfo struct {
	route    string
	duration string
	kind     string
}

// productPitchSentence paraphrases the selected products into one natural
// customer-facing sentence. It never copies the raw name, code, metadata or
// itinerary from the catalogue.
func productPitchSentence(products []store.Row, language string) string {
	english := productPitchEnglish(language)
	infos := make([]productPitchInfo, 0, 2)
	for _, product := range products {
		name := jsonx.AsString(product["name"])
		description := jsonx.AsString(product["description"])
		route := productRouteLabel(name)
		if route == "" {
			continue
		}
		infos = append(infos, productPitchInfo{
			route:    route,
			duration: productDurationLabel(name, description, english),
			kind:     productKindLabel(name, description, english),
		})
		if len(infos) == 2 {
			break
		}
	}
	if len(infos) == 0 {
		return ""
	}
	if english {
		return productPitchSentenceEnglish(infos)
	}
	if len(infos) == 1 {
		info := infos[0]
		sentence := "Em xin phép giới thiệu đến anh/chị dịch vụ tour du lịch"
		if info.kind != "" {
			sentence += " bằng " + info.kind
		}
		sentence += " khám phá tuyến " + info.route
		if info.duration != "" {
			sentence += ", với lịch trình trọn vẹn kéo dài " + info.duration
		}
		return sentence + " bên em ạ."
	}
	first, second := infos[0], infos[1]
	if first.route == second.route {
		sentence := "Bên em có tour " + first.route
		if first.duration != "" {
			sentence += " " + first.duration
		}
		if second.duration != "" {
			sentence += " và " + second.duration
		}
		if first.kind != "" {
			sentence += " bằng " + first.kind
		}
		return sentence + "; anh/chị dự kiến đi mấy ngày ạ?"
	}
	firstPart := "Bên em có tour " + first.route
	if first.duration != "" {
		firstPart += " " + first.duration
	}
	if first.kind != "" {
		firstPart += " bằng " + first.kind
	}
	secondPart := "và tour " + second.route
	if second.duration != "" {
		secondPart += " " + second.duration
	}
	if second.kind != "" {
		secondPart += " bằng " + second.kind
	}
	return firstPart + " " + secondPart + "; anh/chị dự kiến đi mấy ngày ạ?"
}

func productPitchSentenceEnglish(infos []productPitchInfo) string {
	if len(infos) == 0 {
		return ""
	}
	if len(infos) == 1 {
		info := infos[0]
		sentence := "We offer a" + productKindEnglish(info.kind) + " tour of the " + info.route + " route"
		if info.duration != "" {
			sentence += " over " + info.duration
		}
		return sentence + "."
	}
	first, second := infos[0], infos[1]
	if first.route == second.route {
		sentence := "We offer " + first.route + " tours"
		if first.duration != "" && second.duration != "" {
			sentence += " over " + first.duration + " and " + second.duration
		} else if first.duration != "" {
			sentence += " over " + first.duration
		}
		if kind := productKindEnglish(first.kind); kind != "" {
			sentence += " by" + kind
		}
		return sentence + "; how many days are you planning?"
	}
	firstPart := "We offer the " + first.route + " route"
	if first.duration != "" {
		firstPart += " over " + first.duration
	}
	if kind := productKindEnglish(first.kind); kind != "" {
		firstPart += " by" + kind
	}
	secondPart := "and the " + second.route + " route"
	if second.duration != "" {
		secondPart += " over " + second.duration
	}
	if kind := productKindEnglish(second.kind); kind != "" {
		secondPart += " by" + kind
	}
	return firstPart + ", " + secondPart + "; how many days are you planning?"
}

func productPitchEnglish(language string) bool {
	value := strings.ToLower(strings.TrimSpace(language))
	if value == "" || value == "vi" || strings.Contains(value, "viet") || strings.Contains(value, "việt") {
		return false
	}
	return true
}

func productKindEnglish(kind string) string {
	switch kind {
	case "":
		return ""
	case "xe máy có tài xế riêng":
		return " private Easy Rider"
	case "ô tô":
		return " private car with driver"
	default:
		return " " + kind
	}
}

var (
	productDurationEn = regexp.MustCompile(`(?i)(\d+)\s*days?`)
	productNightsEn   = regexp.MustCompile(`(?i)(\d+)\s*nights?`)
	productDurationVi = regexp.MustCompile(`(?i)(\d+)\s*(?:ngày|ngay)`)
	productNightsVi   = regexp.MustCompile(`(?i)(\d+)\s*(?:đêm|dem)`)
	productDurationIn = regexp.MustCompile(`(?i)\b\d+\s*(?:days?|nights?|ngày|đêm|ngay|dem)\b`)
)

func productDurationLabel(name, description string, english bool) string {
	text := name + " " + productSummary(description)
	days, nights := firstInt(productDurationEn, text), firstInt(productNightsEn, text)
	if days == 0 {
		days, nights = firstInt(productDurationVi, text), firstInt(productNightsVi, text)
	}
	if days == 0 {
		return ""
	}
	if english {
		if nights > 0 {
			return strconv.Itoa(days) + " days " + strconv.Itoa(nights) + " nights"
		}
		return strconv.Itoa(days) + " days"
	}
	if nights > 0 {
		return strconv.Itoa(days) + " ngày " + strconv.Itoa(nights) + " đêm"
	}
	return strconv.Itoa(days) + " ngày"
}

func firstInt(pattern *regexp.Regexp, text string) int {
	match := pattern.FindStringSubmatch(text)
	if len(match) != 2 {
		return 0
	}
	value, _ := strconv.Atoi(match[1])
	return value
}

func productKindLabel(name, description string, english bool) string {
	text := strings.ToLower(name + " " + description)
	switch {
	case strings.Contains(text, "easy rider"):
		if english {
			return "private Easy Rider"
		}
		return "xe máy có tài xế riêng"
	case strings.Contains(text, "car"):
		if english {
			return "private car with driver"
		}
		return "ô tô"
	default:
		return ""
	}
}

func productRouteLabel(name string) string {
	route := name
	if index := strings.LastIndex(route, "["); index >= 0 {
		route = route[:index]
	}
	replacer := strings.NewReplacer(
		"Easy Rider", "", "easy rider", "",
		"Car Tour", "", "car tour", "",
		"Car", "", "car", "",
		"Tour", "", "tour", "",
	)
	route = replacer.Replace(route)
	route = productDurationIn.ReplaceAllString(route, " ")
	route = strings.Join(strings.Fields(route), " ")
	route = strings.Trim(route, " -–—")
	if route == "" {
		return ""
	}
	route = strings.ReplaceAll(route, "Ha Giang", "Hà Giang")
	route = strings.ReplaceAll(route, "Cao Bang", "Cao Bằng")
	return route
}

func (b *Brain) isFirstReply(conversationID string) bool {
	if b.DB == nil {
		return true
	}
	count, err := b.DB.Count("SELECT COUNT(*) AS c FROM messages WHERE conversation_id = ? "+
		"AND direction = 'outbound' AND source = 'bot'", conversationID)
	if err != nil {
		return true
	}
	return count == 0
}

const (
	// maxProductPitchRunes bounds the whole "dịch vụ tiêu biểu" block.
	maxProductPitchRunes = 1200
	// maxProductSummaryRunes keeps one product line short. The full description
	// belongs in the system prompt, not in a WhatsApp message.
	maxProductSummaryRunes = 180
	maxProductLineRunes    = 260
	// maxProductDescriptionRunes caps the detailed prompt block. The model only
	// needs enough itinerary to answer concisely, not the entire 7k catalogue.
	maxProductDescriptionRunes = 2000
)

// productSummary extracts the short header of a product description (tour
// type, duration, ...) and drops the itinerary. Catalog descriptions separate
// the header from the itinerary with a blank line and/or a "###" heading.
func productSummary(description string) string {
	description = strings.ReplaceAll(description, "\r\n", "\n")
	if cut := strings.Index(description, "\n\n"); cut >= 0 {
		description = description[:cut]
	}
	if cut := strings.Index(description, "###"); cut >= 0 {
		description = description[:cut]
	}
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(description, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	summary := strings.Join(lines, "; ")
	summary = strings.Join(strings.Fields(summary), " ")
	if summary == "" {
		return ""
	}
	return truncateRunesWithEllipsis(summary, maxProductSummaryRunes)
}

func truncateRunesWithEllipsis(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}

func renderProductLine(product store.Row, addonNames ...string) string {
	name := strings.TrimSpace(jsonx.AsString(product["name"]))
	description := productSummary(jsonx.AsString(product["description"]))
	line := "- " + name
	if description != "" {
		line += ": " + description
	}
	if len(addonNames) > 0 {
		line += " · đi kèm: " + strings.Join(addonNames, ", ")
	}
	return truncateRunesWithEllipsis(line, maxProductLineRunes)
}

func renderProductCatalog(products []store.Row) string {
	addonNames := productNamesByID(products)
	lines := make([]string, 0, len(products))
	for _, product := range products {
		lines = append(lines, renderProductLine(product, productAddonNames(product, addonNames)...))
	}
	return strings.Join(lines, "\n")
}

var productDurationRe = regexp.MustCompile(`(?i)(\d+)\s*(?:days?|ngày|ngay)`)

var queryStopwords = map[string]bool{
	"tour": true, "ha": true, "giang": true, "loop": true,
	"day": true, "days": true, "night": true, "nights": true,
	"ngay": true, "dem": true, "cho": true, "toi": true, "minh": true,
	"ban": true, "muon": true, "can": true, "gia": true, "bao": true,
	"nhieu": true, "price": true, "cost": true, "the": true, "and": true,
	"with": true, "for": true, "from": true, "travel": true, "trip": true,
}

// selectRelevantProducts ports the intent of the old Python
// _select_knowledge: send details for only the 2 most relevant tours instead
// of every itinerary in the catalogue.
func selectRelevantProducts(products []store.Row, query string, max int) []store.Row {
	if len(products) == 0 {
		return nil
	}
	if max <= 0 {
		max = 2
	}
	if len(products) <= max {
		return products
	}
	q := strings.ToLower(query)
	wantsCar := containsAny(q, "car", "ô tô", "o to", "xe hơi", "xe hoi")
	wantsEasy := containsAny(q, "easy rider", "xe máy", "xe may", "tự lái", "tu lai", "self ride")
	caoBang := containsAny(q, "cao bằng", "cao bang")
	days := 0
	if match := productDurationRe.FindStringSubmatch(q); len(match) == 2 {
		days, _ = strconv.Atoi(match[1])
	}
	type scoredProduct struct {
		product store.Row
		score   int
		index   int
	}
	scored := make([]scoredProduct, 0, len(products))
	for index, product := range products {
		text := strings.ToLower(jsonx.AsString(product["name"]) + " " + jsonx.AsString(product["code"]))
		score := 0
		for _, token := range queryTokens(q) {
			if strings.Contains(text, token) {
				score += 2
			}
		}
		if wantsCar {
			if strings.Contains(text, "car") {
				score += 30
			} else {
				score -= 30
			}
		}
		if wantsEasy {
			if strings.Contains(text, "easy rider") {
				score += 30
			} else {
				score -= 30
			}
		}
		if caoBang {
			if strings.Contains(text, "cao bang") {
				score += 50
			} else {
				score -= 20
			}
		}
		if days > 0 {
			if strings.Contains(text, fmt.Sprintf("%d days", days)) ||
				strings.Contains(text, fmt.Sprintf("%d ngày", days)) {
				score += 60
			} else {
				score -= 10
			}
		}
		scored = append(scored, scoredProduct{product: product, score: score, index: index})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score == scored[j].score {
			return scored[i].index < scored[j].index
		}
		return scored[i].score > scored[j].score
	})
	out := make([]store.Row, 0, max)
	for index := 0; index < max && index < len(scored); index++ {
		out = append(out, scored[index].product)
	}
	return out
}

func queryTokens(query string) []string {
	out := make([]string, 0, 8)
	for _, token := range strings.Fields(query) {
		token = strings.Trim(token, ".,!?;:()[]{}\"'")
		if len([]rune(token)) < 3 || queryStopwords[token] {
			continue
		}
		out = append(out, token)
	}
	return out
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// applyRepeatGuard ports engine.on_reply_text's repeat_guard pass: vary the
// wording when the reply is too similar to a recent bot message.
func (b *Brain) applyRepeatGuard(conversationID, replyText string,
	resolved map[string]features.Entry) string {
	entry, ok := resolved["repeat_guard"]
	if !ok || !entry.Enabled || b.DB == nil {
		return replyText
	}
	threshold := float64(configInt(entry.Config, "threshold", 85)) / 100.0
	lookback := configInt(entry.Config, "lookback", 5)
	if lookback < 1 {
		lookback = 1
	}
	recent := b.recentBotReplies(conversationID, lookback)
	action := jsonx.AsString(entry.Config["action"])
	return features.RepeatAddVariation(replyText, recent, threshold, action)
}

// recentBotReplies returns the bot's most recent outbound bodies in the
// conversation, newest first.
func (b *Brain) recentBotReplies(conversationID string, limit int) []string {
	rows, err := b.DB.Query("SELECT body FROM messages WHERE conversation_id = ? "+
		"AND direction = 'outbound' AND source = 'bot' AND body IS NOT NULL "+
		"ORDER BY created_at DESC, rowid DESC LIMIT ?", conversationID, limit)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if body := strings.TrimSpace(jsonx.AsString(row["body"])); body != "" {
			out = append(out, body)
		}
	}
	return out
}
