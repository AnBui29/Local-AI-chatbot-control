package store

import (
	"context"
	"strings"
)

// ClickAbuseLimit is the number of rapid-click violations that blocks an
// account. Administrators still record violations for visibility but are never
// blocked, so an operator cannot lock every administrator out of the panel.
const ClickAbuseLimit = 3

// ClickAbuseState is the durable anti-spam state of one account.
type ClickAbuseState struct {
	Violations int
	Blocked    bool
	Reason     string
	BlockedAt  string
}

// RecordClickAbuse increments the violation counter and blocks blockable
// accounts once the limit is reached. The read-modify-write runs in an
// immediate transaction so parallel reports cannot lose a violation.
func (db *DB) RecordClickAbuse(userID, action, reason string, blockable bool) (ClickAbuseState, error) {
	action = clipText(action, 120)
	reason = clipText(reason, 240)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return ClickAbuseState{}, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return ClickAbuseState{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	var violations, blocked int
	var blockedAt, blockedReason string
	err = conn.QueryRowContext(ctx,
		"SELECT click_violations, click_blocked, click_blocked_at, click_block_reason FROM users WHERE id = ?",
		userID).Scan(&violations, &blocked, &blockedAt, &blockedReason)
	if err != nil {
		return ClickAbuseState{}, err
	}
	violations++
	now := Now()
	if blockable && violations >= ClickAbuseLimit {
		if blocked == 0 {
			blockedAt = now
		}
		blocked = 1
		blockedReason = reason
	}
	if blockedReason == "" {
		blockedReason = reason
	}
	if _, err := conn.ExecContext(ctx,
		"UPDATE users SET click_violations = ?, click_blocked = ?, click_blocked_at = ?, "+
			"click_block_reason = ?, click_last_action = ?, click_last_at = ?, updated_at = ? WHERE id = ?",
		violations, blocked, blockedAt, blockedReason, action, now, now, userID); err != nil {
		return ClickAbuseState{}, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return ClickAbuseState{}, err
	}
	committed = true
	return ClickAbuseState{
		Violations: violations,
		Blocked:    blocked == 1,
		Reason:     blockedReason,
		BlockedAt:  blockedAt,
	}, nil
}

// UnblockClickAbuse clears both the block and the violation counter. Only an
// administrator calls it, after reviewing the account.
func (db *DB) UnblockClickAbuse(userID string) error {
	_, err := db.Exec("UPDATE users SET click_violations = 0, click_blocked = 0, "+
		"click_blocked_at = '', click_block_reason = '', click_last_action = '', "+
		"click_last_at = '', updated_at = ? WHERE id = ?", Now(), userID)
	return err
}

func clipText(value string, limit int) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}
