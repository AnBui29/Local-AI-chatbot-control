package store

import (
	"errors"
	"math"
	"time"

	"botcontrolplane/internal/jsonx"
)

// ExtraBotPriceVND is the list price for one bot beyond the account limit.
// It is returned with the bot-limit read model so every client shows the same
// price without duplicating it in the UI.
const ExtraBotPriceVND = 300000

// BotLifetimeDays is how long one bot stays usable after creation.
const BotLifetimeDays = 30

// BotLoginFailureLimit is how many consecutive login failures disable a bot.
const BotLoginFailureLimit = 5

type BotQuotaDecision struct {
	Allowed  bool
	Platform string
	Limit    int
	Used     int
	Scope    string
}

var ErrBotQuotaInvalid = errors.New("invalid bot quota")

// SetBotLimit stores one extra bot allowance for every platform. The allowance
// is added to the user's plan quota. A value of -1 means unlimited and 0 blocks
// bot creation. Legacy per-platform rows are removed because the product no
// longer divides a user's bots by platform.
func (db *DB) SetBotLimit(ownerID string, allowed int, expiresAt, actorID string) error {
	if ownerID == "" || allowed < -1 || allowed > 9999 {
		return ErrBotQuotaInvalid
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM bot_limits WHERE owner_id = ?", ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM bot_quotas WHERE owner_id = ?", ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO bot_limits (owner_id, allowed, expires_at, granted_by, updated_at) "+
		"VALUES (?, ?, ?, ?, ?)", ownerID, allowed, nullableValue(expiresAt), nullableValue(actorID), Now()); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) botLimitRow(ownerID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM bot_limits WHERE owner_id = ?", ownerID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	return row, nil
}

func quotaActive(row Row, now time.Time) bool {
	if row == nil {
		return false
	}
	raw, ok := ParseTime(asString(row["expires_at"]))
	if !ok {
		return true
	}
	return now.Before(raw)
}

func quotaDaysLeft(expiresAt string, now time.Time) any {
	parsed, ok := ParseTime(expiresAt)
	if !ok {
		return nil
	}
	left := int(parsed.Sub(now).Hours() / 24)
	if left < 0 {
		left = 0
	}
	return left
}

// botLimitState resolves the effective total allowance for a user. The plan's
// MaxBots value is the base allowance; an active custom limit is added on top
// so an admin grant cannot hide the plan's bots after an upgrade. A custom
// limit of -1 means unlimited and 0 blocks bot creation. When no custom limit
// exists, or when it has expired, only the plan's MaxBots value applies.
func (db *DB) botLimitState(ownerID string, planLimit int) (configured, active bool, limit int, expiresAt string, daysLeft any, err error) {
	row, err := db.botLimitRow(ownerID)
	if err != nil {
		return false, false, planLimit, "", nil, err
	}
	if row == nil {
		return false, false, planLimit, "", nil, nil
	}
	now := time.Now().UTC()
	configured = true
	active = quotaActive(row, now)
	expiresAt = asString(row["expires_at"])
	daysLeft = quotaDaysLeft(expiresAt, now)
	limit = planLimit
	if active {
		custom := asInt(row["allowed"])
		switch {
		case custom < 0:
			limit = -1
		case custom == 0:
			limit = 0
		case planLimit < 0:
			limit = -1
		default:
			limit = planLimit + custom
		}
	}
	return configured, active, limit, expiresAt, daysLeft, nil
}

func (db *DB) totalBotUsage(ownerID string) (int, error) {
	return db.Count("SELECT COUNT(*) AS c FROM bots WHERE owner_id = ? AND deleted_at IS NULL", ownerID)
}

// BotQuotaSnapshot is the read model for the member drawer and the customer's
// own license page. It contains one total allowance, not a per-platform map.
func (db *DB) BotQuotaSnapshot(userID string) (map[string]any, error) {
	user, err := db.GetUser(userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrBillingUserMissing
	}
	isAdmin := asString(user["role"]) == "admin"
	used, err := db.totalBotUsage(userID)
	if err != nil {
		return nil, err
	}
	_, _, limits, err := db.PlanForUser(userID)
	if err != nil {
		return nil, err
	}
	configured, active, limit, expiresAt, daysLeft, err := db.botLimitState(userID, limits.MaxBots)
	if err != nil {
		return nil, err
	}
	var customLimit any
	if configured {
		row, rowErr := db.botLimitRow(userID)
		if rowErr != nil {
			return nil, rowErr
		}
		if row != nil {
			customLimit = asInt(row["allowed"])
		}
	}
	slots, err := db.ActiveBotSlots(userID)
	if err != nil {
		return nil, err
	}
	bots, err := db.ListBotExpiries(userID)
	if err != nil {
		return nil, err
	}
	if limit >= 0 {
		limit += slots
	}
	unlimited := isAdmin || limit < 0
	if isAdmin {
		configured = false
		active = true
		limit = -1
		expiresAt = ""
		daysLeft = nil
		slots = 0
		customLimit = nil
	}
	remaining := -1
	if !unlimited {
		remaining = limit - used
		if remaining < 0 {
			remaining = 0
		}
	}
	source := "plan"
	if isAdmin {
		source = "admin"
	} else if configured && active {
		source = "custom"
	} else if configured {
		source = "expired"
	}
	return map[string]any{
		"configured":       configured,
		"active":           active,
		"unlimited":        unlimited,
		"total_limit":      limit,
		"total_used":       used,
		"remaining":        remaining,
		"expires_at":       expiresAt,
		"days_left":        daysLeft,
		"source":           source,
		"extra_slots":      slots,
		"custom_limit":     customLimit,
		"slot_token_price": ExtraBotSlotTokens,
		"slot_days":        ExtraBotSlotDays,
		"extra_bot_tokens": ExtraBotSlotTokens,
		"extra_bot_price":  ExtraBotPriceVND,
		"bots":             bots,
	}, nil
}

// ListBotExpiries returns every live bot of an owner with its expiry state.
// Bots without an expiry (admin-owned) report an empty expires_at and nil
// days_left so the UI can show "không giới hạn".
func (db *DB) ListBotExpiries(ownerID string) ([]map[string]any, error) {
	rows, err := db.Query("SELECT id, name, platform, activity_status, login_status, created_at, expires_at "+
		"FROM bots WHERE owner_id = ? AND deleted_at IS NULL ORDER BY created_at ASC, rowid ASC", ownerID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		expiresAt := asString(row["expires_at"])
		var daysLeft any
		expired := false
		if parsed, ok := ParseTime(expiresAt); ok {
			left := int(math.Ceil(parsed.Sub(now).Hours() / 24))
			if left < 0 {
				left = 0
				expired = true
			}
			daysLeft = left
		}
		out = append(out, map[string]any{
			"id":              row["id"],
			"name":            row["name"],
			"platform":        row["platform"],
			"activity_status": row["activity_status"],
			"login_status":    row["login_status"],
			"created_at":      row["created_at"],
			"expires_at":      expiresAt,
			"days_left":       daysLeft,
			"expired":         expired,
		})
	}
	return out, nil
}

// ExtendBotExpiry pushes one bot's expiry forward by days. The base is the
// later of now and the current expiry, so extending early never loses time.
func (db *DB) ExtendBotExpiry(botID string, days int) (string, error) {
	if days < 1 || days > 3650 {
		return "", ErrBotQuotaInvalid
	}
	row, err := db.QueryOne("SELECT expires_at FROM bots WHERE id = ? AND deleted_at IS NULL", botID)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", ErrNotFound
	}
	now := time.Now().UTC()
	base := now
	if parsed, ok := ParseTime(asString(row["expires_at"])); ok && parsed.After(now) {
		base = parsed
	}
	expiresAt := base.AddDate(0, 0, days).UTC().Format(jsonx.TimeFormat)
	if _, err := db.Exec("UPDATE bots SET expires_at = ?, updated_at = ? WHERE id = ?", expiresAt, Now(), botID); err != nil {
		return "", err
	}
	return expiresAt, nil
}

// ExpiredBots lists bots that are past their lifetime and still switched on.
func (db *DB) ExpiredBots(now time.Time) ([]Row, error) {
	return db.Query("SELECT id, name, owner_id FROM bots WHERE deleted_at IS NULL "+
		"AND expires_at <> '' AND expires_at <= ? "+
		"AND (enabled = 1 OR activity_status IN ('starting', 'running', 'stopping'))",
		now.UTC().Format(jsonx.TimeFormat))
}

// DisableBot is the terminal "off" state used by expiry and repeated login
// failures. It does not touch the login credential, so an admin can extend the
// bot and start it again.
func (db *DB) DisableBot(botID, stage string) error {
	_, err := db.Exec("UPDATE bots SET enabled = 0, activity_status = 'disabled', startup_stage = ?, updated_at = ? WHERE id = ?",
		stage, Now(), botID)
	return err
}

// IncrementBotLoginFailure counts one failed login attempt and returns the new
// total. The caller disables the bot once it reaches BotLoginFailureLimit.
func (db *DB) IncrementBotLoginFailure(botID string) (int, error) {
	if _, err := db.Exec("UPDATE bots SET login_failures = login_failures + 1, updated_at = ? WHERE id = ?", Now(), botID); err != nil {
		return 0, err
	}
	row, err := db.QueryOne("SELECT login_failures FROM bots WHERE id = ?", botID)
	if err != nil || row == nil {
		return 0, err
	}
	return asInt(row["login_failures"]), nil
}

func (db *DB) ResetBotLoginFailures(botID string) error {
	_, err := db.Exec("UPDATE bots SET login_failures = 0, updated_at = ? WHERE id = ? AND login_failures <> 0", Now(), botID)
	return err
}

// CanCreateBot is the server-side quota check. One total allowance applies no
// matter which platform the new bot will use.
func (db *DB) CanCreateBot(ownerID, platform string) (BotQuotaDecision, error) {
	decision := BotQuotaDecision{Allowed: true, Platform: platform, Limit: -1}
	user, err := db.GetUser(ownerID)
	if err != nil {
		return decision, err
	}
	if user == nil {
		return decision, ErrBillingUserMissing
	}
	if asString(user["role"]) == "admin" {
		return decision, nil
	}
	_, _, limits, err := db.PlanForUser(ownerID)
	if err != nil {
		return decision, err
	}
	configured, active, limit, _, _, err := db.botLimitState(ownerID, limits.MaxBots)
	if err != nil {
		return decision, err
	}
	slots, err := db.ActiveBotSlots(ownerID)
	if err != nil {
		return decision, err
	}
	if limit >= 0 {
		limit += slots
	}
	used, err := db.totalBotUsage(ownerID)
	if err != nil {
		return decision, err
	}
	decision.Limit = limit
	decision.Used = used
	decision.Scope = "plan"
	if configured && active {
		decision.Scope = "custom"
	}
	if limit >= 0 && used >= limit {
		decision.Allowed = false
	}
	return decision, nil
}
