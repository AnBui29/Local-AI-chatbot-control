package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

const (
	maxAnnouncementTokenPool    = 100000000
	maxAnnouncementTokenPerUser = 1000000

	// AnnouncementTokenModePool is the bounded pool: total_tokens are split into
	// max_claimants shares of per_user. AnnouncementTokenModePermanent grants
	// per_user to every account once, with no pool or claimant limit.
	AnnouncementTokenModePool      = "pool"
	AnnouncementTokenModePermanent = "permanent"
)

// NormalizeAnnouncementTokenMode keeps stored values inside the two supported
// token grant modes, defaulting to the bounded pool used before modes existed.
func NormalizeAnnouncementTokenMode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), AnnouncementTokenModePermanent) {
		return AnnouncementTokenModePermanent
	}
	return AnnouncementTokenModePool
}

var (
	ErrTokenPoolNotFound = errors.New("announcement token pool not found")
	ErrTokenPoolEmpty    = errors.New("announcement token pool is empty")
	ErrTokenPoolExpired  = errors.New("announcement token pool expired")
	ErrTokenPoolInactive = errors.New("announcement is not active")
	ErrTokenPoolLocked   = errors.New("announcement token pool already has claims")
)

// AnnouncementTokenPool is the claim budget attached to one announcement. The
// pool is exhausted after max_claimants users take per_user tokens.
type AnnouncementTokenPool struct {
	AnnouncementID  string `json:"announcement_id"`
	Mode            string `json:"mode"`
	TotalTokens     int    `json:"total_tokens"`
	PerUser         int    `json:"per_user"`
	MaxClaimants    int    `json:"max_claimants"`
	ClaimedTokens   int    `json:"claimed_tokens"`
	ClaimedCount    int    `json:"claimed_count"`
	ExpiresAt       string `json:"expires_at"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	RemainingTokens int    `json:"remaining_tokens"`
	RemainingClaims int    `json:"remaining_claims"`
	Expired         bool   `json:"expired"`
	ClaimedByMe     bool   `json:"claimed_by_me"`
	ClaimAmount     int    `json:"claim_amount"`
	CanClaim        bool   `json:"can_claim"`
}

// AnnouncementTokenPoolParams is the writable shape of a pool.
type AnnouncementTokenPoolParams struct {
	Mode        string
	TotalTokens int
	PerUser     int
	ExpiresAt   string
}

// AnnouncementTokenClaimResult reports one claim attempt. Already is true when
// the user had claimed before, in which case Amount is the earlier amount.
type AnnouncementTokenClaimResult struct {
	Amount  int                    `json:"amount"`
	Balance float64                `json:"balance"`
	Already bool                   `json:"already"`
	Pool    *AnnouncementTokenPool `json:"pool,omitempty"`
}

// ValidateAnnouncementTokenPool keeps the pool arithmetic exact: the total must
// divide into whole per-user claims so no tokens are stranded.
func ValidateAnnouncementTokenPool(params AnnouncementTokenPoolParams) error {
	mode := NormalizeAnnouncementTokenMode(params.Mode)
	total := params.TotalTokens
	perUser := params.PerUser
	if perUser <= 0 || perUser > maxAnnouncementTokenPerUser {
		return fmt.Errorf("per_user must be between 1 and %d", maxAnnouncementTokenPerUser)
	}
	if mode == AnnouncementTokenModePermanent {
		return nil
	}
	if total <= 0 || total > maxAnnouncementTokenPool {
		return fmt.Errorf("total_tokens must be between 1 and %d", maxAnnouncementTokenPool)
	}
	if perUser > total {
		return fmt.Errorf("per_user must be between 1 and total_tokens")
	}
	if total%perUser != 0 {
		return fmt.Errorf("total_tokens must be divisible by per_user")
	}
	if expires := strings.TrimSpace(params.ExpiresAt); expires != "" {
		when, ok := jsonx.ParseTime(expires)
		if !ok {
			return fmt.Errorf("expires_at is invalid")
		}
		if !when.After(time.Now().UTC()) {
			return fmt.Errorf("expires_at must be in the future")
		}
	}
	return nil
}

func announcementTokenPoolFromRow(row Row, now time.Time) *AnnouncementTokenPool {
	pool := &AnnouncementTokenPool{
		AnnouncementID: asString(row["announcement_id"]),
		Mode:           NormalizeAnnouncementTokenMode(asString(row["mode"])),
		TotalTokens:    asInt(row["total_tokens"]),
		PerUser:        asInt(row["per_user"]),
		MaxClaimants:   asInt(row["max_claimants"]),
		ClaimedTokens:  asInt(row["claimed_tokens"]),
		ClaimedCount:   asInt(row["claimed_count"]),
		ExpiresAt:      asString(row["expires_at"]),
		CreatedAt:      asString(row["created_at"]),
		UpdatedAt:      asString(row["updated_at"]),
	}
	pool.RemainingTokens = pool.TotalTokens - pool.ClaimedTokens
	if pool.RemainingTokens < 0 {
		pool.RemainingTokens = 0
	}
	pool.RemainingClaims = pool.MaxClaimants - pool.ClaimedCount
	if pool.RemainingClaims < 0 {
		pool.RemainingClaims = 0
	}
	if pool.ExpiresAt != "" {
		when, ok := jsonx.ParseTime(pool.ExpiresAt)
		pool.Expired = !ok || !when.After(now)
	}
	return pool
}

func (db *DB) GetAnnouncementTokenPool(announcementID string) (*AnnouncementTokenPool, error) {
	row, err := db.QueryOne(
		"SELECT announcement_id, mode, total_tokens, per_user, max_claimants, claimed_tokens, claimed_count, "+
			"expires_at, created_at, updated_at FROM announcement_token_pools WHERE announcement_id = ?",
		announcementID)
	if err != nil || row == nil {
		return nil, err
	}
	return announcementTokenPoolFromRow(row, time.Now().UTC()), nil
}

func (db *DB) CreateAnnouncementTokenPool(announcementID string, params AnnouncementTokenPoolParams) (*AnnouncementTokenPool, error) {
	if err := ValidateAnnouncementTokenPool(params); err != nil {
		return nil, err
	}
	mode := NormalizeAnnouncementTokenMode(params.Mode)
	totalTokens := params.TotalTokens
	maxClaimants := 0
	expiresAt := strings.TrimSpace(params.ExpiresAt)
	if mode == AnnouncementTokenModePermanent {
		totalTokens = 0
		expiresAt = ""
	} else {
		maxClaimants = totalTokens / params.PerUser
		if expiresAt != "" {
			when, _ := jsonx.ParseTime(expiresAt)
			expiresAt = when.UTC().Format(jsonx.TimeFormat)
		}
	}
	now := Now()
	if _, err := db.Exec(
		"INSERT INTO announcement_token_pools "+
			"(announcement_id, mode, total_tokens, per_user, max_claimants, claimed_tokens, claimed_count, expires_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?, ?)",
		announcementID, mode, totalTokens, params.PerUser, maxClaimants, expiresAt, now, now); err != nil {
		return nil, err
	}
	return db.GetAnnouncementTokenPool(announcementID)
}

func (db *DB) UpdateAnnouncementTokenPool(announcementID string, params AnnouncementTokenPoolParams) (*AnnouncementTokenPool, error) {
	if err := ValidateAnnouncementTokenPool(params); err != nil {
		return nil, err
	}
	existing, err := db.GetAnnouncementTokenPool(announcementID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, ErrTokenPoolNotFound
	}
	if existing.ClaimedCount > 0 {
		return nil, ErrTokenPoolLocked
	}
	mode := NormalizeAnnouncementTokenMode(params.Mode)
	totalTokens := params.TotalTokens
	maxClaimants := 0
	expiresAt := strings.TrimSpace(params.ExpiresAt)
	if mode == AnnouncementTokenModePermanent {
		totalTokens = 0
		expiresAt = ""
	} else {
		maxClaimants = totalTokens / params.PerUser
		if expiresAt != "" {
			when, _ := jsonx.ParseTime(expiresAt)
			expiresAt = when.UTC().Format(jsonx.TimeFormat)
		}
	}
	now := Now()
	if _, err := db.Exec(
		"UPDATE announcement_token_pools SET mode = ?, total_tokens = ?, per_user = ?, max_claimants = ?, expires_at = ?, updated_at = ? "+
			"WHERE announcement_id = ?",
		mode, totalTokens, params.PerUser, maxClaimants, expiresAt, now, announcementID); err != nil {
		return nil, err
	}
	return db.GetAnnouncementTokenPool(announcementID)
}

func (db *DB) DeleteAnnouncementTokenPool(announcementID string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM announcement_token_claims WHERE announcement_id = ?", announcementID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM announcement_token_pools WHERE announcement_id = ?", announcementID); err != nil {
		return err
	}
	return tx.Commit()
}

// AnnouncementTokenClaim reports whether userID already claimed this pool.
func (db *DB) AnnouncementTokenClaim(announcementID, userID string) (int, bool, error) {
	var amount int
	err := db.QueryRow(
		"SELECT amount FROM announcement_token_claims WHERE announcement_id = ? AND user_id = ?",
		announcementID, userID).Scan(&amount)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return amount, true, nil
}

// ClaimAnnouncementTokens grants one per-user share exactly once. The unique
// claim row and the conditional pool update run in one transaction, so two
// simultaneous requests cannot both take the last share.
func (db *DB) ClaimAnnouncementTokens(announcementID, userID string, now time.Time) (AnnouncementTokenClaimResult, error) {
	announcement, err := db.GetAnnouncement(announcementID)
	if err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	if announcement == nil {
		return AnnouncementTokenClaimResult{}, ErrTokenPoolNotFound
	}
	if !announcement.Active {
		return AnnouncementTokenClaimResult{}, ErrTokenPoolInactive
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	defer tx.Rollback()

	row, err := queryOneTx(tx,
		"SELECT announcement_id, mode, total_tokens, per_user, max_claimants, claimed_tokens, claimed_count, "+
			"expires_at, created_at, updated_at FROM announcement_token_pools WHERE announcement_id = ?",
		announcementID)
	if err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	if row == nil {
		return AnnouncementTokenClaimResult{}, ErrTokenPoolNotFound
	}
	nowUTC := now.UTC()
	pool := announcementTokenPoolFromRow(row, nowUTC)
	if pool.Mode != AnnouncementTokenModePermanent && pool.Expired {
		return AnnouncementTokenClaimResult{}, ErrTokenPoolExpired
	}
	nowText := nowUTC.Format(jsonx.TimeFormat)

	var prior int
	err = tx.QueryRow(
		"SELECT amount FROM announcement_token_claims WHERE announcement_id = ? AND user_id = ?",
		announcementID, userID).Scan(&prior)
	if err == nil {
		return AnnouncementTokenClaimResult{
			Amount: prior, Balance: db.balanceTx(tx, userID), Already: true, Pool: pool,
		}, nil
	}
	if err != sql.ErrNoRows {
		return AnnouncementTokenClaimResult{}, err
	}
	if pool.Mode != AnnouncementTokenModePermanent &&
		(pool.ClaimedCount >= pool.MaxClaimants || pool.ClaimedTokens+pool.PerUser > pool.TotalTokens) {
		return AnnouncementTokenClaimResult{}, ErrTokenPoolEmpty
	}

	if _, err := tx.Exec(
		"INSERT INTO announcement_token_claims (id, announcement_id, user_id, amount, created_at) VALUES (?, ?, ?, ?, ?)",
		jsonx.NewID("atc"), announcementID, userID, pool.PerUser, nowText); err != nil {
		var priorAmount int
		if lookupErr := tx.QueryRow(
			"SELECT amount FROM announcement_token_claims WHERE announcement_id = ? AND user_id = ?",
			announcementID, userID).Scan(&priorAmount); lookupErr == nil {
			return AnnouncementTokenClaimResult{
				Amount: priorAmount, Balance: db.balanceTx(tx, userID), Already: true, Pool: pool,
			}, nil
		}
		return AnnouncementTokenClaimResult{}, err
	}

	if pool.Mode == AnnouncementTokenModePermanent {
		if _, err := tx.Exec(
			"UPDATE announcement_token_pools SET claimed_tokens = claimed_tokens + ?, claimed_count = claimed_count + 1, updated_at = ? "+
				"WHERE announcement_id = ?",
			pool.PerUser, nowText, announcementID); err != nil {
			return AnnouncementTokenClaimResult{}, err
		}
	} else {
		result, err := tx.Exec(
			"UPDATE announcement_token_pools SET claimed_tokens = claimed_tokens + ?, claimed_count = claimed_count + 1, updated_at = ? "+
				"WHERE announcement_id = ? AND claimed_tokens + ? <= total_tokens AND claimed_count < max_claimants "+
				"AND (expires_at = '' OR julianday(expires_at) > julianday(?))",
			pool.PerUser, nowText, announcementID, pool.PerUser, nowText)
		if err != nil {
			return AnnouncementTokenClaimResult{}, err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return AnnouncementTokenClaimResult{}, err
		}
		if affected != 1 {
			return AnnouncementTokenClaimResult{}, ErrTokenPoolEmpty
		}
	}

	if _, err := tx.Exec(
		"UPDATE billing_accounts SET paid_tokens = paid_tokens + ?, updated_at = ? WHERE user_id = ?",
		pool.PerUser, nowText, userID); err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	balance := db.balanceTx(tx, userID)
	if _, err := tx.Exec(
		"INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, actor_id, created_at) "+
			"VALUES (?, ?, ?, ?, 'announcement_claim', ?, ?, '', ?)",
		jsonx.NewID("tl"), userID, pool.PerUser, balance,
		"announcement_claim:"+announcementID+":"+userID,
		"Thông báo "+announcementID, nowText); err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return AnnouncementTokenClaimResult{}, err
	}
	pool.ClaimedTokens += pool.PerUser
	pool.ClaimedCount++
	if pool.Mode == AnnouncementTokenModePermanent {
		pool.RemainingTokens = 0
		pool.RemainingClaims = 0
	} else {
		pool.RemainingTokens = pool.TotalTokens - pool.ClaimedTokens
		if pool.RemainingTokens < 0 {
			pool.RemainingTokens = 0
		}
		pool.RemainingClaims = pool.MaxClaimants - pool.ClaimedCount
		if pool.RemainingClaims < 0 {
			pool.RemainingClaims = 0
		}
	}
	pool.UpdatedAt = nowText
	return AnnouncementTokenClaimResult{Amount: pool.PerUser, Balance: balance, Pool: pool}, nil
}
