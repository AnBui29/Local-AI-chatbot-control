package api

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

const defaultAccessScopes = "view_conversations,send_messages"

func (a *App) licensePayload(userID string) (map[string]any, *apierr.Error) {
	license, err := a.DB.LicenseForUser(userID)
	if err != nil {
		if err == store.ErrBillingUserMissing {
			return nil, apierr.Raise("USER_NOT_FOUND", nil)
		}
		return nil, apierr.Unexpected(err)
	}
	ledger, err := a.DB.ListTokenLedger(userID, 8)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	return map[string]any{
		"license": license,
		"ledger":  ledger,
		"pricing": map[string]any{
			"basic_ai":          BasicAICost,
			"reply_base":        features.ReplyBaseCost(),
			"reply_suggestions": features.PluginTokenCost("reply_suggestions"),
			"image_reader":      features.PluginTokenCost("image_reader"),
			"inbound_display":   features.InboundDisplayCost(),
			"extra_bot_price":   store.ExtraBotPriceVND,
			"token_value_vnd":   store.TokenValueVND,
			"plan_days":         store.PlanDurationDays,
			"extra_bot_tokens":  store.ExtraBotSlotTokens,
			"extra_bot_days":    store.ExtraBotSlotDays,
			"plan_tokens": map[string]any{
				"starter":    store.PlanTokenPriceStarter,
				"growth":     store.PlanTokenPriceGrowth,
				"enterprise": store.PlanTokenPriceEnterprise,
			},
		},
	}, nil
}

func (a *App) getMyLicense(c *Ctx) *apierr.Error {
	payload, apiErr := a.licensePayload(asString(c.Raw["id"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payload)
}

func (a *App) claimDailyCheckin(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	result, err := a.DB.ClaimDailyCheckin(userID, time.Now().UTC())
	if err != nil {
		if err == store.ErrDailyCheckinPaidPlan {
			return apierr.Raise("DAILY_CHECKIN_UNAVAILABLE", map[string]any{"reason": "paid_plan"})
		}
		return apierr.Unexpected(err)
	}
	payload, apiErr := a.licensePayload(userID)
	if apiErr != nil {
		return apiErr
	}
	payload["checkin"] = map[string]any{
		"claimed": result.Claimed,
		"already": result.Already,
		"amount":  result.Amount,
		"balance": result.Balance,
		"date":    result.Date,
		"next_at": result.NextAt,
	}
	return c.respond(payload)
}

func purchaseRequestID(payload map[string]any) (string, *apierr.Error) {
	requestID := strings.TrimSpace(asString(payload["request_id"]))
	if len(requestID) < 8 || len(requestID) > 128 {
		return "", apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "request_id"})
	}
	return requestID, nil
}

// purchasePlan lets an owner spend paid tokens on a 30-day plan without an
// admin granting it manually. Pricing and downgrade rules live in the store so
// the browser cannot choose what a plan costs.
func (a *App) purchasePlan(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	plan := strings.ToLower(strings.TrimSpace(asString(payload["plan"])))
	if store.PlanTokenPrice(plan) == 0 {
		return apierr.Raise("PLAN_INVALID", nil)
	}
	requestID, apiErr := purchaseRequestID(payload)
	if apiErr != nil {
		return apiErr
	}
	result, err := a.DB.PurchasePlan(userID, plan, "plan:"+userID+":"+requestID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInsufficientPaidTokens):
			return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{
				"field": "paid_tokens", "required": store.PlanTokenPrice(plan),
			})
		case errors.Is(err, store.ErrPlanDowngradeBlocked):
			return apierr.Raise("PLAN_DOWNGRADE_BLOCKED", nil)
		case errors.Is(err, store.ErrPlanInvalid):
			return apierr.Raise("PLAN_INVALID", nil)
		default:
			return apierr.Unexpected(err)
		}
	}
	if a.Hub != nil && !result.Already {
		a.Hub.Publish("user.plan_changed", nil, "info", map[string]any{
			"user_id": userID, "plan": result.Plan,
		})
	}
	out, apiErr := a.licensePayload(userID)
	if apiErr != nil {
		return apiErr
	}
	out["purchase"] = result
	return c.respond(out)
}

// purchaseBotSlots spends paid tokens on extra bot slots for 30 days. Slots
// stack with the plan allowance and with admin grants.
func (a *App) purchaseBotSlots(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	requestID, apiErr := purchaseRequestID(payload)
	if apiErr != nil {
		return apiErr
	}
	quantity := 1
	if value, present := payload["quantity"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < 1 || number > float64(store.MaxBotSlotsPerPurchase) {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "quantity"})
		}
		quantity = int(number)
	}
	result, err := a.DB.PurchaseBotSlots(userID, quantity, "bot_slots:"+userID+":"+requestID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInsufficientPaidTokens):
			return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{
				"field": "paid_tokens", "required": quantity * store.ExtraBotSlotTokens,
			})
		case errors.Is(err, store.ErrBotSlotsInvalid):
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "quantity"})
		default:
			return apierr.Unexpected(err)
		}
	}
	if a.Hub != nil && !result.Already {
		a.Hub.Publish("user.tokens_changed", nil, "info", map[string]any{"user_id": userID})
	}
	out, apiErr := a.licensePayload(userID)
	if apiErr != nil {
		return apiErr
	}
	out["purchase"] = result
	return c.respond(out)
}

func (a *App) getUserLicense(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload, apiErr := a.licensePayload(asString(target["id"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payload)
}

func (a *App) listUserAccess(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	_ = a.DB.ExpireAccessGrants()
	payload, apiErr := a.userAccessPayload(asString(target["id"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payload)
}

func (a *App) userAccessPayload(userID string) (map[string]any, *apierr.Error) {
	quotas, err := a.DB.BotQuotaSnapshot(userID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	quotas["updated_at"] = jsonx.Now()
	return quotas, nil
}

func (a *App) putUserAccess(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload := c.Body()
	days := 30
	if value, present := payload["days"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < 1 || number > 3650 {
			return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "days"})
		}
		days = int(number)
	}
	// Current clients send one total allowance. A limit of -1 means unlimited.
	totalLimit := 0
	hasTotalLimit := false
	if value, present := payload["total"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < -1 || number > 9999 {
			return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "total"})
		}
		totalLimit = int(number)
		hasTotalLimit = true
	}
	// Older clients still send a platform map. Sum it into the single total so
	// an upgrade never keeps a hidden per-platform restriction alive.
	if !hasTotalLimit {
		if rawPlatforms, ok := payload["platforms"]; ok {
			platformMap, ok := rawPlatforms.(map[string]any)
			if !ok {
				return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "platforms"})
			}
			totalLimit = 0
			for _, rawValue := range platformMap {
				number, ok := rawValue.(float64)
				if !ok || number != math.Trunc(number) || number < -1 || number > 99 {
					return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "platforms"})
				}
				if number < 0 {
					totalLimit = -1
					break
				}
				totalLimit += int(number)
				if totalLimit > 9999 {
					return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "platforms"})
				}
			}
			hasTotalLimit = true
		}
	}
	if hasTotalLimit {
		expiresAt := time.Now().UTC().AddDate(0, 0, days).Format(jsonx.TimeFormat)
		if err := a.DB.SetBotLimit(asString(target["id"]), totalLimit, expiresAt, asString(c.Raw["id"])); err != nil {
			if err == store.ErrBotQuotaInvalid {
				return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "total"})
			}
			return apierr.Unexpected(err)
		}
		a.audit("access.quotas_updated", asString(c.Raw["username"])+" cập nhật hạn mức bot cho "+asString(target["username"])+".", "")
		payloadOut, apiErr := a.userAccessPayload(asString(target["id"]))
		if apiErr != nil {
			return apiErr
		}
		return c.respond(payloadOut)
	}

	// Legacy per-bot grants remain accepted for older clients. The current
	// member UI uses the single total bot limit path above.
	botIDs := stringList(payload["bot_ids"])
	scopes := stringList(payload["scope"])
	if len(scopes) == 0 {
		scopes = strings.Split(defaultAccessScopes, ",")
	}
	for _, scope := range scopes {
		if !store.AccessScopes[scope] {
			return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{"scope": scope})
		}
	}
	expiresAt := time.Now().UTC().AddDate(0, 0, days).Format(jsonx.TimeFormat)
	for _, botID := range botIDs {
		bot, err := a.DB.GetBotRaw(botID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if bot == nil || asString(bot["deleted_at"]) != "" {
			return apierr.Raise("BOT_NOT_FOUND", map[string]any{"bot_id": botID})
		}
	}
	if err := a.DB.ReplaceUserAccess(asString(target["id"]), asString(target["username"]), botIDs, scopes, expiresAt, asString(c.Raw["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("access.updated", asString(c.Raw["username"])+" cập nhật quyền bot cho "+asString(target["username"])+".", "")
	payloadOut, apiErr := a.userAccessPayload(asString(target["id"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payloadOut)
}

func (a *App) grantUserTokens(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload := c.Body()
	units := 0
	if value, present := payload["units"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < 1 || number > 100000000 {
			return apierr.Raise("TOKEN_GRANT_INVALID", nil)
		}
		units = int(number)
	}
	if units <= 0 {
		return apierr.Raise("TOKEN_GRANT_INVALID", nil)
	}
	direction := strings.ToLower(strings.TrimSpace(firstString(payload, "direction")))
	subtract := direction == "subtract" || direction == "deduct" || direction == "remove"
	days := 365
	if value, present := payload["days"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < 0 || number > 3650 {
			return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "days"})
		}
		days = int(number)
	}
	expiresAt := ""
	if days > 0 {
		expiresAt = time.Now().UTC().AddDate(0, 0, days).Format(jsonx.TimeFormat)
	}
	reason := strings.TrimSpace(firstString(payload, "reason"))
	if reason == "" {
		reason = "grant"
		if subtract {
			reason = "admin_adjust"
		}
	}
	note := strings.TrimSpace(firstString(payload, "note"))
	catalogTier := strings.ToLower(strings.TrimSpace(firstString(payload, "catalog_tier")))
	if catalogTier != "" && !store.ValidCatalogTier(catalogTier) {
		return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "catalog_tier"})
	}
	targetID := asString(target["id"])
	if subtract {
		sourceKey := ""
		if key := strings.TrimSpace(c.R.Header.Get("Idempotency-Key")); key != "" {
			sourceKey = "adjust:" + targetID + ":" + key
		}
		result, err := a.DB.AdjustTokens(targetID, -float64(units), reason, note, asString(c.Raw["id"]), sourceKey)
		if err != nil {
			return apierr.Unexpected(err)
		}
		a.audit("billing.tokens_adjusted", asString(c.Raw["username"])+" trừ "+jsonx.AsString(units)+" token của "+asString(target["username"])+".", "")
		if a.Hub != nil {
			a.Hub.Publish("user.tokens_changed", nil, "info", map[string]any{"user_id": targetID})
		}
		payloadOut, apiErr := a.licensePayload(targetID)
		if apiErr != nil {
			return apiErr
		}
		payloadOut["grant"] = result
		return c.respond(payloadOut)
	}
	sourceKey := ""
	if key := strings.TrimSpace(c.R.Header.Get("Idempotency-Key")); key != "" {
		sourceKey = "grant:" + targetID + ":" + key
	}
	result, err := a.DB.GrantTokens(targetID, units, reason, note, expiresAt, asString(c.Raw["id"]), sourceKey)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if catalogTier != "" {
		if err := a.DB.SetCatalogTier(targetID, catalogTier); err != nil {
			return apierr.Unexpected(err)
		}
	}
	a.audit("billing.tokens_granted", asString(c.Raw["username"])+" cấp "+jsonx.AsString(units)+" token cho "+asString(target["username"])+".", "")
	if a.Hub != nil {
		a.Hub.Publish("user.tokens_changed", nil, "info", map[string]any{"user_id": targetID})
	}
	payloadOut, apiErr := a.licensePayload(targetID)
	if apiErr != nil {
		return apiErr
	}
	payloadOut["grant"] = result
	return c.respond(payloadOut)
}

func (a *App) setUserPlan(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload := c.Body()
	plan := strings.ToLower(strings.TrimSpace(firstString(payload, "plan")))
	status := strings.ToLower(strings.TrimSpace(firstString(payload, "status")))
	if status == "" {
		status = "active"
	}
	days := 30
	if value, present := payload["days"]; present {
		number, ok := value.(float64)
		if !ok || number != math.Trunc(number) || number < 0 || number > 3650 {
			return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "days"})
		}
		days = int(number)
	}
	expiresAt := ""
	if plan != "free" && days > 0 {
		expiresAt = time.Now().UTC().AddDate(0, 0, days).Format(jsonx.TimeFormat)
	}
	targetID := asString(target["id"])
	if err := a.DB.SetPlan(targetID, plan, status, expiresAt); err != nil {
		return apierr.Raise("LICENSE_INVALID", map[string]any{"reason": err.Error()})
	}
	a.audit("billing.plan_changed", asString(c.Raw["username"])+" đổi gói "+asString(target["username"])+" thành "+plan+".", "")
	if a.Hub != nil {
		a.Hub.Publish("user.plan_changed", nil, "info", map[string]any{
			"user_id":         targetID,
			"plan":            plan,
			"plan_status":     status,
			"plan_expires_at": expiresAt,
		})
	}
	payloadOut, apiErr := a.licensePayload(targetID)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payloadOut)
}

// setUserCatalogTier sets the message pack bought alongside the software plan.
// The pack controls product and add-on capacity; tokens are granted
// separately so an admin can sell the pack without changing the token grant.
func (a *App) setUserCatalogTier(c *Ctx) *apierr.Error {
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil || asString(target["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	tier := strings.ToLower(strings.TrimSpace(firstString(c.Body(), "tier")))
	if !store.ValidCatalogTier(tier) {
		return apierr.Raise("LICENSE_INVALID", map[string]any{"field": "tier"})
	}
	targetID := asString(target["id"])
	if err := a.DB.SetCatalogTier(targetID, tier); err != nil {
		return apierr.Unexpected(err)
	}
	label := "không mua"
	if tier != "" {
		label = tier
	}
	a.audit("billing.catalog_changed", asString(c.Raw["username"])+" đổi gói tin nhắn của "+
		asString(target["username"])+" thành "+label+".", "")
	if a.Hub != nil {
		a.Hub.Publish("user.catalog_changed", nil, "info", map[string]any{
			"user_id": targetID,
			"tier":    tier,
		})
	}
	payloadOut, apiErr := a.licensePayload(targetID)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(payloadOut)
}

// unlockSendGuard clears one per-contact manual-send lock/pause. The owner can
// clear their own locks; admins can clear any user's.
func (a *App) unlockSendGuard(c *Ctx) *apierr.Error {
	guardID := strings.TrimSpace(c.Param("guard_id"))
	guard, err := a.DB.GetManualSendGuardByID(guardID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	isAdmin := asString(c.User["role"]) == "admin"
	if guard == nil || (!isAdmin && guard.OwnerID != asString(c.User["id"])) {
		return apierr.Raise("SEND_GUARD_NOT_FOUND", nil)
	}
	now := time.Now().UTC()
	updated, err := a.DB.UnlockManualSendGuard(guardID, now)
	if err != nil {
		if err == store.ErrManualSendGuardNotFound {
			return apierr.Raise("SEND_GUARD_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	username := asString(c.User["username"])
	if username == "" {
		username = asString(c.User["id"])
	}
	a.audit("security.send_guard_unlocked", fmt.Sprintf(
		"%s mở khóa gửi tay cho %s của bot %s.", username,
		displayContact(guard.ContactName, guard.ContactID), guard.BotID), guard.BotID)
	a.Hub.Publish("security.manual_send_unlocked", &guard.BotID, "info", map[string]any{
		"guard_id": guardID,
		"owner_id": guard.OwnerID,
	})
	security, err := a.DB.ManualSendSecurity(guard.OwnerID, now)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"guard":      store.ManualSendGuardView(*updated, now),
		"security":   security,
	})
}

func displayContact(name, contactID string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return contactID
}
