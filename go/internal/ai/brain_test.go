package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

type mockSource struct {
	providers []Provider
	revision  string
}

func (m mockSource) EnabledProviders() ([]Provider, string, error) {
	return m.providers, m.revision, nil
}

func TestDetectLanguage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"English"}`))
	}))
	defer server.Close()

	brain := &Brain{
		Gateway: NewGateway(),
		Source: mockSource{
			providers: []Provider{{Priority: 1, Name: "API 1", BaseURL: server.URL, APIKey: "k", Model: "m"}},
			revision:  "rev",
		},
	}
	lang, err := brain.DetectLanguage(context.Background(), nil, "An", []string{"hello"})
	if err != nil {
		t.Fatalf("DetectLanguage error: %v", err)
	}
	if lang != "English" {
		t.Fatalf("language = %q", lang)
	}
}

func TestDetectLanguageEmpty(t *testing.T) {
	brain := &Brain{}
	lang, err := brain.DetectLanguage(context.Background(), nil, "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if lang != "" {
		t.Fatalf("language = %q, want empty", lang)
	}
}

func TestDetectCountry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"completed","output_text":"VN"}`))
	}))
	defer server.Close()
	brain := &Brain{
		Gateway: NewGateway(),
		Source: mockSource{
			providers: []Provider{{Priority: 1, Name: "API 1", BaseURL: server.URL, APIKey: "k", Model: "m"}},
			revision:  "rev",
		},
	}
	code, err := brain.DetectCountry(context.Background(), nil, "An", []string{"Xin chào"})
	if err != nil {
		t.Fatalf("DetectCountry: %v", err)
	}
	if code != "VN" {
		t.Fatalf("country = %q, want VN", code)
	}
}

func TestCountryCodeFromText(t *testing.T) {
	cases := map[string]string{
		"VN":                "VN",
		"France":            "FR",
		"Pháp":              "FR",
		"United States":     "US",
		"USA":               "US",
		"UK":                "GB",
		"I live in Vietnam": "VN",
		"UNKNOWN":           "",
	}
	for input, want := range cases {
		if got := countryCodeFromText(input); got != want {
			t.Fatalf("countryCodeFromText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestContactCountryReadsProfile(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "country.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.SaveContactProfile("u1", "zalo", "contact-1", store.ContactProfile{Country: "FR"}); err != nil {
		t.Fatalf("SaveContactProfile: %v", err)
	}
	brain := &Brain{DB: db}
	country := brain.contactCountry(
		store.Row{"owner_id": "u1"},
		store.Row{"platform": "zalo", "contact_id": "contact-1"},
	)
	if country.Code != "FR" || country.LanguageName != "French" {
		t.Fatalf("country = %#v, want FR/French", country)
	}
}

func TestRenderProducts(t *testing.T) {
	products := []store.Row{
		{
			"name":        "Tour Hà Giang",
			"kind":        "tour",
			"code":        "HG3D",
			"description": "3 ngày 2 đêm",
			"prices": []any{
				map[string]any{"label": "1 khách", "price": float64(1500000), "unit": "khách", "currency": "VND"},
			},
		},
	}
	out := renderProducts(products, 0, false)
	for _, want := range []string{
		"## Tour Hà Giang",
		"3 ngày 2 đêm",
		"Bảng giá:",
		"- 1 khách: 1.500.000 VND / khách",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("renderProducts missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[HG3D]") {
		t.Fatalf("renderProducts leaked the internal code:\n%s", out)
	}
}

func TestRenderProductsShowsAddonNames(t *testing.T) {
	products := []store.Row{
		{
			"id": "p1", "name": "Tour Hà Giang", "kind": "tour",
			"prices": []any{map[string]any{"label": "", "price": float64(100), "currency": "USD"}},
			"addons": []string{"p2"},
		},
		{
			"id": "p2", "name": "Xe đưa đón", "kind": "service",
			"prices": []any{map[string]any{"label": "", "price": float64(20), "currency": "USD"}},
		},
	}
	out := renderProducts(products[:1], 0, false, products)
	if !strings.Contains(out, "Xe đưa đón") {
		t.Fatalf("renderProducts missing addon name:\n%s", out)
	}
	catalog := renderProductCatalog(products)
	if !strings.Contains(catalog, "đi kèm: Xe đưa đón") {
		t.Fatalf("renderProductCatalog missing addon annotation:\n%s", catalog)
	}
}

func TestRenderProductLineDropsItinerary(t *testing.T) {
	description := "Loại tour: Easy Rider\nThời lượng: 6 Days 5 Nights\n\n### METADATA\n" +
		"6 Day/ 5 Night\nDestination\nHa Giang\n### DAY 1\nHa Giang – Quan Ba – Yen Minh\n" +
		strings.Repeat("long itinerary text ", 200)
	line := renderProductLine(store.Row{
		"name": "Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider", "code": "easy_6d5n_cao_bang",
		"kind": "tour", "description": description,
	})
	if strings.Contains(line, "###") || strings.Contains(line, "DAY 1") {
		t.Fatalf("product line leaked the itinerary: %s", line)
	}
	for _, want := range []string{"Loại tour: Easy Rider", "6 Days 5 Nights"} {
		if !strings.Contains(line, want) {
			t.Fatalf("product line missing %q: %s", want, line)
		}
	}
	if strings.Contains(line, "easy_6d5n_cao_bang") {
		t.Fatalf("product line leaked the internal code: %s", line)
	}
	if len([]rune(line)) > maxProductLineRunes {
		t.Fatalf("product line runes = %d, want <= %d", len([]rune(line)), maxProductLineRunes)
	}
}

func TestRenderProductLineCapsSingleParagraph(t *testing.T) {
	line := renderProductLine(store.Row{
		"name": "Tour dài", "description": strings.Repeat("x", 2000),
	})
	if len([]rune(line)) > maxProductLineRunes {
		t.Fatalf("product line runes = %d, want <= %d", len([]rune(line)), maxProductLineRunes)
	}
}

func TestApplyProductPitchStaysShort(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "pitch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-pitch', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	description := "Loại tour: Easy Rider\nThời lượng: 6 Days 5 Nights\n\n### METADATA\n" +
		strings.Repeat("full itinerary ", 400) + "\n### DAY 1\n..."
	for _, name := range []string{
		"Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider",
		"Ha Giang - Cao Bang 5 Days 4 Nights Easy Rider",
		"Ha Giang Loop 3 Days 2 Nights Car Tour",
	} {
		if _, err := db.CreateBotProduct("b1", store.ProductParams{
			Name: name, Code: "easy_6d5n_cao_bang", Kind: "tour", Description: description,
		}); err != nil {
			t.Fatal(err)
		}
	}
	brain := &Brain{DB: db}
	out := brain.applyProductPitch(store.Row{"id": "b1"}, store.Row{"id": "c1"}, "Chào anh/chị",
		map[string]features.Entry{"product_pitch": {Enabled: true}}, false,
		"tôi muốn tour 6 ngày đi xe máy", "Vietnamese")
	if !strings.Contains(out, "Hà Giang - Cao Bằng") || !strings.Contains(out, "6 ngày 5 đêm") {
		t.Fatalf("pitch is not a natural paraphrase: %s", out)
	}
	if !strings.Contains(out, "xe máy có tài xế riêng") {
		t.Fatalf("pitch missing the natural vehicle wording: %s", out)
	}
	for _, raw := range []string{"###", "full itinerary", "easy_6d5n_cao_bang", "Loại tour:", "Thời lượng:"} {
		if strings.Contains(out, raw) {
			t.Fatalf("pitch leaked raw catalogue text %q: %s", raw, out)
		}
	}
	if runes := len([]rune(out)); runes > maxProductPitchRunes+len([]rune("Chào anh/chị"))+8 {
		t.Fatalf("pitch runes = %d, too long", runes)
	}

	rawReply := "Chào anh/chị\n\nDạ em xin giới thiệu một số dịch vụ bên em ạ:\n" +
		"- Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider [easy_6d5n_cao_bang]: Loại tour: Easy Rider\n" +
		"Thời lượng: 6 Days 5 Nights\n\n### METADATA\n### DAY 1\n..."
	replaced := brain.applyProductPitch(store.Row{"id": "b1"}, store.Row{"id": "c1"}, rawReply,
		map[string]features.Entry{"product_pitch": {Enabled: true}}, false, "cao bang 6 ngày xe máy", "Vietnamese")
	for _, bad := range []string{"###", "[easy_", "Loại tour:", "Thời lượng:", "DAY 1"} {
		if strings.Contains(replaced, bad) {
			t.Fatalf("raw block survived the pitch guard (%q): %s", bad, replaced)
		}
	}
	if !strings.Contains(replaced, "Em xin phép giới thiệu") && !strings.Contains(replaced, "Bên em có tour") {
		t.Fatalf("raw block was not replaced with a natural pitch: %s", replaced)
	}
}

func TestSanitizeProductReplyRemovesRawCatalogue(t *testing.T) {
	raw := "Chào anh/chị, em là AnBQ.\n\nDạ em xin giới thiệu một số dịch vụ bên em ạ:\n" +
		"- Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider [easy_6d5n_cao_bang]: Loại tour: Easy Rider\n" +
		"Thời lượng: 6 Days 5 Nights\n\n### METADATA\n6 Day/ 5 Night\n### DAY 1\nHa Giang – Quan Ba"
	clean, hadRaw := sanitizeProductReply(raw)
	if !hadRaw {
		t.Fatal("raw catalogue block was not detected")
	}
	for _, bad := range []string{"###", "[easy_", "Loại tour:", "Thời lượng:", "METADATA", "DAY 1"} {
		if strings.Contains(clean, bad) {
			t.Fatalf("sanitized reply still contains %q: %s", bad, clean)
		}
	}
	if !strings.Contains(clean, "Chào anh/chị") {
		t.Fatalf("sanitizer removed the natural greeting: %s", clean)
	}
	if strings.Contains(clean, "Dạ em xin giới thiệu") {
		t.Fatalf("sanitizer kept the mechanical pitch intro: %s", clean)
	}
}

func TestProductPitchSentenceMatchesNaturalExample(t *testing.T) {
	product := store.Row{
		"name":        "Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider",
		"description": "Loại tour: Easy Rider\nThời lượng: 6 Days 5 Nights\n\n### METADATA\n...",
	}
	got := productPitchSentence([]store.Row{product}, "Vietnamese")
	want := "Em xin phép giới thiệu đến anh/chị dịch vụ tour du lịch bằng xe máy có tài xế riêng " +
		"khám phá tuyến Hà Giang - Cao Bằng, với lịch trình trọn vẹn kéo dài 6 ngày 5 đêm bên em ạ."
	if got != want {
		t.Fatalf("pitch = %q\nwant  %q", got, want)
	}

	english := productPitchSentence([]store.Row{product}, "English")
	if !strings.Contains(english, "We offer") || !strings.Contains(english, "6 days 5 nights") {
		t.Fatalf("English pitch = %q", english)
	}
	for _, leaked := range []string{"Em xin phép", "Bên em", "ngày", "đêm"} {
		if strings.Contains(english, leaked) {
			t.Fatalf("English pitch leaked Vietnamese %q: %s", leaked, english)
		}
	}
}

func TestStripGreetingPrefix(t *testing.T) {
	cases := []struct{ input, want string }{
		{"Hi, I’m AnBQ from Ha Giang Top Travel.\nThanks for asking.", "Thanks for asking."},
		{"Hi! The drive takes about 6 hours.", "The drive takes about 6 hours."},
		{"Chào anh/chị, em gửi báo giá ạ.", "em gửi báo giá ạ."},
		{"Dạ em chào anh/chị. Em gửi báo giá ạ.", "Em gửi báo giá ạ."},
		{"The drive takes about 6 hours.", "The drive takes about 6 hours."},
	}
	for _, test := range cases {
		if got := stripGreetingPrefix(test.input); got != test.want {
			t.Fatalf("stripGreetingPrefix(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestSelectRelevantProducts(t *testing.T) {
	products := []store.Row{
		{"name": "Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider", "code": "easy_6d5n_cao_bang"},
		{"name": "Ha Giang - Cao Bang 5 Days 4 Nights Easy Rider", "code": "easy_5d4n_cao_bang"},
		{"name": "Ha Giang Loop 4 Days 3 Nights Easy Rider", "code": "easy_4d3n"},
		{"name": "Ha Giang Loop 3 Days 2 Nights Car Tour", "code": "car_3d2n"},
	}
	got := selectRelevantProducts(products, "tôi muốn tour 3 ngày 2 đêm đi ô tô", 2)
	if len(got) != 2 || got[0]["name"] != "Ha Giang Loop 3 Days 2 Nights Car Tour" {
		t.Fatalf("car/duration selection = %#v", got)
	}
	got = selectRelevantProducts(products, "cao bang 6 ngày easy rider", 2)
	if len(got) != 2 || got[0]["name"] != "Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider" {
		t.Fatalf("cao bang/easy selection = %#v", got)
	}
}

func TestBuildSystemPromptSelectsRelevantProducts(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "prompt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-prompt', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	long := "Loại tour: Car\nThời lượng: 3 Days 2 Nights\n\n### METADATA\n" + strings.Repeat("itinerary ", 900)
	for index, name := range []string{
		"Ha Giang - Cao Bang 6 Days 5 Nights Easy Rider",
		"Ha Giang Loop 3 Days 2 Nights Car Tour",
		"Ha Giang Loop 4 Days 3 Nights Easy Rider",
	} {
		if _, err := db.CreateBotProduct("b1", store.ProductParams{
			Name: name, Code: "code" + string(rune('0'+index)), Kind: "tour", Description: long,
		}); err != nil {
			t.Fatal(err)
		}
	}
	brain := &Brain{DB: db}
	prompt := brain.buildSystemPrompt(store.Row{"id": "b1"}, map[string]features.Entry{},
		"tôi muốn tour 3 ngày 2 đêm đi ô tô")
	if !strings.Contains(prompt, "# DANH MỤC SẢN PHẨM") || !strings.Contains(prompt, "3 Days 2 Nights Car Tour") {
		t.Fatalf("prompt missing compact catalogue or relevant product:\n%s", prompt)
	}
	if runes := len([]rune(prompt)); runes > 8000 {
		t.Fatalf("system prompt runes = %d, want <= 8000 (all itineraries must not be sent)", runes)
	}
}

func TestDefaultAnBQProductsAppearInPrompt(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "anbq-prompt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'zalo', 'zca-js', 1, 'running', 'connected', 'zalo-anbq', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedDefaultAnBQProducts("b1"); err != nil {
		t.Fatal(err)
	}
	brain := &Brain{DB: db}
	prompt := brain.buildSystemPrompt(store.Row{"id": "b1"}, map[string]features.Entry{},
		"báo giá gói khởi đầu AnBQ")
	for _, want := range []string{"Gói Khởi đầu AnBQ", "300.000", "BẢNG GIÁ ANBQ"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if runes := len([]rune(prompt)); runes > 8000 {
		t.Fatalf("system prompt runes = %d, want <= 8000", runes)
	}
}

func TestBuildPrompt(t *testing.T) {
	brain := &Brain{}
	history := []store.Row{
		{"direction": "inbound", "body": "Chào em"},
		{"direction": "outbound", "source": "bot", "body": "Dạ em chào anh"},
	}
	prompt := brain.buildPrompt(nil, store.Row{"id": "c1"}, history, nil, "SYSTEM", "Vietnamese", nil)
	if !strings.Contains(prompt, "SYSTEM") || !strings.Contains(prompt, "Hội thoại:") ||
		!strings.HasSuffix(prompt, "Bot:") {
		t.Fatalf("unexpected prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Khách: Chào em") || !strings.Contains(prompt, "Bot: Dạ em chào anh") {
		t.Fatalf("missing transcript:\n%s", prompt)
	}
}

func TestBuildPromptTellsModelTheCurrentChannel(t *testing.T) {
	brain := &Brain{}
	prompt := brain.buildPrompt(store.Row{"platform": "whatsapp"},
		store.Row{"id": "c1", "platform": "whatsapp"}, nil, nil, "SYSTEM", "", nil)
	for _, want := range []string{"# KÊNH LIÊN HỆ", "qua WhatsApp", "Không hỏi lại số WhatsApp/điện thoại của khách"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("WhatsApp prompt missing %q:\n%s", want, prompt)
		}
	}

	prompt = brain.buildPrompt(store.Row{"platform": "messenger"},
		store.Row{"id": "c1", "platform": "messenger"}, nil, nil, "SYSTEM", "", nil)
	for _, want := range []string{"qua Messenger", "tài khoản Facebook/Messenger của khách"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("Messenger prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "số WhatsApp/điện thoại") {
		t.Fatalf("Messenger prompt must not forbid asking for WhatsApp:\n%s", prompt)
	}
}

func TestSmartChatPromptIncludesChannelContext(t *testing.T) {
	brain := &Brain{}
	resolved := map[string]features.Entry{"smart_chat": {Enabled: true}}
	prompt := brain.buildPrompt(store.Row{"platform": "whatsapp"},
		store.Row{"id": "c1", "platform": "whatsapp"}, nil, nil, "SYSTEM", "", resolved)
	for _, want := range []string{"PLAYBOOK TƯ VẤN", "# KÊNH LIÊN HỆ", "Không hỏi lại số WhatsApp/điện thoại"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("smart_chat prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestBuildPromptMultiSendJSONDirective(t *testing.T) {
	brain := &Brain{}
	resolved := map[string]features.Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"max_messages": "3"}},
	}
	prompt := brain.buildPrompt(nil, store.Row{"id": "c1"}, nil, nil, "SYSTEM", "", resolved)
	if !strings.Contains(prompt, "ĐỊNH DẠNG TRẢ LỜI") || !strings.Contains(prompt, `"messages"`) {
		t.Fatalf("json directive missing:\n%s", prompt)
	}

	legacy := map[string]features.Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"reply_format": "text"}},
	}
	prompt = brain.buildPrompt(nil, store.Row{"id": "c1"}, nil, nil, "SYSTEM", "", legacy)
	if !strings.Contains(prompt, "ĐỊNH DẠNG TRẢ LỜI") {
		t.Fatalf("json directive must be injected even with a legacy config:\n%s", prompt)
	}

	disabled := map[string]features.Entry{
		"multi_send": {Enabled: false},
	}
	prompt = brain.buildPrompt(nil, store.Row{"id": "c1"}, nil, nil, "SYSTEM", "", disabled)
	if strings.Contains(prompt, "ĐỊNH DẠNG TRẢ LỜI") {
		t.Fatalf("json directive injected while plugin is off:\n%s", prompt)
	}
}

func TestBuildPromptSkipsEmojiOnlyBotHistory(t *testing.T) {
	brain := &Brain{}
	history := []store.Row{
		{"direction": "outbound", "source": "bot", "body": "😊"},
		{"direction": "outbound", "source": "bot", "body": "Xin chào anh"},
		{"direction": "inbound", "source": "contact", "body": "Chào em"},
	}
	prompt := brain.buildPrompt(nil, store.Row{"id": "c1"}, history, nil, "SYSTEM", "", nil)
	if strings.Contains(prompt, "Bot: 😊") {
		t.Fatalf("emoji-only bot turn leaked into prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Bot: Xin chào anh") {
		t.Fatalf("text bot turn missing from prompt:\n%s", prompt)
	}
}

func TestMultiSendJSONPartsMergesEmojiOnlyBubble(t *testing.T) {
	brain := &Brain{}
	resolved := map[string]features.Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"max_messages": "3"}},
	}
	parts, ok := brain.multiSendJSONParts(resolved, `{"messages":[
		"Of course, Raphael!",
		"😊",
		"Would you like me to hold the date?"
	]}`)
	if !ok {
		t.Fatal("valid JSON plan was rejected")
	}
	if len(parts) != 2 || parts[0] != "Of course, Raphael! 😊" {
		t.Fatalf("parts = %v", parts)
	}
	if _, ok := brain.multiSendJSONParts(resolved, "not json"); ok {
		t.Fatal("invalid JSON plan should not be accepted")
	}
}

func TestFollowupBodyUnwrapsJSONPlan(t *testing.T) {
	cases := map[string]string{
		`{"messages":["Anh còn quan tâm chuyến đi không ạ?"]}`:       "Anh còn quan tâm chuyến đi không ạ?",
		`{"messages":["Dạ vâng","Anh cần em tư vấn thêm không ạ?"]}`: "Dạ vâng Anh cần em tư vấn thêm không ạ?",
		"Dạ em chào anh ạ.": "Dạ em chào anh ạ.",
	}
	for input, want := range cases {
		if got := followupBody(input); got != want {
			t.Fatalf("followupBody(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSplitReplyFallbackHonorsMaxAndEmoji(t *testing.T) {
	resolved := map[string]features.Entry{
		"multi_send": {Enabled: true, Config: map[string]any{
			"max_messages": "3", "delay_seconds": float64(0),
		}},
	}
	long := "Xin chào anh, em bên Peak Homestay đây ạ. Tour Hà Giang 3 ngày rất phù hợp với nhóm của anh. " +
		"Anh muốn khởi hành ngày nào và đi mấy người? Em có thể giữ chỗ và báo giá chi tiết cho anh ngay hôm nay."
	parts := splitReplyFallback(resolved, long)
	if len(parts) < 2 || len(parts) > 3 {
		t.Fatalf("fallback parts = %d, want 2-3", len(parts))
	}

	// max_messages=1 keeps a single bubble even for a long reply.
	single := map[string]features.Entry{
		"multi_send": {Enabled: true, Config: map[string]any{"max_messages": "1"}},
	}
	if got := splitReplyFallback(single, long); len(got) != 1 {
		t.Fatalf("max_messages=1 fallback = %d, want 1", len(got))
	}

	// A standalone emoji line is folded into a neighbouring text bubble.
	withEmoji := "Chào anh. 😊\nAnh muốn đi mấy ngày? Em tư vấn lịch trình phù hợp cho anh nhé."
	for _, part := range splitReplyFallback(resolved, withEmoji) {
		if !features.HasTextContent(part) {
			t.Fatalf("emoji-only bubble leaked: %q", part)
		}
	}
}
