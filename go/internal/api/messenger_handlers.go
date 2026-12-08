package api

// Messenger Graph configuration endpoints. These write the same files the
// webhook and worker already read:
//
//	data/bots/<instance>/data/messenger-graph.json          (page_id, verify_token, flags)
//	data/bots/<instance>/data/.messenger-graph.dpapi.json  (verify_token, app_secret, page_access_token)
//
// and mirror the app secret into the webhook secret store, which is what
// webhooks.Service.verify() uses for X-Hub-Signature-256.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

const messengerGraphBase = "https://graph.facebook.com/v23.0"

type messengerConfig struct {
	AppID           string
	PageID          string
	VerifyToken     string
	AppSecret       string
	PageAccessToken string
	PublicURL       string
}

func (a *App) messengerBot(c *Ctx) (string, store.Row, *apierr.Error) {
	bot, err := a.DB.GetBotRaw(c.Param("bot_id"))
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return "", nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if asString(bot["platform"]) != "messenger" {
		return "", nil, apierr.Raise("VALIDATION_PLATFORM_INVALID", nil)
	}
	if !c.IsAdmin() && asString(bot["owner_id"]) != asString(c.User["id"]) {
		return "", nil, apierr.Raise("FORBIDDEN", nil)
	}
	return asString(bot["instance_id"]), bot, nil
}

func (a *App) messengerDataDir(instanceID string) string {
	return filepath.Join(a.Settings.BotsDir, instanceID, "data")
}

func (a *App) messengerCallbackURL(instanceID string) string {
	base := strings.TrimRight(a.Settings.PublicWebhookBaseURL, "/")
	if base == "" {
		base = strings.TrimRight(a.Settings.PublicOrigin, "/")
	}
	return base + "/api/webhooks/messenger?instance_id=" + url.QueryEscape(instanceID)
}

func readMessengerJSON(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return map[string]any{}
	}
	return data
}

func unprotectMessengerValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "plain:") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "plain:"))
		if err != nil {
			return ""
		}
		return string(raw)
	}
	plain, err := secrets.Unprotect(value)
	if err != nil {
		return ""
	}
	return plain
}

func (a *App) readMessengerConfig(instanceID string) messengerConfig {
	dir := a.messengerDataDir(instanceID)
	plain := readMessengerJSON(filepath.Join(dir, "messenger-graph.json"))
	secret := readMessengerJSON(filepath.Join(dir, ".messenger-graph.dpapi.json"))
	config := messengerConfig{
		AppID:       asString(plain["app_id"]),
		PageID:      asString(plain["page_id"]),
		VerifyToken: asString(plain["verify_token"]),
		PublicURL:   asString(plain["public_url"]),
	}
	if config.VerifyToken == "" {
		config.VerifyToken = unprotectMessengerValue(asString(secret["verify_token"]))
	}
	config.AppSecret = unprotectMessengerValue(asString(secret["app_secret"]))
	config.PageAccessToken = unprotectMessengerValue(asString(secret["page_access_token"]))
	if config.AppSecret == "" {
		config.AppSecret = a.Secrets.GetWebhookSecret(instanceID, "messenger")
	}
	return config
}

func writeMessengerJSON(path string, value map[string]any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func (a *App) writeMessengerConfig(instanceID string, config messengerConfig) error {
	dir := a.messengerDataDir(instanceID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	plain := map[string]any{
		"app_id":            config.AppID,
		"page_id":           config.PageID,
		"verify_token":      config.VerifyToken,
		"enforce_signature": true,
		"auto_reply":        true,
		"natural_chat":      true,
		"public_url":        config.PublicURL,
	}
	if err := writeMessengerJSON(filepath.Join(dir, "messenger-graph.json"), plain); err != nil {
		return err
	}
	secretPath := filepath.Join(dir, ".messenger-graph.dpapi.json")
	existing := readMessengerJSON(secretPath)
	secret := map[string]any{}
	for key, value := range existing {
		secret[key] = value
	}
	for field, value := range map[string]string{
		"verify_token":      config.VerifyToken,
		"app_secret":        config.AppSecret,
		"page_access_token": config.PageAccessToken,
	} {
		if strings.TrimSpace(value) == "" {
			continue // keep the stored secret when the operator leaves the field blank
		}
		encoded, err := secrets.Protect(value)
		if err != nil {
			return err
		}
		secret[field] = encoded
	}
	if err := writeMessengerJSON(secretPath, secret); err != nil {
		return err
	}
	if strings.TrimSpace(config.AppSecret) != "" {
		if err := a.Secrets.SetWebhookSecret(instanceID, "messenger", config.AppSecret); err != nil {
			return err
		}
	}
	return nil
}

func randomMessengerToken() string {
	buffer := make([]byte, 24)
	if _, err := rand.Read(buffer); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(buffer)
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func (a *App) getMessengerConfig(c *Ctx) *apierr.Error {
	instanceID, _, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	config := a.readMessengerConfig(instanceID)
	if strings.TrimSpace(config.VerifyToken) == "" {
		config.VerifyToken = randomMessengerToken()
		if err := a.writeMessengerConfig(instanceID, config); err != nil {
			return apierr.Unexpected(err)
		}
	}
	callbackURL := a.messengerCallbackURL(instanceID)
	verifyToken := config.VerifyToken
	// When the shared Meta app is declared, show the app-level callback and
	// verify token so the operator registers one webhook for every Page.
	if global, hasGlobal, err := a.readFacebookAppSettings(); err == nil && hasGlobal &&
		strings.TrimSpace(global.AppID) != "" && a.Secrets != nil &&
		strings.TrimSpace(a.Secrets.GetFacebookAppSecret()) != "" {
		callbackURL = a.facebookAppCallbackURL()
		if strings.TrimSpace(global.VerifyToken) != "" {
			verifyToken = global.VerifyToken
		}
	}
	return c.respond(map[string]any{
		"callback_url":          callbackURL,
		"public_url":            config.PublicURL,
		"app_id":                config.AppID,
		"page_id":               config.PageID,
		"verify_token":          verifyToken,
		"has_app_secret":        strings.TrimSpace(config.AppSecret) != "",
		"has_page_access_token": strings.TrimSpace(config.PageAccessToken) != "",
		"enforce_signature":     true,
		"auto_reply":            true,
		"natural_chat":          true,
	})
}

// messengerPage is one Page returned by /me/accounts or derived from a Page token.
type messengerPage struct {
	ID    string
	Name  string
	Token string
}

// messengerPagesPayload is the browser-safe projection: id and name only, never
// the Page access token.
func messengerPagesPayload(pages []messengerPage) []any {
	out := make([]any, 0, len(pages))
	for _, page := range pages {
		out = append(out, map[string]any{"id": page.ID, "name": page.Name})
	}
	return out
}

// messengerTokenPage reports the Page behind a Page Access Token. Meta's /me
// returns the Page (with a category) for page tokens and the user otherwise.
func (a *App) messengerTokenPage(ctx context.Context, token string) (string, string, bool) {
	data, err := messengerGraph(ctx, http.MethodGet,
		messengerGraphBase+"/me?fields=id,name,category&access_token="+url.QueryEscape(token))
	if err != nil {
		return "", "", false
	}
	id := strings.TrimSpace(asString(data["id"]))
	category := strings.TrimSpace(asString(data["category"]))
	if id == "" || category == "" {
		return "", "", false
	}
	return id, strings.TrimSpace(asString(data["name"])), true
}

// messengerTokenKind asks Graph whether a token is a Page token, a User/Admin
// token, or could not be checked. Only a Page token can carry Messenger
// traffic; a User token is the one that lists Pages.
func (a *App) messengerTokenKind(ctx context.Context, token string) (kind, pageID, name string) {
	data, err := messengerGraph(ctx, http.MethodGet,
		messengerGraphBase+"/me?fields=id,name,category&access_token="+url.QueryEscape(token))
	if err != nil {
		// User tokens have no category field, so Graph rejects the request with
		// "nonexisting field (category)". That is a definitive user token, not
		// an unknown failure.
		if strings.Contains(strings.ToLower(err.Error()), "category") {
			return "user", "", ""
		}
		return "unknown", "", ""
	}
	id := strings.TrimSpace(asString(data["id"]))
	if id == "" {
		return "unknown", "", ""
	}
	name = strings.TrimSpace(asString(data["name"]))
	if strings.TrimSpace(asString(data["category"])) != "" {
		return "page", id, name
	}
	return "user", id, name
}

// listMessengerPages lists the Pages a User/System-User token manages. Graph
// paginates /me/accounts, so paging.next is followed with a hard cap: a token
// that manages a huge portfolio must not turn one dialog into hundreds of
// calls. A Graph error is returned to the caller instead of looking like an
// empty portfolio, which is what made expired tokens undiagnosable.
func (a *App) listMessengerPages(ctx context.Context, token string) ([]messengerPage, error) {
	next := messengerGraphBase + "/me/accounts?" + url.Values{
		"fields":       {"id,name,access_token"},
		"access_token": {token},
		"limit":        {"200"},
	}.Encode()
	pages := make([]messengerPage, 0, 25)
	seen := make(map[string]bool)
	for page := 0; next != "" && page < 10; page++ {
		data, err := messengerGraph(ctx, http.MethodGet, next)
		if err != nil {
			return nil, err
		}
		list, _ := data["data"].([]any)
		for _, item := range list {
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id := strings.TrimSpace(asString(row["id"]))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			pages = append(pages, messengerPage{
				ID:    id,
				Name:  asString(row["name"]),
				Token: strings.TrimSpace(asString(row["access_token"])),
			})
		}
		next = ""
		if paging, ok := data["paging"].(map[string]any); ok {
			next = strings.TrimSpace(asString(paging["next"]))
		}
	}
	return pages, nil
}

// facebookTokenInfo reports which account and app a token belongs to, plus its
// expiry, so the picker can show what it is about to use. Best effort: a token
// that cannot be introspected still lists Pages through the normal call.
func (a *App) facebookTokenInfo(ctx context.Context, token, appID, appSecret string) map[string]any {
	info := map[string]any{}
	if data, err := messengerGraph(ctx, http.MethodGet,
		messengerGraphBase+"/me?fields=id,name&access_token="+url.QueryEscape(token)); err == nil {
		info["owner_id"] = strings.TrimSpace(asString(data["id"]))
		info["owner_name"] = strings.TrimSpace(asString(data["name"]))
	}
	if appID == "" || appSecret == "" {
		return info
	}
	params := url.Values{
		"input_token":  {token},
		"access_token": {appID + "|" + appSecret},
	}
	data, err := messengerGraph(ctx, http.MethodGet, messengerGraphBase+"/debug_token?"+params.Encode())
	if err != nil {
		return info
	}
	row, ok := data["data"].(map[string]any)
	if !ok {
		return info
	}
	info["app_id"] = strings.TrimSpace(asString(row["app_id"]))
	info["is_valid"] = row["is_valid"] == true
	info["expires_at"] = row["expires_at"]
	return info
}

func (a *App) putMessengerConfig(c *Ctx) *apierr.Error {
	instanceID, bot, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	payload := c.Body()
	config := a.readMessengerConfig(instanceID)
	// When the shared Meta app is configured, a blank App ID/App Secret falls
	// back to it so a Page picked from the app card connects without retyping
	// the credentials. Per-bot values still win when present.
	global, hasGlobal, globalErr := a.readFacebookAppSettings()
	if globalErr != nil {
		return apierr.Unexpected(globalErr)
	}
	globalSecret := ""
	if a.Secrets != nil {
		globalSecret = strings.TrimSpace(a.Secrets.GetFacebookAppSecret())
	}
	// App ID is public and optional: it is stored for reference and for the
	// documented "App ID + App Secret + admin token" setup, but the older
	// Page-token-only connection keeps working when it is left blank.
	if value, ok := payload["app_id"]; ok {
		config.AppID = strings.TrimSpace(asString(value))
	} else if config.AppID == "" && hasGlobal {
		config.AppID = global.AppID
	}
	if value, ok := payload["page_id"]; ok {
		pageID := strings.TrimSpace(asString(value))
		if pageID != "" && !isDigits(pageID) {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
				"field": "page_id", "reason": "Page ID phải là dãy số của Fanpage",
			})
		}
		config.PageID = pageID
	}
	if value, ok := payload["verify_token"]; ok {
		config.VerifyToken = strings.TrimSpace(asString(value))
	} else if config.VerifyToken == "" && hasGlobal {
		config.VerifyToken = global.VerifyToken
	}
	if value, ok := payload["app_secret"]; ok {
		// A blank field means "keep the stored secret"; only replace it when
		// the operator types a new value.
		if trimmed := strings.TrimSpace(asString(value)); trimmed != "" {
			config.AppSecret = trimmed
		}
	} else if config.AppSecret == "" && globalSecret != "" {
		config.AppSecret = globalSecret
	}
	rejectedToken := ""
	pageTokenKind := ""
	if value, ok := payload["page_access_token"]; ok {
		if trimmed := strings.TrimSpace(asString(value)); trimmed != "" {
			// A Page token and a User/Admin token both fit the single dialog
			// field, but only a Page token can receive and send messages. Ask
			// Graph which one this is; when Graph cannot be reached keep the
			// old "save whatever was typed" behaviour.
			var tokenPageID string
			pageTokenKind, tokenPageID, _ = a.messengerTokenKind(c.R.Context(), trimmed)
			switch pageTokenKind {
			case "user":
				rejectedToken = "Token này là token quản trị (User token), không phải Page Access Token nên bot không thể nhận/gửi tin. Bấm \"Chọn Trang từ Ứng dụng Facebook\" để lấy Page token của Trang."
				if c.IsAdmin() && a.Secrets != nil {
					_ = a.Secrets.SetFacebookAdminToken(trimmed)
				}
			case "page":
				config.PageAccessToken = trimmed
				if strings.TrimSpace(config.PageID) == "" && tokenPageID != "" {
					config.PageID = tokenPageID
				}
			default:
				config.PageAccessToken = trimmed
			}
		}
	}
	if value, ok := payload["admin_token"]; ok {
		if trimmed := strings.TrimSpace(asString(value)); trimmed != "" && c.IsAdmin() && a.Secrets != nil {
			kind := pageTokenKind
			if trimmed != strings.TrimSpace(asString(payload["page_access_token"])) {
				kind, _, _ = a.messengerTokenKind(c.R.Context(), trimmed)
			}
			if kind == "user" {
				_ = a.Secrets.SetFacebookAdminToken(trimmed)
			}
		}
	}
	if strings.TrimSpace(config.VerifyToken) == "" {
		config.VerifyToken = randomMessengerToken()
	}
	pageToken := strings.TrimSpace(config.PageAccessToken)
	// The old Manager's dialog saved whatever the operator typed and left the
	// Graph checks to the explicit "Kiểm tra" / "Đăng ký webhook" buttons. Do
	// the same: never block a save on a Graph round-trip. A Page token alone is
	// enough to learn its Page ID, so fill it when the field is blank.
	if pageToken != "" && strings.TrimSpace(config.PageID) == "" {
		if pageID, _, ok := a.messengerTokenPage(c.R.Context(), pageToken); ok {
			config.PageID = pageID
		}
	}
	pageID := strings.TrimSpace(config.PageID)
	if pageID != "" && !isDigits(pageID) {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
			"field": "page_id", "reason": "Page ID phải là dãy số của Fanpage.",
		})
	}
	// The worker binds the Page after it verifies the token with Graph, so a
	// typed Page ID alone cannot reserve another owner's Page. Clearing the
	// config releases the previous binding.
	if pageID == "" && pageToken == "" {
		if botID := asString(bot["id"]); botID != "" {
			if a.Manager != nil {
				_, _ = a.Manager.StopBot(botID, true)
			}
			_ = a.DB.ReleasePlatformIdentitiesForBot(botID, "messenger", "page_cleared")
			_ = a.DB.ClearBotIdentityConflict(botID)
		}
	}
	// Changing Page ID while keeping the old token is no longer blocked here:
	// the old Manager saved whatever was typed and the "Kiểm tra Page / token"
	// button reports the mismatch before the operator relies on it.
	if err := a.writeMessengerConfig(instanceID, config); err != nil {
		return apierr.Unexpected(err)
	}
	// Keep the Page -> bot routing table in sync with what was saved so the
	// shared app webhook can deliver to this bot.
	botID := asString(bot["id"])
	_ = a.DB.DeleteMessengerPagesByBot(botID)
	if pageID != "" {
		steal := false
		if existing, ok, bindingErr := a.DB.MessengerPage(pageID); bindingErr == nil && ok &&
			existing.BotID != "" && existing.BotID != botID {
			steal = true
		}
		if !steal {
			_ = a.DB.UpsertMessengerPage(pageID, botID, instanceID, "")
		}
	}
	// A saved token also refreshes name/avatar of threads that arrived before
	// the token was fixed; without it only conversations with new traffic heal.
	if strings.TrimSpace(config.PageID) != "" && strings.TrimSpace(config.PageAccessToken) != "" && a.Webhooks != nil {
		go a.Webhooks.BackfillMessengerProfiles(instanceID)
	}
	if rejectedToken != "" {
		return c.respond(map[string]any{
			"ok":                    false,
			"error":                 rejectedToken,
			"hint":                  "Token quản trị đã được lưu để liệt kê Trang. Bấm Chọn Trang để lấy Page token.",
			"app_id":                config.AppID,
			"page_id":               config.PageID,
			"has_app_secret":        strings.TrimSpace(config.AppSecret) != "",
			"has_page_access_token": strings.TrimSpace(config.PageAccessToken) != "",
		})
	}
	return c.respond(map[string]any{
		"ok":                    true,
		"callback_url":          a.messengerCallbackURL(instanceID),
		"app_id":                config.AppID,
		"page_id":               config.PageID,
		"verify_token":          config.VerifyToken,
		"has_app_secret":        strings.TrimSpace(config.AppSecret) != "",
		"has_page_access_token": strings.TrimSpace(config.PageAccessToken) != "",
	})
}

// deleteMessengerConfig clears only this bot's Messenger files and webhook
// secret. Other bots keep their configuration.
func (a *App) deleteMessengerConfig(c *Ctx) *apierr.Error {
	instanceID, bot, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	botID := asString(bot["id"])
	// Stop the worker first so it cannot heartbeat the old Page back into the
	// identity table after the release below.
	if a.Manager != nil {
		_, _ = a.Manager.StopBot(botID, true)
	}
	dir := a.messengerDataDir(instanceID)
	_ = os.Remove(filepath.Join(dir, "messenger-graph.json"))
	_ = os.Remove(filepath.Join(dir, ".messenger-graph.dpapi.json"))
	_ = a.Secrets.SetWebhookSecret(instanceID, "messenger", "")
	_ = a.DB.ReleasePlatformIdentitiesForBot(botID, "messenger", "config_deleted")
	_ = a.DB.DeleteMessengerPagesByBot(botID)
	_ = a.DB.ClearBotIdentityConflict(botID)
	return c.respond(map[string]any{"ok": true})
}

func appsecretProof(secret, token string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

func messengerGraph(ctx context.Context, method, endpoint string) (map[string]any, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("Không gọi được Facebook Graph: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("Facebook Graph trả về dữ liệu không hợp lệ")
	}
	if response.StatusCode >= 400 || data["error"] != nil {
		return nil, fmt.Errorf("%s", messengerGraphError(data, response.StatusCode))
	}
	return data, nil
}

func messengerGraphError(data map[string]any, status int) string {
	if raw, ok := data["error"].(map[string]any); ok {
		message := strings.TrimSpace(asString(raw["message"]))
		code := asInt(raw["code"])
		subcode := asInt(raw["error_subcode"])
		prefix := ""
		switch {
		case code == 190 || code == 102 || subcode == 463:
			// Meta words this as "Application has been deleted" when the app
			// behind the token no longer exists; the old hint ("token thiếu
			// quyền") sent operators chasing permissions instead.
			prefix = "Meta App/Token không hợp lệ hoặc đã bị xóa. "
		case code == 100:
			prefix = "PSID/Page không khớp với token. "
		}
		if message == "" && code == 0 {
			return fmt.Sprintf("Facebook Graph trả về HTTP %d", status)
		}
		detail := fmt.Sprintf("%s%s (code=%d", prefix, message, code)
		if subcode != 0 {
			detail += fmt.Sprintf(", subcode=%d", subcode)
		}
		return detail + fmt.Sprintf(", HTTP %d)", status)
	}
	return fmt.Sprintf("Facebook Graph trả về HTTP %d", status)
}

// messengerWebhookFields matches the old Manager's subscription list so edits,
// reactions, reads and deliveries reach the bot, not only plain messages.
var messengerWebhookFields = []string{
	"call_permission_reply",
	"calls",
	"message_deliveries",
	"message_echoes",
	"message_edits",
	"message_reactions",
	"message_reads",
	"messages",
	"messaging_customer_information",
	"messaging_postbacks",
}

func (a *App) testMessenger(c *Ctx) *apierr.Error {
	instanceID, _, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	config := a.readMessengerConfig(instanceID)
	token := strings.TrimSpace(config.PageAccessToken)
	if token == "" {
		return c.respond(map[string]any{"ok": false, "error": "Chưa có Page Access Token."})
	}
	pageID := strings.TrimSpace(config.PageID)
	appID := strings.TrimSpace(config.AppID)
	secret := strings.TrimSpace(config.AppSecret)

	// Look up a node with the token itself. Deliberately no appsecret_proof:
	// a Page token is valid even when the App Secret is wrong, and adding the
	// proof here made a working Page token look like a permission failure.
	lookup := func(target string) (string, string, error) {
		params := url.Values{"fields": {"id,name"}, "access_token": {token}}
		data, err := messengerGraph(c.R.Context(), http.MethodGet,
			messengerGraphBase+"/"+url.PathEscape(target)+"?"+params.Encode())
		if err != nil {
			return "", "", err
		}
		return strings.TrimSpace(asString(data["id"])), strings.TrimSpace(asString(data["name"])), nil
	}

	var tokenInfo map[string]any

	// debug_token tells us the token type, owning app and expiry without
	// requiring pages_read_engagement. It needs the app access token, so it is
	// best effort: a wrong or rotated App Secret must not make a working Page
	// token look broken, because save/login only needs the Page token itself.
	if appID != "" && secret != "" {
		params := url.Values{
			"input_token":  {token},
			"access_token": {appID + "|" + secret},
		}
		if data, err := messengerGraph(c.R.Context(), http.MethodGet, messengerGraphBase+"/debug_token?"+params.Encode()); err == nil {
			if info, ok := data["data"].(map[string]any); ok {
				tokenInfo = info
				if valid, ok := info["is_valid"].(bool); ok && !valid {
					return c.respond(map[string]any{
						"ok":         false,
						"error":      "Token không hợp lệ hoặc đã hết hạn.",
						"hint":       "Tạo Page Access Token mới (System User trong Meta Business Suite) rồi dán vào ô Page Access Token.",
						"token_info": info,
						"mode":       "unknown",
					})
				}
			}
		}
	}

	// Identify the node behind the token with the same check the save path
	// uses, so "Kiểm tra" and "Xác nhận & đăng nhập" agree on what is stored.
	mode, tokenID, tokenName := a.messengerTokenKind(c.R.Context(), token)

	// Mode 1: Page Access Token. It belongs to exactly one Page, so validate
	// that Page directly instead of asking for pages_show_list.
	if mode == "page" {
		target := pageID
		if target == "" {
			target = tokenID
		}
		if target == "" {
			return c.respond(map[string]any{
				"ok":    false,
				"error": "Không xác định được Page của token.",
				"hint":  "Nhập Page ID hoặc dán Page Access Token đúng Page.",
				"mode":  "page",
			})
		}
		id, name, err := lookup(target)
		if err != nil {
			return c.respond(map[string]any{
				"ok":         false,
				"error":      fmt.Sprintf("Token thuộc Page %s, không đọc được Page %s: %s", tokenID, target, err.Error()),
				"hint":       "Nhập đúng Page ID hoặc dán Page Access Token của Page đang cấu hình.",
				"token_id":   tokenID,
				"token_name": tokenName,
				"mode":       "page",
				"token_info": tokenInfo,
			})
		}
		return c.respond(map[string]any{
			"ok":         true,
			"mode":       "page",
			"page":       map[string]any{"id": id, "name": name},
			"token_info": tokenInfo,
		})
	}

	// Mode 2: User/System-User token. It may read the Page directly or list
	// Pages through /me/accounts. Neither path requires pages_read_engagement
	// just to prove the token works.
	if pageID != "" {
		if id, name, err := lookup(pageID); err == nil {
			return c.respond(map[string]any{
				"ok":         true,
				"mode":       "user",
				"page":       map[string]any{"id": id, "name": name},
				"token_info": tokenInfo,
			})
		}
		pages, listErr := a.listMessengerPages(c.R.Context(), token)
		if listErr == nil {
			for _, page := range pages {
				if page.ID == pageID {
					return c.respond(map[string]any{
						"ok":         true,
						"mode":       "user",
						"page":       map[string]any{"id": page.ID, "name": page.Name},
						"token_info": tokenInfo,
					})
				}
			}
			return c.respond(map[string]any{
				"ok":         false,
				"error":      fmt.Sprintf("Token quản lý %d Trang nhưng không có Page %s.", len(pages), pageID),
				"hint":       "Chọn đúng Trang hoặc dùng Page Access Token của Trang đó.",
				"mode":       "user",
				"pages":      messengerPagesPayload(pages),
				"token_info": tokenInfo,
			})
		}
		return c.respond(map[string]any{
			"ok":         false,
			"error":      listErr.Error(),
			"hint":       "User token không đọc được Page này. Cần quyền pages_read_engagement, hoặc dán trực tiếp Page Access Token.",
			"mode":       "user",
			"token_info": tokenInfo,
		})
	}

	pages, err := a.listMessengerPages(c.R.Context(), token)
	if err != nil {
		return c.respond(map[string]any{
			"ok":         false,
			"error":      err.Error(),
			"hint":       "User token cần quyền pages_show_list. Nếu bạn có Page Access Token, dán trực tiếp vào ô Page Access Token.",
			"mode":       "user",
			"token_info": tokenInfo,
		})
	}
	if len(pages) == 0 {
		return c.respond(map[string]any{
			"ok":         false,
			"error":      "Token không quản lý Trang nào.",
			"hint":       "Kiểm tra quyền pages_show_list hoặc dán Page Access Token.",
			"mode":       "user",
			"token_info": tokenInfo,
		})
	}
	return c.respond(map[string]any{
		"ok":         true,
		"mode":       "user",
		"page":       map[string]any{"id": pages[0].ID, "name": pages[0].Name},
		"pages":      messengerPagesPayload(pages),
		"token_info": tokenInfo,
	})
}

func (a *App) subscribeMessenger(c *Ctx) *apierr.Error {
	instanceID, _, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	config := a.readMessengerConfig(instanceID)
	if config.PageID == "" || strings.TrimSpace(config.PageAccessToken) == "" {
		return c.respond(map[string]any{"ok": false, "error": "Cần Page ID và Page Access Token để đăng ký webhook."})
	}
	params := url.Values{
		"access_token":      {config.PageAccessToken},
		"subscribed_fields": {strings.Join(messengerWebhookFields, ",")},
	}
	result, err := messengerGraph(c.R.Context(), http.MethodPost,
		messengerGraphBase+"/"+url.PathEscape(config.PageID)+"/subscribed_apps?"+params.Encode())
	if err != nil {
		return c.respond(map[string]any{"ok": false, "error": err.Error()})
	}
	return c.respond(map[string]any{"ok": true, "result": result})
}

// resolveMessengerPages mirrors the old "Lấy Page ID + token" action: with a
// User/System User token that has pages_show_list it lists the Pages and their
// Page tokens via /me/accounts.
func (a *App) resolveMessengerPages(c *Ctx) *apierr.Error {
	instanceID, _, apiErr := a.messengerBot(c)
	if apiErr != nil {
		return apiErr
	}
	config := a.readMessengerConfig(instanceID)
	requestToken := strings.TrimSpace(asString(c.Body()["page_access_token"]))
	token := requestToken
	if token == "" {
		token = config.PageAccessToken
	}
	if token == "" {
		return c.respond(map[string]any{"ok": false, "error": "Cần Page Access Token hoặc token quản trị (User token) để dò Page."})
	}

	found, listErr := a.listMessengerPages(c.R.Context(), token)
	if len(found) == 0 {
		// The operator pasted a Page Access Token: it cannot list pages, but
		// /me tells us exactly which Page it belongs to. The old bot accepted a
		// Page token directly, so do the same instead of failing the button.
		if pageID, name, ok := a.messengerTokenPage(c.R.Context(), token); ok {
			found = []messengerPage{{ID: pageID, Name: name, Token: token}}
		}
	}
	if len(found) == 0 {
		errorText := "Không đọc được Page từ token này."
		if listErr != nil {
			errorText = listErr.Error()
		}
		return c.respond(map[string]any{
			"ok":    false,
			"error": errorText,
			"hint":  "Kiểm tra token còn hạn và có quyền pages_show_list (nếu là User token), hoặc dán thẳng Page Access Token của Fanpage.",
		})
	}

	pages := make([]any, 0, len(found))
	for _, page := range found {
		entry := map[string]any{
			"id":   page.ID,
			"name": page.Name,
		}
		// Only echo a page token when the caller supplied the token in this
		// request. A stored token must not be turned into page credentials for
		// whoever happens to hold the browser session.
		if requestToken != "" {
			entry["access_token"] = page.Token
		}
		pages = append(pages, entry)
	}
	return c.respond(map[string]any{"ok": true, "pages": pages})
}
