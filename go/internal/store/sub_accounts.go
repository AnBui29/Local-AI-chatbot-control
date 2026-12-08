package store

import (
	"database/sql"
	"fmt"
	"strings"

	"botcontrolplane/internal/jsonx"
)

// SubAccountLifetimeDays is the automatic validity window of a child account.
// Once it lapses the account is suspended until an admin approves it again.
const SubAccountLifetimeDays = 30

// SubAccountParams describes one child account creation.
type SubAccountParams struct {
	ID              string
	Username        string
	DisplayName     string
	PasswordHash    string
	ParentID        string
	PermissionsJSON string
	ExpiresAt       string
	BotIDs          []string
	CanSend         bool
	CanEdit         bool
}

// CreateSubAccount inserts the child user and its bot grants in one transaction.
// Grants inherit the same expiry so suspending the account also suspends access.
func (db *DB) CreateSubAccount(params SubAccountParams) (Row, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := Now()
	if _, err := tx.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, "+
		"session_version, parent_id, sub_state, sub_expires_at, permissions_json, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, 'user', 'active', 1, ?, 'active', ?, ?, ?, ?)",
		params.ID, params.Username, params.DisplayName, params.PasswordHash, params.ParentID,
		params.ExpiresAt, params.PermissionsJSON, now, now); err != nil {
		return nil, err
	}
	if err := insertSubAccountGrants(tx, params); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.GetUser(params.ID)
}

func insertSubAccountGrants(tx *sql.Tx, params SubAccountParams) error {
	scopes := []string{"view_conversations"}
	if params.CanSend {
		scopes = append(scopes, "send_messages")
	}
	if params.CanEdit {
		scopes = append(scopes, "manage_bot")
	}
	now := Now()
	for _, botID := range params.BotIDs {
		botID = strings.TrimSpace(botID)
		if botID == "" {
			continue
		}
		if _, err := tx.Exec("INSERT INTO access_grants (id, bot_id, subject, subject_user_id, scope, state, "+
			"expires_at, granted_at, granted_by, updated_at) VALUES (?, ?, ?, ?, ?, 'active', ?, ?, ?, ?)",
			"g_"+jsonx.Hex(8), botID, params.Username, params.ID, joinComma(scopes),
			nullableValue(params.ExpiresAt), now, nullableValue(params.ParentID), now); err != nil {
			return err
		}
	}
	return nil
}

// ListSubAccounts returns the children of one parent, oldest first.
func (db *DB) ListSubAccounts(parentID string) ([]Row, error) {
	rows, err := db.Query("SELECT u.*, (SELECT COUNT(*) FROM bots b WHERE b.owner_id = u.id AND b.deleted_at IS NULL) AS bot_count "+
		"FROM users u WHERE u.parent_id = ? AND u.deleted_at IS NULL ORDER BY u.created_at ASC", parentID)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapUser(row))
	}
	return out, nil
}

// CountSubAccounts counts every non-deleted child so deleting one frees a slot.
func (db *DB) CountSubAccounts(parentID string) (int, error) {
	return db.Count("SELECT COUNT(*) AS c FROM users WHERE parent_id = ? AND deleted_at IS NULL", parentID)
}

// UpdateSubAccount rewrites permissions and replaces the selected-bot grants.
func (db *DB) UpdateSubAccount(parentID, childID, displayName, permissionsJSON, expiresAt string, botIDs []string, canSend, canEdit bool) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := Now()
	var username string
	if err := tx.QueryRow("SELECT username FROM users WHERE id = ? AND parent_id = ? AND deleted_at IS NULL",
		childID, parentID).Scan(&username); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	if displayName != "" {
		if _, err := tx.Exec("UPDATE users SET display_name = ?, updated_at = ? WHERE id = ?",
			displayName, now, childID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE users SET permissions_json = ?, updated_at = ? WHERE id = ?",
		permissionsJSON, now, childID); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? "+
		"WHERE subject_user_id = ? AND state = 'active'", now, now, childID); err != nil {
		return err
	}
	params := SubAccountParams{
		ID: childID, Username: username, ParentID: parentID,
		ExpiresAt: expiresAt, BotIDs: botIDs, CanSend: canSend, CanEdit: canEdit,
	}
	if err := insertSubAccountGrants(tx, params); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteSubAccount soft-deletes the child, revokes grants and sessions.
func (db *DB) DeleteSubAccount(parentID, childID string) error {
	now := Now()
	result, err := db.Exec("UPDATE users SET deleted_at = ?, status = 'disabled', "+
		"session_version = session_version + 1, updated_at = ? WHERE id = ? AND parent_id = ? AND deleted_at IS NULL",
		now, now, childID, parentID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	if _, err := db.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? "+
		"WHERE subject_user_id = ? AND state = 'active'", now, now, childID); err != nil {
		return err
	}
	_, err = db.Exec("UPDATE auth_sessions SET revoked_at = ?, revoke_reason = 'sub_deleted' "+
		"WHERE user_id = ? AND revoked_at IS NULL", now, childID)
	return err
}

// ApproveSubAccount extends the window by another 30 days and re-activates it.
func (db *DB) ApproveSubAccount(childID, expiresAt string) error {
	now := Now()
	result, err := db.Exec("UPDATE users SET sub_state = 'active', sub_expires_at = ?, "+
		"status = 'active', session_version = session_version + 1, updated_at = ? "+
		"WHERE id = ? AND parent_id <> '' AND parent_id IS NOT NULL AND deleted_at IS NULL", expiresAt, now, childID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	_, err = db.Exec("UPDATE access_grants SET expires_at = ?, updated_at = ? "+
		"WHERE subject_user_id = ? AND state = 'active'", expiresAt, now, childID)
	return err
}

// SetSubLimit is the admin-controlled number of child accounts one parent may hold.
func (db *DB) SetSubLimit(userID string, limit int) error {
	if limit < 0 {
		limit = 0
	}
	if limit > 100 {
		limit = 100
	}
	_, err := db.Exec("UPDATE users SET sub_limit = ?, updated_at = ? WHERE id = ?", limit, Now(), userID)
	return err
}

// ExpireSubAccounts flips every child whose window lapsed to 'expired'.
func (db *DB) ExpireSubAccounts(now string) (int64, error) {
	result, err := db.Exec("UPDATE users SET sub_state = 'expired', updated_at = ? "+
		"WHERE parent_id <> '' AND parent_id IS NOT NULL AND sub_state = 'active' "+
		"AND sub_expires_at IS NOT NULL AND sub_expires_at <> '' AND sub_expires_at <= ?", now, now)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return affected, nil
}

// SubAccountNotFound is returned when the child does not belong to the parent.
var SubAccountNotFound = fmt.Errorf("sub account not found")
