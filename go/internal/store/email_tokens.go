package store

import (
	"time"

	"botcontrolplane/internal/jsonx"
)

const (
	EmailTokenVerify = "verify"
	EmailTokenReset  = "reset"
)

// CreateEmailToken stores only the keyed hash of the raw token. Any previous
// unused token of the same kind is dropped so a user always has at most one
// live link per purpose.
func (db *DB) CreateEmailToken(userID, kind, tokenHash, email string, ttl time.Duration) error {
	now := time.Now().UTC()
	if _, err := db.Exec("DELETE FROM email_tokens WHERE user_id = ? AND kind = ? AND used_at IS NULL", userID, kind); err != nil {
		return err
	}
	_, err := db.Exec("INSERT INTO email_tokens (id, user_id, kind, token_hash, email, expires_at, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?)",
		"et_"+jsonx.Hex(8), userID, kind, tokenHash, email,
		now.Add(ttl).Format(jsonx.TimeFormat), now.Format(jsonx.TimeFormat))
	return err
}

// ConsumeEmailToken marks a token used exactly once. It returns nil for an
// unknown, already used or expired token; the conditional UPDATE keeps the
// check-and-set atomic under parallel requests.
func (db *DB) ConsumeEmailToken(tokenHash, kind string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM email_tokens WHERE token_hash = ? AND kind = ?", tokenHash, kind)
	if err != nil || row == nil {
		return nil, err
	}
	if asString(row["used_at"]) != "" {
		return nil, nil
	}
	expires, ok := ParseTime(asString(row["expires_at"]))
	if !ok || time.Now().UTC().After(expires) {
		return nil, nil
	}
	result, err := db.Exec("UPDATE email_tokens SET used_at = ? WHERE id = ? AND used_at IS NULL", Now(), asString(row["id"]))
	if err != nil {
		return nil, err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return nil, nil
	}
	return row, nil
}

// LatestEmailTokenAge reports how long ago the newest token of one kind was
// created, used as a resend cooldown.
func (db *DB) LatestEmailTokenAge(userID, kind string) (time.Duration, bool) {
	row, err := db.QueryOne("SELECT created_at FROM email_tokens WHERE user_id = ? AND kind = ? "+
		"ORDER BY created_at DESC LIMIT 1", userID, kind)
	if err != nil || row == nil {
		return 0, false
	}
	created, ok := ParseTime(asString(row["created_at"]))
	if !ok {
		return 0, false
	}
	return time.Since(created), true
}

func (db *DB) SetUserEmail(userID, email string, verified bool) error {
	_, err := db.Exec("UPDATE users SET email = ?, email_verified = ?, updated_at = ? WHERE id = ?",
		email, boolToInt(verified), Now(), userID)
	return err
}

func (db *DB) MarkEmailVerified(userID string) error {
	_, err := db.Exec("UPDATE users SET email_verified = 1, updated_at = ? WHERE id = ?", Now(), userID)
	return err
}

func (db *DB) GetUserByEmail(email string) (Row, error) {
	return db.QueryOne("SELECT * FROM users WHERE email = ? AND deleted_at IS NULL", email)
}

// PurgeEmailTokens drops spent and expired rows; callers run it opportunistically.
func (db *DB) PurgeEmailTokens() error {
	_, err := db.Exec("DELETE FROM email_tokens WHERE used_at IS NOT NULL OR expires_at < ?", Now())
	return err
}

// ReserveResetEmailSlot caps reset mails per recipient per UTC day. The
// check-and-bump lives in one statement so parallel requests cannot overshoot.
func (db *DB) ReserveResetEmailSlot(email, day string, limit int) (bool, error) {
	if limit < 1 {
		limit = 1
	}
	result, err := db.Exec("INSERT INTO email_reset_usage (email, day, sent) VALUES (?, ?, 1) "+
		"ON CONFLICT(email, day) DO UPDATE SET sent = sent + 1 WHERE sent < ?", email, day, limit)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// ReleaseResetEmailSlot refunds one reserved slot when the send failed.
func (db *DB) ReleaseResetEmailSlot(email, day string) error {
	_, err := db.Exec("UPDATE email_reset_usage SET sent = sent - 1 WHERE email = ? AND day = ? AND sent > 0", email, day)
	return err
}

// ResetEmailsSentToday reports how many reset mails one recipient got today.
func (db *DB) ResetEmailsSentToday(email, day string) (int, error) {
	return db.Count("SELECT sent AS c FROM email_reset_usage WHERE email = ? AND day = ?", email, day)
}

// PurgeResetEmailUsage drops counters older than the newest kept day.
func (db *DB) PurgeResetEmailUsage(beforeDay string) error {
	_, err := db.Exec("DELETE FROM email_reset_usage WHERE day < ?", beforeDay)
	return err
}
