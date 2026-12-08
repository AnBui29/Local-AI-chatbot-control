package api

import (
	"errors"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

var apiRateMu sync.Mutex
var apiRateHits = map[string][]time.Time{}

func allowAPIKeyCall(keyID string, limit int) bool {
	if limit <= 0 {
		limit = 60
	}
	now := time.Now()
	cutoff := now.Add(-time.Minute)
	apiRateMu.Lock()
	defer apiRateMu.Unlock()
	hits := apiRateHits[keyID]
	kept := hits[:0]
	for _, hit := range hits {
		if hit.After(cutoff) {
			kept = append(kept, hit)
		}
	}
	if len(kept) >= limit {
		apiRateHits[keyID] = kept
		return false
	}
	apiRateHits[keyID] = append(kept, now)
	return true
}

func (a *App) apiKeyLimit(userID string) (int, *apierr.Error) {
	_, _, limits, err := a.DB.PlanForUser(userID)
	if err != nil {
		return 0, apierr.Unexpected(err)
	}
	return limits.APIKeys, nil
}

func (a *App) listAPIKeys(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	keys, err := a.DB.ListAPIKeys(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	limit, apiErr := a.apiKeyLimit(userID)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "limit": limit, "items": keys})
}

func (a *App) createAPIKey(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	limit, apiErr := a.apiKeyLimit(userID)
	if apiErr != nil {
		return apiErr
	}
	if limit == 0 {
		return apierr.Raise("API_NOT_AVAILABLE", nil)
	}
	name := strings.TrimSpace(firstString(c.Body(), "name"))
	if name == "" {
		name = "API key"
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	created, err := a.DB.CreateAPIKey(userID, name, "read", 60, limit)
	if errors.Is(err, store.ErrAPIKeyLimit) {
		return apierr.Raise("API_KEY_LIMIT", map[string]any{"limit": limit})
	}
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("api_key.created", asString(c.Raw["username"])+" tạo API key "+name+".", "")
	return c.respondStatus(201, map[string]any{
		"updated_at": jsonx.Now(),
		"id":         created.ID,
		"name":       created.Name,
		"prefix":     created.Prefix,
		"key":        created.Raw,
		"warning":    "Key chỉ hiển thị một lần. Hãy lưu ngay.",
	})
}

func (a *App) revokeAPIKey(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	if err := a.DB.RevokeAPIKey(userID, c.Param("key_id")); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("api_key.revoked", asString(c.Raw["username"])+" thu hồi API key "+c.Param("key_id")+".", "")
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "revoked": true})
}

// apiV1Me is the smallest useful read endpoint: it proves a key works and
// returns the caller's plan without exposing password/session material.
func (a *App) apiV1Me(c *Ctx) *apierr.Error {
	raw := strings.TrimSpace(c.R.Header.Get("Authorization"))
	token := ""
	if strings.HasPrefix(strings.ToLower(raw), "bearer ") {
		token = strings.TrimSpace(raw[7:])
	}
	if token == "" {
		token = strings.TrimSpace(c.R.Header.Get("X-API-Key"))
	}
	user, err := a.DB.APIKeyUser(token)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if user == nil {
		return apierr.Raise("API_KEY_INVALID", nil)
	}
	if !allowAPIKeyCall(asString(user["api_key_id"]), asInt(user["rate_limit_per_min"])) {
		return apierr.Raise("API_RATE_LIMITED", nil)
	}
	license, err := a.DB.LicenseForUser(asString(user["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"user": map[string]any{"id": user["id"], "username": user["username"]},
		"plan": license["plan"], "plan_status": license["plan_status"],
		"tokens": license["tokens"], "api_key": map[string]any{
			"id": user["api_key_id"], "scopes": user["scopes"],
		},
	})
}
