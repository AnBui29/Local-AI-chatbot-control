package store

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func seedAnnouncementTokenUsers(t *testing.T, db *DB, ids ...string) {
	t.Helper()
	now := Now()
	for _, id := range ids {
		if _, err := db.Exec(
			"INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
				"VALUES (?, ?, ?, 'x', 'user', 'active', ?, ?)",
			id, id, id, now, now); err != nil {
			t.Fatalf("insert user %s: %v", id, err)
		}
		if _, err := db.EnsureBillingAccount(id); err != nil {
			t.Fatalf("billing account %s: %v", id, err)
		}
	}
}

func newAnnouncementTokenPool(t *testing.T, db *DB, total, perUser int) *Announcement {
	t.Helper()
	announcement, err := db.CreateAnnouncement("u_admin", AnnouncementParams{
		Title: "Phát token", Body: "Nhận token từ pool.", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create announcement: %v", err)
	}
	if _, err := db.CreateAnnouncementTokenPool(announcement.ID, AnnouncementTokenPoolParams{
		TotalTokens: total, PerUser: perUser,
	}); err != nil {
		t.Fatalf("create pool: %v", err)
	}
	return announcement
}

func TestAnnouncementTokenPoolClaimsAreAtomic(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "announcement-pool.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	users := make([]string, 20)
	for i := range users {
		users[i] = "u_pool_" + string(rune('a'+i))
	}
	seedAnnouncementTokenUsers(t, db, users...)
	announcement := newAnnouncementTokenPool(t, db, 100, 10)

	var wg sync.WaitGroup
	var mu sync.Mutex
	success, empty := 0, 0
	for _, userID := range users {
		wg.Add(1)
		go func(userID string) {
			defer wg.Done()
			result, err := db.ClaimAnnouncementTokens(announcement.ID, userID, time.Now().UTC())
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil && !result.Already:
				success++
			case errors.Is(err, ErrTokenPoolEmpty):
				empty++
			default:
				t.Errorf("claim %s = %#v/%v", userID, result, err)
			}
		}(userID)
	}
	wg.Wait()

	if success != 10 || empty != 10 {
		t.Fatalf("success=%d empty=%d, want 10/10", success, empty)
	}
	pool, err := db.GetAnnouncementTokenPool(announcement.ID)
	if err != nil || pool == nil {
		t.Fatalf("pool = %#v/%v", pool, err)
	}
	if pool.ClaimedTokens != 100 || pool.ClaimedCount != 10 || pool.RemainingClaims != 0 {
		t.Fatalf("pool = %#v", pool)
	}
	ledger, err := db.Count("SELECT COUNT(*) AS c FROM token_ledger WHERE reason = 'announcement_claim'")
	if err != nil || ledger != 10 {
		t.Fatalf("ledger rows = %d/%v, want 10", ledger, err)
	}
}

func TestAnnouncementTokenPoolDoubleClaimAndLimits(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "announcement-pool-limits.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	seedAnnouncementTokenUsers(t, db, "u_pool_1", "u_pool_2", "u_pool_3")
	announcement := newAnnouncementTokenPool(t, db, 20, 10)
	now := time.Now().UTC()

	first, err := db.ClaimAnnouncementTokens(announcement.ID, "u_pool_1", now)
	if err != nil || first.Already || first.Amount != 10 {
		t.Fatalf("first claim = %#v/%v", first, err)
	}
	again, err := db.ClaimAnnouncementTokens(announcement.ID, "u_pool_1", now)
	if err != nil || !again.Already || again.Amount != 10 {
		t.Fatalf("second claim = %#v/%v", again, err)
	}
	if _, err := db.ClaimAnnouncementTokens(announcement.ID, "u_pool_2", now); err != nil {
		t.Fatalf("second user claim: %v", err)
	}
	if _, err := db.ClaimAnnouncementTokens(announcement.ID, "u_pool_3", now); !errors.Is(err, ErrTokenPoolEmpty) {
		t.Fatalf("third user claim error = %v, want ErrTokenPoolEmpty", err)
	}
	if _, err := db.UpdateAnnouncementTokenPool(announcement.ID, AnnouncementTokenPoolParams{
		TotalTokens: 40, PerUser: 10,
	}); !errors.Is(err, ErrTokenPoolLocked) {
		t.Fatalf("update after claim error = %v, want ErrTokenPoolLocked", err)
	}

	expired := newAnnouncementTokenPool(t, db, 20, 10)
	if _, err := db.Exec("UPDATE announcement_token_pools SET expires_at = ? WHERE announcement_id = ?",
		now.Add(-time.Hour).Format("2006-01-02T15:04:05+00:00"), expired.ID); err != nil {
		t.Fatalf("expire pool: %v", err)
	}
	if _, err := db.ClaimAnnouncementTokens(expired.ID, "u_pool_1", now); !errors.Is(err, ErrTokenPoolExpired) {
		t.Fatalf("expired claim error = %v, want ErrTokenPoolExpired", err)
	}

	inactive := newAnnouncementTokenPool(t, db, 20, 10)
	if _, err := db.Exec("UPDATE announcements SET enabled = 0 WHERE id = ?", inactive.ID); err != nil {
		t.Fatalf("disable announcement: %v", err)
	}
	if _, err := db.ClaimAnnouncementTokens(inactive.ID, "u_pool_1", now); !errors.Is(err, ErrTokenPoolInactive) {
		t.Fatalf("inactive claim error = %v, want ErrTokenPoolInactive", err)
	}
}

func TestAnnouncementPermanentTokenGrant(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "announcement-permanent.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	seedAnnouncementTokenUsers(t, db, "u_perm_1", "u_perm_2", "u_perm_3")

	announcement, err := db.CreateAnnouncement("u_admin", AnnouncementParams{
		Title: "Token vĩnh viễn", Body: "Mỗi người nhận một lần.", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create announcement: %v", err)
	}
	pool, err := db.CreateAnnouncementTokenPool(announcement.ID, AnnouncementTokenPoolParams{
		Mode: AnnouncementTokenModePermanent, PerUser: 7,
	})
	if err != nil {
		t.Fatalf("create permanent grant: %v", err)
	}
	if pool.Mode != AnnouncementTokenModePermanent || pool.TotalTokens != 0 || pool.MaxClaimants != 0 || pool.ExpiresAt != "" {
		t.Fatalf("permanent pool = %#v", pool)
	}

	now := time.Now().UTC()
	before, err := db.TokenBalance("u_perm_1")
	if err != nil {
		t.Fatalf("balance before: %v", err)
	}
	first, err := db.ClaimAnnouncementTokens(announcement.ID, "u_perm_1", now)
	if err != nil || first.Already || first.Amount != 7 {
		t.Fatalf("first claim = %#v/%v", first, err)
	}
	again, err := db.ClaimAnnouncementTokens(announcement.ID, "u_perm_1", now)
	if err != nil || !again.Already || again.Amount != 7 {
		t.Fatalf("second claim = %#v/%v", again, err)
	}
	after, err := db.TokenBalance("u_perm_1")
	if err != nil || after-before != 7 {
		t.Fatalf("balance delta = %v-%v/%v, want 7", after, before, err)
	}
	if _, err := db.ClaimAnnouncementTokens(announcement.ID, "u_perm_2", now); err != nil {
		t.Fatalf("second user claim: %v", err)
	}

	// A permanent grant ignores a stale pool expiry and never runs out.
	if _, err := db.Exec("UPDATE announcement_token_pools SET expires_at = ? WHERE announcement_id = ?",
		now.Add(-time.Hour).Format("2006-01-02T15:04:05+00:00"), announcement.ID); err != nil {
		t.Fatalf("expire permanent grant: %v", err)
	}
	if _, err := db.ClaimAnnouncementTokens(announcement.ID, "u_perm_3", now); err != nil {
		t.Fatalf("third user claim after expiry: %v", err)
	}

	pool, err = db.GetAnnouncementTokenPool(announcement.ID)
	if err != nil || pool == nil {
		t.Fatalf("pool = %#v/%v", pool, err)
	}
	if pool.Mode != AnnouncementTokenModePermanent || pool.ClaimedTokens != 21 || pool.ClaimedCount != 3 {
		t.Fatalf("pool after claims = %#v", pool)
	}
}

func TestAnnouncementTokenPoolValidation(t *testing.T) {
	cases := []AnnouncementTokenPoolParams{
		{TotalTokens: 0, PerUser: 10},
		{TotalTokens: 100, PerUser: 0},
		{TotalTokens: 100, PerUser: 30},
		{TotalTokens: 10, PerUser: 20},
		{Mode: AnnouncementTokenModePermanent, PerUser: 0},
	}
	for _, params := range cases {
		if err := ValidateAnnouncementTokenPool(params); err == nil {
			t.Fatalf("ValidateAnnouncementTokenPool(%#v) = nil, want error", params)
		}
	}
	if err := ValidateAnnouncementTokenPool(AnnouncementTokenPoolParams{TotalTokens: 100, PerUser: 10}); err != nil {
		t.Fatalf("valid pool: %v", err)
	}
	if err := ValidateAnnouncementTokenPool(AnnouncementTokenPoolParams{
		Mode: AnnouncementTokenModePermanent, PerUser: 10,
	}); err != nil {
		t.Fatalf("valid permanent grant: %v", err)
	}
}
