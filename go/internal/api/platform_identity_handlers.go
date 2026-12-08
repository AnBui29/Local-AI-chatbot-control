package api

import (
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// listPlatformIdentities is the admin-only identity registry: every active
// platform account with the bot and web account that hold it.
func (a *App) listPlatformIdentities(c *Ctx) *apierr.Error {
	if !c.IsAdmin() {
		return apierr.Raise("FORBIDDEN", nil)
	}
	rows, err := a.DB.ListActivePlatformIdentities()
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"id":                 row["id"],
			"platform":           row["platform"],
			"identity_key":       row["identity_key"],
			"display_name":       row["display_name"],
			"phone":              row["phone"],
			"bot_id":             row["bot_id"],
			"bot_name":           row["bot_name"],
			"owner_id":           row["owner_id"],
			"owner_username":     row["owner_username"],
			"owner_display_name": row["owner_display_name"],
			"bound_at":           row["bound_at"],
			"updated_at":         row["updated_at"],
		})
	}
	return c.respond(map[string]any{
		"items":      items,
		"updated_at": jsonx.Now(),
	})
}

// releasePlatformIdentity frees an identity without deleting the bot. The bot
// is logged out and stopped first so it cannot heartbeat the identity back into
// the table; its chats and configuration stay untouched.
func (a *App) releasePlatformIdentity(c *Ctx) *apierr.Error {
	if !c.IsAdmin() {
		return apierr.Raise("FORBIDDEN", nil)
	}
	id := strings.TrimSpace(c.Param("identity_id"))
	if id == "" {
		return apierr.Raise("PLATFORM_IDENTITY_NOT_FOUND", nil)
	}
	row, err := a.DB.PlatformIdentityByID(id)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if row == nil || asString(row["state"]) != "active" {
		return apierr.Raise("PLATFORM_IDENTITY_NOT_FOUND", nil)
	}
	botID := asString(row["bot_id"])
	platformName := asString(row["platform"])
	displayName := asString(row["display_name"])
	if strings.TrimSpace(displayName) == "" {
		displayName = asString(row["identity_key"])
	}
	botName := ""
	if bot, _ := a.DB.GetBotRaw(botID); bot != nil {
		botName = asString(bot["name"])
	}
	if a.Manager != nil && botID != "" {
		// Clear the stored session first, then stop the worker. If the stop
		// fails, keep the identity locked and surface the error to the admin.
		_, _ = a.Manager.RequestLogout(botID)
		if _, apiErr := a.Manager.StopBot(botID, true); apiErr != nil && apiErr.Spec.Code != "BOT_NOT_FOUND" {
			return apiErr
		}
	}
	releasedBy := asString(c.User["username"])
	if releasedBy == "" {
		releasedBy = asString(c.User["id"])
	}
	if err := a.DB.ReleasePlatformIdentityByID(id, releasedBy); err != nil {
		if err == store.ErrNotFound {
			return apierr.Raise("PLATFORM_IDENTITY_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	if botID != "" {
		_ = a.DB.ClearBotIdentityConflict(botID)
	}
	description := fmt.Sprintf("Giải phóng định danh %s %q của bot %q; tài khoản nền tảng có thể đăng nhập vào tài khoản web khác.",
		platformLabel(platformName), displayName, botName)
	a.audit("platform_identity.released", description, botID)
	return c.respond(map[string]any{
		"ok":           true,
		"released":     id,
		"bot_id":       botID,
		"bot_name":     botName,
		"platform":     platformName,
		"display_name": displayName,
	})
}

func platformLabel(name string) string {
	switch name {
	case "zalo":
		return "Zalo"
	case "messenger":
		return "Messenger"
	case "whatsapp":
		return "WhatsApp"
	}
	return name
}
