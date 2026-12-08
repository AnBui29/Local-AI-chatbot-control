package api

import (
	"encoding/json"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/countries"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// profileOwner returns the owner whose CRM record this conversation belongs to.
// Admins can inspect another user's bot, but the record must stay attached to
// the bot owner rather than the admin.
func (a *App) profileOwner(conversation store.Row) string {
	if bot, err := a.DB.GetBot(jsonx.AsString(conversation["bot_id"])); err == nil && bot != nil {
		if owner := jsonx.AsString(bot["owner_id"]); owner != "" {
			return owner
		}
	}
	return jsonx.AsString(conversation["owner_id"])
}

func phoneFromContactID(contactID string) string {
	value := contactID
	if index := strings.Index(value, "@"); index > 0 {
		value = value[:index]
	}
	digits := make([]rune, 0, len(value))
	for _, char := range value {
		if char >= '0' && char <= '9' {
			digits = append(digits, char)
		}
	}
	number := string(digits)
	if strings.HasPrefix(number, "84") && len(number) >= 10 {
		number = "0" + number[2:]
	}
	return number
}

func (a *App) contactProfilePayload(ownerID string, conversation store.Row, profile store.Row) map[string]any {
	displayName := jsonx.AsString(conversation["contact_name"])
	phone := phoneFromContactID(jsonx.AsString(conversation["contact_id"]))
	avatar := jsonx.AsString(conversation["contact_avatar"])
	email, gender, address, country, notes := "", "", "", "", ""
	age := 0
	labelCodes := []string{}
	labelNames := []string{}
	saved := profile != nil
	if profile != nil {
		displayName = jsonx.AsString(profile["display_name"])
		phone = jsonx.AsString(profile["phone"])
		email = jsonx.AsString(profile["email"])
		gender = jsonx.AsString(profile["gender"])
		age = asInt(profile["age"])
		avatar = jsonx.AsString(profile["avatar"])
		address = jsonx.AsString(profile["address"])
		country = jsonx.AsString(profile["country"])
		notes = jsonx.AsString(profile["notes"])
		if raw := jsonx.AsString(profile["tags_json"]); raw != "" {
			_ = json.Unmarshal([]byte(raw), &labelCodes)
		}
		if names, err := a.DB.CustomerLabelNamesForCodes(ownerID, labelCodes); err == nil {
			labelNames = names
		}
	}
	return map[string]any{
		"contact_id":   jsonx.AsString(conversation["contact_id"]),
		"platform":     jsonx.AsString(conversation["platform"]),
		"display_name": displayName,
		"phone":        phone,
		"email":        email,
		"gender":       gender,
		"age":          age,
		"avatar":       avatar,
		"address":      address,
		"country":      country,
		"notes":        notes,
		"tags":         labelNames,
		"label_codes":  labelCodes,
		"label_names":  labelNames,
		"saved":        saved,
	}
}

func (a *App) getContactProfile(c *Ctx) *apierr.Error {
	conversation, apiErr := a.conversationOrError(c)
	if apiErr != nil {
		return apiErr
	}
	ownerID := a.profileOwner(conversation)
	if ownerID == "" {
		ownerID = asString(c.User["id"])
	}
	profile, err := a.DB.GetContactProfile(ownerID, jsonx.AsString(conversation["platform"]),
		jsonx.AsString(conversation["contact_id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(a.contactProfilePayload(ownerID, conversation, profile))
}

func (a *App) patchContactProfile(c *Ctx) *apierr.Error {
	conversation, apiErr := a.conversationOrError(c)
	if apiErr != nil {
		return apiErr
	}
	if apiErr := a.requireConversationWriteScope(c, conversation); apiErr != nil {
		return apiErr
	}
	ownerID := a.profileOwner(conversation)
	if ownerID == "" {
		ownerID = asString(c.User["id"])
	}
	profile, apiErr := a.parseContactProfile(ownerID, c.Body())
	if apiErr != nil {
		return apiErr
	}
	platform := jsonx.AsString(conversation["platform"])
	contactID := jsonx.AsString(conversation["contact_id"])
	saved, err := a.DB.SaveContactProfile(ownerID, platform, contactID, profile)
	if err != nil {
		return apierr.Unexpected(err)
	}
	// The inbox header/list reads the conversation mirror, so keep the two in
	// sync when the operator edits the CRM name or avatar.
	if _, err := a.DB.Exec("UPDATE conversations SET contact_name = ?, contact_avatar = NULLIF(?, '') WHERE id = ?",
		profile.DisplayName, profile.Avatar, jsonx.AsString(conversation["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	conversation["contact_name"] = profile.DisplayName
	conversation["contact_avatar"] = profile.Avatar
	botID := jsonx.AsString(conversation["bot_id"])
	a.Hub.Publish("conversation.updated", &botID, "info", map[string]any{
		"conversation_id": jsonx.AsString(conversation["id"]),
		"contact_name":    profile.DisplayName,
		"contact_avatar":  profile.Avatar,
	})
	return c.respond(a.contactProfilePayload(ownerID, conversation, saved))
}

func (a *App) parseContactProfile(ownerID string, payload map[string]any) (store.ContactProfile, *apierr.Error) {
	if len(payload) == 0 {
		return store.ContactProfile{}, apierr.Raise("VALIDATION_BODY_EMPTY", nil)
	}
	known := map[string]bool{
		"display_name": true, "phone": true, "email": true, "gender": true,
		"age": true, "avatar": true, "address": true, "country": true, "notes": true,
		"tags": true, "labels": true, "label_codes": true,
	}
	for key := range payload {
		if !known[key] {
			return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": key})
		}
	}
	text := func(key string) (string, *apierr.Error) {
		value, present := payload[key]
		if !present || value == nil {
			return "", nil
		}
		typed, ok := value.(string)
		if !ok {
			return "", apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": key})
		}
		return strings.TrimSpace(typed), nil
	}
	displayName, apiErr := text("display_name")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	phone, apiErr := text("phone")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	email, apiErr := text("email")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	gender, apiErr := text("gender")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	avatar, apiErr := text("avatar")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	address, apiErr := text("address")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	country, apiErr := text("country")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	country = strings.ToUpper(country)
	if country != "" {
		if _, ok := countries.ByCode(country); !ok {
			return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "country"})
		}
	}
	notes, apiErr := text("notes")
	if apiErr != nil {
		return store.ContactProfile{}, apiErr
	}
	if len([]rune(displayName)) > 120 || len([]rune(phone)) > 40 || len([]rune(email)) > 160 ||
		len([]rune(avatar)) > 2000 || len([]rune(address)) > 300 || len([]rune(notes)) > 2000 {
		return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "profile"})
	}
	if email != "" && (!strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n")) {
		return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "email"})
	}
	switch gender {
	case "", "male", "female", "other":
	default:
		return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "gender"})
	}
	age := 0
	if value, present := payload["age"]; present && value != nil {
		typed, ok := value.(float64)
		if !ok || typed < 0 || typed > 120 || typed != float64(int(typed)) {
			return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "age"})
		}
		age = int(typed)
	}
	rawLabels := []string{}
	for _, key := range []string{"label_codes", "tags", "labels"} {
		value, present := payload[key]
		if !present || value == nil {
			continue
		}
		switch typed := value.(type) {
		case []any:
			for _, item := range typed {
				text, ok := item.(string)
				if !ok {
					return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": key})
				}
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					rawLabels = append(rawLabels, trimmed)
				}
			}
		case string:
			for _, item := range strings.Split(typed, ",") {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					rawLabels = append(rawLabels, trimmed)
				}
			}
		default:
			return store.ContactProfile{}, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": key})
		}
		break
	}
	if len(rawLabels) > 50 {
		return store.ContactProfile{}, apierr.Raise("LABEL_NAME_INVALID", map[string]any{"field": "labels"})
	}
	for _, label := range rawLabels {
		if len([]rune(label)) > 40 {
			return store.ContactProfile{}, apierr.Raise("LABEL_NAME_INVALID", map[string]any{"field": "labels"})
		}
	}
	// Labels are owner-scoped now: resolve names/codes before writing stable
	// codes. Unknown values are rejected instead of becoming free-form tags.
	if len(rawLabels) > 0 {
		resolved, err := a.DB.ResolveCustomerLabelCodes(ownerID, rawLabels)
		if err != nil {
			return store.ContactProfile{}, customerLabelError(err)
		}
		rawLabels = resolved
	}
	tagsJSON, err := json.Marshal(rawLabels)
	if err != nil {
		return store.ContactProfile{}, apierr.Unexpected(err)
	}
	return store.ContactProfile{
		DisplayName: displayName,
		Phone:       phone,
		Email:       email,
		Gender:      gender,
		Age:         age,
		Avatar:      avatar,
		Address:     address,
		Country:     country,
		Notes:       notes,
		TagsJSON:    string(tagsJSON),
	}, nil
}

func (a *App) conversationOrError(c *Ctx) (store.Row, *apierr.Error) {
	conversationID := c.Param("conversation_id")
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return nil, apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	return conversation, nil
}

func (a *App) conversationSuggestions(c *Ctx) *apierr.Error {
	conversation, apiErr := a.conversationOrError(c)
	if apiErr != nil {
		return apiErr
	}
	bot, err := a.DB.GetBot(jsonx.AsString(conversation["bot_id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	enabled := false
	if bot != nil && a.Features != nil && a.DB.AISuiteEntitled(jsonx.AsString(bot["owner_id"])) {
		entry, ok := a.Features.ResolveForBot(jsonx.AsString(bot["plugins_json"]))["reply_suggestions"]
		enabled = ok && entry.Enabled
	}
	row, err := a.DB.GetReplySuggestions(jsonx.AsString(conversation["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	suggestions := []string{}
	sourceMessageID, provider, createdAt := "", "", ""
	if row != nil {
		sourceMessageID = jsonx.AsString(row["source_message_id"])
		provider = jsonx.AsString(row["provider"])
		createdAt = jsonx.AsString(row["created_at"])
		if raw := jsonx.AsString(row["suggestions_json"]); raw != "" {
			_ = json.Unmarshal([]byte(raw), &suggestions)
		}
	}
	return c.respond(map[string]any{
		"suggestions":       suggestions,
		"source_message_id": sourceMessageID,
		"provider":          provider,
		"created_at":        createdAt,
		"enabled":           enabled,
		"cost":              features.PluginTokenCost("reply_suggestions"),
	})
}
