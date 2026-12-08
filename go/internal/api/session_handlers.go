package api

import (
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
)

func currentSession(c *Ctx) (auth.Session, bool) {
	session, ok := c.R.Context().Value(sessionKey).(auth.Session)
	return session, ok && session.ID != ""
}

// listAuthSessions returns the two active device slots for the account.
func (a *App) listAuthSessions(c *Ctx) *apierr.Error {
	session, ok := currentSession(c)
	if !ok {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	rows, err := a.DB.ListAuthSessions(asString(c.Raw["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":           asString(row["id"]),
			"device_id":    asString(row["device_id"]),
			"device_label": asString(row["device_label"]),
			"user_agent":   asString(row["user_agent"]),
			"ip":           asString(row["ip"]),
			"created_at":   asString(row["created_at"]),
			"last_seen_at": asString(row["last_seen_at"]),
			"expires_at":   asString(row["expires_at"]),
			"current":      asString(row["id"]) == session.ID,
		})
	}
	return c.respond(map[string]any{"items": items, "limit": 2})
}

func (a *App) revokeAuthSession(c *Ctx) *apierr.Error {
	session, ok := currentSession(c)
	if !ok {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	target := c.Param("session_id")
	if target == "" {
		return apierr.Raise("SESSION_NOT_FOUND", nil)
	}
	removed, err := a.DB.RevokeAuthSession(target, asString(c.Raw["id"]), "manual")
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !removed {
		return apierr.Raise("SESSION_NOT_FOUND", nil)
	}
	if target == session.ID {
		a.clearSessionCookie(c.W)
	}
	return c.respond(map[string]any{"revoked": target})
}

func (a *App) logoutAll(c *Ctx) *apierr.Error {
	if c.Raw == nil {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	if err := a.DB.RevokeAllAuthSessions(asString(c.Raw["id"]), "logout_all"); err != nil {
		return apierr.Unexpected(err)
	}
	a.clearSessionCookie(c.W)
	return c.respond(map[string]any{"authenticated": false, "revoked": true})
}

// mediaTicket returns a short-lived signed capability for <img>/<video> URLs,
// which cannot attach the X-Device-* headers used by fetch().
func (a *App) mediaTicket(c *Ctx) *apierr.Error {
	session, ok := currentSession(c)
	if !ok {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	expires := time.Now().Add(time.Hour).Unix()
	return c.respond(map[string]any{
		"ticket":     a.Sessions.SignTicket("media", session.ID, expires),
		"expires_at": expires,
	})
}

// realtimeTicket allows EventSource to open the SSE stream without exposing the
// cookie as the only credential.
func (a *App) realtimeTicket(c *Ctx) *apierr.Error {
	session, ok := currentSession(c)
	if !ok {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	expires := time.Now().Add(2 * time.Minute).Unix()
	return c.respond(map[string]any{
		"ticket":     a.Sessions.SignTicket("stream", session.ID, expires),
		"expires_at": expires,
	})
}
