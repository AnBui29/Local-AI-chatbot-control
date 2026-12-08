package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/instancecfg"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
	"botcontrolplane/internal/zalobot"
)

var (
	errSecretStoreUnavailable = errors.New("plugin secret store is not configured")
	errSecretStoreVerify      = errors.New("plugin secret did not round-trip through the secret store")
)

func featureDict(manifest features.Manifest) map[string]any {
	schema := map[string]any{}
	for key, spec := range manifest.ConfigSchema {
		entry := map[string]any{"type": spec.Type, "default": spec.Default}
		if spec.Style != "" {
			entry["style"] = spec.Style
		}
		if spec.Label != "" {
			entry["label"] = spec.Label
		}
		if spec.Min != nil {
			entry["min"] = *spec.Min
		}
		if spec.Max != nil {
			entry["max"] = *spec.Max
		}
		if len(spec.Options) > 0 {
			entry["options"] = spec.Options
		}
		if spec.Secret {
			entry["secret"] = true
			// Never publish a secret default or a previous value to the UI.
			entry["default"] = ""
		}
		schema[key] = entry
	}
	tokenCost := features.ManifestTokenCost(manifest)
	return map[string]any{
		"code": manifest.Code,
		"name": manifest.Name,
		// Every plugin publishes its description so the operator can see what it
		// does, whether it is a free code plugin or a paid AI plugin.
		"description":     manifest.Description,
		"icon":            manifest.Icon,
		"group":           manifest.Group,
		"order":           manifest.Order,
		"default_enabled": manifest.DefaultEnabled,
		"always_on":       manifest.AlwaysOn,
		"recommended":     manifest.Recommended,
		"kind":            manifest.Kind,
		"token_cost":      tokenCost,
		"runtime":         manifest.Runtime,
		"hooks":           manifest.Hooks,
		"priority":        manifest.Priority,
		"timeout_ms":      manifest.TimeoutMS,
		"failure_policy":  manifest.FailurePolicy,
		"api_version":     manifest.APIVersion,
		"config_version":  manifest.ConfigVersion,
		"bindings":        manifest.Bindings,
		"entitlement":     entitlementFor(manifest.Code),
		"config_schema":   schema,
	}
}

func manifestSupportsPlatform(manifest features.Manifest, platformName string) bool {
	if len(manifest.Platforms) == 0 {
		return true
	}
	for _, candidate := range manifest.Platforms {
		if strings.EqualFold(candidate, platformName) {
			return true
		}
	}
	return false
}

func entitlementFor(code string) string {
	if features.IsSuite(code) {
		return "suite"
	}
	return "basic"
}

func (a *App) listFeatures(c *Ctx) *apierr.Error {
	items := []any{}
	for _, manifest := range a.Features.Load() {
		items = append(items, featureDict(manifest))
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

// --- bots -----------------------------------------------------------------

func (a *App) listBots(c *Ctx) *apierr.Error {
	filter := store.BotFilter{
		Platform:       c.Query("platform"),
		ActivityStatus: c.Query("activity_status"),
		LoginStatus:    c.Query("login_status"),
		Query:          c.Query("q"),
	}
	if !c.IsAdmin() {
		filter.AccessUserID = asString(c.User["id"])
		filter.AccessUsername = asString(c.User["username"])
	}
	bots, err := a.DB.ListBots(filter)
	if err != nil {
		return apierr.Unexpected(err)
	}
	// One aggregate query for every bot instead of four per bot (the list was
	// the slowest API call on installs with many bots).
	summaries, err := a.DB.ListBotSummaries()
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]any, 0, len(bots))
	for _, bot := range bots {
		summary := a.publicBot(bot, c.IsAdmin())
		row := summaries[asString(bot["id"])]
		summary["active_conversations"] = row.Conversations
		summary["unread_count"] = row.Unread
		summary["pending_messages"] = row.Pending
		summary["pending_message_count"] = row.Pending
		summary["last_inbound_at"] = row.LastInboundAt
		summary["last_error"] = nil
		if asString(bot["platform"]) == "zalo" {
			summary["zalo_token_configured"] = a.Secrets != nil &&
				a.Secrets.InstanceSecretConfigured(asString(bot["instance_id"]), secrets.ZaloBotTokenField)
		}
		items = append(items, summary)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) getBot(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil || asString(bot["deleted_at"]) != "" {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	detail, err := a.botSummary(bot, c.IsAdmin())
	if err != nil {
		return apierr.Unexpected(err)
	}
	raw, err := a.DB.GetBotRaw(botID)
	if err != nil || raw == nil {
		return apierr.Unexpected(err)
	}
	detail["transport"] = raw["transport"]
	identityPayload, conflictPayload, err := a.botIdentityPayload(botID, c.IsAdmin())
	if err != nil {
		return apierr.Unexpected(err)
	}
	detail["identity"] = identityPayload
	detail["identity_conflict"] = conflictPayload
	if c.IsAdmin() {
		detail["worker_port"] = raw["worker_port"]
	}
	priority := []any{}
	if encoded := asString(raw["provider_priority"]); encoded != "" {
		_ = json.Unmarshal([]byte(encoded), &priority)
	}
	detail["provider_priority"] = priority
	webhookPath := "/api/webhooks/" + asString(bot["platform"])
	if asString(bot["platform"]) == "messenger" {
		webhookPath += "?instance_id=" + url.QueryEscape(asString(bot["instance_id"]))
	}
	detail["webhook_url"] = a.Settings.PublicWebhookBaseURL + webhookPath
	loginMode := strings.ToLower(strings.TrimSpace(asString(bot["login_mode"])))
	if loginMode == "" {
		loginMode = "qr"
	}
	detail["login_mode"] = loginMode
	detail["zalo_token_configured"] = asString(bot["platform"]) == "zalo" && a.Secrets != nil &&
		a.Secrets.InstanceSecretConfigured(asString(bot["instance_id"]), secrets.ZaloBotTokenField)
	paths := map[string]any{"auth_dir": "auth", "log_dir": "logs", "media_dir": "data/chat_media"}
	if config := a.readBotJSON(asString(bot["instance_id"])); config != nil {
		if saved, ok := config["paths"].(map[string]any); ok {
			if value := asString(saved["auth_dir"]); value != "" {
				paths["auth_dir"] = value
			}
			if value := asString(saved["log_dir"]); value != "" {
				paths["log_dir"] = value
			}
		}
	}
	detail["paths"] = paths
	if c.IsAdmin() {
		detail["ports"] = map[string]any{"worker": raw["worker_port"]}
	}
	// qr_ttl_seconds is not a column: patchBot persists it into the instance's
	// bot.json, so read it back instead of reporting a hard-coded default.
	qrTTL := 120
	if config := a.readBotJSON(asString(bot["instance_id"])); config != nil {
		if saved := asInt(config["qr_ttl_seconds"]); saved > 0 {
			qrTTL = saved
		}
	}
	detail["qr_ttl_seconds"] = qrTTL
	if c.Query("include_prompt") == "1" {
		detail["prompt"] = a.readPrompt(asString(bot["instance_id"]))
	} else {
		detail["prompt"] = ""
	}
	payload := map[string]any{"updated_at": jsonx.Now()}
	for key, value := range detail {
		payload[key] = value
	}
	return c.respond(payload)
}

func (a *App) createBot(c *Ctx) *apierr.Error {
	if !a.canEditBots(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con không có quyền tạo bot.",
		})
	}
	payload := c.Body()
	platformName := strings.ToLower(strings.TrimSpace(firstString(payload, "platform")))
	if platformName != "zalo" && platformName != "messenger" && platformName != "whatsapp" {
		return apierr.Raise("VALIDATION_PLATFORM_INVALID", nil)
	}
	name, nameOK := normalizeBotName(firstString(payload, "name"))
	if !nameOK {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{
			"field": "name", "max": 20,
			"reason": "Tên bot 1-20 ký tự, chỉ gồm chữ, số, khoảng trắng và - _ . & '",
		})
	}
	if !asBool(payload["terms_accepted"]) {
		return apierr.Raise("BOT_CONSENT_REQUIRED", map[string]any{
			"field":  "terms_accepted",
			"reason": "Bạn phải đọc và đồng ý điều khoản sử dụng (mục chống spam) trước khi tạo bot.",
		})
	}
	if !asBool(payload["business_account"]) {
		return apierr.Raise("BOT_CONSENT_REQUIRED", map[string]any{
			"field":  "business_account",
			"reason": "Bạn phải cam kết kết nối bằng tài khoản kinh doanh, không dùng tài khoản cá nhân.",
		})
	}
	if platformName == "messenger" && !asBool(payload["messenger_24h"]) {
		return apierr.Raise("BOT_CONSENT_REQUIRED", map[string]any{
			"field":  "messenger_24h",
			"reason": "Bạn phải xác nhận quy định 24 giờ của Messenger trước khi tạo bot.",
		})
	}
	ownerRaw, err := a.DB.GetUserRaw(asString(c.User["id"]))
	if err != nil || ownerRaw == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if c.IsAdmin() {
		requestedOwner := strings.TrimSpace(firstString(payload, "owner_id"))
		if requestedOwner != "" && requestedOwner != asString(c.User["id"]) {
			candidate, err := a.DB.GetUserRaw(requestedOwner)
			if err != nil {
				return apierr.Unexpected(err)
			}
			if candidate == nil || asString(candidate["status"]) != "active" {
				return apierr.Raise("USER_NOT_FOUND", nil)
			}
			ownerRaw = candidate
		}
	}
	// WhatsApp moved from the Node WPPConnect bridge to the GOWA gateway. Keep
	// accepting the legacy transport name for bots created before the switch.
	expected := map[string]string{"zalo": "zca-js", "messenger": "graph", "whatsapp": "gowa"}[platformName]
	transport := strings.TrimSpace(firstString(payload, "transport"))
	if transport == "" {
		transport = expected
	}
	if platformName == "whatsapp" && transport == "wppconnect" {
		transport = "gowa"
	}
	if transport != expected {
		return apierr.Raise("VALIDATION_TRANSPORT_MISMATCH", nil)
	}
	if asString(ownerRaw["role"]) != "admin" {
		decision, quotaErr := a.DB.CanCreateBot(asString(ownerRaw["id"]), platformName)
		if quotaErr != nil {
			return apierr.Unexpected(quotaErr)
		}
		if !decision.Allowed {
			detail := map[string]any{
				"platform":         platformName,
				"limit":            decision.Limit,
				"used":             decision.Used,
				"scope":            decision.Scope,
				"extra_bot_price":  store.ExtraBotPriceVND,
				"extra_bot_tokens": store.ExtraBotSlotTokens,
				"extra_bot_days":   store.ExtraBotSlotDays,
			}
			if decision.Scope == "custom" {
				detail["message"] = "Tài khoản đã dùng hết hạn mức bot được cấp. Mua thêm bot với 3.000 token/bot (30 ngày) để tiếp tục."
			} else {
				detail["message"] = "Tài khoản đã đạt giới hạn bot của gói. Mua thêm bot với 3.000 token/bot (30 ngày) để tiếp tục."
			}
			return apierr.Raise("BOT_QUOTA_REACHED", detail)
		}
	}
	if asString(ownerRaw["role"]) != "admin" {
		// Soft-deleted bots keep their rows, so cap create/delete churn per
		// hour instead of letting a client fill the table and the bots dir.
		recent, countErr := a.DB.Count(
			"SELECT COUNT(*) AS c FROM bots WHERE owner_id = ? AND created_at >= ?",
			asString(ownerRaw["id"]), time.Now().UTC().Add(-time.Hour).Format(jsonx.TimeFormat))
		if countErr != nil {
			return apierr.Unexpected(countErr)
		}
		if recent >= 30 {
			return apierr.Raise("BOT_CREATE_RATE_LIMITED", map[string]any{"limit": 30, "window": "1h"})
		}
	}
	proxyID := strings.TrimSpace(asString(payload["proxy_id"]))
	if proxyID == "" {
		return apierr.Raise("PROXY_REQUIRED", map[string]any{
			"message": "Chọn proxy đã xác minh trước khi tạo bot.",
		})
	}
	proxyRecord, proxyFound, proxyErr := a.DB.GetProxy(asString(ownerRaw["id"]), proxyID)
	if proxyErr != nil {
		return apierr.Unexpected(proxyErr)
	}
	if !proxyFound || proxyRecord.Status != "verified" {
		return apierr.Raise("PROXY_REQUIRED", map[string]any{
			"message": "Proxy đã chọn chưa được xác minh. Vào Cài đặt → Proxy để kiểm tra lại.",
		})
	}
	instanceID, botID, apiErr := a.nextBotIdentity(asString(ownerRaw["id"]), asString(ownerRaw["username"]), platformName)
	if apiErr != nil {
		return apiErr
	}
	var requestedPort *int
	if c.IsAdmin() {
		if rawPort, ok := payload["worker_port"]; ok && rawPort != nil && asString(rawPort) != "" {
			port := asInt(rawPort)
			if port == 0 {
				return apierr.Raise("PORT_IN_USE", map[string]any{"reason": "worker_port phải là số nguyên"})
			}
			requestedPort = &port
		}
	}
	workerPort, apiErr := a.allocateWorkerPort(platformName, requestedPort)
	if apiErr != nil {
		return apiErr
	}
	priority := payload["provider_priority"]
	if priority == nil {
		priority = []any{1, 2, 3, 4}
	}
	encodedPriority, err := json.Marshal(priority)
	if err != nil {
		return apierr.Unexpected(err)
	}
	now := jsonx.Now()
	aiEnabled := 0
	expiresAt := ""
	if asString(ownerRaw["role"]) != "admin" {
		expiresAt = time.Now().UTC().AddDate(0, 0, store.BotLifetimeDays).Format(jsonx.TimeFormat)
	}
	insertSQL := "INSERT INTO bots (id, name, platform, transport, enabled, activity_status, " +
		"login_status, instance_id, auth_dir, worker_port, proxy_id, provider_priority, owner_id, ai_enabled, persona, knowledge, created_at, updated_at, expires_at) " +
		"VALUES (?, ?, ?, ?, 0, 'disabled', 'logged_out', ?, 'auth', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	var insertErr error
	for attempt := 0; attempt < 5; attempt++ {
		_, insertErr = a.DB.Exec(insertSQL,
			botID, name, platformName, transport, instanceID, workerPort, proxyID, string(encodedPriority),
			asString(ownerRaw["id"]), aiEnabled, defaultTrainingPersona, defaultTrainingKnowledge, now, now, expiresAt)
		if insertErr == nil {
			break
		}
		// Two concurrent creates can pass the port check and then collide on the
		// unique index; retry with the next free port instead of returning 500.
		if !strings.Contains(strings.ToLower(insertErr.Error()), "unique") {
			break
		}
		next, apiErr := a.allocateWorkerPort(platformName, nil)
		if apiErr != nil {
			return apiErr
		}
		workerPort = next
	}
	if insertErr != nil {
		return apierr.Unexpected(insertErr)
	}
	if err := a.DB.EnsureBotConfigs(botID); err != nil {
		return apierr.Unexpected(err)
	}
	if err := a.DB.SeedDefaultAnBQProducts(botID); err != nil {
		return apierr.Unexpected(err)
	}
	document := instancecfg.DefaultDocument(instancecfg.BotDefaults{
		InstanceID:  instanceID,
		Name:        name,
		Platform:    platformName,
		Transport:   transport,
		LoginStatus: "logged_out",
		OwnerID:     asString(ownerRaw["id"]),
		AuthDir:     "auth",
		Enabled:     false,
		WorkerPort:  workerPort,
	})
	document["owner_username"] = asString(ownerRaw["username"])
	document["ai_message_quota_used"] = 0
	document["ai_provider_priority"] = priority
	if err := a.writeBotJSON(instanceID, document, false); err != nil {
		return apierr.Unexpected(err)
	}
	instanceDir := filepath.Join(a.Settings.BotsDir, instanceID)
	if err := instancecfg.EnsureInstanceLayout(instanceDir, a.Settings.Root, document); err != nil {
		return apierr.Unexpected(err)
	}
	a.Hub.Publish("bot.created", &botID, "info", map[string]any{"instance_id": instanceID})
	created, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	payloadOut := map[string]any{"updated_at": now}
	for key, value := range created {
		payloadOut[key] = value
	}
	return c.respondStatus(201, payloadOut)
}

func (a *App) extendBot(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil || asString(bot["deleted_at"]) != "" {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	expiresAt, err := a.DB.ExtendBotExpiry(botID, store.BotLifetimeDays)
	if err != nil {
		if err == store.ErrNotFound {
			return apierr.Raise("BOT_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	a.audit("bot.extended", fmt.Sprintf("Gia hạn bot %q thêm %d ngày.", asString(bot["name"]), store.BotLifetimeDays), botID)
	updated, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"expires_at": expiresAt, "bot": updated})
}

func (a *App) patchBot(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	payload := c.Body()
	if _, ok := payload["instance_id"]; ok {
		return apierr.Raise("FORBIDDEN", nil)
	}
	if _, ok := payload["owner_id"]; ok {
		return apierr.Raise("FORBIDDEN", nil)
	}
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if name, ok := payload["name"]; ok {
		value, nameOK := normalizeBotName(asString(name))
		if !nameOK {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{
				"field": "name", "max": 20,
				"reason": "Tên bot 1-20 ký tự, chỉ gồm chữ, số, khoảng trắng và - _ . & '",
			})
		}
		if _, err := a.DB.Exec("UPDATE bots SET name = ?, updated_at = ? WHERE id = ?", value, jsonx.Now(), botID); err != nil {
			return apierr.Unexpected(err)
		}
	}
	updates := map[string]any{}
	if rawProxy, ok := payload["proxy_id"]; ok {
		proxyID := strings.TrimSpace(asString(rawProxy))
		if proxyID == "" {
			return apierr.Raise("PROXY_REQUIRED", map[string]any{
				"message": "Bot phải được gán proxy đã xác minh.",
			})
		}
		record, found, proxyErr := a.DB.GetProxy(asString(bot["owner_id"]), proxyID)
		if proxyErr != nil {
			return apierr.Unexpected(proxyErr)
		}
		if !found || record.Status != "verified" {
			return apierr.Raise("PROXY_REQUIRED", map[string]any{
				"message": "Proxy đã chọn chưa được xác minh.",
			})
		}
		changed := asString(bot["proxy_id"]) != proxyID
		if changed {
			switch asString(bot["activity_status"]) {
			case "running", "starting", "stopping":
				return apierr.Raise("BOT_MUST_STOP", map[string]any{
					"message": "Tắt bot trước khi đổi proxy.",
				})
			}
		}
		if _, err := a.DB.Exec("UPDATE bots SET proxy_id = ?, updated_at = ? WHERE id = ?",
			proxyID, jsonx.Now(), botID); err != nil {
			return apierr.Unexpected(err)
		}
		updates["proxy_id"] = proxyID
	}
	if rawPort, ok := payload["worker_port"]; ok {
		if !c.IsAdmin() {
			return apierr.Raise("FORBIDDEN", nil)
		}
		port := asInt(rawPort)
		if port == 0 {
			return apierr.Raise("PORT_IN_USE", map[string]any{"reason": "worker_port phải là số nguyên"})
		}
		if apiErr := a.assertPortAvailable(port, botID); apiErr != nil {
			return apiErr
		}
		if _, err := a.DB.Exec("UPDATE bots SET worker_port = ?, updated_at = ? WHERE id = ?", port, jsonx.Now(), botID); err != nil {
			return apierr.Unexpected(err)
		}
		updates["ports.worker"] = port
	}
	if ttl, ok := payload["qr_ttl_seconds"]; ok {
		if asInt(ttl) == 0 {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "qr_ttl_seconds"})
		}
		updates["qr_ttl_seconds"] = asInt(ttl)
	}
	if priority, ok := payload["provider_priority"]; ok {
		items, isList := priority.([]any)
		if !isList || len(items) == 0 {
			return apierr.Raise("VALIDATION_PROVIDER_PRIORITY_INVALID", nil)
		}
		encoded, err := json.Marshal(items)
		if err != nil {
			return apierr.Unexpected(err)
		}
		updates["ai_provider_priority"] = items
		if _, err := a.DB.Exec("UPDATE bots SET provider_priority = ?, updated_at = ? WHERE id = ?",
			string(encoded), jsonx.Now(), botID); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if rawFlags, ok := payload["feature_flags"]; ok {
		if !c.IsAdmin() {
			return apierr.Raise("FORBIDDEN", nil)
		}
		flags, ok := rawFlags.(map[string]any)
		if !ok {
			return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "feature_flags"})
		}
		clean := map[string]bool{}
		for key, value := range flags {
			if key != "guard_async" {
				return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "feature_flags." + key})
			}
			enabled, ok := value.(bool)
			if !ok {
				return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "feature_flags." + key})
			}
			clean[key] = enabled
		}
		encoded, err := json.Marshal(clean)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if _, err := a.DB.Exec("UPDATE bots SET feature_flags_json = ?, updated_at = ? WHERE id = ?",
			string(encoded), jsonx.Now(), botID); err != nil {
			return apierr.Unexpected(err)
		}
		updates["feature_flags"] = clean
	}
	if prompt, ok := payload["prompt"]; ok {
		updates["prompt_override"] = asString(prompt)
	}
	if len(updates) > 0 {
		_ = a.writeBotJSON(asString(bot["instance_id"]), updates, true)
	}
	updated, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	out := map[string]any{"updated_at": jsonx.Now()}
	for key, value := range updated {
		out[key] = value
	}
	return c.respond(out)
}

func (a *App) deleteBot(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if c.Query("confirm") != asString(bot["name"]) {
		return apierr.Raise("VALIDATION_NAME_INVALID", nil)
	}
	deleteData := c.Query("delete_data") == "1" || strings.EqualFold(c.Query("delete_data"), "true")
	// Stop the worker before touching rows: it may still be writing messages.
	// Deletion is final, so force-stop even when outbound messages are queued.
	_, _ = a.Manager.StopBot(botID, true)
	now := jsonx.Now()
	// Free the worker port: a soft-deleted bot never runs again, and keeping
	// the number reserved leaked one port per create/delete cycle.
	if _, err := a.DB.Exec("UPDATE bots SET enabled = 0, activity_status = 'stopped', deleted_at = ?, updated_at = ?, worker_port = NULL WHERE id = ?",
		now, now, botID); err != nil {
		return apierr.Unexpected(err)
	}
	// Deleting a bot always deletes its chat history. The operator cannot keep
	// messages behind because the bot row is soft-deleted and no longer visible.
	if err := a.DB.DeleteBotChatData(botID); err != nil {
		return apierr.Unexpected(err)
	}
	if err := a.DB.ClearBotIdentityConflict(botID); err != nil {
		return apierr.Unexpected(err)
	}
	if deleteData {
		if instanceID := asString(bot["instance_id"]); instanceID != "" {
			// Auth/logs of a deleted bot are useless and may contain customer
			// data; the opt-in flag still removes the whole instance directory.
			_ = os.RemoveAll(filepath.Join(a.Settings.BotsDir, instanceID))
		}
	}
	botIDCopy := botID
	a.Hub.Publish("bot.deleted", &botIDCopy, "info", map[string]any{
		"bot_id": botID, "delete_data": true,
	})
	a.audit("bot.deleted", asString(bot["name"]), botID)
	return c.respond(map[string]any{"deleted": botID, "soft": true, "delete_data": true})
}

func (a *App) startBot(c *Ctx) *apierr.Error {
	release, apiErr := a.beginLifecycle(c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	defer release()
	result, apiErr := a.Manager.StartBot(c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	return c.respondStatus(202, result)
}

// setBotLoginMode stores the Zalo sign-in mode before the operator starts the
// bot. token mode is verified against the official Bot API and kept in the
// DPAPI secret store; the raw token never reaches a response or event row.
func (a *App) setBotLoginMode(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil || asString(bot["deleted_at"]) != "" {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if apiErr := a.requireBotManageScope(c.User, botID); apiErr != nil {
		return apiErr
	}
	if asString(bot["platform"]) != "zalo" {
		return apierr.Raise("VALIDATION_PLATFORM_INVALID", map[string]any{
			"reason": "Chế độ đăng nhập này chỉ áp dụng cho bot Zalo.",
		})
	}
	status := asString(bot["activity_status"])
	if status == "starting" || status == "running" || status == "stopping" {
		return apierr.Raise("BOT_MUST_STOP", map[string]any{
			"message": "Dừng bot trước khi đổi chế độ đăng nhập.",
		})
	}
	payload := c.Body()
	mode := strings.ToLower(strings.TrimSpace(firstString(payload, "mode")))
	switch mode {
	case "qr", "token":
	case "oa":
		return apierr.Raise("ZALO_OA_CONTACT_ADMIN", map[string]any{
			"message": "Chế độ Zalo OA API chưa mở. Vui lòng liên hệ admin để được cấp quyền.",
		})
	default:
		return apierr.Raise("VALIDATION_LOGIN_MODE_INVALID", map[string]any{
			"reason": "Chế độ đăng nhập phải là qr hoặc token.",
		})
	}
	instanceID := asString(bot["instance_id"])
	previousMode := strings.ToLower(strings.TrimSpace(asString(bot["login_mode"])))
	if previousMode == "" {
		previousMode = "qr"
	}
	modeChanged := previousMode != mode
	verifiedName := ""
	if mode == "token" {
		token := strings.TrimSpace(firstString(payload, "token"))
		if token == "" {
			if a.Secrets == nil || !a.Secrets.InstanceSecretConfigured(instanceID, secrets.ZaloBotTokenField) {
				return apierr.Raise("ZALO_BOT_TOKEN_REQUIRED", map[string]any{
					"message": "Nhập token Zalo Bot API để dùng chế độ HTTPS.",
				})
			}
		} else {
			if len(token) > 256 || strings.ContainsAny(token, " \t\r\n") || !strings.Contains(token, ":") {
				return apierr.Raise("ZALO_TOKEN_INVALID", map[string]any{
					"message": "Token không đúng định dạng. Dán nguyên token Zalo Bot gửi khi khởi tạo bot.",
				})
			}
			ctx, cancel := context.WithTimeout(c.R.Context(), 20*time.Second)
			client := zalobot.New(token)
			if _, proxyValue, ok, proxyErr := a.DB.VerifiedProxyForBot(bot); proxyErr == nil && ok {
				client.HTTP = proxy.HTTPClient(proxyValue, 20*time.Second)
			}
			info, verifyErr := client.GetMe(ctx)
			cancel()
			if verifyErr != nil {
				return apierr.Raise("ZALO_TOKEN_INVALID", map[string]any{
					"message": "Không xác minh được token: " + truncateText(verifyErr.Error(), 200),
				})
			}
			if a.Secrets == nil {
				return apierr.Raise("WORKER_UNAVAILABLE", map[string]any{"reason": "secret store is not configured"})
			}
			if saveErr := a.Secrets.SetInstanceSecret(instanceID, secrets.ZaloBotTokenField, token); saveErr != nil {
				return apierr.Unexpected(saveErr)
			}
			verifiedName = info.AccountName
			if verifiedName == "" {
				verifiedName = info.ID
			}
		}
	}
	now := jsonx.Now()
	loginStatus := asString(bot["login_status"])
	if modeChanged {
		loginStatus = "logged_out"
		if _, err := a.DB.Exec(
			"UPDATE bots SET login_mode = ?, login_status = 'logged_out', startup_progress = 0, "+
				"startup_stage = NULL, login_failures = 0, identity_conflict_json = '', updated_at = ? WHERE id = ?",
			mode, now, botID); err != nil {
			return apierr.Unexpected(err)
		}
		if err := a.DB.ReleasePlatformIdentitiesForBot(botID, "zalo", "login_mode_changed"); err != nil {
			return apierr.Unexpected(err)
		}
	} else if _, err := a.DB.Exec("UPDATE bots SET login_mode = ?, updated_at = ? WHERE id = ?", mode, now, botID); err != nil {
		return apierr.Unexpected(err)
	}
	if modeChanged && mode == "qr" && a.Secrets != nil {
		if err := a.Secrets.SetInstanceSecret(instanceID, secrets.ZaloBotTokenField, ""); err != nil {
			return apierr.Unexpected(err)
		}
	}
	botIDCopy := botID
	a.Hub.Publish("bot.updated", &botIDCopy, "info", map[string]any{
		"bot_id": botID, "login_mode": mode,
	})
	a.audit("bot.login_mode_updated", asString(bot["name"])+" → "+mode, botID)
	return c.respond(map[string]any{
		"updated_at":            now,
		"login_mode":            mode,
		"login_status":          loginStatus,
		"verified_account_name": verifiedName,
		"zalo_token_configured": a.Secrets != nil && a.Secrets.InstanceSecretConfigured(instanceID, secrets.ZaloBotTokenField),
	})
}

func truncateText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}

func (a *App) stopBot(c *Ctx) *apierr.Error {
	payload := c.Body()
	result, apiErr := a.Manager.StopBot(c.Param("bot_id"), asBool(payload["force"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(result)
}

func (a *App) restartBot(c *Ctx) *apierr.Error {
	release, apiErr := a.beginLifecycle(c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	defer release()
	result, apiErr := a.Manager.RestartBot(c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	return c.respondStatus(202, result)
}

func (a *App) startAllBots(c *Ctx) *apierr.Error {
	payload := c.Body()
	onlyPlatform := strings.ToLower(strings.TrimSpace(firstString(payload, "platform")))
	filter := store.BotFilter{Platform: onlyPlatform}
	if !c.IsAdmin() {
		filter.OwnerID = asString(c.User["id"])
	}
	bots, err := a.DB.ListBots(filter)
	if err != nil {
		return apierr.Unexpected(err)
	}
	results := make([]any, 0, len(bots))
	for _, bot := range bots {
		status := asString(bot["activity_status"])
		if status == "running" || status == "starting" {
			results = append(results, map[string]any{"id": bot["id"], "status": "already", "activity_status": status})
			continue
		}
		if _, apiErr := a.Manager.StartBot(asString(bot["id"])); apiErr != nil {
			results = append(results, map[string]any{"id": bot["id"], "status": "failed", "error_code": apiErr.Spec.Code})
			continue
		}
		results = append(results, map[string]any{"id": bot["id"], "status": "started", "activity_status": "starting"})
	}
	return c.respondStatus(202, map[string]any{"updated_at": jsonx.Now(), "results": results})
}

func (a *App) stopAllBots(c *Ctx) *apierr.Error {
	payload := c.Body()
	force := asBool(payload["force"])
	onlyPlatform := strings.ToLower(strings.TrimSpace(firstString(payload, "platform")))
	filter := store.BotFilter{Platform: onlyPlatform}
	if !c.IsAdmin() {
		filter.OwnerID = asString(c.User["id"])
	}
	bots, err := a.DB.ListBots(filter)
	if err != nil {
		return apierr.Unexpected(err)
	}
	results := make([]any, 0, len(bots))
	for _, bot := range bots {
		status := asString(bot["activity_status"])
		if status == "stopped" || status == "disabled" {
			results = append(results, map[string]any{"id": bot["id"], "status": "already", "activity_status": status})
			continue
		}
		if _, apiErr := a.Manager.StopBot(asString(bot["id"]), force); apiErr != nil {
			if apiErr.Spec.Code == "BOT_BUSY" && !force {
				results = append(results, map[string]any{"id": bot["id"], "status": "busy", "error_code": apiErr.Spec.Code})
				continue
			}
			results = append(results, map[string]any{"id": bot["id"], "status": "failed", "error_code": apiErr.Spec.Code})
			continue
		}
		results = append(results, map[string]any{"id": bot["id"], "status": "stopped", "activity_status": "stopped"})
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "results": results})
}

func (a *App) setBotAI(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	payload := c.Body()
	var aiEnabled *bool
	if value, ok := payload["ai_enabled"]; ok && value != nil {
		typed, ok := value.(bool)
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "ai_enabled"})
		}
		aiEnabled = &typed
	}
	var blockMode *string
	if value, ok := payload["block_mode"]; ok && value != nil {
		mode := asString(value)
		if mode != "none" && mode != "limit" && mode != "all" {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "block_mode"})
		}
		blockMode = &mode
	}
	var blockLimit *int
	if value, ok := payload["block_limit"]; ok && value != nil {
		limit := asInt(value)
		if limit < 0 {
			limit = 0
		}
		blockLimit = &limit
	}
	updated, err := a.DB.SetBotAISettings(botID, aiEnabled, blockMode, blockLimit)
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.Hub.Publish("bot.ai_settings_changed", &botID, "info", map[string]any{
		"ai_enabled":  asBool(updated["ai_enabled"]),
		"block_mode":  defaultString(updated["block_mode"], "none"),
		"block_limit": asInt(updated["block_limit"]),
	})
	a.audit("bot.ai_settings_changed",
		asString(c.Raw["username"])+" cập nhật cài đặt AI cho bot "+
			defaultString(updated["name"], botID)+".", botID)
	out := map[string]any{"updated_at": jsonx.Now()}
	for key, value := range updated {
		out[key] = value
	}
	return c.respond(out)
}

func defaultString(value any, fallback string) string {
	if text := asString(value); text != "" {
		return text
	}
	return fallback
}

// --- plugins --------------------------------------------------------------

// botAILanes resolves the concurrent AI lane cap that applies to a bot. The
// cap comes from the owner's plan, never from the viewer's session: an admin
// editing a starter owner's bot must see the same 1-lane cap the worker
// enforces. -1 means unlimited (admin-owned or legacy/unowned bots).
func (a *App) botAILanes(bot store.Row) (int, *apierr.Error) {
	ownerID := asString(bot["owner_id"])
	if ownerID == "" {
		return -1, nil
	}
	_, _, limits, err := a.DB.PlanForUser(ownerID)
	if err != nil {
		if errors.Is(err, store.ErrBillingUserMissing) {
			return -1, nil
		}
		return 0, apierr.Unexpected(err)
	}
	return limits.AILanes, nil
}

func (a *App) aiSuiteInfo(bot store.Row, viewerAdmin bool) (map[string]any, *apierr.Error) {
	ownerID := asString(bot["owner_id"])
	if ownerID == "" {
		// Legacy/unowned bot (and test fixtures): there is no billing owner to
		// gate, so keep the pre-billing behaviour.
		return map[string]any{"entitled": true, "enabled": true, "source": "legacy",
			"slots_used": 0, "slots_total": -1, "plan_unlocked": true}, nil
	}
	used, err := a.DB.Count("SELECT COUNT(*) AS c FROM bots WHERE owner_id = ? AND deleted_at IS NULL AND ai_suite_enabled = 1", ownerID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	enabled := asBool(bot["ai_suite_enabled"])
	if viewerAdmin {
		// Administrators manage every owner's bots. Their session already
		// bypasses bot/customer/plan limits, so it must also unlock the AI suite
		// here; otherwise an admin editing a free user's bot sees "0/0 slots".
		return map[string]any{
			"entitled":      true,
			"enabled":       enabled,
			"source":        "admin",
			"slots_used":    used,
			"slots_total":   -1,
			"plan_unlocked": true,
		}, nil
	}
	_, status, limits, err := a.DB.PlanForUser(ownerID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	total := limits.AISuiteBots
	if total < 0 {
		total = -1
	}
	// Paid plans unlock the whole AI suite. Only the free plan (and expired
	// plans) stay locked; the per-bot switch is no longer a prerequisite.
	entitled := total != 0 && (status == "" || status == "active" || status == "grace" || status == "trialing")
	return map[string]any{
		"entitled":      entitled,
		"enabled":       entitled,
		"source":        "plan",
		"slots_used":    used,
		"slots_total":   total,
		"plan_unlocked": entitled,
	}, nil
}

// featureBlockForever is the sentinel blocked_until the guards write for a
// permanent block (store.FeatureStateBlocked treats it the same way).
const featureBlockForever = "9999-12-31T23:59:59+00:00"

// featureContactState classifies one bot_feature_state row for the plugin UI.
// Blocked means the customer's AI replies are stopped; warned means the contact
// already triggered the plugin but is still answered.
type featureContactState struct {
	Blocked   bool
	Permanent bool
	Warned    bool
	Threshold int
}

func (a *App) featureContactState(row store.Row, resolved map[string]features.Entry, now time.Time) featureContactState {
	state := featureContactState{}
	entry := resolved[asString(row["feature_code"])]
	if value := asInt(entry.Config["threshold"]); value > 0 {
		state.Threshold = value
	}
	if until := asString(row["blocked_until"]); until != "" {
		if until == featureBlockForever {
			state.Blocked = true
			state.Permanent = true
			return state
		}
		if parsed, ok := jsonx.ParseTime(until); ok && parsed.After(now) {
			state.Blocked = true
			return state
		}
	}
	if asInt(row["counter"]) > 0 {
		start, ok := jsonx.ParseTime(asString(row["window_start"]))
		if !ok {
			// Unparseable window: keep the warning visible instead of hiding a
			// customer the guard flagged.
			state.Warned = true
			return state
		}
		window := 1440
		if value := asInt(entry.Config["window_minutes"]); value > 0 {
			window = value
		}
		state.Warned = now.Sub(start) <= time.Duration(window)*time.Minute
	}
	return state
}

func (a *App) listBotPlugins(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	suite, apiErr := a.aiSuiteInfo(bot, c.IsAdmin())
	if apiErr != nil {
		return apiErr
	}
	allowed := asBool(suite["entitled"])
	resolved := a.Features.ResolveForBot(asString(bot["plugins_json"]))
	// One query for every feature: counting per plugin used to run 26 queries
	// per page load and only ever counted permanently blocked customers.
	contacts, err := a.DB.ListFeatureContacts(botID, "")
	if err != nil {
		return apierr.Unexpected(err)
	}
	now := time.Now().UTC()
	blockedCounts := map[string]int{}
	warnedCounts := map[string]int{}
	for _, row := range contacts {
		state := a.featureContactState(row, resolved, now)
		code := asString(row["feature_code"])
		if state.Blocked {
			blockedCounts[code]++
		} else if state.Warned {
			warnedCounts[code]++
		}
	}
	items := []any{}
	botPlatform := asString(bot["platform"])
	for _, manifest := range a.Features.Load() {
		// AI labels were replaced by the fixed 20-label CRM catalog. Keep the
		// manifest for config compatibility, but never offer the old plugin.
		if manifest.Code == "auto_label" {
			continue
		}
		if !manifestSupportsPlatform(manifest, botPlatform) {
			continue
		}
		entry, ok := resolved[manifest.Code]
		if !ok {
			entry = features.Entry{Enabled: false, Config: map[string]any{}}
		}
		item := featureDict(manifest)
		locked := features.IsSuite(manifest.Code) && !allowed
		item["locked"] = locked
		item["enabled"] = (entry.Enabled || manifest.AlwaysOn) && !locked
		item["config"] = features.RedactConfig(manifest, entry.Config)
		configured := features.SecretConfigured(manifest, entry.Config)
		if a.Secrets != nil {
			for key := range manifest.SecretKeys() {
				if a.Secrets.PluginSecretConfigured(botID, manifest.Code, key) {
					configured[key] = true
				}
			}
		}
		item["secret_configured"] = configured
		item["blocked_count"] = blockedCounts[manifest.Code]
		item["warned_count"] = warnedCounts[manifest.Code]
		if manifest.Code == "ai_concurrency" {
			lanes, apiErr := a.botAILanes(bot)
			if apiErr != nil {
				return apiErr
			}
			item["plan_max_concurrent"] = lanes
		}
		items = append(items, item)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "ai_suite": suite,
		"revision": asInt(bot["plugins_revision"]), "items": items})
}

func (a *App) setBotAISuite(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	payload := c.Body()
	enabled, ok := payload["enabled"].(bool)
	if !ok {
		return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "enabled"})
	}
	info, apiErr := a.aiSuiteInfo(bot, c.IsAdmin())
	if apiErr != nil {
		return apiErr
	}
	total := asInt(info["slots_total"])
	used := asInt(info["slots_used"])
	if enabled {
		if total == 0 {
			return apierr.Raise("AI_SUITE_REQUIRED", nil)
		}
		if total > 0 && used >= total && !asBool(bot["ai_suite_enabled"]) {
			return apierr.Raise("AI_SUITE_LIMIT", nil)
		}
	}
	if _, err := a.DB.Exec("UPDATE bots SET ai_suite_enabled = ?, updated_at = ? WHERE id = ?",
		boolInt(enabled), jsonx.Now(), botID); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("bot.ai_suite_changed", asString(c.Raw["username"])+" "+
		map[bool]string{true: "bật", false: "tắt"}[enabled]+" AI suite cho bot "+asString(bot["name"])+".", botID)
	a.Hub.Publish("bot.ai_suite_changed", &botID, "info", map[string]any{"enabled": enabled})
	fresh, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	freshInfo, apiErr := a.aiSuiteInfo(fresh, c.IsAdmin())
	if apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "ai_suite": freshInfo})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (a *App) patchBotPlugin(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	code := c.Param("code")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	manifest, ok := a.Features.Get(code)
	if !ok {
		return apierr.Raise("FEATURE_NOT_FOUND", nil)
	}
	if !manifestSupportsPlatform(manifest, asString(bot["platform"])) {
		return apierr.Raise("FEATURE_NOT_FOUND", nil)
	}
	payload := c.Body()
	var enabled *bool
	if value, present := payload["enabled"]; present && value != nil {
		typed, ok := value.(bool)
		if !ok {
			return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "enabled"})
		}
		enabled = &typed
	}
	if manifest.AlwaysOn && enabled != nil && !*enabled {
		return apierr.Raise("FEATURE_ALWAYS_ON", map[string]any{"plugin": code})
	}
	var cleanConfig map[string]any
	removeSecretKeys := make([]string, 0, len(manifest.SecretKeys()))
	for key := range manifest.SecretKeys() {
		removeSecretKeys = append(removeSecretKeys, key)
	}
	if features.IsSuite(code) {
		info, apiErr := a.aiSuiteInfo(bot, c.IsAdmin())
		if apiErr != nil {
			return apiErr
		}
		allowed := asBool(info["entitled"])
		if !allowed && enabled != nil && *enabled {
			return apierr.Raise("AI_SUITE_REQUIRED", map[string]any{"plugin": code})
		}
	}
	secretsToSet := map[string]string{}
	if value, present := payload["config"]; present {
		rawConfig, ok := value.(map[string]any)
		if !ok {
			return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "config"})
		}
		clean, invalid := a.Features.ValidateConfig(manifest, rawConfig)
		if len(invalid) > 0 {
			return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{
				"field": invalid[0], "fields": invalid,
			})
		}
		// Secret fields are write-only and live in the DPAPI plugin store, never
		// in plugins_json. Empty (or the UI mask) means "keep the stored value";
		// the API never returns the old value to echo back. Defer the write
		// until CAS succeeds so a rejected update cannot rotate a secret.
		for key := range manifest.SecretKeys() {
			if value, ok := clean[key]; ok {
				text, _ := value.(string)
				if strings.TrimSpace(text) == "" || text == features.SecretMask {
					delete(clean, key)
					continue
				}
				if a.Secrets == nil {
					return apierr.Unexpected(errSecretStoreUnavailable)
				}
				secretsToSet[key] = strings.TrimSpace(text)
				delete(clean, key)
			}
		}
		cleanConfig = clean
	}
	// The ai_concurrency lane count is a plan entitlement, not a free tuning
	// knob: reject a value above the bot owner's plan cap before CAS. The
	// AI worker applies the same cap at runtime for configs stored earlier.
	if code == "ai_concurrency" && cleanConfig != nil {
		if value, present := cleanConfig["max_concurrent"]; present {
			lanes, apiErr := a.botAILanes(bot)
			if apiErr != nil {
				return apiErr
			}
			if lanes >= 0 && asInt(value) > lanes {
				return apierr.Raise("AI_LANES_LIMIT", map[string]any{"limit": lanes})
			}
		}
	}
	revision := -1
	if value, present := payload["revision"]; present {
		number, ok := value.(float64)
		if !ok || number < 0 || number != math.Trunc(number) {
			return apierr.Raise("VALIDATION_FEATURE_CONFIG", map[string]any{"field": "revision"})
		}
		revision = int(number)
	}
	state, newRevision, conflict, err := a.DB.SetBotPluginVersionedCAS(botID, code, enabled, cleanConfig,
		removeSecretKeys, revision, manifest.ConfigVersion)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if conflict {
		return apierr.Raise("CONFIG_CONFLICT", map[string]any{"revision": newRevision})
	}
	for key, secret := range secretsToSet {
		if err := a.Secrets.SetPluginSecret(botID, code, key, secret); err != nil {
			return apierr.Unexpected(err)
		}
		if got := a.Secrets.GetPluginSecret(botID, code, key); got != secret {
			return apierr.Unexpected(errSecretStoreVerify)
		}
	}
	if len(secretsToSet) > 0 {
		keys := make([]string, 0, len(secretsToSet))
		for key := range secretsToSet {
			keys = append(keys, key)
		}
		a.audit("bot.plugin_secret_updated",
			"Cập nhật secret "+strings.Join(keys, ", ")+" cho plugin "+code+".", botID)
	}
	if payload["config"] != nil {
		a.audit("bot.plugin_config_updated", "Cập nhật cấu hình plugin "+code+".", botID)
	}
	// bot.json is an observability mirror; never write a secret there.
	mirror := features.RedactPluginState(a.Features.Load(), state)
	_ = a.writeBotJSON(asString(bot["instance_id"]), map[string]any{"plugins": mirror}, true)
	entry, _ := state[code].(map[string]any)
	if entry == nil {
		entry = map[string]any{}
	}
	rawConfig, _ := entry["config"].(map[string]any)
	configOut := features.RedactConfig(manifest, rawConfig)
	configuredOut := features.SecretConfigured(manifest, rawConfig)
	if a.Secrets != nil {
		for key := range manifest.SecretKeys() {
			if a.Secrets.PluginSecretConfigured(botID, code, key) {
				configuredOut[key] = true
			}
		}
	}
	effective := manifest.DefaultEnabled
	if manifest.AlwaysOn {
		effective = true
	} else if value, ok := entry["enabled"].(bool); ok {
		effective = value
	}
	a.Hub.Publish("bot.plugins_changed", &botID, "info", map[string]any{
		"code":              code,
		"enabled":           effective,
		"config":            configOut,
		"secret_configured": configuredOut,
	})
	return c.respond(map[string]any{
		"updated_at":        jsonx.Now(),
		"revision":          newRevision,
		"code":              code,
		"enabled":           effective,
		"config":            configOut,
		"secret_configured": configuredOut,
	})
}

func (a *App) listBlockedFeatures(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	resolved := a.Features.ResolveForBot(asString(bot["plugins_json"]))
	now := time.Now().UTC()
	rows, err := a.DB.ListFeatureContacts(botID, c.Query("feature_code"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		state := a.featureContactState(row, resolved, now)
		if !state.Blocked && !state.Warned {
			// The counter already fell outside the feature window: nothing to
			// show, and the next inbound message will reset it.
			continue
		}
		if state.Blocked {
			row["state"] = "blocked"
		} else {
			row["state"] = "warned"
		}
		row["permanent"] = state.Permanent
		row["threshold"] = state.Threshold
		items = append(items, row)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) permanentBlockAdminGate(c *Ctx, botID, featureCode string, contactIDs []string) *apierr.Error {
	if c.IsAdmin() {
		return nil
	}
	rows, err := a.DB.ListBlockedContacts(botID, featureCode)
	if err != nil {
		return apierr.Unexpected(err)
	}
	wanted := make(map[string]bool, len(contactIDs))
	for _, id := range contactIDs {
		wanted[id] = true
	}
	for _, row := range rows {
		if wanted[asString(row["contact_id"])] && asString(row["blocked_until"]) == featureBlockForever {
			return apierr.Raise("PERMANENT_BLOCK_ADMIN_ONLY", map[string]any{
				"reason": "Khách bị plugin chặn vĩnh viễn; chỉ quản trị viên bỏ chặn được ở Quản lý khách hàng.",
			})
		}
	}
	return nil
}

func (a *App) unblockFeatureContact(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	featureCode := c.Param("feature_code")
	contactID := c.Param("contact_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if gate := a.permanentBlockAdminGate(c, botID, featureCode, []string{contactID}); gate != nil {
		return gate
	}
	if err := a.DB.UnblockFeatureContact(botID, featureCode, contactID); err != nil {
		return apierr.Unexpected(err)
	}
	a.Hub.Publish("feature.contact_unblocked", &botID, "info", map[string]any{
		"feature_code": featureCode, "contact_id": contactID,
	})
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "unblocked": contactID})
}

func (a *App) unblockFeatureContacts(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	featureCode := c.Param("feature_code")
	raw, _ := c.Body()["contact_ids"].([]any)
	contactIDs := make([]string, 0, len(raw))
	for _, value := range raw {
		if id := strings.TrimSpace(asString(value)); id != "" {
			contactIDs = append(contactIDs, id)
		}
	}
	if len(contactIDs) == 0 {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "contact_ids"})
	}
	if len(contactIDs) > 500 {
		contactIDs = contactIDs[:500]
	}
	if gate := a.permanentBlockAdminGate(c, botID, featureCode, contactIDs); gate != nil {
		return gate
	}
	count, err := a.DB.UnblockFeatureContacts(botID, featureCode, contactIDs)
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.Hub.Publish("feature.contact_unblocked", &botID, "info", map[string]any{
		"feature_code": featureCode,
		"count":        count,
		"contact_ids":  contactIDs,
	})
	return c.respond(map[string]any{
		"unblocked":  count,
		"updated_at": jsonx.Now(),
	})
}

// --- lifecycle status -----------------------------------------------------

func (a *App) botStatus(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	instanceID := asString(bot["instance_id"])
	handle := a.Manager.Snapshot()[instanceID]
	workerState := a.Manager.WorkerState(instanceID)
	loginStatus := asString(bot["login_status"])
	if workerState != nil {
		if reported := asString(workerState["login_status"]); reported != "" {
			loginStatus = reported
		}
	}
	var lastError any
	if workerState != nil {
		lastError = workerState["last_error"]
	}
	if !c.IsAdmin() {
		if row, ok := handle.(map[string]any); ok {
			delete(row, "port")
		}
	}
	identityPayload, conflictPayload, identityErr := a.botIdentityPayload(botID, c.IsAdmin())
	if identityErr != nil {
		return apierr.Unexpected(identityErr)
	}
	if conflictPayload != nil {
		if conflict, ok := conflictPayload.(map[string]any); ok {
			lastError = conflict["message"]
		}
	}
	return c.respond(map[string]any{
		"updated_at":        jsonx.Now(),
		"id":                botID,
		"activity_status":   bot["activity_status"],
		"login_status":      loginStatus,
		"startup_progress":  bot["startup_progress"],
		"startup_stage":     bot["startup_stage"],
		"last_error":        lastError,
		"identity":          identityPayload,
		"identity_conflict": conflictPayload,
		"worker":            handle,
	})
}

func (a *App) loginBot(c *Ctx) *apierr.Error {
	release, apiErr := a.beginLifecycle(c.Param("bot_id"))

	if apiErr != nil {
		return apiErr
	}
	defer release()
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if apiErr := a.Manager.EnsureGOWAForBot(botID); apiErr != nil {
		return apiErr
	}
	result, apiErr := a.Manager.RequestLogin(botID)
	if apiErr != nil {
		return apiErr
	}
	return c.respondStatus(202, result)
}

func (a *App) logoutBot(c *Ctx) *apierr.Error {
	result, apiErr := a.Manager.RequestLogout(c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(result)
}

func (a *App) botQR(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if apiErr := a.requireBotManageScope(c.User, botID); apiErr != nil {
		return apiErr
	}
	instanceID := asString(bot["instance_id"])
	loginStatus := asString(bot["login_status"])
	if workerState := a.Manager.WorkerState(instanceID); workerState != nil {
		if reported := asString(workerState["login_status"]); reported != "" {
			loginStatus = reported
		}
	}
	if loginStatus != "waiting_qr" {
		return apierr.Raise("QR_EXPIRED", nil)
	}
	data, contentType, apiErr := a.Manager.WorkerQR(instanceID)
	if apiErr != nil {
		return apiErr
	}
	c.W.Header().Set("Content-Type", contentType)
	c.W.Header().Set("Cache-Control", "no-store")
	c.W.WriteHeader(200)
	_, _ = c.W.Write(data)
	return nil
}

func (a *App) refreshQR(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	instanceID := asString(bot["instance_id"])
	loginStatus := asString(bot["login_status"])
	if workerState := a.Manager.WorkerState(instanceID); workerState != nil {
		if reported := asString(workerState["login_status"]); reported != "" {
			loginStatus = reported
		}
	}
	if loginStatus != "waiting_qr" {
		return apierr.Raise("QR_EXPIRED", nil)
	}
	refreshed := a.Manager.RequestQRRefresh(instanceID)
	var expiresAt any
	if refreshed != nil {
		expiresAt = refreshed["expires_at"]
	}
	return c.respond(map[string]any{"login_status": "waiting_qr", "expires_at": expiresAt})
}

func (a *App) botLogs(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	rows, err := a.DB.ListEvents(store.EventFilter{BotID: botID, Limit: c.Limit(), AllowAll: true})
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !c.IsAdmin() {
		redactEventPorts(rows)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": rows})
}

func (a *App) botMetrics(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	metrics, err := a.DB.BotMetrics(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	raw, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	var uptimeSince any
	if asString(raw["activity_status"]) == "running" {
		uptimeSince = raw["updated_at"]
	}
	recent, err := a.DB.ListEvents(store.EventFilter{BotID: botID, Limit: 10, AllowAll: true})
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"uptime_since":        uptimeSince,
		"conversations_today": metrics["conversations_today"],
		"last_inbound_at":     metrics["last_inbound_at"],
		"last_outbound_at":    metrics["last_outbound_at"],
		"messages":            metrics["messages"],
		"provider_in_use":     metrics["provider_in_use"],
		"recent_events":       recent,
	})
}
