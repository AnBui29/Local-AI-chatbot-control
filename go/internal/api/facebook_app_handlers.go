package api

// System-wide Meta (Facebook) app configuration. The operator declares App ID,
// App Secret and an admin token once; every Messenger channel then shares the
// same app and webhook, and only picks a Page.

import (
	"net/http"
	"net/url"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

func (a *App) facebookAppCallbackURL() string {
	base := strings.TrimRight(a.Settings.PublicWebhookBaseURL, "/")
	if base == "" {
		base = strings.TrimRight(a.Settings.PublicOrigin, "/")
	}
	return base + "/api/webhooks/messenger/app"
}

func (a *App) readFacebookAppSettings() (store.FacebookAppSettings, bool, error) {
	return a.DB.GetFacebookAppSettings()
}

func (a *App) facebookAppView(settings store.FacebookAppSettings) map[string]any {
	appSecret := ""
	adminToken := ""
	if a.Secrets != nil {
		appSecret = a.Secrets.GetFacebookAppSecret()
		adminToken = a.Secrets.GetFacebookAdminToken()
	}
	return map[string]any{
		"app_id":           settings.AppID,
		"verify_token":     settings.VerifyToken,
		"callback_url":     a.facebookAppCallbackURL(),
		"has_app_secret":   strings.TrimSpace(appSecret) != "",
		"has_admin_token":  strings.TrimSpace(adminToken) != "",
		"configured":       strings.TrimSpace(settings.AppID) != "" && strings.TrimSpace(appSecret) != "",
		"webhook_verified": strings.TrimSpace(settings.VerifyToken) != "",
	}
}

func (a *App) getFacebookApp(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	settings, found, err := a.readFacebookAppSettings()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		settings = store.FacebookAppSettings{}
	}
	if strings.TrimSpace(settings.VerifyToken) == "" {
		settings.VerifyToken = randomMessengerToken()
		if err := a.DB.SaveFacebookAppSettings(settings); err != nil {
			return apierr.Unexpected(err)
		}
	}
	return c.respond(a.facebookAppView(settings))
}

func (a *App) putFacebookApp(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	settings, found, err := a.readFacebookAppSettings()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		settings = store.FacebookAppSettings{}
	}
	payload := c.Body()
	if value, ok := payload["app_id"]; ok {
		appID := strings.TrimSpace(asString(value))
		if appID != "" && !isDigits(appID) {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
				"field": "app_id", "reason": "App ID phải là dãy số trong Meta App → Cài đặt → Thông tin cơ bản.",
			})
		}
		settings.AppID = appID
	}
	if value, ok := payload["verify_token"]; ok {
		settings.VerifyToken = strings.TrimSpace(asString(value))
	}
	if strings.TrimSpace(settings.VerifyToken) == "" {
		settings.VerifyToken = randomMessengerToken()
	}
	if a.Secrets == nil {
		return apierr.Raise("INTERNAL_ERROR", nil)
	}
	if value := strings.TrimSpace(asString(payload["app_secret"])); value != "" {
		if err := a.Secrets.SetFacebookAppSecret(value); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if value := strings.TrimSpace(asString(payload["admin_token"])); value != "" {
		if err := a.Secrets.SetFacebookAdminToken(value); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if err := a.DB.SaveFacebookAppSettings(settings); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(a.facebookAppView(settings))
}

// testFacebookApp validates the stored admin token by asking Meta which Pages
// it manages. It does not change any Page binding.
func (a *App) testFacebookApp(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	token := ""
	if a.Secrets != nil {
		token = strings.TrimSpace(a.Secrets.GetFacebookAdminToken())
	}
	if token == "" {
		return c.respond(map[string]any{"ok": false, "error": "Chưa có token người quản trị."})
	}
	pages, listErr := a.listMessengerPages(c.R.Context(), token)
	if len(pages) == 0 {
		if pageID, name, ok := a.messengerTokenPage(c.R.Context(), token); ok {
			pages = []messengerPage{{ID: pageID, Name: name}}
		}
	}
	if len(pages) == 0 {
		errorText := "Không đọc được Page từ token này."
		if listErr != nil {
			errorText = listErr.Error()
		}
		return c.respond(map[string]any{
			"ok":    false,
			"error": errorText,
			"hint":  "Kiểm tra token còn hạn và có quyền pages_show_list, pages_messaging, pages_manage_metadata.",
		})
	}
	items := make([]any, 0, len(pages))
	for _, page := range pages {
		items = append(items, map[string]any{"id": page.ID, "name": page.Name})
	}
	return c.respond(map[string]any{"ok": true, "count": len(items), "pages": items})
}

// listFacebookPages returns the Pages the shared admin token manages. Page
// access tokens stay on the server; the picker only needs id and name.
func (a *App) listFacebookPages(c *Ctx) *apierr.Error {
	if !a.canEditBots(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản này không có quyền thêm kênh.",
		})
	}
	token := strings.TrimSpace(asString(c.Body()["admin_token"]))
	source := "request"
	if token == "" && a.Secrets != nil {
		token = strings.TrimSpace(a.Secrets.GetFacebookAdminToken())
		source = "stored"
	}
	if token == "" {
		return c.respond(map[string]any{
			"ok":    false,
			"error": "Chưa có token quản trị. Nhập token quản trị của ứng dụng Facebook.",
		})
	}
	appID := strings.TrimSpace(asString(c.Body()["app_id"]))
	appSecret := strings.TrimSpace(asString(c.Body()["app_secret"]))
	if settings, found, err := a.readFacebookAppSettings(); err == nil && found {
		if appID == "" {
			appID = strings.TrimSpace(settings.AppID)
		}
	}
	if a.Secrets != nil && appSecret == "" {
		appSecret = strings.TrimSpace(a.Secrets.GetFacebookAppSecret())
	}
	pages, listErr := a.listMessengerPages(c.R.Context(), token)
	fallbackUsed := false
	if len(pages) == 0 {
		if pageID, name, ok := a.messengerTokenPage(c.R.Context(), token); ok {
			pages = []messengerPage{{ID: pageID, Name: name}}
			fallbackUsed = true
		}
	}
	if len(pages) == 0 && listErr != nil {
		return c.respond(map[string]any{
			"ok":    false,
			"error": listErr.Error(),
			"hint":  "Token có thể đã hết hạn, thuộc ứng dụng khác, hoặc thiếu quyền pages_show_list.",
			"token": a.facebookTokenInfo(c.R.Context(), token, appID, appSecret),
		})
	}
	items := make([]any, 0, len(pages))
	for _, page := range pages {
		items = append(items, map[string]any{
			"id":        page.ID,
			"name":      page.Name,
			"has_token": page.Token != "" || fallbackUsed,
		})
	}
	tokenInfo := a.facebookTokenInfo(c.R.Context(), token, appID, appSecret)
	tokenInfo["source"] = source
	if fallbackUsed {
		tokenInfo["page_token"] = true
	}
	return c.respond(map[string]any{"ok": true, "items": items, "token": tokenInfo})
}

// subscribeMessengerPage registers the app webhook fields for one Page.
func (a *App) subscribeMessengerPage(c *Ctx, config messengerConfig) error {
	params := url.Values{
		"access_token":      {config.PageAccessToken},
		"subscribed_fields": {strings.Join(messengerWebhookFields, ",")},
	}
	_, err := messengerGraph(c.R.Context(), http.MethodPost,
		messengerGraphBase+"/"+url.PathEscape(config.PageID)+"/subscribed_apps?"+params.Encode())
	return err
}

// connectFacebookPage binds one Page to an existing Messenger bot using the
// shared app credentials. The Page token is fetched server-side from the admin
// token, so it never reaches the browser.
func (a *App) connectFacebookPage(c *Ctx) *apierr.Error {
	instanceID, bot, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	pageID := strings.TrimSpace(asString(c.Body()["page_id"]))
	if pageID == "" || !isDigits(pageID) {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
			"field": "page_id", "reason": "Chọn một Trang Facebook hợp lệ.",
		})
	}
	settings, found, err := a.readFacebookAppSettings()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		settings = store.FacebookAppSettings{}
	}
	// The dialog can supply credentials directly; blank fields fall back to the
	// bot's saved Messenger config first, then the shared app card, so a Page
	// picked in the dialog connects without retyping a stored App Secret.
	current := a.readMessengerConfig(instanceID)
	adminToken := strings.TrimSpace(asString(c.Body()["admin_token"]))
	appSecret := strings.TrimSpace(asString(c.Body()["app_secret"]))
	appID := strings.TrimSpace(asString(c.Body()["app_id"]))
	if appSecret == "" {
		appSecret = strings.TrimSpace(current.AppSecret)
	}
	if appID == "" {
		appID = strings.TrimSpace(current.AppID)
	}
	if a.Secrets != nil {
		if adminToken == "" {
			adminToken = strings.TrimSpace(a.Secrets.GetFacebookAdminToken())
		}
		if appSecret == "" {
			appSecret = strings.TrimSpace(a.Secrets.GetFacebookAppSecret())
		}
	}
	if appID == "" {
		appID = strings.TrimSpace(settings.AppID)
	}
	if appSecret == "" || adminToken == "" {
		return c.respond(map[string]any{
			"ok":    false,
			"error": "Cần App Secret và token quản trị. Nhập ngay trong hộp Cấu hình Messenger.",
		})
	}
	botID := asString(bot["id"])
	if binding, ok, err := a.DB.MessengerPage(pageID); err != nil {
		return apierr.Unexpected(err)
	} else if ok && binding.BotID != "" && binding.BotID != botID {
		other, _ := a.DB.GetBotRaw(binding.BotID)
		if other != nil && asString(other["deleted_at"]) == "" {
			return c.respond(map[string]any{
				"ok":    false,
				"error": "Trang này đã được kết nối cho một bot khác.",
			})
		}
	}
	listed, listErr := a.listMessengerPages(c.R.Context(), adminToken)
	pages := listed
	if len(pages) == 0 {
		if singleID, singleName, ok := a.messengerTokenPage(c.R.Context(), adminToken); ok {
			pages = []messengerPage{{ID: singleID, Name: singleName, Token: adminToken}}
		}
	}
	if len(pages) == 0 && listErr != nil {
		return c.respond(map[string]any{
			"ok":    false,
			"error": listErr.Error(),
			"hint":  "Token có thể đã hết hạn hoặc thiếu quyền pages_show_list.",
		})
	}
	var chosen *messengerPage
	for index := range pages {
		if pages[index].ID == pageID {
			chosen = &pages[index]
			break
		}
	}
	if chosen == nil {
		return c.respond(map[string]any{
			"ok":    false,
			"error": "Token người quản trị không quản lý Trang này.",
			"hint":  "Kiểm tra Trang đã được nối vào ứng dụng Meta và token có quyền pages_show_list.",
		})
	}
	verifyToken := strings.TrimSpace(settings.VerifyToken)
	if verifyToken == "" {
		verifyToken = randomMessengerToken()
	}
	config := current
	config.AppID = appID
	config.PageID = chosen.ID
	config.PageAccessToken = chosen.Token
	config.AppSecret = appSecret
	config.VerifyToken = verifyToken
	if err := a.writeMessengerConfig(instanceID, config); err != nil {
		return apierr.Unexpected(err)
	}
	if err := a.DB.UpsertMessengerPage(chosen.ID, botID, instanceID, chosen.Name); err != nil {
		return apierr.Unexpected(err)
	}
	// An admin connecting a Page also completes the shared app card, so the
	// app-level webhook has the same secret and verify token.
	if c.IsAdmin() && a.Secrets != nil {
		settings.AppID = appID
		settings.VerifyToken = verifyToken
		if err := a.DB.SaveFacebookAppSettings(settings); err != nil {
			return apierr.Unexpected(err)
		}
		if err := a.Secrets.SetFacebookAppSecret(appSecret); err != nil {
			return apierr.Unexpected(err)
		}
		if len(listed) > 0 {
			if err := a.Secrets.SetFacebookAdminToken(adminToken); err != nil {
				return apierr.Unexpected(err)
			}
		}
	}
	subscribeErr := a.subscribeMessengerPage(c, config)
	if a.Webhooks != nil && strings.TrimSpace(config.PageAccessToken) != "" {
		go a.Webhooks.BackfillMessengerProfiles(instanceID)
	}
	result := map[string]any{
		"ok":      true,
		"page":    map[string]any{"id": chosen.ID, "name": chosen.Name},
		"page_id": chosen.ID,
	}
	if subscribeErr != nil {
		result["subscribed"] = false
		result["subscribe_error"] = subscribeErr.Error()
	} else {
		result["subscribed"] = true
	}
	return c.respond(result)
}
