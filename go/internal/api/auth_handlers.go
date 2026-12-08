package api

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// --- cookie helpers -------------------------------------------------------

func (c *Ctx) clearSession() {
	c.App.clearSessionCookie(c.W)
}

// --- handlers -------------------------------------------------------------

// sessionState answers GET /api/auth/session. It is an open route, so the
// middleware does not resolve the session for it; decode the cookie here like
// apps/control_plane/auth.py:_session_state does.
func (a *App) sessionState(c *Ctx) *apierr.Error {
	count, err := a.DB.CountUsers()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if count == 0 {
		return c.respond(map[string]any{
			"enabled":            true,
			"authenticated":      false,
			"setup_required":     true,
			"allow_registration": a.allowRegistration(),
			"role":               nil,
			"user":               nil,
			"csrf":               nil,
		})
	}
	session := auth.Session{}
	raw := c.Raw
	if raw == nil {
		var apiErr *apierr.Error
		session, raw, apiErr = a.sessionUser(c.R)
		if apiErr != nil {
			return apiErr
		}
	}
	if raw == nil {
		return c.respond(map[string]any{
			"enabled":            true,
			"authenticated":      false,
			"setup_required":     false,
			"allow_registration": a.allowRegistration(),
			"role":               nil,
			"user":               nil,
			"csrf":               nil,
		})
	}
	csrf := c.CSRF
	if csrf == "" {
		csrf = session.CSRF
	}
	return c.respond(map[string]any{
		"enabled":            true,
		"authenticated":      true,
		"setup_required":     false,
		"allow_registration": a.allowRegistration(),
		"role":               asString(raw["role"]),
		"user":               auth.PublicUser(raw),
		"can_send":           a.canSendMessages(raw),
		"csrf":               csrf,
		"blocked":            asBool(raw["click_blocked"]) && asString(raw["role"]) != "admin",
		"block_reason":       asString(raw["click_block_reason"]),
		"click_violations":   asInt(raw["click_violations"]),
	})
}

func (a *App) setup(c *Ctx) *apierr.Error {
	payload := c.Body()
	if _, apiErr := deviceCredentialsFrom(payload); apiErr != nil {
		return apiErr
	}

	username := auth.NormalizeUsername(firstString(payload, "username"))
	if username == "" {
		username = "admin"
	}
	password := asString(payload["password"])
	displayName := strings.TrimSpace(firstString(payload, "display_name"))
	if displayName == "" {
		displayName = username
	}
	if !auth.ValidUsername(username, true) {
		return apierr.Raise("USERNAME_INVALID", nil)
	}
	if apiErr := passwordValidationError(username, password); apiErr != nil {
		return apiErr
	}
	name, ok := auth.ValidateDisplayName(displayName)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
	}

	count, err := a.DB.CountUsers()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if count > 0 {
		return apierr.Raise("SETUP_ALREADY_COMPLETED", nil)
	}
	raw, err := a.DB.CreateUser(store.CreateUserParams{
		ID:           "u_" + jsonx.Hex(6),
		Username:     username,
		DisplayName:  name,
		PasswordHash: auth.HashPassword(password),
		Role:         "admin",
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	if _, err := a.DB.ClaimUnownedBots(asString(raw["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	if err := a.DB.BackfillMediaAssets(asString(raw["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	if a.OnSetup != nil {
		a.OnSetup(raw)
	}
	data, apiErr := c.startSession(raw, payload)
	if apiErr != nil {
		return apiErr
	}
	return c.respondStatus(201, data)
}

func (a *App) register(c *Ctx) *apierr.Error {
	if a.attackMode() {
		return apierr.Raise("REGISTRATION_DISABLED", map[string]any{"reason": "defense_mode"})
	}
	if !a.Settings.AllowRegistration {
		return apierr.Raise("REGISTRATION_DISABLED", nil)
	}
	count, err := a.DB.CountUsers()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if count == 0 {
		return apierr.Raise("SETUP_REQUIRED", nil)
	}
	ip := a.clientIP(c.R)
	if allowed, err := a.DB.RegistrationIPAllowed(ip, time.Now(), store.RegistrationIPWindow); err != nil {
		return apierr.Unexpected(err)
	} else if !allowed {
		return registrationRateLimited(c)
	}
	payload := c.Body()
	if _, apiErr := deviceCredentialsFrom(payload); apiErr != nil {
		return apiErr
	}

	username := auth.NormalizeUsername(firstString(payload, "username"))
	password := asString(payload["password"])
	displayName := strings.TrimSpace(firstString(payload, "display_name"))
	if displayName == "" {
		displayName = username
	}
	if !auth.ValidUsername(username, false) {
		return apierr.Raise("USERNAME_INVALID", nil)
	}
	if apiErr := passwordValidationError(username, password); apiErr != nil {
		return apiErr
	}
	name, ok := auth.ValidateDisplayName(displayName)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
	}
	email := auth.NormalizeEmail(firstString(payload, "email"))
	if email != "" && !auth.ValidEmail(email) {
		return apierr.Raise("EMAIL_INVALID", nil)
	}
	if existing, err := a.DB.GetUserByUsername(username); err != nil {
		return apierr.Unexpected(err)
	} else if existing != nil {
		return apierr.Raise("USERNAME_TAKEN", nil)
	}
	if email != "" {
		if existing, err := a.DB.GetUserByEmail(email); err != nil {
			return apierr.Unexpected(err)
		} else if existing != nil {
			return apierr.Raise("EMAIL_TAKEN", nil)
		}
	}
	raw, err := a.DB.CreateUserWithinIPLimit(store.CreateUserParams{
		ID:           "u_" + jsonx.Hex(6),
		Username:     username,
		DisplayName:  name,
		PasswordHash: auth.HashPassword(password),
		Role:         "user",
		Email:        email,
	}, ip, time.Now(), store.RegistrationIPWindow)
	if errors.Is(err, store.ErrRegistrationRateLimited) {
		return registrationRateLimited(c)
	}
	if err != nil {
		return apierr.Raise("USERNAME_TAKEN", nil)
	}
	if email != "" && a.mailEnabled() {
		if apiErr := a.sendEmailToken(c, raw, store.EmailTokenVerify, email, emailVerifyTTL, false); apiErr != nil {
			if a.Logger != nil {
				a.Logger.Warn("register verification mail failed", "error", apiErr)
			}
		}
	}
	data, apiErr := c.startSession(raw, payload)
	if apiErr != nil {
		return apiErr
	}
	return c.respondStatus(201, data)
}

func registrationRateLimited(c *Ctx) *apierr.Error {
	retryAfter := int(store.RegistrationIPWindow.Seconds())
	c.W.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	return apierr.Raise("REGISTRATION_RATE_LIMITED", map[string]any{"retry_after": retryAfter})
}

func (a *App) login(c *Ctx) *apierr.Error {
	payload := c.Body()
	username := auth.NormalizeUsername(firstString(payload, "username"))
	password := asString(payload["password"])
	if username == "" || strings.TrimSpace(password) == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", nil)
	}
	count, err := a.DB.CountUsers()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if count == 0 {
		return apierr.Raise("SETUP_REQUIRED", nil)
	}
	if _, apiErr := deviceCredentialsFrom(payload); apiErr != nil {
		return apiErr
	}

	client := a.clientIP(c.R)
	if auth.RateLimited(client, username) {
		// A locked account must still get the actionable lock message even
		// after the in-memory rate limiter has tripped.
		if raw, lookupErr := a.DB.GetUserByUsername(username); lookupErr == nil && raw != nil {
			if lock, lockErr := a.DB.ReadLoginLock(asString(raw["id"])); lockErr == nil && lock.Active(time.Now().UTC()) {
				return loginLockError(lock, a.softLock())
			}
		}
		c.W.Header().Set("Retry-After", "300")
		writeError(c.W, apierr.Raise("AUTH_RATE_LIMITED", nil))
		return nil
	}
	var raw store.Row
	if username != "" {
		raw, err = a.DB.GetUserByUsername(username)
		if err != nil {
			return apierr.Unexpected(err)
		}
	}
	if raw == nil {
		auth.DummyVerify(password)
		auth.RecordFailure(client, username)
		return apierr.Raise("AUTH_INVALID", nil)
	}
	userID := asString(raw["id"])
	lock, err := a.DB.ReadLoginLock(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if lock.Active(time.Now().UTC()) {
		// Spend the same PBKDF2 work as a normal verification so a locked
		// account is not distinguishable by response time. Count this request
		// in the RAM limiter too, otherwise a locked account could be hammered
		// with unlimited expensive 423 responses.
		auth.RecordFailure(client, username)
		auth.DummyVerify(password)
		_ = a.DB.LogAuthEvent(userID, username, "auth.login_blocked", client, c.R.UserAgent())
		return loginLockError(lock, a.softLock())
	}
	if asString(raw["status"]) != "active" {
		auth.RecordFailure(client, username)
		return apierr.Raise("AUTH_DISABLED", nil)
	}
	if apiErr := a.subAccountBlocked(raw); apiErr != nil {
		auth.RecordFailure(client, username)
		return apiErr
	}
	if !auth.VerifyPassword(password, asString(raw["password_hash"])) {
		auth.RecordFailure(client, username)
		result, lockErr := a.DB.RecordLoginFailure(userID, time.Now().UTC(),
			a.lockThreshold(), a.lockWindow(), a.softLock(), a.lockPermanentAfter())
		if lockErr != nil {
			return apierr.Unexpected(lockErr)
		}
		_ = a.DB.LogAuthEvent(userID, username, "auth.login_failed", client, c.R.UserAgent())
		if result.Active(time.Now().UTC()) {
			event := "auth.account_locked_soft"
			description := "Tài khoản " + username + " bị tạm khóa " + formatLockDuration(a.softLock()) + " do sai mật khẩu quá nhiều lần."
			if result.LockLevel == store.LoginLockPermanent {
				event = "auth.account_locked_permanent"
				description = "Tài khoản " + username + " bị khóa vĩnh viễn do sai mật khẩu quá nhiều lần; cần admin mở khóa."
			}
			_ = a.DB.LogAuthEvent(userID, username, event, client, c.R.UserAgent())
			a.audit(event, description, "")
			return loginLockError(result, a.softLock())
		}
		return apierr.Raise("AUTH_INVALID", nil)
	}
	auth.ClearFailures(client, username)
	if err := a.DB.ClearLoginFailures(userID); err != nil {
		return apierr.Unexpected(err)
	}
	data, apiErr := c.startSession(raw, payload)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(data)
}

func (a *App) lockThreshold() int {
	if a.Settings != nil && a.Settings.LoginLockThreshold > 0 {
		return a.Settings.LoginLockThreshold
	}
	return 5
}

func (a *App) lockWindow() time.Duration {
	if a.Settings != nil && a.Settings.LoginLockWindowMinutes > 0 {
		return time.Duration(a.Settings.LoginLockWindowMinutes) * time.Minute
	}
	return 15 * time.Minute
}

func (a *App) softLock() time.Duration {
	if a.Settings != nil && a.Settings.LoginLockMinutes > 0 {
		return time.Duration(a.Settings.LoginLockMinutes) * time.Minute
	}
	return 300 * time.Minute
}

func (a *App) lockPermanentAfter() int {
	if a.Settings != nil {
		return a.Settings.LoginLockPermanentAfter
	}
	return 0
}

func loginLockError(lock store.LoginLock, fallback time.Duration) *apierr.Error {
	if lock.LockLevel == store.LoginLockPermanent {
		return apierr.Raise("AUTH_LOCKED_PERMANENT", map[string]any{"permanent": true})
	}
	remaining := fallback
	if until, ok := store.ParseTime(lock.LockedUntil); ok {
		if seconds := int(time.Until(until).Seconds()); seconds > 0 {
			remaining = time.Duration(seconds) * time.Second
		}
	}
	if remaining <= 0 {
		remaining = 5 * time.Hour
	}
	apiErr := apierr.Raise("AUTH_LOCKED", map[string]any{
		"permanent":    false,
		"locked_until": lock.LockedUntil,
		"retry_after":  int(remaining.Seconds()),
	})
	apiErr.Spec.Message = "Tài khoản tạm khóa do sai mật khẩu quá nhiều lần. Thử lại sau " +
		formatLockDuration(remaining) + "."
	return apiErr
}

func formatLockDuration(d time.Duration) string {
	if d <= 0 {
		return "ít phút"
	}
	if d >= time.Hour {
		return fmt.Sprintf("%d giờ", int(math.Ceil(d.Hours())))
	}
	return fmt.Sprintf("%d phút", int(math.Ceil(d.Minutes())))
}

func (a *App) logout(c *Ctx) *apierr.Error {
	if cookie, err := c.R.Cookie(auth.CookieName); err == nil && cookie.Value != "" {
		_ = a.DB.RevokeAuthSessionByTokenHash(a.Sessions.HashToken(cookie.Value), "logout")
	}
	c.clearSession()
	return c.respond(map[string]any{"authenticated": false})
}

func (a *App) changePassword(c *Ctx) *apierr.Error {
	if c.Raw == nil {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	current := asString(payload["current_password"])
	next := asString(payload["new_password"])
	if apiErr := passwordValidationError(asString(c.Raw["username"]), next); apiErr != nil {
		return apiErr
	}
	if !auth.VerifyPassword(current, asString(c.Raw["password_hash"])) {
		return apierr.Raise("AUTH_INVALID", nil)
	}
	if err := a.DB.SetUserPassword(asString(c.Raw["id"]), auth.HashPassword(next)); err != nil {
		return apierr.Unexpected(err)
	}
	updated, err := a.DB.GetUserRaw(asString(c.Raw["id"]))
	if err != nil || updated == nil {
		updated = c.Raw
	}
	session, _ := c.R.Context().Value(sessionKey).(auth.Session)
	deviceKey := strings.TrimSpace(c.R.Header.Get("X-Device-Key"))
	if session.ID == "" || deviceKey == "" {
		c.clearSession()
		return apierr.Raise("SESSION_DEVICE_MISMATCH", nil)
	}
	// A password change invalidates every other device. Keep this browser
	// signed in by issuing a fresh session for its existing device id.
	if err := a.DB.RevokeAllAuthSessions(asString(updated["id"]), "password_change"); err != nil {
		return apierr.Unexpected(err)
	}
	data, apiErr := c.startSession(updated, map[string]any{
		"device_id":  session.DeviceID,
		"device_key": deviceKey,
	})
	if apiErr != nil {
		return apiErr
	}
	data["updated"] = true
	return c.respond(data)
}
