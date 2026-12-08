package store

import (
	"fmt"
	"time"
)

// ClaimTimerSlot atomically acquires one logical timer slot. It returns true
// only for the first caller, or for a caller that finds an expired claim. A
// completed/failed slot is never re-claimed: the scheduled_key is the logical
// action identity, not a poll cursor.
func (db *DB) ClaimTimerSlot(botID, kind, scheduledKey, leaseToken string,
	leaseUntilMS int64, watermark string) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	now := Now()
	result, err := tx.Exec("INSERT INTO timer_slots "+
		"(bot_id, kind, scheduled_key, status, lease_token, lease_until_ms, watermark, created_at, updated_at) "+
		"VALUES (?, ?, ?, 'claimed', ?, ?, ?, ?, ?) "+
		"ON CONFLICT(bot_id, kind, scheduled_key) DO NOTHING",
		botID, kind, scheduledKey, leaseToken, leaseUntilMS, watermark, now, now)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 1 {
		return true, tx.Commit()
	}
	result, err = tx.Exec("UPDATE timer_slots SET status = 'claimed', lease_token = ?, "+
		"lease_until_ms = ?, watermark = ?, updated_at = ? "+
		"WHERE bot_id = ? AND kind = ? AND scheduled_key = ? "+
		"AND (status = 'pending' OR (status = 'claimed' AND lease_until_ms <= ?)) "+
		"AND NOT (status = 'succeeded' OR status = 'failed')",
		leaseToken, leaseUntilMS, watermark, now, botID, kind, scheduledKey,
		time.Now().UnixMilli())
	if err != nil {
		return false, err
	}
	affected, err = result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, tx.Commit()
}

// CompleteTimerSlot marks a claimed slot terminal. The lease token prevents a
// stale tick that lost its lease from completing someone else's claim.
func (db *DB) CompleteTimerSlot(botID, kind, scheduledKey, leaseToken, status string) error {
	if status != "succeeded" && status != "failed" {
		return fmt.Errorf("timer slot status must be succeeded or failed, got %q", status)
	}
	result, err := db.Exec("UPDATE timer_slots SET status = ?, lease_token = NULL, lease_until_ms = 0, "+
		"updated_at = ? WHERE bot_id = ? AND kind = ? AND scheduled_key = ? "+
		"AND status = 'claimed' AND lease_token = ?",
		status, Now(), botID, kind, scheduledKey, leaseToken)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return fmt.Errorf("timer slot %s/%s/%s is no longer leased by this token",
			botID, kind, scheduledKey)
	}
	return nil
}

// ReleaseTimerSlot returns a failed/interrupted tick to pending with no lease,
// so the next timer tick can retry the same logical slot.
func (db *DB) ReleaseTimerSlot(botID, kind, scheduledKey, leaseToken string) error {
	_, err := db.Exec("UPDATE timer_slots SET status = 'pending', lease_token = NULL, lease_until_ms = 0, "+
		"updated_at = ? WHERE bot_id = ? AND kind = ? AND scheduled_key = ? "+
		"AND status = 'claimed' AND lease_token = ?",
		Now(), botID, kind, scheduledKey, leaseToken)
	return err
}

// GetTimerSlot returns one row for diagnostics/tests, or nil.
func (db *DB) GetTimerSlot(botID, kind, scheduledKey string) (Row, error) {
	return db.QueryOne("SELECT * FROM timer_slots WHERE bot_id = ? AND kind = ? AND scheduled_key = ?",
		botID, kind, scheduledKey)
}
