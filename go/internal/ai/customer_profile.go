package ai

// Customer addressing: infer a customer's gender once from the platform name
// and avatar, store it in the shared CRM profile, and give the model the name +
// pronoun to use instead of a bare "anh/chị".

import (
	"context"
	"os"
	"strings"
	"unicode"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/media"
	"botcontrolplane/internal/store"
)

// DetectGender asks the model for one of male/female/other. The avatar is sent
// as an image block when it is a remote URL or a local chat_media file; if the
// provider cannot take images the call falls back to the name-only prompt.
func (b *Brain) DetectGender(ctx context.Context, name, avatar string) (string, error) {
	prompt := "Bạn là bộ nhận diện giới tính cho khách hàng. Dựa vào tên và ảnh đại diện " +
		"(nếu có), hãy trả về DUY NHẤT một trong ba từ: male, female, other. " +
		"male = nam, female = nữ, other = không đủ chắc chắn hoặc giới tính khác. " +
		"Không giải thích, không thêm chữ nào khác.\n\n" +
		"Tên khách: " + defaultText(name, "(không rõ)")
	input := any(prompt)
	if block := b.avatarImageBlock(avatar); block != nil {
		input = visionInput(prompt, []map[string]any{block})
	}
	text, _, _, err := b.callProviderInput(ctx, input)
	if err != nil && input != any(prompt) {
		text, _, _, err = b.oneShot(ctx, prompt)
	}
	if err != nil {
		return "", err
	}
	return normalizeGender(text), nil
}

// avatarImageBlock turns a remote avatar URL or a local chat_media reference
// into the input_image block shape used by visionInput.
func (b *Brain) avatarImageBlock(avatar string) map[string]any {
	value := strings.TrimSpace(avatar)
	if value == "" {
		return nil
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return map[string]any{
			"data_url": value, "mime": "", "detail": "low", "label": "Ảnh đại diện khách:",
		}
	}
	reference := value
	if index := strings.Index(reference, "chat_media/"); index >= 0 {
		reference = reference[index:]
	}
	path := media.Resolve(b.Root, reference)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 || len(raw) > visionMaxSourceBytes {
		return nil
	}
	dataURL, mime := imageDataURL(raw)
	if dataURL == "" {
		return nil
	}
	return map[string]any{
		"data_url": dataURL, "mime": mime, "detail": "low", "label": "Ảnh đại diện khách:",
	}
}

// normalizeGender accepts the model's word (or a short sentence) and maps it to
// the profile enum. "female" is checked before "male" because it contains it.
func normalizeGender(value string) string {
	text := strings.ToLower(strings.TrimSpace(value))
	switch {
	case strings.Contains(text, "female"), strings.Contains(text, "nữ"), text == "nu":
		return "female"
	case strings.Contains(text, "male"), strings.Contains(text, "nam"):
		return "male"
	case text == "":
		return ""
	default:
		return "other"
	}
}

// ensureContactGender fills the shared CRM identity and infers gender once. A
// checked marker is stored even for "other" so a weak avatar/name is not sent
// to the model on every reply.
func (b *Brain) ensureContactGender(ctx context.Context, bot, conversation store.Row,
	resolved map[string]features.Entry) {

	entry, ok := resolved["customer_addressing"]
	if !ok || !entry.Enabled || b.DB == nil {
		return
	}
	ownerID := jsonx.AsString(bot["owner_id"])
	platform := strings.TrimSpace(jsonx.AsString(conversation["platform"]))
	contactID := jsonx.AsString(conversation["contact_id"])
	if ownerID == "" || contactID == "" {
		return
	}
	name := strings.TrimSpace(jsonx.AsString(conversation["contact_name"]))
	avatar := strings.TrimSpace(jsonx.AsString(conversation["contact_avatar"]))
	profile, err := b.DB.GetContactProfile(ownerID, platform, contactID)
	if err != nil {
		return
	}
	// Copy the platform identity into the shared CRM only when a field is
	// actually missing, so a normal reply does not write the profile row.
	needIdentity := false
	if profile == nil {
		needIdentity = name != "" || avatar != ""
	} else {
		if name != "" && strings.TrimSpace(jsonx.AsString(profile["display_name"])) == "" {
			needIdentity = true
		}
		if avatar != "" && strings.TrimSpace(jsonx.AsString(profile["avatar"])) == "" {
			needIdentity = true
		}
	}
	if needIdentity {
		_ = b.DB.UpsertContactIdentity(ownerID, platform, contactID, name, avatar)
		profile, err = b.DB.GetContactProfile(ownerID, platform, contactID)
		if err != nil {
			return
		}
	}
	gender := ""
	checked := ""
	if profile != nil {
		gender = strings.TrimSpace(jsonx.AsString(profile["gender"]))
		checked = strings.TrimSpace(jsonx.AsString(profile["gender_checked_at"]))
		if name == "" {
			name = strings.TrimSpace(jsonx.AsString(profile["display_name"]))
		}
		if avatar == "" {
			avatar = strings.TrimSpace(jsonx.AsString(profile["avatar"]))
		}
	}
	if gender != "" || checked != "" {
		return
	}
	if name == "" && avatar == "" {
		return
	}
	if !configBool(entry.Config, "use_avatar", true) {
		avatar = ""
	}
	detected, err := b.DetectGender(ctx, name, avatar)
	if err != nil {
		return
	}
	gender = normalizeGender(detected)
	if gender == "" {
		gender = "other"
	}
	_ = b.DB.SetContactGender(ownerID, platform, contactID, gender, jsonx.Now())
}

// contactAddressingContext is the prompt block that tells the model the
// customer's name and the pronoun to use. It reads the shared profile so a
// manual gender edit in the customer panel applies to every bot immediately.
func (b *Brain) contactAddressingContext(bot, conversation store.Row,
	resolved map[string]features.Entry) string {

	entry, ok := resolved["customer_addressing"]
	if !ok || !entry.Enabled || b.DB == nil {
		return ""
	}
	ownerID := jsonx.AsString(bot["owner_id"])
	platform := strings.TrimSpace(jsonx.AsString(conversation["platform"]))
	contactID := jsonx.AsString(conversation["contact_id"])
	if ownerID == "" || contactID == "" {
		return ""
	}
	profile, err := b.DB.GetContactProfile(ownerID, platform, contactID)
	if err != nil {
		return ""
	}
	name := ""
	gender := ""
	countryCode := ""
	notes := ""
	if profile != nil {
		name = strings.TrimSpace(jsonx.AsString(profile["display_name"]))
		gender = strings.TrimSpace(jsonx.AsString(profile["gender"]))
		countryCode = strings.TrimSpace(jsonx.AsString(profile["country"]))
		notes = strings.TrimSpace(jsonx.AsString(profile["notes"]))
	}
	if name == "" {
		name = strings.TrimSpace(jsonx.AsString(conversation["contact_name"]))
	}
	if name == "" && gender == "" && notes == "" {
		return ""
	}
	genderLabel := "chưa rõ"
	address := "bạn"
	switch gender {
	case "male":
		genderLabel, address = "nam", "anh"
	case "female":
		genderLabel, address = "nữ", "chị"
	case "other":
		genderLabel, address = "khác", "bạn"
	}
	if gender == "" && strings.TrimSpace(jsonx.AsString(entry.Config["fallback"])) == "anh_chi" {
		address = "anh/chị"
	}
	givenName := preferredCustomerName(name, countryCode)
	addressText := address
	if givenName != "" {
		addressText += " " + givenName
	}
	var prompt strings.Builder
	prompt.WriteString("# THÔNG TIN KHÁCH HÀNG\n")
	prompt.WriteString("Tên đầy đủ: ")
	prompt.WriteString(defaultText(name, "(chưa có)"))
	prompt.WriteString("\n")
	if givenName != "" {
		prompt.WriteString("Tên nên gọi: ")
		prompt.WriteString(givenName)
		prompt.WriteString("\n")
	}
	prompt.WriteString("Giới tính: ")
	prompt.WriteString(genderLabel)
	prompt.WriteString("\n")
	prompt.WriteString("Cách xưng hô gợi ý: ")
	prompt.WriteString(addressText)
	prompt.WriteString("\n")
	if notes != "" {
		prompt.WriteString("Ghi chú khách hàng: ")
		prompt.WriteString(truncateRunes(notes, 500))
		prompt.WriteString("\n")
	}
	prompt.WriteString("- Chỉ gọi tên riêng, không gọi cả họ và tên.\n")
	prompt.WriteString("- Nếu Ghi chú khách hàng hoặc phần TÓM TẮT HỘI THOẠI (nếu có) có cách xưng hô ưu tiên, dùng đúng cách đó; ưu tiên yêu cầu đó hơn gợi ý ở trên.\n")
	prompt.WriteString("- Nếu chưa chắc tên riêng hoặc cách gọi phù hợp với quốc gia/ngôn ngữ, hỏi khách một lần rồi dùng.\n")
	prompt.WriteString("- Nếu khách yêu cầu đổi cách xưng hô hoặc giới tính, dùng đúng yêu cầu đó từ tin nhắn này trở đi.\n")
	prompt.WriteString("- Không tự đoán lại giới tính khi đã có thông tin ở trên.")
	return prompt.String()
}

// preferredCustomerName returns the given name the bot should use by default.
// East Asian and Vietnamese names put the family name first, so the last token
// is the given name; most other countries put it first. When the country is
// unknown and the name has no Vietnamese diacritics, return "" and let the
// model decide instead of risking the family name.
func preferredCustomerName(fullName, countryCode string) string {
	fields := nameTokens(fullName)
	if len(fields) == 0 {
		return ""
	}
	if len(fields) == 1 {
		return displayGivenName(fields[0])
	}
	code := strings.ToUpper(strings.TrimSpace(countryCode))
	if hasVietnameseDiacritics(fullName) {
		return displayGivenName(fields[len(fields)-1])
	}
	if code == "" {
		return ""
	}
	if familyNameFirstCountry(code) {
		return displayGivenName(fields[len(fields)-1])
	}
	return displayGivenName(fields[0])
}

func familyNameFirstCountry(code string) bool {
	switch code {
	case "VN", "CN", "JP", "KR", "KP", "TW", "HK", "MO":
		return true
	default:
		return false
	}
}

func nameTokens(value string) []string {
	fields := strings.Fields(strings.TrimSpace(value))
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		for _, r := range field {
			if unicode.IsLetter(r) {
				out = append(out, field)
				break
			}
		}
	}
	return out
}

func hasVietnameseDiacritics(value string) bool {
	const letters = "ăâđêôơưáàảãạắằẳẵặấầẩẫậéèẻẽẹếềểễệíìỉĩịóòỏõọốồổỗộớờởỡợúùủũụứừửữựýỳỷỹỵ"
	return strings.ContainsAny(strings.ToLower(value), letters)
}

func displayGivenName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value != strings.ToUpper(value) {
		return value
	}
	runes := []rune(strings.ToLower(value))
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}
