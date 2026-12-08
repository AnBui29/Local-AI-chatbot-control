package store

import (
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

var AccessScopes = map[string]bool{
	"view_conversations": true,
	"send_messages":      true,
	"manage_bot":         true,
	"manage_ai":          true,
}

func (db *DB) ListAccessGrants(botID string) ([]Row, error) {
	var rows []Row
	var err error
	if botID != "" {
		rows, err = db.Query("SELECT * FROM access_grants WHERE bot_id = ? ORDER BY updated_at DESC", botID)
	} else {
		rows, err = db.Query("SELECT * FROM access_grants ORDER BY updated_at DESC")
	}
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapAccessGrant(row))
	}
	return out, nil
}

func (db *DB) ListAccessGrantsForUser(userID, username string) ([]Row, error) {
	rows, err := db.Query("SELECT * FROM access_grants WHERE subject_user_id = ? OR subject = ? ORDER BY updated_at DESC",
		userID, username)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapAccessGrant(row))
	}
	return out, nil
}

func (db *DB) GetAccessGrant(grantID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM access_grants WHERE id = ?", grantID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapAccessGrant(row), nil
}

func (db *DB) CreateAccessGrant(grantID, botID, subject string, scopes []string) (Row, error) {
	return db.CreateAccessGrantWithExpiry(grantID, botID, subject, "", scopes, "", "")
}

func (db *DB) CreateAccessGrantWithExpiry(grantID, botID, subject, subjectUserID string, scopes []string, expiresAt, actorID string) (Row, error) {
	for _, scope := range scopes {
		if !AccessScopes[scope] {
			return nil, ErrNotFound
		}
	}
	now := Now()
	if _, err := db.Exec("INSERT INTO access_grants "+
		"(id, bot_id, subject, subject_user_id, scope, state, expires_at, granted_at, granted_by, updated_at) "+
		"VALUES (?, ?, ?, ?, ?, 'active', ?, ?, ?, ?)",
		grantID, botID, subject, nullableValue(subjectUserID), joinComma(scopes),
		nullableValue(expiresAt), now, nullableValue(actorID), now); err != nil {
		return nil, err
	}
	return db.GetAccessGrant(grantID)
}

func (db *DB) RevokeAccessGrant(grantID string) error {
	now := Now()
	_, err := db.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? WHERE id = ?", now, now, grantID)
	return err
}

func (db *DB) GrantActive(grant Row) bool {
	if asString(grant["state"]) != "active" {
		return false
	}
	raw, ok := ParseTime(asString(grant["expires_at"]))
	if !ok {
		return true
	}
	return time.Now().UTC().Before(raw)
}

// HasBotGrant answers the ownership-adjacent question: does this user have a
// non-expired active grant for the bot? Admin/owner checks stay in the API.
func (db *DB) HasBotGrant(userID, username, botID string) (bool, error) {
	row, err := db.QueryOne("SELECT 1 AS ok FROM access_grants WHERE bot_id = ? AND state = 'active' "+
		"AND (expires_at IS NULL OR expires_at = '' OR expires_at > ?) "+
		"AND (subject_user_id = ? OR subject = ?) LIMIT 1",
		botID, Now(), userID, username)
	if err != nil {
		return false, err
	}
	return row != nil, nil
}

// HasBotGrantScope reports whether an active grant for the bot includes the
// exact scope requested. Scopes are stored as a comma-separated list, so the
// comparison is token-by-token; a substring match would let "manage_bot"
// satisfy "manage_ai" style lookups.
func (db *DB) HasBotGrantScope(userID, username, botID, scope string) (bool, error) {
	rows, err := db.Query("SELECT scope FROM access_grants WHERE bot_id = ? AND state = 'active' "+
		"AND (expires_at IS NULL OR expires_at = '' OR expires_at > ?) "+
		"AND (subject_user_id = ? OR subject = ?)",
		botID, Now(), userID, username)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		for _, granted := range strings.Split(asString(row["scope"]), ",") {
			if strings.TrimSpace(granted) == scope {
				return true, nil
			}
		}
	}
	return false, nil
}

// ReplaceUserAccess applies the checkbox diff in one admin save. Bots that are
// not in botIDs lose their active grants for this user.
func (db *DB) ReplaceUserAccess(userID, username string, botIDs []string, scopes []string, expiresAt, actorID string) error {
	keep := make(map[string]bool, len(botIDs))
	for _, id := range botIDs {
		if strings.TrimSpace(id) != "" {
			keep[id] = true
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := Now()
	if _, err := tx.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? "+
		"WHERE state = 'active' AND (subject_user_id = ? OR subject = ?)",
		now, now, userID, username); err != nil {
		return err
	}
	for botID := range keep {
		if _, err := tx.Exec("INSERT INTO access_grants "+
			"(id, bot_id, subject, subject_user_id, scope, state, expires_at, granted_at, granted_by, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, 'active', ?, ?, ?, ?)",
			jsonx.NewID("g"), botID, username, userID, joinComma(scopes),
			nullableValue(expiresAt), now, nullableValue(actorID), now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ExpireAccessGrants is a cheap lazy sweep used by the license/access reads.
func (db *DB) ExpireAccessGrants() error {
	now := Now()
	_, err := db.Exec("UPDATE access_grants SET state = 'expired', updated_at = ? "+
		"WHERE state = 'active' AND expires_at IS NOT NULL AND expires_at <> '' AND expires_at <= ?", now, now)
	return err
}

func joinComma(items []string) string {
	out := ""
	for index, item := range items {
		if index > 0 {
			out += ","
		}
		out += item
	}
	return out
}
