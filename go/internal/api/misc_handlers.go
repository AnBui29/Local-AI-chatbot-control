package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// requireAdmin is the per-route guard for endpoints mounted outside the
// admin-only prefixes.
func (c *Ctx) requireAdmin() *apierr.Error {
	if !c.IsAdmin() {
		return apierr.Raise("FORBIDDEN", nil)
	}
	return nil
}

// --- providers ------------------------------------------------------------

func (a *App) providerOptions(c *Ctx) *apierr.Error {
	rows, err := a.DB.ListProviders()
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"priority": row["priority"],
			"name":     row["name"],
			"model":    row["model"],
			"enabled":  asBool(row["enabled"]),
		})
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) listProviders(c *Ctx) *apierr.Error {
	if _, err := a.Providers.RefreshHealth(); err != nil {
		return apierr.Unexpected(err)
	}
	rows, err := a.DB.ListProviders()
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, row)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) createProvider(c *Ctx) *apierr.Error {
	payload := c.Body()
	slot := asInt(payload["priority"])
	if slot < 1 || slot > 5 {
		return apierr.Raise("VALIDATION_PROVIDER_PRIORITY_INVALID", nil)
	}
	if key := strings.TrimSpace(asString(payload["api_key"])); key != "" {
		if err := a.Providers.SaveKey(slot, key); err != nil {
			return apierr.Unexpected(err)
		}
	}
	row, err := a.Providers.CreateOrUpdate(slot, payload)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if _, err := a.Providers.RefreshHealth(); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, row)
}

func (a *App) patchProvider(c *Ctx) *apierr.Error {
	providerID := c.Param("provider_id")
	if row, err := a.DB.GetProvider(providerID); err != nil || row == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	row, err := a.Providers.Patch(providerID, c.Body())
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(row)
}

func (a *App) setProviderKey(c *Ctx) *apierr.Error {
	providerID := c.Param("provider_id")
	if row, err := a.DB.GetProvider(providerID); err != nil || row == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	row, err := a.Providers.SetKey(providerID, strings.TrimSpace(asString(c.Body()["api_key"])))
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(row)
}

func (a *App) deleteProvider(c *Ctx) *apierr.Error {
	providerID := c.Param("provider_id")
	if row, err := a.DB.GetProvider(providerID); err != nil || row == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	result, err := a.Providers.Delete(providerID)
	if err != nil {
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	return c.respond(result)
}

func (a *App) deleteProviderKey(c *Ctx) *apierr.Error {
	providerID := c.Param("provider_id")
	if row, err := a.DB.GetProvider(providerID); err != nil || row == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	row, err := a.Providers.SetKey(providerID, "")
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(row)
}

func (a *App) testProvider(c *Ctx) *apierr.Error {
	providerID := c.Param("provider_id")
	if row, err := a.DB.GetProvider(providerID); err != nil || row == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("PROVIDER_NOT_FOUND", nil)
	}
	result, err := a.Providers.Test(c.R.Context(), providerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(result)
}

// providerModels lists the models a provider exposes and probes each chat
// model with a small request, so the operator can pick one that actually runs.
// The draft base_url/key win over the saved provider.
func (a *App) providerModels(c *Ctx) *apierr.Error {
	payload := c.Body()
	result, err := a.Providers.ScanModels(c.R.Context(),
		asString(payload["base_url"]), asString(payload["api_key"]), asString(payload["provider_id"]))
	if err != nil {
		code := "PROVIDER_CALL_FAILED"
		if strings.Contains(err.Error(), "PROVIDER_INPUT_INVALID") {
			code = "PROVIDER_INPUT_INVALID"
		}
		return c.respond(map[string]any{
			"ok":         false,
			"error_code": code,
			"detail":     err.Error(),
			"models":     []any{},
			"count":      0,
		})
	}
	return c.respond(map[string]any{
		"ok":            true,
		"models":        result.Models,
		"count":         result.Count,
		"working_count": result.WorkingCount,
	})
}

func (a *App) reorderProviders(c *Ctx) *apierr.Error {
	payload := c.Body()
	order := stringList(payload["order"])
	result, err := a.Providers.Reorder(order)
	if err != nil {
		return apierr.Raise("VALIDATION_PROVIDER_PRIORITY_INVALID", map[string]any{"reason": err.Error()})
	}
	a.Hub.Publish("provider.health_changed", nil, "info", map[string]any{
		"providers": result["order"],
	})
	return c.respond(result)
}

func (a *App) undoProviderOrder(c *Ctx) *apierr.Error {
	token := strings.TrimSpace(firstString(c.Body(), "undo_token"))
	result, err := a.Providers.UndoOrder(token)
	if err != nil {
		return apierr.Raise("VALIDATION_PROVIDER_PRIORITY_INVALID", map[string]any{"reason": err.Error()})
	}
	return c.respond(result)
}

func (a *App) providerHealth(c *Ctx) *apierr.Error {
	summary, err := a.Providers.RefreshHealth()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(summary)
}

func (a *App) getAssist(c *Ctx) *apierr.Error {
	payload := map[string]any{"updated_at": jsonx.Now()}
	for key, value := range a.Providers.GetAssist() {
		payload[key] = value
	}
	return c.respond(payload)
}

func (a *App) putAssist(c *Ctx) *apierr.Error {
	payload := c.Body()
	result, err := a.Providers.SaveAssist(payload)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if _, present := payload["api_key"]; present {
		if err := a.Providers.SaveAssistKey(asString(payload["api_key"])); err != nil {
			return apierr.Unexpected(err)
		}
		result = a.Providers.GetAssist()
	}
	out := map[string]any{"updated_at": jsonx.Now()}
	for key, value := range result {
		out[key] = value
	}
	return c.respond(out)
}

func (a *App) testAssist(c *Ctx) *apierr.Error {
	return c.respond(a.Providers.TestAssist(c.R.Context()))
}

// assistModels lists the models an assist API exposes so the operator can pick
// one instead of typing it. The draft base_url/key win over the saved config.
func (a *App) assistModels(c *Ctx) *apierr.Error {
	payload := c.Body()
	models, err := a.Providers.ListAssistModels(c.R.Context(), asString(payload["base_url"]), asString(payload["api_key"]))
	if err != nil {
		code := "ASSIST_CALL_FAILED"
		if strings.Contains(err.Error(), "ASSIST_INPUT_INVALID") {
			code = "ASSIST_INPUT_INVALID"
		}
		return c.respond(map[string]any{
			"ok":         false,
			"error_code": code,
			"detail":     err.Error(),
			"models":     []string{},
		})
	}
	return c.respond(map[string]any{"ok": true, "models": models, "count": len(models)})
}

func (a *App) rewriteAssist(c *Ctx) *apierr.Error {
	payload := c.Body()
	text := asString(payload["text"])
	instruction := asString(payload["instruction"])
	if apiErr := a.checkAITokenBudget(c, BasicAICost); apiErr != nil {
		return apiErr
	}
	outcome, err := a.Providers.RewriteAssist(c.R.Context(), text, instruction)
	if err != nil {
		code := "ASSIST_CALL_FAILED"
		if strings.Contains(err.Error(), "ASSIST_NOT_CONFIGURED") {
			code = "ASSIST_NOT_CONFIGURED"
		} else if strings.Contains(err.Error(), "ASSIST_INPUT_INVALID") {
			code = "ASSIST_INPUT_INVALID"
		}
		return apierr.Raise(code, map[string]any{"reason": err.Error()})
	}
	if apiErr := a.chargeAIAction(c, BasicAICost, "ai_assist_rewrite"); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{
		"result":     outcome.Text,
		"token_cost": BasicAICost,
		"fallback":   outcome.Fallback,
		"provider":   outcome.Provider,
	})
}

// --- access grants --------------------------------------------------------

func (a *App) listAccess(c *Ctx) *apierr.Error {
	items, err := a.DB.ListAccessGrants(c.Query("bot_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if items == nil {
		items = []store.Row{}
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) createAccess(c *Ctx) *apierr.Error {
	payload := c.Body()
	botID := strings.TrimSpace(firstString(payload, "bot_id"))
	subject := strings.TrimSpace(firstString(payload, "subject"))
	scopes := stringList(payload["scope"])
	if bot, err := a.DB.GetBot(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if subject == "" || len(scopes) == 0 {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "subject"})
	}
	grantID := "g_" + jsonx.Now() + "_" + jsonx.Hex(4)
	grant, err := a.DB.CreateAccessGrant(grantID, botID, subject, scopes)
	if err != nil {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{"reason": err.Error()})
	}
	a.Hub.Publish("access.changed", &botID, "info", map[string]any{
		"grant_id": grantID, "bot_id": botID, "subject": subject, "state": "active",
	})
	return c.respondStatus(201, grant)
}

func (a *App) revokeAccess(c *Ctx) *apierr.Error {
	grantID := c.Param("grant_id")
	grant, err := a.DB.GetAccessGrant(grantID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if grant == nil {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if err := a.DB.RevokeAccessGrant(grantID); err != nil {
		return apierr.Unexpected(err)
	}
	botID := asString(grant["bot_id"])
	a.Hub.Publish("access.changed", &botID, "info", map[string]any{
		"grant_id": grantID, "bot_id": botID,
		"subject": grant["subject"], "state": "revoked",
	})
	return c.respond(map[string]any{"grant_id": grantID, "state": "revoked"})
}

// --- users ----------------------------------------------------------------

func (a *App) listUsers(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	items, err := a.DB.ListUsers()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if items == nil {
		items = []store.Row{}
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items})
}

func (a *App) createUser(c *Ctx) *apierr.Error {
	actor := c.Raw
	payload := c.Body()
	username := auth.NormalizeUsername(firstString(payload, "username"))
	if err := auth.ValidUsername(username, username == "admin"); !err {
		return apierr.Raise("USERNAME_INVALID", nil)
	}
	password := asString(payload["password"])
	if apiErr := passwordValidationError(username, password); apiErr != nil {
		return apiErr
	}
	displayName := firstString(payload, "display_name")
	if displayName == "" {
		displayName = username
	}
	name, ok := auth.ValidateDisplayName(displayName)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
	}
	if existing, err := a.DB.GetUserByUsername(username); err != nil {
		return apierr.Unexpected(err)
	} else if existing != nil {
		return apierr.Raise("USERNAME_TAKEN", nil)
	}
	raw, err := a.DB.CreateUser(store.CreateUserParams{
		ID:           "u_" + jsonx.Hex(8),
		Username:     username,
		DisplayName:  name,
		PasswordHash: auth.HashPassword(password),
		Role:         "user",
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("user.created", asString(actor["username"])+" đã tạo tài khoản "+username+" (user).", "")
	return c.respondStatus(201, raw)
}

func (a *App) patchUser(c *Ctx) *apierr.Error {
	actor := c.Raw
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload := c.Body()
	if _, present := payload["username"]; present {
		return apierr.Raise("FORBIDDEN", nil)
	}
	var displayName *string
	if value, present := payload["display_name"]; present {
		name, ok := auth.ValidateDisplayName(asString(value))
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
		}
		displayName = &name
	}
	role := strings.ToLower(defaultString(payload["role"], asString(target["role"])))
	status := strings.ToLower(defaultString(payload["status"], asString(target["status"])))
	if role != "admin" && role != "user" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "role"})
	}
	if status != "active" && status != "disabled" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "status"})
	}
	wasActiveAdmin := asString(target["role"]) == "admin" && asString(target["status"]) == "active"
	losesAdmin := wasActiveAdmin && (role != "admin" || status != "active")
	if losesAdmin {
		remaining, err := a.DB.CountActiveAdmins(userID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if remaining == 0 {
			return apierr.Raise("LAST_ADMIN", nil)
		}
	}
	if _, err := a.DB.UpdateUser(userID, ptrString(displayName), role, status); err != nil {
		return apierr.Unexpected(err)
	}
	// A promoted administrator must not stay locked out by an earlier
	// click-abuse block; administrators are never blockable.
	if role == "admin" && asString(target["role"]) != "admin" {
		_ = a.DB.UnblockClickAbuse(userID)
	}
	if role != asString(target["role"]) || status != asString(target["status"]) {
		if err := a.DB.BumpSessionVersion(userID); err != nil {
			return apierr.Unexpected(err)
		}
		_ = a.DB.RevokeAllAuthSessions(userID, "admin_update")
	}
	if role != asString(target["role"]) {
		a.audit("user.role_changed", asString(actor["username"])+" đổi quyền "+asString(target["username"])+" thành "+role+".", "")
	}
	if status != asString(target["status"]) {
		a.audit("user.status_changed", asString(actor["username"])+" đổi trạng thái "+asString(target["username"])+" thành "+status+".", "")
	}
	updated, err := a.DB.GetUser(userID)
	if err != nil || updated == nil {
		updated = store.Row{}
	}
	return c.respond(updated)
}

func ptrString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (a *App) resetUserPassword(c *Ctx) *apierr.Error {
	actor := c.Raw
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	password := asString(c.Body()["password"])
	temporary := false
	if password == "" {
		password = "Tmp-" + jsonx.Hex(6) + "!Aa1"
		temporary = true
	} else if apiErr := passwordValidationError(asString(target["username"]), password); apiErr != nil {
		return apiErr
	}
	if err := a.DB.SetUserPasswordPolicy(userID, auth.HashPassword(password), temporary); err != nil {
		return apierr.Unexpected(err)
	}
	_ = a.DB.RevokeAllAuthSessions(userID, "password_reset")
	a.audit("user.password_reset", asString(actor["username"])+" đặt lại mật khẩu cho tài khoản "+userID+".", "")
	payload := map[string]any{"updated": true, "user_id": userID, "must_change_password": temporary}
	if temporary {
		// Show-once: this field is never persisted or returned again.
		payload["temporary_password"] = password
	}
	return c.respond(payload)
}

func (a *App) unlockUser(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	actor := c.Raw
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if err := a.DB.UnlockUser(userID); err != nil {
		return apierr.Unexpected(err)
	}
	username := asString(target["username"])
	auth.ClearUserFailures(username)
	_ = a.DB.LogAuthEvent(userID, username, "auth.account_unlocked", a.clientIP(c.R), c.R.UserAgent())
	a.audit("user.unlocked", asString(actor["username"])+" đã mở khóa đăng nhập cho tài khoản "+username+".", "")
	return c.respond(map[string]any{"updated": true, "user_id": userID, "username": username})
}

func (a *App) deleteUser(c *Ctx) *apierr.Error {
	actor := c.Raw
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if userID == asString(actor["id"]) {
		return apierr.Raise("FORBIDDEN", nil)
	}
	confirm := strings.ToLower(c.Query("confirm"))
	if confirm != "1" && confirm != "true" && confirm != "yes" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "confirm"})
	}
	bots, err := a.DB.CountUserBots(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bots > 0 {
		recipient := strings.TrimSpace(c.Query("transfer_to"))
		if recipient == "" {
			recipient = asString(actor["id"])
		}
		if recipient == "" || recipient == userID {
			return apierr.Raise("USER_HAS_BOTS", map[string]any{"bots": bots})
		}
		target, err := a.DB.GetUserRaw(recipient)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if target == nil || asString(target["deleted_at"]) != "" {
			return apierr.Raise("USER_NOT_FOUND", nil)
		}
		if err := a.DB.ReassignUserBots(userID, recipient); err != nil {
			return apierr.Unexpected(err)
		}
	}
	if asString(target["role"]) == "admin" && asString(target["status"]) == "active" {
		remaining, err := a.DB.CountActiveAdmins(userID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if remaining == 0 {
			return apierr.Raise("LAST_ADMIN", nil)
		}
	}
	if err := a.DB.ReassignMediaOwner(userID, asString(actor["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	_ = a.DB.RevokeAllAuthSessions(userID, "user_deleted")
	if err := a.DB.DeleteUser(userID, asString(c.Raw["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("user.deleted", asString(actor["username"])+" đã xóa tài khoản "+asString(target["username"])+".", "")
	return c.respond(map[string]any{"deleted": userID})
}

func (a *App) transferBot(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	actor := c.Raw
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	switch asString(bot["activity_status"]) {
	case "starting", "running", "stopping":
		return apierr.Raise("BOT_MUST_STOP", nil)
	}
	ownerID := strings.TrimSpace(firstString(c.Body(), "owner_id"))
	var target store.Row
	if ownerID != "" {
		target, err = a.DB.GetUserRaw(ownerID)
		if err != nil {
			return apierr.Unexpected(err)
		}
	}
	if target == nil || asString(target["status"]) != "active" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if err := a.DB.SetBotOwner(botID, ownerID); err != nil {
		return apierr.Unexpected(err)
	}
	_ = a.writeBotJSON(asString(bot["instance_id"]), map[string]any{
		"owner_id": ownerID, "owner_username": asString(target["username"]),
	}, true)
	a.Hub.Publish("bot.owner_changed", &botID, "info", map[string]any{
		"owner_id": ownerID, "owner_username": asString(target["username"]),
	})
	a.audit("bot.owner_changed", asString(actor["username"])+" chuyển bot "+
		asString(bot["instance_id"])+" sang "+asString(target["username"])+".", botID)
	updated, err := a.DB.GetBot(botID)
	if err != nil || updated == nil {
		updated = store.Row{}
	}
	return c.respond(updated)
}

// audit records an informational event; failures never break the action.
func (a *App) audit(eventType, description, botID string) {
	if err := a.DB.AddEvent(a.DB.NewEventID(), botID, eventType, "info", description); err != nil {
		if a.Logger != nil {
			a.Logger.Warn("audit event failed", "type", eventType, "error", err)
		}
	}
}

// --- webhooks -------------------------------------------------------------

func (a *App) verifyMessenger(c *Ctx) *apierr.Error {
	challenge, ok := a.Webhooks.VerifyMessenger(map[string]string{
		"hub.mode":         c.Query("hub.mode"),
		"hub.verify_token": c.Query("hub.verify_token"),
		"hub.challenge":    c.Query("hub.challenge"),
		"instance_id":      c.Query("instance_id"),
	})
	if !ok {
		c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		c.W.WriteHeader(http.StatusForbidden)
		_, _ = c.W.Write([]byte("Forbidden"))
		return nil
	}
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(http.StatusOK)
	_, _ = c.W.Write([]byte(challenge))
	return nil
}

func (a *App) receiveWebhook(c *Ctx, platformName string) *apierr.Error {
	// Read the raw bytes once: HMAC signatures are computed over the exact body,
	// so re-serialising the decoded map breaks every real Messenger/Zalo
	// signature whenever key order or spacing differs.
	rawBody, _ := io.ReadAll(io.LimitReader(c.R.Body, 8<<20))
	payload := map[string]any{}
	if len(rawBody) > 0 {
		_ = json.Unmarshal(rawBody, &payload)
	}
	instanceID := firstString(payload, "instance_id")
	if instanceID == "" {
		instanceID = c.Query("instance_id")
	}
	headers := map[string]string{}
	for name, values := range c.R.Header {
		if len(values) > 0 {
			headers[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	result, apiErr := a.Webhooks.Handle(platformName, instanceID, payload, headers, c.R.RemoteAddr, rawBody)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(result)
}

func (a *App) receiveMessenger(c *Ctx) *apierr.Error { return a.receiveWebhook(c, "messenger") }
func (a *App) receiveZalo(c *Ctx) *apierr.Error      { return a.receiveWebhook(c, "zalo") }
func (a *App) receiveWhatsApp(c *Ctx) *apierr.Error  { return a.receiveWebhook(c, "whatsapp") }

// verifyMessengerApp answers the shared app-level subscription challenge.
func (a *App) verifyMessengerApp(c *Ctx) *apierr.Error {
	challenge, ok := a.Webhooks.VerifyMessengerApp(map[string]string{
		"hub.mode":         c.Query("hub.mode"),
		"hub.verify_token": c.Query("hub.verify_token"),
		"hub.challenge":    c.Query("hub.challenge"),
	})
	if !ok {
		c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		c.W.WriteHeader(http.StatusForbidden)
		_, _ = c.W.Write([]byte("Forbidden"))
		return nil
	}
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(http.StatusOK)
	_, _ = c.W.Write([]byte(challenge))
	return nil
}

// receiveMessengerApp verifies with the shared app secret and routes each
// Page's entries to its bot.
func (a *App) receiveMessengerApp(c *Ctx) *apierr.Error {
	rawBody, _ := io.ReadAll(io.LimitReader(c.R.Body, 8<<20))
	headers := map[string]string{}
	for name, values := range c.R.Header {
		if len(values) > 0 {
			headers[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	result, apiErr := a.Webhooks.HandleMessengerApp(headers, rawBody)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(result)
}

// --- events and SSE -------------------------------------------------------

func (a *App) listEvents(c *Ctx) *apierr.Error {
	allowed, allowAll := a.allowedBotIDs(c.User)
	requested := c.Query("bot_id")
	if requested != "" && !allowAll && !contains(allowed, requested) {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	items, err := a.DB.ListEvents(store.EventFilter{
		BotID: requested, Severity: c.Query("severity"), Type: c.Query("type"),
		Query: strings.TrimSpace(c.Query("q")),
		Limit: c.Limit(), AllowedBotIDs: allowed, AllowAll: allowAll,
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !c.IsAdmin() {
		redactEventPorts(items)
	}
	types, err := a.DB.ListEventTypes(allowed, allowAll)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": items, "types": types})
}

var eventPortPattern = regexp.MustCompile(`\s*trên\s+cổng\s+\d+`)

func redactEventPorts(items []store.Row) {
	for _, item := range items {
		description := asString(item["description"])
		if description == "" {
			continue
		}
		item["description"] = eventPortPattern.ReplaceAllString(description, "")
	}
}

func (a *App) streamEvents(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	var allowedBots map[string]bool
	if !c.IsAdmin() {
		ids, allowAll := a.allowedBotIDs(c.User)
		if !allowAll {
			allowedBots = make(map[string]bool, len(ids))
			for _, id := range ids {
				allowedBots[id] = true
			}
		}
	}
	subscriber, subscribeErr := a.Hub.SubscribeLimitedFor(userID, c.IsAdmin(), allowedBots)
	if subscribeErr != nil {
		if errors.Is(subscribeErr, realtime.ErrTooManyStreams) {
			return apierr.Raise("SSE_TOO_MANY_STREAMS", nil)
		}
		return apierr.Raise("SERVICE_UNAVAILABLE", map[string]any{"reason": "hub_closed"})
	}
	defer a.Hub.Unsubscribe(subscriber)
	header := c.W.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	header.Set("Connection", "keep-alive")
	flusher, ok := c.W.(http.Flusher)
	if !ok {
		return apierr.Unexpected(nil)
	}
	lastID := 0
	hasCursor := false
	cursor := c.R.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = c.Query("last_event_id")
	}
	if cursor != "" {
		hasCursor = true
		parsed, parseErr := strconv.Atoi(cursor)
		if parseErr != nil || parsed < 0 {
			return apierr.Raise("VALIDATION_CURSOR_INVALID", map[string]any{"last_event_id": cursor})
		}
		lastID = parsed
	}
	if lastID > a.Hub.LastEventID() {
		return apierr.Raise("CURSOR_AHEAD", map[string]any{
			"last_event_id": lastID, "latest_event_id": a.Hub.LastEventID(),
		})
	}
	c.W.WriteHeader(http.StatusOK)
	// Per-response write deadline: SSE is long-lived, so the global server has
	// no WriteTimeout. Refresh before every frame so a stuck peer is dropped
	// without killing idle-but-healthy streams.
	controller := http.NewResponseController(c.W)
	refreshWriteDeadline := func() {
		_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	}
	// Replay what the client missed while disconnected; EventSource sends
	// Last-Event-ID automatically because every frame carries "id: N". A fresh
	// page load has no cursor and already fetches a snapshot, so replaying old
	// notifications would duplicate them (for example system.recovered).
	var messages []realtime.Message
	gap := false
	if hasCursor {
		messages, gap = a.Hub.ReplayWithGapFor(lastID, asString(c.Raw["id"]), c.IsAdmin(), allowedBots)
	}
	if gap {
		refreshWriteDeadline()
		_, _ = c.W.Write([]byte("event: cursor_gap\ndata: {\"last_event_id\": " + strconv.Itoa(lastID) +
			", \"oldest_event_id\": " + strconv.Itoa(a.Hub.OldestEventID()) + "}\n\n"))
		flusher.Flush()
		return nil
	}
	for _, message := range messages {
		refreshWriteDeadline()
		if _, err := c.W.Write([]byte("id: " + strconv.Itoa(message.ID) + "\ndata: " + string(message.Data) + "\n\n")); err != nil {
			return nil
		}
		if message.ID > lastID {
			lastID = message.ID
		}
	}
	refreshWriteDeadline()
	_, _ = c.W.Write([]byte("event: ready\ndata: {\"last_event_id\": " + strconv.Itoa(a.Hub.LastEventID()) + "}\n\n"))
	flusher.Flush()
	sessionID := ""
	if session, ok := currentSession(c); ok {
		sessionID = session.ID
	}
	checkSession := time.NewTicker(10 * time.Second)
	defer checkSession.Stop()
	for {
		select {
		case <-c.R.Context().Done():
			return nil
		case <-checkSession.C:
			if !a.sessionStillActive(sessionID) {
				return nil
			}
		case <-subscriber.Done():
			// The hub drops subscribers that fall behind (buffer full) or when
			// the whole hub shuts down. Without this case the handler blocked
			// forever and leaked a goroutine + socket per reconnect.
			return nil
		case message, open := <-subscriber.Events():
			if !open {
				return nil
			}
			if message.ID <= lastID {
				continue
			}
			lastID = message.ID
			refreshWriteDeadline()
			if _, err := c.W.Write([]byte("id: " + strconv.Itoa(message.ID) + "\ndata: " + string(message.Data) + "\n\n")); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func (a *App) systemStats(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	queues := map[string]any{}
	if a.Sender != nil {
		for name, depth := range a.Sender.Depth() {
			queues[name] = depth
		}
	}
	summary, err := a.Providers.HealthSummary()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"queue":           queues,
		"ai_job_inflight": 0,
		"all_down":        summary["all_down"],
		"defense":         a.defenseSnapshot(),
	})
}

// defenseSnapshot is nil-safe: tests build an App without wiring Defense,
// limits or stats.
func (a *App) defenseSnapshot() map[string]any {
	if a.Defense == nil {
		return map[string]any{"mode": map[string]any{"active": false, "expires_at": int64(0)}}
	}
	return map[string]any{
		"mode":            a.Defense.Snapshot(),
		"inflight":        a.inflight.Inflight(),
		"inflight_cap":    256,
		"requests_total":  a.stats.Requests.Load(),
		"rejected_ip":     a.stats.RejectedIP.Load(),
		"rejected_global": a.stats.RejectedGlobal.Load(),
		"sse_streams":     a.Hub.Count(),
	}
}
