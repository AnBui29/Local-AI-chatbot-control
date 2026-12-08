package store

import (
	"database/sql"
	"errors"
	"time"

	"botcontrolplane/internal/jsonx"
)

// Manual-send protection limits how fast an operator can message the same
// contact from a bot. It is deliberately per bot+contact: the platform risk is
// the bot account, while the escalation is scoped to the person being flooded.
const (
	ManualSendBurst        = 3
	ManualSendWindow       = 10 * time.Second
	ManualSendPauseShort   = time.Minute
	ManualSendPauseLong    = 10 * time.Minute
	ManualSendLockStrikes  = 3
	ManualSendStrikeDecay  = 24 * time.Hour
	ManualSendStateClean   = "clean"
	ManualSendStateWatch   = "watch"
	ManualSendStatePaused  = "paused"
	ManualSendStateLocked  = "locked"
	ManualSendLockReason   = "rapid_manual_send"
	ManualSendViolationMsg = "manual_send_too_fast"
)

var ErrManualSendGuardNotFound = errors.New("manual send guard not found")

// ManualSendGuard is one bot+contact throttle row.
type ManualSendGuard struct {
	ID              string
	OwnerID         string
	BotID           string
	Platform        string
	ContactID       string
	ContactName     string
	Strikes         int
	WindowStartedAt string
	WindowCount     int
	LastSentAt      string
	LastViolationAt string
	PausedUntil     string
	LockedAt        string
	LockReason      string
	CreatedAt       string
	UpdatedAt       string
}

func (g ManualSendGuard) Locked() bool { return g.LockedAt != "" }

func (g ManualSendGuard) Paused(now time.Time) bool {
	until, ok := ParseTime(g.PausedUntil)
	return ok && until.After(now)
}

func (g ManualSendGuard) RetryAfter(now time.Time) int {
	if g.Locked() {
		return 0
	}
	until, ok := ParseTime(g.PausedUntil)
	if !ok || !until.After(now) {
		return 0
	}
	seconds := int(until.Sub(now).Seconds())
	if seconds < 0 {
		return 0
	}
	return seconds
}

func (g ManualSendGuard) State(now time.Time) string {
	switch {
	case g.Locked():
		return ManualSendStateLocked
	case g.Paused(now):
		return ManualSendStatePaused
	case g.Strikes > 0:
		return ManualSendStateWatch
	default:
		return ManualSendStateClean
	}
}

type ManualSendDecision struct {
	Allowed    bool
	State      string
	Strikes    int
	RetryAfter int
	JustLocked bool
	Guard      ManualSendGuard
}

func manualSendPause(strikes int) time.Duration {
	if strikes >= 2 {
		return ManualSendPauseLong
	}
	return ManualSendPauseShort
}

// ReserveManualSend records one manual-send attempt and decides whether it may
// proceed. A denied attempt is never queued, so the recipient does not receive
// the message that triggered the pause or lock.
func (db *DB) ReserveManualSend(ownerID, botID, platform, contactID, contactName string, now time.Time) (ManualSendDecision, error) {
	if ownerID == "" || botID == "" || contactID == "" {
		return ManualSendDecision{Allowed: true, State: ManualSendStateClean}, nil
	}
	if now.IsZero() {
		now = billingNow()
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return ManualSendDecision{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT OR IGNORE INTO manual_send_guards "+
		"(id, owner_id, bot_id, platform, contact_id, contact_name, strikes, window_started_at, "+
		"window_count, last_sent_at, last_violation_at, paused_until, locked_at, lock_reason, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, 0, '', 0, '', '', '', '', '', ?, ?)",
		jsonx.NewID("ms"), ownerID, botID, platform, contactID, contactName,
		now.UTC().Format(jsonx.TimeFormat), now.UTC().Format(jsonx.TimeFormat)); err != nil {
		return ManualSendDecision{}, err
	}
	guard, err := manualSendGuardTx(tx, botID, contactID)
	if err != nil {
		return ManualSendDecision{}, err
	}
	if guard == nil {
		return ManualSendDecision{Allowed: true, State: ManualSendStateClean}, nil
	}
	// Keep the row with the current owner when a bot is transferred.
	guard.OwnerID = ownerID
	if guard.ContactName == "" && contactName != "" {
		guard.ContactName = contactName
	}

	if guard.Locked() {
		return ManualSendDecision{State: ManualSendStateLocked, Strikes: guard.Strikes, Guard: *guard}, nil
	}
	if guard.Paused(now) {
		return ManualSendDecision{
			State: ManualSendStatePaused, Strikes: guard.Strikes,
			RetryAfter: guard.RetryAfter(now), Guard: *guard,
		}, nil
	}
	if guard.Strikes > 0 {
		if violated, ok := ParseTime(guard.LastViolationAt); ok && now.Sub(violated) >= ManualSendStrikeDecay {
			guard.Strikes = 0
			guard.LastViolationAt = ""
		}
	}

	windowStart, startedOK := ParseTime(guard.WindowStartedAt)
	if startedOK && !now.Before(windowStart) && now.Sub(windowStart) <= ManualSendWindow {
		guard.WindowCount++
	} else {
		guard.WindowCount = 1
		guard.WindowStartedAt = now.UTC().Format(jsonx.TimeFormat)
	}
	guard.LastSentAt = now.UTC().Format(jsonx.TimeFormat)
	if guard.ContactName != "" {
		contactName = guard.ContactName
	}

	violation := guard.WindowCount > ManualSendBurst
	if violation {
		guard.WindowCount = 0
		guard.WindowStartedAt = ""
		guard.Strikes++
		guard.LastViolationAt = now.UTC().Format(jsonx.TimeFormat)
		if guard.Strikes >= ManualSendLockStrikes {
			guard.LockedAt = now.UTC().Format(jsonx.TimeFormat)
			guard.LockReason = ManualSendLockReason
			guard.PausedUntil = ""
		} else {
			guard.PausedUntil = now.Add(manualSendPause(guard.Strikes)).UTC().Format(jsonx.TimeFormat)
			guard.LockedAt = ""
			guard.LockReason = ""
		}
	} else {
		guard.PausedUntil = ""
	}
	guard.UpdatedAt = now.UTC().Format(jsonx.TimeFormat)
	if _, err := tx.Exec("UPDATE manual_send_guards SET owner_id = ?, contact_name = ?, strikes = ?, "+
		"window_started_at = ?, window_count = ?, last_sent_at = ?, last_violation_at = ?, paused_until = ?, "+
		"locked_at = ?, lock_reason = ?, updated_at = ? WHERE id = ?",
		guard.OwnerID, contactName, guard.Strikes, guard.WindowStartedAt, guard.WindowCount, guard.LastSentAt,
		guard.LastViolationAt, guard.PausedUntil, guard.LockedAt, guard.LockReason, guard.UpdatedAt, guard.ID); err != nil {
		return ManualSendDecision{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManualSendDecision{}, err
	}
	if violation {
		state := ManualSendStatePaused
		if guard.Locked() {
			state = ManualSendStateLocked
		}
		return ManualSendDecision{
			State: state, Strikes: guard.Strikes, RetryAfter: guard.RetryAfter(now),
			JustLocked: guard.Locked(), Guard: *guard,
		}, nil
	}
	return ManualSendDecision{Allowed: true, State: ManualSendStateClean, Strikes: guard.Strikes, Guard: *guard}, nil
}

func manualSendGuardTx(tx *sql.Tx, botID, contactID string) (*ManualSendGuard, error) {
	var guard ManualSendGuard
	err := tx.QueryRow("SELECT id, owner_id, bot_id, platform, contact_id, contact_name, strikes, "+
		"window_started_at, window_count, last_sent_at, last_violation_at, paused_until, locked_at, "+
		"lock_reason, created_at, updated_at FROM manual_send_guards WHERE bot_id = ? AND contact_id = ?",
		botID, contactID).Scan(
		&guard.ID, &guard.OwnerID, &guard.BotID, &guard.Platform, &guard.ContactID, &guard.ContactName,
		&guard.Strikes, &guard.WindowStartedAt, &guard.WindowCount, &guard.LastSentAt,
		&guard.LastViolationAt, &guard.PausedUntil, &guard.LockedAt, &guard.LockReason,
		&guard.CreatedAt, &guard.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &guard, nil
}

// GetManualSendGuard returns one bot+contact throttle row.
func (db *DB) GetManualSendGuard(botID, contactID string) (*ManualSendGuard, error) {
	row, err := db.QueryOne("SELECT * FROM manual_send_guards WHERE bot_id = ? AND contact_id = ?", botID, contactID)
	if err != nil || row == nil {
		return nil, err
	}
	return manualSendGuardFromRow(row), nil
}

// GetManualSendGuardByID is used by the unlock endpoint.
func (db *DB) GetManualSendGuardByID(guardID string) (*ManualSendGuard, error) {
	row, err := db.QueryOne("SELECT * FROM manual_send_guards WHERE id = ?", guardID)
	if err != nil || row == nil {
		return nil, err
	}
	return manualSendGuardFromRow(row), nil
}

func manualSendGuardFromRow(row Row) *ManualSendGuard {
	return &ManualSendGuard{
		ID: asString(row["id"]), OwnerID: asString(row["owner_id"]), BotID: asString(row["bot_id"]),
		Platform: asString(row["platform"]), ContactID: asString(row["contact_id"]),
		ContactName: asString(row["contact_name"]), Strikes: asInt(row["strikes"]),
		WindowStartedAt: asString(row["window_started_at"]), WindowCount: asInt(row["window_count"]),
		LastSentAt: asString(row["last_sent_at"]), LastViolationAt: asString(row["last_violation_at"]),
		PausedUntil: asString(row["paused_until"]), LockedAt: asString(row["locked_at"]),
		LockReason: asString(row["lock_reason"]), CreatedAt: asString(row["created_at"]),
		UpdatedAt: asString(row["updated_at"]),
	}
}

// ListManualSendGuards returns rows that are locked, paused or carry strikes
// for one owner. Fully clean rows are omitted from the account panel.
func (db *DB) ListManualSendGuards(ownerID string) ([]ManualSendGuard, error) {
	rows, err := db.Query("SELECT * FROM manual_send_guards WHERE owner_id = ? AND "+
		"(locked_at <> '' OR paused_until <> '' OR strikes > 0) "+
		"ORDER BY CASE WHEN locked_at <> '' THEN 0 WHEN paused_until <> '' THEN 1 ELSE 2 END, updated_at DESC",
		ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]ManualSendGuard, 0, len(rows))
	for _, row := range rows {
		out = append(out, *manualSendGuardFromRow(row))
	}
	return out, nil
}

// ManualSendSecurity summarizes the owner's manual-send state for the account
// page and license payload.
func (db *DB) ManualSendSecurity(ownerID string, now time.Time) (Row, error) {
	guards, err := db.ListManualSendGuards(ownerID)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = billingNow()
	}
	items := make([]map[string]any, 0, len(guards))
	paused, locked, watch := 0, 0, 0
	for _, guard := range guards {
		state := guard.State(now)
		switch state {
		case ManualSendStateLocked:
			locked++
		case ManualSendStatePaused:
			paused++
		case ManualSendStateWatch:
			watch++
		}
		items = append(items, ManualSendGuardView(guard, now))
	}
	status := ManualSendStateClean
	if locked > 0 {
		status = ManualSendStateLocked
	} else if paused > 0 {
		status = ManualSendStatePaused
	} else if watch > 0 {
		status = ManualSendStateWatch
	}
	return Row{
		"status":  status,
		"paused":  paused,
		"locked":  locked,
		"watch":   watch,
		"guards":  items,
		"checked": now.UTC().Format(jsonx.TimeFormat),
	}, nil
}

// ManualSendGuardView is the JSON-safe shape used by the chat composer and the
// account security panel.
func ManualSendGuardView(guard ManualSendGuard, now time.Time) map[string]any {
	state := guard.State(now)
	remaining := guard.RetryAfter(now)
	unlockable := guard.Locked() || guard.Strikes > 0
	return map[string]any{
		"id":             guard.ID,
		"bot_id":         guard.BotID,
		"platform":       guard.Platform,
		"contact_id":     guard.ContactID,
		"contact_name":   guard.ContactName,
		"state":          state,
		"strikes":        guard.Strikes,
		"retry_after":    remaining,
		"paused_until":   nullString(Row{"v": guard.PausedUntil}, "v"),
		"locked_at":      nullString(Row{"v": guard.LockedAt}, "v"),
		"lock_reason":    guard.LockReason,
		"last_violation": nullString(Row{"v": guard.LastViolationAt}, "v"),
		"unlockable":     unlockable,
	}
}

// UnlockManualSendGuard clears one lock/pause and resets strikes so the owner
// starts clean with that contact. The caller checks ownership.
func (db *DB) UnlockManualSendGuard(guardID string, now time.Time) (*ManualSendGuard, error) {
	if now.IsZero() {
		now = billingNow()
	}
	result, err := db.Exec("UPDATE manual_send_guards SET strikes = 0, window_started_at = '', window_count = 0, "+
		"last_violation_at = '', paused_until = '', locked_at = '', lock_reason = '', updated_at = ? WHERE id = ?",
		now.UTC().Format(jsonx.TimeFormat), guardID)
	if err != nil {
		return nil, err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return nil, ErrManualSendGuardNotFound
	}
	return db.GetManualSendGuardByID(guardID)
}

// ResetManualSendGuardWindow is called after a manually sent message is
// accepted so retries with the same client token do not consume quota.
func (db *DB) ResetManualSendGuardWindow(botID, contactID string) error {
	_, err := db.Exec("UPDATE manual_send_guards SET window_count = 0, window_started_at = '' "+
		"WHERE bot_id = ? AND contact_id = ? AND locked_at = '' AND paused_until = ''",
		botID, contactID)
	return err
}
