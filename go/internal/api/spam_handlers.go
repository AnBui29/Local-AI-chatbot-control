package api

import (
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// Inbound anti-spam management. The webhook gate itself lives in the store and
// webhooks packages; these endpoints expose the block list and manual unlock.
// The public payload intentionally omits counters, thresholds and reasons so
// the UI only tells an operator that a contact is blocked.

func (a *App) listSpamBlocks(c *Ctx) *apierr.Error {
	botID := strings.TrimSpace(c.Param("bot_id"))
	if _, apiErr := a.requireBotAccess(c.User, botID); apiErr != nil {
		return apiErr
	}
	rows, err := a.DB.ListInboundSpamBlocks(botID, 100)
	if err != nil {
		return apierr.Unexpected(err)
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, spamBlockView(row))
	}
	return c.respond(map[string]any{
		"items":      items,
		"updated_at": jsonx.Now(),
	})
}

func (a *App) unlockSpamBlock(c *Ctx) *apierr.Error {
	botID := strings.TrimSpace(c.Param("bot_id"))
	contactID := strings.TrimSpace(c.Param("contact_id"))
	bot, apiErr := a.requireBotAccess(c.User, botID)
	if apiErr != nil {
		return apiErr
	}
	existing, err := a.DB.GetInboundSpamBlock(botID, contactID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil {
		return apierr.Raise("SPAM_BLOCK_NOT_FOUND", nil)
	}
	permanent := asBool(existing["permanent"])
	if permanent && !c.IsAdmin() {
		return apierr.Raise("SPAM_PERMANENT_ADMIN_ONLY", nil)
	}
	if _, err := a.DB.UnlockInboundSpam(botID, contactID, c.IsAdmin()); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("spam.unblocked", fmt.Sprintf("%s mở khóa cho khách %s tại bot %s.",
		asString(c.User["username"]), contactID, asString(bot["name"])), botID)
	if a.Hub != nil {
		a.Hub.Publish("spam.unblocked", &botID, "info", map[string]any{
			"bot_id":     botID,
			"contact_id": contactID,
		})
	}
	return c.respond(map[string]any{
		"unlocked":   contactID,
		"updated_at": jsonx.Now(),
	})
}

// spamBlockView is the only shape the UI receives. It deliberately excludes
// strike_count, blocked_until, block_reason, window counters and thresholds.
func spamBlockView(row store.Row) map[string]any {
	return map[string]any{
		"contact_id":      asString(row["contact_id"]),
		"contact_name":    asString(row["contact_name"]),
		"conversation_id": asString(row["conversation_id"]),
		"active":          asBool(row["active"]),
		"permanent":       asBool(row["permanent"]),
		"blocked_at":      asString(row["blocked_at"]),
		"updated_at":      asString(row["updated_at"]),
	}
}
