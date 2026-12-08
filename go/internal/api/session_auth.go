package api

import (
	"net/http"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// deviceCredentials is what the browser sends once at login. The raw device
// key is never stored; only its keyed hash lives in SQLite.
type deviceCredentials struct {
	ID    string
	Key   string
	Label string
}

func deviceCredentialsFrom(payload map[string]any) (deviceCredentials, *apierr.Error) {
	creds := deviceCredentials{
		ID:    strings.TrimSpace(firstString(payload, "device_id")),
		Key:   strings.TrimSpace(firstString(payload, "device_key")),
		Label: strings.TrimSpace(firstString(payload, "device_label")),
	}
	if !auth.ValidDeviceID(creds.ID) || !auth.ValidDeviceKey(creds.Key) {
		return creds, apierr.Raise("DEVICE_REQUIRED", nil)
	}
	if len([]rune(creds.Label)) > 120 {
		creds.Label = string([]rune(creds.Label)[:120])
	}
	return creds, nil
}

// startSession creates a server-side session, rotates the cookie token and
// enforces the per-user cap. It returns the Python-shaped login payload.
func (c *Ctx) startSession(raw store.Row, payload map[string]any) (map[string]any, *apierr.Error) {
	creds, apiErr := deviceCredentialsFrom(payload)
	if apiErr != nil {
		return nil, apiErr
	}
	now := time.Now().UTC()
	expires := now.Add(auth.SessionIdleLifetime)
	absolute := now.Add(auth.SessionMaxLifetime)
	if expires.After(absolute) {
		expires = absolute
	}
	token := auth.NewSessionToken()
	params := store.AuthSessionParams{
		ID:             auth.NewSessionID(),
		UserID:         asString(raw["id"]),
		TokenHash:      c.App.Sessions.HashToken(token),
		DeviceID:       creds.ID,
		DeviceKeyHash:  c.App.Sessions.HashDeviceKey(creds.Key),
		SessionVersion: auth.SessionVersion(raw),
		DeviceLabel:    creds.Label,
		UserAgent:      truncate(c.R.UserAgent(), 512),
		IP:             c.App.clientIP(c.R),
		CreatedAt:      now.Format(jsonx.TimeFormat),
		ExpiresAt:      expires.Format(jsonx.TimeFormat),
	}
	sessionID, evicted, err := c.App.DB.CreateAuthSession(params, 2)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	csrf := c.App.Sessions.CSRF(sessionID)
	c.App.setSessionCookie(c.W, token)
	_ = c.App.DB.TouchLastLogin(asString(raw["id"]))
	if len(evicted) > 0 {
		c.App.audit("auth.session_limit",
			"Đăng nhập thiết bị thứ 3; đã đăng xuất phiên cũ nhất.", "")
	}
	return map[string]any{
		"authenticated":      true,
		"allow_registration": c.App.Settings.AllowRegistration,
		"role":               asString(raw["role"]),
		"user":               auth.PublicUser(raw),
		"csrf":               csrf,
		"blocked":            asBool(raw["click_blocked"]) && asString(raw["role"]) != "admin",
		"block_reason":       asString(raw["click_block_reason"]),
		"click_violations":   asInt(raw["click_violations"]),
		"session_id":         sessionID,
		"sessions_limit":     2,
	}, nil
}

func (a *App) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.Sessions.Secure(),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(auth.SessionIdleLifetime.Seconds()),
	})
}

func (a *App) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   a.Sessions.Secure(),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// sessionUser resolves the opaque cookie to a live server-side session, checks
// the device proof and returns the current user. A stolen cookie without the
// browser-held device key is rejected here.
func (a *App) sessionUser(r *http.Request) (auth.Session, store.Row, *apierr.Error) {
	cookie, err := r.Cookie(auth.CookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return auth.Session{}, nil, nil
	}
	token := strings.TrimSpace(cookie.Value)
	row, err := a.DB.GetAuthSessionByTokenHash(a.Sessions.HashToken(token))
	if err != nil {
		return auth.Session{}, nil, apierr.Unexpected(err)
	}
	if row == nil {
		return auth.Session{}, nil, apierr.Raise("SESSION_REVOKED", nil)
	}
	if asString(row["revoked_at"]) != "" {
		return auth.Session{}, nil, apierr.Raise("SESSION_REVOKED", map[string]any{
			"reason": asString(row["revoke_reason"]),
		})
	}
	expiresAt, ok := store.ParseTime(asString(row["expires_at"]))
	if !ok || time.Now().After(expiresAt) {
		_, _ = a.DB.RevokeAuthSession(asString(row["id"]), "", "expired")
		return auth.Session{}, nil, apierr.Raise("SESSION_EXPIRED", nil)
	}
	createdAt, _ := store.ParseTime(asString(row["created_at"]))
	if !createdAt.IsZero() && time.Now().After(createdAt.Add(auth.SessionMaxLifetime)) {
		_, _ = a.DB.RevokeAuthSession(asString(row["id"]), "", "absolute_expired")
		return auth.Session{}, nil, apierr.Raise("SESSION_EXPIRED", nil)
	}
	userID := asString(row["user_id"])
	raw, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return auth.Session{}, nil, apierr.Unexpected(err)
	}
	if raw == nil || asString(raw["status"]) != "active" {
		_, _ = a.DB.RevokeAuthSession(asString(row["id"]), "", "user_disabled")
		return auth.Session{}, nil, apierr.Raise("AUTH_DISABLED", nil)
	}
	if apiErr := a.subAccountBlocked(raw); apiErr != nil {
		_, _ = a.DB.RevokeAuthSession(asString(row["id"]), "", "sub_expired")
		return auth.Session{}, nil, apiErr
	}
	if asInt(row["session_version"]) != auth.SessionVersion(raw) {
		_, _ = a.DB.RevokeAuthSession(asString(row["id"]), "", "session_version")
		return auth.Session{}, nil, apierr.Raise("SESSION_REVOKED", nil)
	}
	if err := a.requireDeviceProof(r, row); err != nil {
		return auth.Session{}, nil, err
	}

	session := auth.Session{
		ID:        asString(row["id"]),
		UserID:    userID,
		DeviceID:  asString(row["device_id"]),
		Token:     token,
		ExpiresAt: expiresAt,
		CreatedAt: createdAt,
		CSRF:      a.Sessions.CSRF(asString(row["id"])),
	}
	lastSeen, _ := store.ParseTime(asString(row["last_seen_at"]))
	now := time.Now().UTC()
	if lastSeen.IsZero() || now.Sub(lastSeen) > time.Minute {
		expires := now.Add(auth.SessionIdleLifetime)
		if absolute := createdAt.Add(auth.SessionMaxLifetime); !absolute.IsZero() && expires.After(absolute) {
			expires = absolute
		}
		_ = a.DB.TouchAuthSession(session.ID, now.Format(jsonx.TimeFormat), expires.Format(jsonx.TimeFormat))
		session.ExpiresAt = expires
	}
	return session, raw, nil
}

func (a *App) requireDeviceProof(r *http.Request, row store.Row) *apierr.Error {
	deviceID := strings.TrimSpace(r.Header.Get("X-Device-Id"))
	deviceKey := strings.TrimSpace(r.Header.Get("X-Device-Key"))
	storedID := asString(row["device_id"])
	storedHash := asString(row["device_key_hash"])
	if deviceID == "" || deviceKey == "" ||
		!auth.SecureEqual(deviceID, storedID) ||
		!auth.SecureEqual(a.Sessions.HashDeviceKey(deviceKey), storedHash) {
		return apierr.Raise("SESSION_DEVICE_MISMATCH", nil)
	}
	return nil
}

// sessionStillActive re-checks a live session for the SSE stream. EventSource
// is authenticated once when it connects; without this, a revoked session
// would keep receiving events until it happened to reconnect.
func (a *App) sessionStillActive(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	row, err := a.DB.GetAuthSession(sessionID)
	if err != nil || row == nil || asString(row["revoked_at"]) != "" {
		return false
	}
	expiresAt, ok := store.ParseTime(asString(row["expires_at"]))
	if !ok || time.Now().After(expiresAt) {
		return false
	}
	raw, err := a.DB.GetUserRaw(asString(row["user_id"]))
	if err != nil || raw == nil || asString(raw["status"]) != "active" {
		return false
	}
	return asInt(row["session_version"]) == auth.SessionVersion(raw)
}

// ticketSession resolves a signed capability for GET endpoints that cannot
// send custom headers (SSE and media elements). It deliberately bypasses the
// device header check: the ticket itself is only mintable by an authenticated,
// device-bound request.
func (a *App) ticketSession(r *http.Request, kind string) (auth.Session, store.Row, bool, *apierr.Error) {
	value := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if value == "" {
		return auth.Session{}, nil, false, nil
	}
	sessionID, _, ok := a.Sessions.ParseTicket(kind, value)
	if !ok {
		return auth.Session{}, nil, true, apierr.Raise("SESSION_TICKET_INVALID", nil)
	}
	row, err := a.DB.GetAuthSession(sessionID)
	if err != nil {
		return auth.Session{}, nil, true, apierr.Unexpected(err)
	}
	if row == nil || asString(row["revoked_at"]) != "" {
		return auth.Session{}, nil, true, apierr.Raise("SESSION_REVOKED", nil)
	}
	expiresAt, ok := store.ParseTime(asString(row["expires_at"]))
	if !ok || time.Now().After(expiresAt) {
		return auth.Session{}, nil, true, apierr.Raise("SESSION_EXPIRED", nil)
	}
	raw, err := a.DB.GetUserRaw(asString(row["user_id"]))
	if err != nil {
		return auth.Session{}, nil, true, apierr.Unexpected(err)
	}
	if raw == nil || asString(raw["status"]) != "active" {
		return auth.Session{}, nil, true, apierr.Raise("AUTH_DISABLED", nil)
	}
	if asInt(row["session_version"]) != auth.SessionVersion(raw) {
		return auth.Session{}, nil, true, apierr.Raise("SESSION_REVOKED", nil)
	}
	return auth.Session{
		ID:        asString(row["id"]),
		UserID:    asString(row["user_id"]),
		DeviceID:  asString(row["device_id"]),
		ExpiresAt: expiresAt,
		CSRF:      a.Sessions.CSRF(asString(row["id"])),
	}, raw, true, nil
}

// writeSessionCookie refreshes the cookie lifetime after a successful request.
func (a *App) writeSessionCookie(r *http.Request, session auth.Session) {
	if session.Token == "" {
		return
	}
	writer := a.writerFor(r)
	if writer == nil {
		return
	}
	a.setSessionCookie(writer, session.Token)
}
