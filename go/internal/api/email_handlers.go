package api

import (
	"errors"
	"html"
	"net/http"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/mailer"
	"botcontrolplane/internal/store"
)

const (
	emailVerifyTTL = 24 * time.Hour
	emailResetTTL  = 30 * time.Minute
	emailCooldown  = 60 * time.Second
	// One mailbox may receive at most two reset mails per UTC day, no matter
	// which account or IP requests them; admin manual sends bypass the cap.
	emailResetDailyLimit = 2
)

// mailEnabled is nil-safe for Apps built without a mailer (tests, CLI tools).
func (a *App) mailEnabled() bool { return a.Mailer != nil && a.Mailer.Enabled() }

// publicBaseURL builds the origin used inside email links.
func (a *App) publicBaseURL(r *http.Request) string {
	if a.Settings != nil && a.Settings.PublicOrigin != "" {
		return a.Settings.PublicOrigin
	}
	scheme := "http"
	if r.TLS != nil || (a.Settings != nil && a.Settings.HTTPS) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// sendEmailToken mints a single-use token and mails the link. A resend inside
// the cooldown window is silently skipped so the response stays uniform.
// Reset mails also consume a per-recipient daily slot; force (admin manual
// send) skips both the cooldown and the daily cap.
func (a *App) sendEmailToken(c *Ctx, raw store.Row, kind, email string, ttl time.Duration, force bool) *apierr.Error {
	userID := asString(raw["id"])
	if !force {
		if age, ok := a.DB.LatestEmailTokenAge(userID, kind); ok && age < emailCooldown {
			return nil
		}
	}
	day := store.MailDay(time.Now())
	reserved := false
	if kind == store.EmailTokenReset && !force {
		ok, err := a.DB.ReserveResetEmailSlot(email, day, emailResetDailyLimit)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if !ok {
			return nil
		}
		reserved = true
	}
	token := jsonx.RandomURLToken(32)
	if err := a.DB.CreateEmailToken(userID, kind, a.Sessions.HashToken(token), email, ttl); err != nil {
		return apierr.Unexpected(err)
	}
	base := a.publicBaseURL(c.R)
	var subject, link, heading, intro, expiry string
	if kind == store.EmailTokenReset {
		subject = "Đặt lại mật khẩu Bot Control Plane"
		link = base + "/#/reset-password?token=" + token
		heading = "Đặt lại mật khẩu"
		intro = "Bạn (hoặc ai đó) vừa yêu cầu đặt lại mật khẩu cho tài khoản <strong>" +
			html.EscapeString(asString(raw["username"])) + "</strong>. Bấm nút bên dưới để chọn mật khẩu mới."
		expiry = "Liên kết hết hạn sau 30 phút và chỉ dùng được một lần."
	} else {
		subject = "Xác minh email Bot Control Plane"
		link = base + "/#/verify-email?token=" + token
		heading = "Xác minh email"
		intro = "Xác nhận địa chỉ email này cho tài khoản <strong>" +
			html.EscapeString(asString(raw["username"])) + "</strong> trên Bot Control Plane."
		expiry = "Liên kết hết hạn sau 24 giờ và chỉ dùng được một lần."
	}
	body := "<div style=\"font-family:Arial,sans-serif;max-width:480px;margin:0 auto\">" +
		"<h2 style=\"color:#111\">" + heading + "</h2>" +
		"<p>" + intro + "</p>" +
		"<p style=\"margin:24px 0\"><a href=\"" + html.EscapeString(link) + "\" " +
		"style=\"background:#2563eb;color:#fff;padding:12px 24px;border-radius:8px;text-decoration:none;display:inline-block\">" +
		heading + "</a></p>" +
		"<p style=\"color:#555;font-size:13px\">" + expiry + "</p>" +
		"<p style=\"color:#555;font-size:13px\">Nếu bạn không yêu cầu, hãy bỏ qua mail này. " +
		"Mật khẩu của bạn không thay đổi cho tới khi bấm liên kết.</p>" +
		"</div>"
	if err := a.Mailer.Send(email, subject, body); err != nil {
		if reserved {
			_ = a.DB.ReleaseResetEmailSlot(email, day)
		}
		if a.Logger != nil {
			a.Logger.Error("mail.send_failed", "kind", kind, "error", err)
		}
		if errors.Is(err, mailer.ErrQuotaExceeded) {
			return apierr.Raise("MAIL_QUOTA_EXCEEDED", nil)
		}
		return apierr.Raise("MAIL_SEND_FAILED", nil)
	}
	return nil
}

// forgotPassword answers uniformly so the endpoint cannot enumerate accounts.
func (a *App) forgotPassword(c *Ctx) *apierr.Error {
	if !a.mailEnabled() {
		return apierr.Raise("MAIL_NOT_CONFIGURED", nil)
	}
	payload := c.Body()
	email := auth.NormalizeEmail(firstString(payload, "email"))
	username := auth.NormalizeUsername(firstString(payload, "username"))
	client := a.clientIP(c.R)
	if !auth.AllowEmailRequest(client) || !auth.AllowEmailRequest("target:"+email+":"+username) {
		return apierr.Raise("EMAIL_RATE_LIMITED", nil)
	}
	_ = a.DB.PurgeEmailTokens()
	var raw store.Row
	var err error
	switch {
	case email != "":
		raw, err = a.DB.GetUserByEmail(email)
	case username != "":
		raw, err = a.DB.GetUserByUsername(username)
	}
	if err != nil {
		return apierr.Unexpected(err)
	}
	sent := map[string]any{"sent": true}
	if raw == nil || asString(raw["status"]) != "active" {
		return c.respond(sent)
	}
	// A reset link must only go to an address the account owner proved they
	// control. Otherwise anyone who briefly holds a session could point the
	// account at their own mailbox and take it over later.
	if !asBool(raw["email_verified"]) {
		return c.respond(sent)
	}
	target := auth.NormalizeEmail(asString(raw["email"]))
	if target == "" {
		return c.respond(sent)
	}
	if apiErr := a.sendEmailToken(c, raw, store.EmailTokenReset, target, emailResetTTL, false); apiErr != nil {
		return apiErr
	}
	_ = a.DB.LogAuthEvent(asString(raw["id"]), asString(raw["username"]), "auth.password_reset_requested", client, c.R.UserAgent())
	return c.respond(sent)
}

// adminSendResetEmail lets an operator mail a reset link by hand when the
// recipient hit the daily self-service cap.
func (a *App) adminSendResetEmail(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	if !a.mailEnabled() {
		return apierr.Raise("MAIL_NOT_CONFIGURED", nil)
	}
	target, err := a.DB.GetUserRaw(c.Param("user_id"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	email := auth.NormalizeEmail(asString(target["email"]))
	if email == "" {
		return apierr.Raise("EMAIL_REQUIRED", nil)
	}
	if apiErr := a.sendEmailToken(c, target, store.EmailTokenReset, email, emailResetTTL, true); apiErr != nil {
		return apiErr
	}
	_ = a.DB.LogAuthEvent(asString(target["id"]), asString(target["username"]), "auth.password_reset_requested", a.clientIP(c.R), c.R.UserAgent())
	a.audit("user.reset_email", asString(c.Raw["username"])+" gửi tay mail đặt lại mật khẩu cho tài khoản "+asString(target["username"])+".", "")
	return c.respond(map[string]any{"sent": true})
}

func (a *App) resetPassword(c *Ctx) *apierr.Error {
	payload := c.Body()
	token := strings.TrimSpace(firstString(payload, "token"))
	password := asString(payload["new_password"])
	if token == "" {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	row, err := a.DB.ConsumeEmailToken(a.Sessions.HashToken(token), store.EmailTokenReset)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if row == nil {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	userID := asString(row["user_id"])
	raw, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if raw == nil || asString(raw["status"]) != "active" {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	if apiErr := passwordValidationError(asString(raw["username"]), password); apiErr != nil {
		return apiErr
	}
	if err := a.DB.SetUserPasswordPolicy(userID, auth.HashPassword(password), false); err != nil {
		return apierr.Unexpected(err)
	}
	if err := a.DB.RevokeAllAuthSessions(userID, "password_reset"); err != nil {
		return apierr.Unexpected(err)
	}
	client := a.clientIP(c.R)
	_ = a.DB.LogAuthEvent(userID, asString(raw["username"]), "auth.password_reset", client, c.R.UserAgent())
	a.audit("auth.password_reset", "Tài khoản "+asString(raw["username"])+" đặt lại mật khẩu qua email.", "")
	return c.respond(map[string]any{"updated": true})
}

func (a *App) verifyEmail(c *Ctx) *apierr.Error {
	token := strings.TrimSpace(firstString(c.Body(), "token"))
	if token == "" {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	row, err := a.DB.ConsumeEmailToken(a.Sessions.HashToken(token), store.EmailTokenVerify)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if row == nil {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	userID := asString(row["user_id"])
	raw, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	// A token only verifies the address it was issued for; changing the email
	// afterwards must not let an old link verify the new one.
	if raw == nil || auth.NormalizeEmail(asString(raw["email"])) != auth.NormalizeEmail(asString(row["email"])) {
		return apierr.Raise("EMAIL_TOKEN_INVALID", nil)
	}
	if err := a.DB.MarkEmailVerified(userID); err != nil {
		return apierr.Unexpected(err)
	}
	_ = a.DB.LogAuthEvent(userID, asString(raw["username"]), "auth.email_verified", a.clientIP(c.R), c.R.UserAgent())
	return c.respond(map[string]any{"verified": true, "email": asString(row["email"])})
}

func (a *App) resendVerification(c *Ctx) *apierr.Error {
	if c.Raw == nil {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	if !a.mailEnabled() {
		return apierr.Raise("MAIL_NOT_CONFIGURED", nil)
	}
	email := auth.NormalizeEmail(asString(c.Raw["email"]))
	if email == "" {
		return apierr.Raise("EMAIL_REQUIRED", nil)
	}
	if asBool(c.Raw["email_verified"]) {
		return c.respond(map[string]any{"sent": false, "verified": true})
	}
	if !auth.AllowEmailRequest(asString(c.Raw["id"])) {
		return apierr.Raise("EMAIL_RATE_LIMITED", nil)
	}
	if apiErr := a.sendEmailToken(c, c.Raw, store.EmailTokenVerify, email, emailVerifyTTL, false); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"sent": true})
}

// setMyEmail lets a signed-in account add or change its email. The address
// always starts unverified and a verification link is sent when SMTP is on.
func (a *App) setMyEmail(c *Ctx) *apierr.Error {
	if c.Raw == nil {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	email := auth.NormalizeEmail(firstString(c.Body(), "email"))
	if !auth.ValidEmail(email) {
		return apierr.Raise("EMAIL_INVALID", nil)
	}
	userID := asString(c.Raw["id"])
	currentEmail := auth.NormalizeEmail(asString(c.Raw["email"]))
	if strings.EqualFold(email, currentEmail) {
		return c.respond(map[string]any{
			"email":             email,
			"email_verified":    asBool(c.Raw["email_verified"]),
			"verification_sent": false,
		})
	}
	// Changing the recovery address is a sensitive account change. Require the
	// current password so a stolen session cannot redirect password resets.
	current := asString(c.Body()["current_password"])
	if !auth.VerifyPassword(current, asString(c.Raw["password_hash"])) {
		return apierr.Raise("AUTH_PASSWORD_INVALID", nil)
	}
	if existing, err := a.DB.GetUserByEmail(email); err != nil {
		return apierr.Unexpected(err)
	} else if existing != nil && asString(existing["id"]) != userID {
		return apierr.Raise("EMAIL_TAKEN", nil)
	}
	if err := a.DB.SetUserEmail(userID, email, false); err != nil {
		return apierr.Unexpected(err)
	}
	updated, err := a.DB.GetUserRaw(userID)
	if err != nil || updated == nil {
		updated = c.Raw
	}
	sent := false
	if a.mailEnabled() {
		if apiErr := a.sendEmailToken(c, updated, store.EmailTokenVerify, email, emailVerifyTTL, false); apiErr != nil {
			return apiErr
		}
		sent = true
	}
	return c.respond(map[string]any{"email": email, "email_verified": false, "verification_sent": sent})
}
