package api

import (
	"errors"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

var ictLocation = time.FixedZone("ICT", 7*3600)

func (a *App) analyticsOwner(c *Ctx) string {
	owner := asString(c.User["id"])
	if c.IsAdmin() {
		if requested := strings.TrimSpace(c.Query("owner_id")); requested != "" {
			owner = requested
		}
	}
	return owner
}

func (a *App) customerExists(ownerID, platform, contactID string) (bool, error) {
	count, err := a.DB.Count(
		"SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ? AND platform = ? AND contact_id = ?",
		ownerID, platform, contactID,
	)
	if err != nil || count > 0 {
		return count > 0, err
	}
	count, err = a.DB.Count(
		"SELECT COUNT(*) AS c FROM conversations c JOIN bots b ON b.id = c.bot_id "+
			"WHERE b.owner_id = ? AND c.platform = ? AND c.contact_id = ?",
		ownerID, platform, contactID,
	)
	return count > 0, err
}

func (a *App) listCustomerLabels(c *Ctx) *apierr.Error {
	ownerID := a.analyticsOwner(c)
	items, err := a.DB.OwnerCustomerLabels(ownerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"items":              items,
		"completed_code":     store.OrderCompletedCode,
		"completed_label":    store.OrderCompletedLabel,
		"completed_locked":   true,
		"custom_label_limit": 50,
	})
}

func (a *App) getCustomerLabels(c *Ctx) *apierr.Error {
	platform := strings.TrimSpace(c.Query("platform"))
	contactID := strings.TrimSpace(c.Query("contact_id"))
	if platform == "" || contactID == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "platform/contact_id"})
	}
	ownerID := a.analyticsOwner(c)
	labels, err := a.DB.CustomerLabels(ownerID, platform, contactID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	names, err := a.DB.CustomerLabelNamesForCodes(ownerID, labels)
	if err != nil {
		return apierr.Unexpected(err)
	}
	profile, err := a.DB.GetContactProfile(ownerID, platform, contactID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	purchasedAt := ""
	if profile != nil {
		purchasedAt = asString(profile["purchased_at"])
	}
	return c.respond(map[string]any{
		"platform":     platform,
		"contact_id":   contactID,
		"labels":       labels,
		"label_names":  names,
		"purchased_at": purchasedAt,
	})
}

func (a *App) setCustomerLabels(c *Ctx) *apierr.Error {
	body := c.Body()
	platform := strings.TrimSpace(asString(body["platform"]))
	contactID := strings.TrimSpace(asString(body["contact_id"]))
	if platform == "" || contactID == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "platform/contact_id"})
	}
	ownerID := a.analyticsOwner(c)
	exists, err := a.customerExists(ownerID, platform, contactID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !exists {
		return apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	values := customerLabelValues(body["labels"])
	codes, err := a.DB.ResolveCustomerLabelCodes(ownerID, values)
	if err != nil {
		if errors.Is(err, store.ErrLabelNotFound) {
			return apierr.Raise("LABEL_NOT_FOUND", map[string]any{"label": err.Error()})
		}
		return apierr.Unexpected(err)
	}
	profile, err := a.DB.SetCustomerLabels(ownerID, platform, contactID, codes)
	if err != nil {
		return apierr.Unexpected(err)
	}
	names, err := a.DB.CustomerLabelNamesForCodes(ownerID, codes)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"platform":     platform,
		"contact_id":   contactID,
		"labels":       codes,
		"label_names":  names,
		"purchased_at": asString(profile["purchased_at"]),
	})
}

func (a *App) createCustomerLabel(c *Ctx) *apierr.Error {
	ownerID := a.analyticsOwner(c)
	label, err := a.DB.CreateCustomerLabel(ownerID, asString(c.Body()["name"]))
	if err != nil {
		return customerLabelError(err)
	}
	items, err := a.DB.OwnerCustomerLabels(ownerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"label": label, "items": items})
}

func (a *App) renameCustomerLabel(c *Ctx) *apierr.Error {
	ownerID := a.analyticsOwner(c)
	label, err := a.DB.RenameCustomerLabel(ownerID, strings.TrimSpace(c.Param("code")), asString(c.Body()["name"]))
	if err != nil {
		return customerLabelError(err)
	}
	items, err := a.DB.OwnerCustomerLabels(ownerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"label": label, "items": items})
}

func (a *App) deleteCustomerLabel(c *Ctx) *apierr.Error {
	ownerID := a.analyticsOwner(c)
	if err := a.DB.DeleteCustomerLabel(ownerID, strings.TrimSpace(c.Param("code"))); err != nil {
		return customerLabelError(err)
	}
	items, err := a.DB.OwnerCustomerLabels(ownerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"deleted": true, "items": items})
}

func customerLabelError(err error) *apierr.Error {
	switch {
	case errors.Is(err, store.ErrLabelNotFound):
		return apierr.Raise("LABEL_NOT_FOUND", nil)
	case errors.Is(err, store.ErrLabelLocked):
		return apierr.Raise("LABEL_LOCKED", nil)
	case errors.Is(err, store.ErrLabelNameExists):
		return apierr.Raise("LABEL_NAME_EXISTS", nil)
	case errors.Is(err, store.ErrLabelNameInvalid):
		return apierr.Raise("LABEL_NAME_INVALID", nil)
	case errors.Is(err, store.ErrLabelLimit):
		return apierr.Raise("LABEL_LIMIT_REACHED", nil)
	case errors.Is(err, store.ErrLabelSelection):
		return apierr.Raise("LABEL_SELECTION_LIMIT", nil)
	default:
		return apierr.Unexpected(err)
	}
}

func customerLabelValues(value any) []string {
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]string); ok {
			return store.NormalizeCustomerLabels(typed)
		}
		return []string{}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, asString(item))
	}
	return store.NormalizeCustomerLabels(out)
}

func (a *App) customerAnalytics(c *Ctx) *apierr.Error {
	from, to, err := analyticsRange(c.Query("from"), c.Query("to"))
	if err != nil {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "from/to"})
	}
	limit := 200
	if c.HasQuery("limit") {
		limit = c.Limit()
	}
	result, err := a.DB.CustomerAnalytics(a.analyticsOwner(c), from, to,
		c.Query("q"), c.Query("platform"), c.Query("label"), limit)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(result)
}

func analyticsRange(fromText, toText string) (time.Time, time.Time, error) {
	now := time.Now().In(ictLocation)
	to := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, ictLocation)
	from := to.AddDate(0, 0, -29)
	var err error
	if strings.TrimSpace(fromText) != "" {
		from, err = time.ParseInLocation("2006-01-02", strings.TrimSpace(fromText), ictLocation)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	if strings.TrimSpace(toText) != "" {
		to, err = time.ParseInLocation("2006-01-02", strings.TrimSpace(toText), ictLocation)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, &time.ParseError{Layout: "range", Value: "to < from"}
	}
	if to.Sub(from) > 400*24*time.Hour {
		from = to.AddDate(0, 0, -399)
	}
	return from, to.AddDate(0, 0, 1), nil
}
