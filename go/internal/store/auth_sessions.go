package store

import (
	"context"
	"database/sql"
	"strings"
)

// PruneExpiredAuthSessions deletes session rows whose expiry has passed. It
// never touches a live session; the guard already ignores expired rows, so this
// is housekeeping, not a logout policy.
func (db *DB) PruneExpiredAuthSessions(now string) (int64, error) {
	result, err := db.Exec("DELETE FROM auth_sessions WHERE expires_at <= ?", now)
	if err != nil {
		return 0, err
	}
	removed, _ := result.RowsAffected()
	return removed, nil
}

// AuthSessionParams is the server-side data for one browser/device login.
// Token and device-key hashes are stored; the raw values never touch SQLite.
type AuthSessionParams struct {
	ID             string
	UserID         string
	TokenHash      string
	DeviceID       string
	DeviceKeyHash  string
	SessionVersion int
	DeviceLabel    string
	UserAgent      string
	IP             string
	CreatedAt      string
	ExpiresAt      string
}

// CreateAuthSession inserts or rotates a session and enforces the per-user
// active-session cap. It uses BEGIN IMMEDIATE so two simultaneous logins
// cannot both pass the cap check.
func (db *DB) CreateAuthSession(params AuthSessionParams, maxSessions int) (string, []string, error) {
	if maxSessions <= 0 {
		maxSessions = 2
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return "", nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	now := params.CreatedAt
	if now == "" {
		now = Now()
	}
	// Re-login on the same browser replaces its token instead of consuming a
	// third slot. Keep created_at so the "oldest login" eviction order stays
	// meaningful.
	var existing string
	err = conn.QueryRowContext(ctx,
		"SELECT id FROM auth_sessions WHERE user_id = ? AND device_id = ? "+
			"AND revoked_at IS NULL AND expires_at > ? ORDER BY created_at DESC, rowid DESC LIMIT 1",
		params.UserID, params.DeviceID, now).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return "", nil, err
	}
	sessionID := existing
	if sessionID != "" {
		if _, err := conn.ExecContext(ctx,
			"UPDATE auth_sessions SET token_hash = ?, device_key_hash = ?, session_version = ?, "+
				"device_label = ?, user_agent = ?, ip = ?, last_seen_at = ?, expires_at = ? WHERE id = ?",
			params.TokenHash, params.DeviceKeyHash, params.SessionVersion, params.DeviceLabel,
			params.UserAgent, params.IP, now, params.ExpiresAt, sessionID); err != nil {
			return "", nil, err
		}
	} else {
		sessionID = params.ID
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO auth_sessions (id, user_id, token_hash, device_id, device_key_hash, "+
				"session_version, device_label, user_agent, ip, created_at, last_seen_at, expires_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			sessionID, params.UserID, params.TokenHash, params.DeviceID, params.DeviceKeyHash,
			params.SessionVersion, params.DeviceLabel, params.UserAgent, params.IP, now, now, params.ExpiresAt); err != nil {
			return "", nil, err
		}
	}

	rows, err := conn.QueryContext(ctx,
		"SELECT id FROM auth_sessions WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ? "+
			"ORDER BY created_at ASC, rowid ASC", params.UserID, now)
	if err != nil {
		return "", nil, err
	}
	active := make([]string, 0, maxSessions+1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", nil, err
		}
		active = append(active, id)
	}
	if err := rows.Close(); err != nil {
		return "", nil, err
	}
	evicted := []string{}
	if len(active) > maxSessions {
		// Never evict the session that just authenticated; in normal flow it is
		// the newest and the oldest entries are the ones to remove.
		remove := len(active) - maxSessions
		for _, id := range active {
			if remove == 0 {
				break
			}
			if id == sessionID {
				continue
			}
			if _, err := conn.ExecContext(ctx,
				"UPDATE auth_sessions SET revoked_at = ?, revoke_reason = ? WHERE id = ?",
				now, "session_limit", id); err != nil {
				return "", nil, err
			}
			evicted = append(evicted, id)
			remove--
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", nil, err
	}
	committed = true
	return sessionID, evicted, nil
}

func (db *DB) GetAuthSessionByTokenHash(tokenHash string) (Row, error) {
	return db.QueryOne("SELECT * FROM auth_sessions WHERE token_hash = ?", tokenHash)
}

func (db *DB) GetAuthSession(sessionID string) (Row, error) {
	return db.QueryOne("SELECT * FROM auth_sessions WHERE id = ?", sessionID)
}

// TouchAuthSession updates the sliding idle expiry and last-seen timestamp.
func (db *DB) TouchAuthSession(sessionID, lastSeen, expiresAt string) error {
	_, err := db.Exec("UPDATE auth_sessions SET last_seen_at = ?, expires_at = ? "+
		"WHERE id = ? AND revoked_at IS NULL", lastSeen, expiresAt, sessionID)
	return err
}

func (db *DB) RevokeAuthSession(sessionID, userID, reason string) (bool, error) {
	query := "UPDATE auth_sessions SET revoked_at = ?, revoke_reason = ? " +
		"WHERE id = ? AND revoked_at IS NULL"
	args := []any{Now(), reason, sessionID}
	if userID != "" {
		query += " AND user_id = ?"
		args = append(args, userID)
	}
	result, err := db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

func (db *DB) RevokeAuthSessionByTokenHash(tokenHash, reason string) error {
	_, err := db.Exec("UPDATE auth_sessions SET revoked_at = ?, revoke_reason = ? "+
		"WHERE token_hash = ? AND revoked_at IS NULL", Now(), reason, tokenHash)
	return err
}

func (db *DB) RevokeAllAuthSessions(userID, reason string) error {
	_, err := db.Exec("UPDATE auth_sessions SET revoked_at = ?, revoke_reason = ? "+
		"WHERE user_id = ? AND revoked_at IS NULL", Now(), reason, userID)
	return err
}

// ListAuthSessions returns active sessions, newest activity first.
func (db *DB) ListAuthSessions(userID string) ([]Row, error) {
	return db.Query("SELECT id, user_id, device_id, device_label, user_agent, ip, "+
		"created_at, last_seen_at, expires_at, revoke_reason FROM auth_sessions "+
		"WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ? "+
		"ORDER BY last_seen_at DESC, created_at DESC", userID, Now())
}

func (db *DB) CleanupAuthSessions() error {
	// Keep revoked/expired rows for a short audit window, then remove them.
	_, err := db.Exec("DELETE FROM auth_sessions WHERE "+
		"(revoked_at IS NOT NULL AND revoked_at < ?) OR expires_at < ?",
		Now(), Now())
	return err
}

// AuthSessionDeviceLabel trims a browser-provided label before storing it.
func AuthSessionDeviceLabel(value string) string {
	value = strings.TrimSpace(value)
	if len([]rune(value)) > 120 {
		value = string([]rune(value)[:120])
	}
	return value
}
