package api

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// Announcements are the admin-managed notice board. Administrators can create
// text and/or image notices, turn them on or off, and every enabled notice
// expires automatically after AnnouncementTTLHours.

func (a *App) listAnnouncements(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	items, err := a.DB.ListAnnouncements(false)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"items":      items,
		"updated_at": jsonx.Now(),
		"ttl_hours":  store.AnnouncementTTLHours,
	})
}

// listActiveAnnouncements is readable by every signed-in account so the notice
// banner works for normal users. Expired and disabled rows are never returned.
// listAnnouncementHistory is the read-only user page: it returns old and new
// notices, not just the live banner rows used by /announcements/active.
func (a *App) listAnnouncementHistory(c *Ctx) *apierr.Error {
	items, err := a.DB.ListAnnouncements(false)
	if err != nil {
		return apierr.Unexpected(err)
	}
	// Users see published notices and expired history, but not disabled drafts.
	published := make([]store.Announcement, 0, len(items))
	for _, item := range items {
		if item.Enabled || item.Expired {
			published = append(published, item)
		}
	}
	return c.respond(map[string]any{
		"items":      published,
		"updated_at": jsonx.Now(),
		"ttl_hours":  store.AnnouncementTTLHours,
	})
}

func (a *App) listActiveAnnouncements(c *Ctx) *apierr.Error {
	items, err := a.DB.ListAnnouncements(true)
	if err != nil {
		return apierr.Unexpected(err)
	}
	userID := asString(c.User["id"])
	for i := range items {
		pool := items[i].TokenPool
		if pool == nil {
			continue
		}
		amount, claimed, err := a.DB.AnnouncementTokenClaim(items[i].ID, userID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		pool.ClaimedByMe = claimed
		pool.ClaimAmount = amount
		if pool.Mode == store.AnnouncementTokenModePermanent {
			pool.CanClaim = items[i].Active && !claimed
		} else {
			pool.CanClaim = items[i].Active && !claimed && !pool.Expired && pool.RemainingClaims > 0
		}
	}
	return c.respond(map[string]any{
		"items":      items,
		"updated_at": jsonx.Now(),
		"ttl_hours":  store.AnnouncementTTLHours,
	})
}

func (a *App) createAnnouncement(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	payload := c.Body()
	title := strings.TrimSpace(asString(payload["title"]))
	body := strings.TrimSpace(asString(payload["body"]))
	imageRef := strings.TrimSpace(asString(payload["image_ref"]))
	previewRef := strings.TrimSpace(asString(payload["image_preview_ref"]))
	if previewRef == "" {
		previewRef = imageRef
	}
	kind := store.NormalizeAnnouncementKind(asString(payload["kind"]))
	if apiErr := validateAnnouncementContent(title, body, imageRef, previewRef); apiErr != nil {
		return apiErr
	}
	enabled := true
	if _, present := payload["enabled"]; present {
		enabled = asBool(payload["enabled"])
	}
	repeatDaily := false
	if _, present := payload["repeat_daily"]; present {
		repeatDaily = asBool(payload["repeat_daily"])
	}
	poolParams, poolPresent, poolEnabled, apiErr := parseAnnouncementTokenPool(payload["token_pool"])
	if apiErr != nil {
		return apiErr
	}
	announcement, err := a.DB.CreateAnnouncement(asString(c.User["id"]), store.AnnouncementParams{
		Title:           title,
		Body:            body,
		ImageRef:        imageRef,
		ImagePreviewRef: previewRef,
		Kind:            kind,
		Enabled:         enabled,
		RepeatDaily:     repeatDaily,
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	if poolPresent && poolEnabled {
		if _, err := a.DB.CreateAnnouncementTokenPool(announcement.ID, poolParams); err != nil {
			_, _ = a.DB.DeleteAnnouncement(announcement.ID)
			return apierr.Raise("VALIDATION_ANNOUNCEMENT_TOKEN_POOL", map[string]any{"reason": err.Error()})
		}
		announcement, err = a.DB.GetAnnouncement(announcement.ID)
		if err != nil {
			return apierr.Unexpected(err)
		}
	}
	a.audit("announcement.created", fmt.Sprintf(
		"%s tạo thông báo %s.", asString(c.User["username"]), announcement.ID), "")
	a.Hub.Publish("announcements.changed", nil, "info", map[string]any{
		"announcement_id": announcement.ID,
	})
	return c.respondStatus(201, map[string]any{
		"announcement": announcement,
		"updated_at":   jsonx.Now(),
		"ttl_hours":    store.AnnouncementTTLHours,
	})
}

func (a *App) patchAnnouncement(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	announcementID := c.Param("announcement_id")
	existing, err := a.DB.GetAnnouncement(announcementID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil {
		return apierr.Raise("ANNOUNCEMENT_NOT_FOUND", nil)
	}
	payload := c.Body()
	title := existing.Title
	if value, present := payload["title"]; present {
		title = strings.TrimSpace(asString(value))
	}
	body := existing.Body
	if value, present := payload["body"]; present {
		body = strings.TrimSpace(asString(value))
	}
	imageRef := existing.ImageRef
	imageChanged := false
	if value, present := payload["image_ref"]; present {
		imageRef = strings.TrimSpace(asString(value))
		imageChanged = true
	}
	previewRef := existing.ImagePreviewRef
	previewProvided := false
	if value, present := payload["image_preview_ref"]; present {
		previewRef = strings.TrimSpace(asString(value))
		previewProvided = true
	}
	if imageRef == "" {
		previewRef = ""
	} else if previewRef == "" || (imageChanged && !previewProvided) {
		previewRef = imageRef
	}
	if apiErr := validateAnnouncementContent(title, body, imageRef, previewRef); apiErr != nil {
		return apiErr
	}
	enabled := existing.Enabled
	if value, present := payload["enabled"]; present {
		enabled = asBool(value)
	}
	repeatDaily := existing.RepeatDaily
	if value, present := payload["repeat_daily"]; present {
		repeatDaily = asBool(value)
	}
	kind := existing.Kind
	if value, present := payload["kind"]; present {
		kind = store.NormalizeAnnouncementKind(asString(value))
	}
	poolParams, poolPresent, poolEnabled, apiErr := parseAnnouncementTokenPool(payload["token_pool"])
	if apiErr != nil {
		return apiErr
	}
	var existingPool *store.AnnouncementTokenPool
	if poolPresent {
		existingPool, err = a.DB.GetAnnouncementTokenPool(announcementID)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if existingPool != nil && existingPool.ClaimedCount > 0 {
			if !poolEnabled || !sameAnnouncementTokenPool(existingPool, poolParams) {
				return apierr.Raise("TOKEN_POOL_LOCKED", nil)
			}
		}
	}
	// Turning a notice back on always starts a fresh 24-hour window, even when
	// the previous one already expired.
	resetExpiry := asBool(payload["reset_expiry"]) || (!existing.Enabled && enabled)
	updated, err := a.DB.UpdateAnnouncement(announcementID, store.AnnouncementParams{
		Title:           title,
		Body:            body,
		ImageRef:        imageRef,
		ImagePreviewRef: previewRef,
		Kind:            kind,
		Enabled:         enabled,
		RepeatDaily:     repeatDaily,
		ExpiresAt:       existing.ExpiresAt,
	}, resetExpiry)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if updated == nil {
		return apierr.Raise("ANNOUNCEMENT_NOT_FOUND", nil)
	}
	if poolPresent {
		switch {
		case !poolEnabled:
			if existingPool != nil {
				if err := a.DB.DeleteAnnouncementTokenPool(announcementID); err != nil {
					return apierr.Unexpected(err)
				}
			}
		case existingPool == nil:
			if _, err := a.DB.CreateAnnouncementTokenPool(announcementID, poolParams); err != nil {
				return apierr.Raise("VALIDATION_ANNOUNCEMENT_TOKEN_POOL", map[string]any{"reason": err.Error()})
			}
		case existingPool.ClaimedCount == 0:
			if _, err := a.DB.UpdateAnnouncementTokenPool(announcementID, poolParams); err != nil {
				return apierr.Raise("VALIDATION_ANNOUNCEMENT_TOKEN_POOL", map[string]any{"reason": err.Error()})
			}
		}
		updated, err = a.DB.GetAnnouncement(announcementID)
		if err != nil {
			return apierr.Unexpected(err)
		}
	}
	a.audit("announcement.updated", fmt.Sprintf(
		"%s cập nhật thông báo %s.", asString(c.User["username"]), announcementID), "")
	a.Hub.Publish("announcements.changed", nil, "info", map[string]any{
		"announcement_id": announcementID,
	})
	return c.respond(map[string]any{
		"announcement": updated,
		"updated_at":   jsonx.Now(),
		"ttl_hours":    store.AnnouncementTTLHours,
	})
}

func (a *App) deleteAnnouncement(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	announcementID := c.Param("announcement_id")
	deleted, err := a.DB.DeleteAnnouncement(announcementID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !deleted {
		return apierr.Raise("ANNOUNCEMENT_NOT_FOUND", nil)
	}
	a.audit("announcement.deleted", fmt.Sprintf(
		"%s xóa thông báo %s.", asString(c.User["username"]), announcementID), "")
	a.Hub.Publish("announcements.changed", nil, "info", map[string]any{
		"announcement_id": announcementID,
	})
	return c.respond(map[string]any{
		"deleted":    announcementID,
		"updated_at": jsonx.Now(),
	})
}

func (a *App) claimAnnouncementTokens(c *Ctx) *apierr.Error {
	announcementID := c.Param("announcement_id")
	userID := asString(c.User["id"])
	result, err := a.DB.ClaimAnnouncementTokens(announcementID, userID, time.Now().UTC())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrTokenPoolNotFound):
			return apierr.Raise("ANNOUNCEMENT_TOKEN_POOL_NOT_FOUND", nil)
		case errors.Is(err, store.ErrTokenPoolExpired):
			return apierr.Raise("ANNOUNCEMENT_TOKEN_POOL_EXPIRED", nil)
		case errors.Is(err, store.ErrTokenPoolEmpty):
			return apierr.Raise("ANNOUNCEMENT_TOKEN_POOL_EMPTY", nil)
		case errors.Is(err, store.ErrTokenPoolInactive):
			return apierr.Raise("ANNOUNCEMENT_INACTIVE", nil)
		default:
			return apierr.Unexpected(err)
		}
	}
	if !result.Already {
		a.audit("announcement.token_claimed", fmt.Sprintf(
			"%s nhận %d token từ thông báo %s.", asString(c.User["username"]), result.Amount, announcementID), "")
		a.Hub.Publish("user.tokens_changed", nil, "info", map[string]any{"user_id": userID})
	}
	a.Hub.Publish("announcements.changed", nil, "info", map[string]any{
		"announcement_id": announcementID,
	})
	return c.respond(map[string]any{
		"ok":         true,
		"already":    result.Already,
		"amount":     result.Amount,
		"balance":    result.Balance,
		"token_pool": result.Pool,
	})
}

func parseAnnouncementTokenPool(value any) (store.AnnouncementTokenPoolParams, bool, bool, *apierr.Error) {
	if value == nil {
		return store.AnnouncementTokenPoolParams{}, false, false, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return store.AnnouncementTokenPoolParams{}, true, false, apierr.Raise(
			"VALIDATION_ANNOUNCEMENT_TOKEN_POOL", map[string]any{"field": "token_pool"})
	}
	enabled := true
	if raw, present := object["enabled"]; present {
		enabled = asBool(raw)
	}
	if !enabled {
		return store.AnnouncementTokenPoolParams{}, true, false, nil
	}
	params := store.AnnouncementTokenPoolParams{
		Mode:        store.NormalizeAnnouncementTokenMode(asString(object["mode"])),
		TotalTokens: asInt(object["total_tokens"]),
		PerUser:     asInt(object["per_user"]),
		ExpiresAt:   strings.TrimSpace(asString(object["expires_at"])),
	}
	if err := store.ValidateAnnouncementTokenPool(params); err != nil {
		return params, true, true, apierr.Raise(
			"VALIDATION_ANNOUNCEMENT_TOKEN_POOL", map[string]any{"reason": err.Error()})
	}
	return params, true, true, nil
}

func sameAnnouncementTokenPool(pool *store.AnnouncementTokenPool, params store.AnnouncementTokenPoolParams) bool {
	return pool.Mode == store.NormalizeAnnouncementTokenMode(params.Mode) &&
		pool.TotalTokens == params.TotalTokens && pool.PerUser == params.PerUser
}

func validateAnnouncementContent(title, body, imageRef, previewRef string) *apierr.Error {
	if len([]rune(title)) > 120 || len([]rune(body)) > 4000 {
		return apierr.Raise("VALIDATION_ANNOUNCEMENT", map[string]any{
			"field": "title/body", "title_max": 120, "body_max": 4000,
		})
	}
	if title == "" && body == "" && imageRef == "" {
		return apierr.Raise("VALIDATION_ANNOUNCEMENT", map[string]any{
			"reason": "empty",
		})
	}
	for _, reference := range []string{imageRef, previewRef} {
		if reference != "" && !strings.HasPrefix(reference, "chat_media/") {
			return apierr.Raise("VALIDATION_ANNOUNCEMENT", map[string]any{
				"field": "image_ref",
			})
		}
	}
	return nil
}
