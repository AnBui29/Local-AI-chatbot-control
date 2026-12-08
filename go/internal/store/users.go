package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// Login lock levels. 0 = none, 1 = temporary, 2 = permanent until an admin
// unlocks the account.
const (
	LoginLockNone      = 0
	LoginLockSoft      = 1
	LoginLockPermanent = 2
)

// LoginLock is the durable brute-force state of one account.
type LoginLock struct {
	FailedAttempts int
	LockLevel      int
	LockCount      int
	LockedUntil    string
}

// Active reports whether the account is currently locked at now.
func (lock LoginLock) Active(now time.Time) bool {
	if lock.LockLevel == LoginLockPermanent {
		return true
	}
	if lock.LockLevel != LoginLockSoft {
		return false
	}
	until, ok := ParseTime(lock.LockedUntil)
	return ok && now.Before(until)
}

// ReadLoginLock reads the brute-force state of one user.
func (db *DB) ReadLoginLock(userID string) (LoginLock, error) {
	row, err := db.QueryOne("SELECT failed_attempts, lock_level, lock_count, locked_until FROM users WHERE id = ?", userID)
	if err != nil || row == nil {
		return LoginLock{}, err
	}
	return LoginLock{
		FailedAttempts: asInt(row["failed_attempts"]),
		LockLevel:      asInt(row["lock_level"]),
		LockCount:      asInt(row["lock_count"]),
		LockedUntil:    asString(row["locked_until"]),
	}, nil
}

// RecordLoginFailure increments the failure counter and applies the escalation.
// permanentAfter > 0 opts into a permanent lock after that many temporary
// locks; zero keeps every lock temporary so the account unlocks itself.
func (db *DB) RecordLoginFailure(userID string, now time.Time, threshold int, window, softLock time.Duration, permanentAfter int) (LoginLock, error) {
	if threshold < 1 {
		threshold = 5
	}
	if permanentAfter < 0 {
		permanentAfter = 0
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return LoginLock{}, err
	}
	defer conn.Close()
	// BEGIN IMMEDIATE serialises the read-modify-write. A deferred transaction
	// would let parallel login attempts read the same counter and lose failures.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return LoginLock{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	var failed, level, count int
	var until, last string
	err = conn.QueryRowContext(ctx, "SELECT failed_attempts, lock_level, lock_count, locked_until, last_failed_at "+
		"FROM users WHERE id = ?", userID).Scan(&failed, &level, &count, &until, &last)
	if err != nil {
		return LoginLock{}, err
	}
	// Parallel requests can all pass the login-side lock check before the first
	// one writes. Do not let the rest of that burst turn a soft lock permanent.
	if level == LoginLockPermanent {
		return LoginLock{FailedAttempts: failed, LockLevel: level, LockCount: count, LockedUntil: until}, nil
	}
	if level == LoginLockSoft {
		if untilTime, ok := ParseTime(until); ok && now.Before(untilTime) {
			return LoginLock{FailedAttempts: failed, LockLevel: level, LockCount: count, LockedUntil: until}, nil
		}
	}
	if last != "" {
		if previous, ok := ParseTime(last); ok && now.Sub(previous) > window {
			failed = 0
		}
	}
	failed++
	if failed >= threshold {
		count++
		failed = 0
		if permanentAfter > 0 && count >= permanentAfter {
			level = LoginLockPermanent
			until = ""
		} else {
			level = LoginLockSoft
			until = now.Add(softLock).UTC().Format(jsonx.TimeFormat)
		}
	}
	nowText := now.UTC().Format(jsonx.TimeFormat)
	if _, err := conn.ExecContext(ctx, "UPDATE users SET failed_attempts = ?, lock_level = ?, lock_count = ?, "+
		"locked_until = ?, last_failed_at = ?, updated_at = ? WHERE id = ?",
		failed, level, count, until, nowText, nowText, userID); err != nil {
		return LoginLock{}, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return LoginLock{}, err
	}
	committed = true
	return LoginLock{FailedAttempts: failed, LockLevel: level, LockCount: count, LockedUntil: until}, nil
}

// ClearLoginFailures clears the counter after a successful login but keeps
// lock_count so a second lock escalates to permanent.
func (db *DB) ClearLoginFailures(userID string) error {
	_, err := db.Exec("UPDATE users SET failed_attempts = 0, lock_level = 0, locked_until = '', "+
		"updated_at = ? WHERE id = ? AND lock_level != ?", Now(), userID, LoginLockPermanent)
	return err
}

// UnlockUser clears every lock field. Only an admin (or a password reset) calls it.
func (db *DB) UnlockUser(userID string) error {
	_, err := db.Exec("UPDATE users SET failed_attempts = 0, lock_level = 0, lock_count = 0, "+
		"locked_until = '', last_failed_at = '', updated_at = ? WHERE id = ?", Now(), userID)
	return err
}

// LogAuthEvent records a credential event without ever storing a password.
func (db *DB) LogAuthEvent(userID, username, event, ip, userAgent string) error {
	_, err := db.Exec("INSERT INTO auth_events (user_id, username, event, ip, user_agent, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?)", userID, username, event, ip, userAgent, Now())
	return err
}

// User roles, statuses and username rules are a public contract.
const UsernamePattern = `^[a-z0-9]{3,24}$`

var ReservedUsernames = map[string]bool{
	"admin": true, "root": true, "system": true, "support": true,
	"api": true, "bot": true, "null": true, "undefined": true,
}

var UserRoles = map[string]bool{"admin": true, "user": true}
var UserStatuses = map[string]bool{"active": true, "disabled": true}

func (db *DB) CountUsers() (int, error) {
	return db.Count("SELECT COUNT(*) AS c FROM users")
}

func (db *DB) ListUsers() ([]Row, error) {
	rows, err := db.Query("SELECT u.*, " +
		"(SELECT COUNT(*) FROM bots b WHERE b.owner_id = u.id AND b.deleted_at IS NULL) AS bot_count, " +
		"(SELECT MIN(b.expires_at) FROM bots b WHERE b.owner_id = u.id AND b.deleted_at IS NULL AND b.expires_at <> '') AS bot_expires_at " +
		"FROM users u WHERE u.deleted_at IS NULL ORDER BY u.created_at ASC, u.rowid ASC")
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapUser(row))
	}
	return out, nil
}

func (db *DB) GetUser(userID string) (Row, error) {
	row, err := db.QueryOne("SELECT u.*, "+
		"(SELECT COUNT(*) FROM bots b WHERE b.owner_id = u.id AND b.deleted_at IS NULL) AS bot_count, "+
		"(SELECT MIN(b.expires_at) FROM bots b WHERE b.owner_id = u.id AND b.deleted_at IS NULL AND b.expires_at <> '') AS bot_expires_at "+
		"FROM users u WHERE u.id = ?", userID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapUser(row), nil
}

func (db *DB) GetUserRaw(userID string) (Row, error) {
	return db.QueryOne("SELECT * FROM users WHERE id = ?", userID)
}

func (db *DB) GetUserByUsername(username string) (Row, error) {
	return db.QueryOne("SELECT * FROM users WHERE username = ?", username)
}

type CreateUserParams struct {
	ID           string
	Username     string
	DisplayName  string
	PasswordHash string
	Role         string
	Status       string
	Email        string
}

// ErrRegistrationRateLimited reports an IP that already created an account
// inside the registration window.
var ErrRegistrationRateLimited = errors.New("registration rate limited")

// RegistrationIPWindow is the minimum gap between two accounts from one IP.
const RegistrationIPWindow = 24 * time.Hour

type userExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func normalizeCreateUserParams(params *CreateUserParams) error {
	if !UserRoles[params.Role] {
		return ErrNotFound
	}
	if params.Status == "" {
		params.Status = "active"
	}
	if !UserStatuses[params.Status] {
		return ErrNotFound
	}
	return nil
}

func insertUser(exec userExecutor, params CreateUserParams) error {
	now := Now()
	_, err := exec.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, "+
		"session_version, email, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)",
		params.ID, params.Username, params.DisplayName, params.PasswordHash, params.Role, params.Status, params.Email, now, now)
	return err
}

func (db *DB) CreateUser(params CreateUserParams) (Row, error) {
	if err := normalizeCreateUserParams(&params); err != nil {
		return nil, err
	}
	if err := insertUser(db, params); err != nil {
		return nil, err
	}
	return db.GetUser(params.ID)
}

// RegistrationIPAllowed reports whether ip may create an account at now. It is
// a cheap pre-check; CreateUserWithinIPLimit remains the atomic authority.
func (db *DB) RegistrationIPAllowed(ip string, now time.Time, window time.Duration) (bool, error) {
	if ip == "" {
		ip = "unknown"
	}
	row, err := db.QueryOne("SELECT created_at FROM registration_ip_limits WHERE ip = ?", ip)
	if err != nil {
		return false, err
	}
	if row == nil {
		return true, nil
	}
	createdAt, ok := ParseTime(asString(row["created_at"]))
	if !ok {
		return true, nil
	}
	return !createdAt.Add(window).After(now), nil
}

// CreateUserWithinIPLimit creates the account only when ip has not created
// another account in the last window. The claim and the insert share one
// transaction, so a failed insert does not consume the daily slot.
func (db *DB) CreateUserWithinIPLimit(params CreateUserParams, ip string, now time.Time, window time.Duration) (Row, error) {
	if err := normalizeCreateUserParams(&params); err != nil {
		return nil, err
	}
	if ip == "" {
		ip = "unknown"
	}
	claimedAt := now.UTC().Format(jsonx.TimeFormat)
	cutoff := now.Add(-window).UTC().Format(jsonx.TimeFormat)
	err := db.Tx(func(tx *sql.Tx) error {
		result, err := tx.Exec("INSERT INTO registration_ip_limits (ip, created_at) VALUES (?, ?) "+
			"ON CONFLICT(ip) DO UPDATE SET created_at = excluded.created_at "+
			"WHERE registration_ip_limits.created_at <= ?", ip, claimedAt, cutoff)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRegistrationRateLimited
		}
		return insertUser(tx, params)
	})
	if err != nil {
		return nil, err
	}
	return db.GetUser(params.ID)
}

// UpdateUser applies the allowed fields. Empty values are skipped exactly like
// the Python helper.
func (db *DB) UpdateUser(userID string, displayName, role, status string) (Row, error) {
	sets := []string{}
	params := []any{}
	if displayName != "" {
		sets = append(sets, "display_name = ?")
		params = append(params, displayName)
	}
	if role != "" {
		if !UserRoles[role] {
			return nil, ErrNotFound
		}
		sets = append(sets, "role = ?")
		params = append(params, role)
	}
	if status != "" {
		if !UserStatuses[status] {
			return nil, ErrNotFound
		}
		sets = append(sets, "status = ?")
		params = append(params, status)
	}
	if len(sets) == 0 {
		return db.GetUser(userID)
	}
	sets = append(sets, "updated_at = ?")
	params = append(params, Now(), userID)
	if _, err := db.Exec("UPDATE users SET "+joinSets(sets)+" WHERE id = ?", params...); err != nil {
		return nil, err
	}
	return db.GetUser(userID)
}

func (db *DB) SetUserPassword(userID, passwordHash string) error {
	return db.SetUserPasswordPolicy(userID, passwordHash, false)
}

func (db *DB) SetUserPasswordPolicy(userID, passwordHash string, mustChange bool) error {
	_, err := db.Exec("UPDATE users SET password_hash = ?, must_change_password = ?, password_changed_at = ?, "+
		"session_version = session_version + 1, "+
		"failed_attempts = 0, lock_level = 0, lock_count = 0, locked_until = '', last_failed_at = '', "+
		"updated_at = ? WHERE id = ?", passwordHash, boolToInt(mustChange), Now(), Now(), userID)
	return err
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (db *DB) BumpSessionVersion(userID string) error {
	_, err := db.Exec("UPDATE users SET session_version = session_version + 1, updated_at = ? WHERE id = ?",
		Now(), userID)
	return err
}

func (db *DB) TouchLastLogin(userID string) error {
	now := Now()
	_, err := db.Exec("UPDATE users SET last_login_at = ?, updated_at = ? WHERE id = ?", now, now, userID)
	return err
}

// ReassignUserBots moves every live bot owned by one account to another
// account. Bots are moved before a user is deleted so delete never destroys a
// running bot or leaves it ownerless.
func (db *DB) ReassignUserBots(userID, ownerID string) error {
	_, err := db.Exec("UPDATE bots SET owner_id = ?, updated_at = ? WHERE owner_id = ? AND deleted_at IS NULL",
		ownerID, Now(), userID)
	return err
}

func (db *DB) DeleteUser(userID string, actorID ...string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := Now()
	by := ""
	if len(actorID) > 0 {
		by = actorID[0]
	}
	var username string
	if err := tx.QueryRow("SELECT username FROM users WHERE id = ?", userID).Scan(&username); err != nil {
		return err
	}
	tombstone := "deleted_" + strings.TrimPrefix(userID, "u_")
	if _, err := tx.Exec("UPDATE users SET username = ?, display_name = 'Tài khoản đã xóa', status = 'disabled', "+
		"deleted_at = ?, deleted_by = ?, session_version = session_version + 1, "+
		"email = '', email_verified = 0, password_hash = '!deleted', permissions_json = '', "+
		"must_change_password = 0, sub_state = 'expired', updated_at = ? WHERE id = ?",
		tombstone, now, nullableValue(by), now, userID); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE auth_sessions SET revoked_at = ?, revoke_reason = 'account_deleted' WHERE user_id = ? AND revoked_at IS NULL",
		now, userID); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? "+
		"WHERE state = 'active' AND (subject_user_id = ? OR subject = ?)",
		now, now, userID, username); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE billing_accounts SET free_tokens = 0, paid_tokens = 0, updated_at = ? WHERE user_id = ?", now, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// PurgeDeletedUserSecrets removes credential and contact material that is no
// longer needed after a soft delete. The user row stays for audit/billing, but
// the stored password hash can never be reused and the recovery email is gone.
func (db *DB) PurgeDeletedUserSecrets() (int64, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := Now()
	result, err := tx.Exec("UPDATE users SET email = '', email_verified = 0, password_hash = '!deleted', "+
		"permissions_json = '', must_change_password = 0, sub_state = 'expired', "+
		"failed_attempts = 0, lock_level = 0, lock_count = 0, locked_until = '', last_failed_at = '', "+
		"updated_at = ? WHERE deleted_at IS NOT NULL AND deleted_at <> '' "+
		"AND (password_hash <> '!deleted' OR email <> '' OR email_verified <> 0 OR "+
		"COALESCE(permissions_json, '') <> '' OR must_change_password <> 0 OR sub_state <> 'expired')", now)
	if err != nil {
		return 0, err
	}
	purged, _ := result.RowsAffected()
	if _, err := tx.Exec("UPDATE auth_sessions SET revoked_at = ?, revoke_reason = 'account_deleted' "+
		"WHERE revoked_at IS NULL AND user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL AND deleted_at <> '')",
		now); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE email_tokens SET used_at = ? WHERE used_at IS NULL AND user_id IN "+
		"(SELECT id FROM users WHERE deleted_at IS NOT NULL AND deleted_at <> '')", now); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("UPDATE access_grants SET state = 'revoked', revoked_at = ?, updated_at = ? "+
		"WHERE state = 'active' AND (subject_user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL AND deleted_at <> '') "+
		"OR subject IN (SELECT username FROM users WHERE deleted_at IS NOT NULL AND deleted_at <> ''))",
		now, now); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return purged, nil
}

func (db *DB) CountActiveAdmins(excludeID string) (int, error) {
	if excludeID != "" {
		return db.Count("SELECT COUNT(*) AS c FROM users WHERE role = 'admin' AND status = 'active' AND id != ?", excludeID)
	}
	return db.Count("SELECT COUNT(*) AS c FROM users WHERE role = 'admin' AND status = 'active'")
}

func (db *DB) CountUserBots(userID string) (int, error) {
	return db.Count("SELECT COUNT(*) AS c FROM bots WHERE owner_id = ? AND deleted_at IS NULL", userID)
}

func (db *DB) ClaimUnownedBots(ownerID string) (int, error) {
	result, err := db.Exec("UPDATE bots SET owner_id = ?, updated_at = ? WHERE owner_id IS NULL", ownerID, Now())
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return int(affected), nil
}

func (db *DB) SetBotOwner(botID, ownerID string) error {
	_, err := db.Exec("UPDATE bots SET owner_id = ?, updated_at = ? WHERE id = ?", ownerID, Now(), botID)
	return err
}

func joinSets(sets []string) string {
	out := ""
	for index, item := range sets {
		if index > 0 {
			out += ", "
		}
		out += item
	}
	return out
}
