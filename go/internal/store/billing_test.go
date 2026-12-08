package store

import (
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestConsumeAITokenUsesFreeThenPaidAndIsIdempotent(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_tokens", Username: "tokens", DisplayName: "Tokens",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	charge, err := db.ConsumeAIToken("u_tokens", "reply:m1")
	if err != nil || !charge.Free || charge.Balance != 49 {
		t.Fatalf("first charge = %+v, %v", charge, err)
	}
	again, err := db.ConsumeAIToken("u_tokens", "reply:m1")
	if err != nil || !again.Already || again.Balance != 49 {
		t.Fatalf("idempotent charge = %+v, %v", again, err)
	}
	if _, err := db.GrantTokens("u_tokens", 2, "test", "", "", "admin", "grant:m1"); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 49; index++ {
		if _, err := db.ConsumeAIToken("u_tokens", fmt.Sprintf("reply:free-%d", index)); err != nil {
			t.Fatalf("free charge %d: %v", index, err)
		}
	}
	paid, err := db.ConsumeAIToken("u_tokens", "reply:paid")
	if err != nil || paid.Free || paid.Balance != 1 {
		t.Fatalf("paid charge = %+v, %v", paid, err)
	}
	if _, err := db.ConsumeAIToken("u_tokens", "reply:last"); err != nil {
		t.Fatalf("last paid charge: %v", err)
	}
	if _, err := db.ConsumeAIToken("u_tokens", "reply:empty"); err != ErrInsufficientTokens {
		t.Fatalf("empty balance error = %v", err)
	}
}

func TestPaidPlanDisablesWeeklyFreeTokens(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "paid-free.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_paid_free", Username: "paidfree", DisplayName: "Paid Free",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	acct, err := db.EnsureBillingAccount("u_paid_free")
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(acct["free_tokens"]) != 50 {
		t.Fatalf("initial free tokens = %v, want 50", acct["free_tokens"])
	}
	if _, err := db.GrantTokens("u_paid_free", 7, "admin_grant", "test", "", "u_admin", "grant:paid-free"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan("u_paid_free", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	license, err := db.LicenseForUser("u_paid_free")
	if err != nil {
		t.Fatal(err)
	}
	tokens, ok := license["tokens"].(map[string]any)
	if !ok {
		t.Fatalf("missing tokens: %#v", license["tokens"])
	}
	if asFloat(tokens["free_remaining"]) != 0 || asFloat(tokens["paid_balance"]) != 7 || asFloat(tokens["total"]) != 7 {
		t.Fatalf("paid tokens = %#v, want free=0 paid=7 total=7", tokens)
	}
	if tokens["free_disabled"] != true {
		t.Fatalf("free_disabled = %#v, want true", tokens["free_disabled"])
	}
	if tokens["reset_at"] != nil {
		t.Fatalf("paid reset_at = %#v, want nil", tokens["reset_at"])
	}

	// Even when the old weekly reset time has passed, a paid account stays at
	// zero free tokens; only granted paid tokens are usable.
	if _, err := db.Exec("UPDATE billing_accounts SET free_reset_at = ? WHERE user_id = ?",
		time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339), "u_paid_free"); err != nil {
		t.Fatal(err)
	}
	acct, err = db.EnsureBillingAccount("u_paid_free")
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(acct["free_tokens"]) != 0 || asFloat(acct["paid_tokens"]) != 7 {
		t.Fatalf("after reset attempt free=%v paid=%v, want 0/7", acct["free_tokens"], acct["paid_tokens"])
	}
	charge, err := db.ConsumeTokens("u_paid_free", "ai:paid-free", 1, "ai_reply")
	if err != nil {
		t.Fatal(err)
	}
	if charge.Free || charge.Balance != 6 {
		t.Fatalf("paid charge = %+v, want paid balance 6", charge)
	}
}

func TestWeeklyFreeTokensResetAndAccumulate(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weekly-free.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_weekly", Username: "weekly", DisplayName: "Weekly",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	acct, err := db.EnsureBillingAccount("u_weekly")
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(acct["free_tokens"]) != 50 {
		t.Fatalf("initial free = %v, want 50", acct["free_tokens"])
	}
	past := time.Now().UTC().AddDate(0, 0, -8).Format(time.RFC3339)
	if _, err := db.Exec("UPDATE billing_accounts SET free_week_reset_at = ? WHERE user_id = ?", past, "u_weekly"); err != nil {
		t.Fatal(err)
	}
	acct, err = db.EnsureBillingAccount("u_weekly")
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(acct["free_tokens"]) != 0 {
		t.Fatalf("free after weekly reset = %v, want 0", acct["free_tokens"])
	}
	ledger, err := db.ListTokenLedger("u_weekly", 1)
	if err != nil || len(ledger) != 1 || ledger[0]["reason"] != "weekly_reset" {
		t.Fatalf("weekly ledger = %#v, %v", ledger, err)
	}
	claim, err := db.ClaimDailyCheckin("u_weekly", time.Now())
	if err != nil || !claim.Claimed || claim.Balance != 10 {
		t.Fatalf("check-in = %+v, %v", claim, err)
	}
	again, err := db.ClaimDailyCheckin("u_weekly", time.Now())
	if err != nil || again.Claimed || !again.Already || again.Balance != 10 {
		t.Fatalf("second check-in = %+v, %v", again, err)
	}
	if _, err := db.Exec("UPDATE billing_accounts SET free_week_reset_at = ? WHERE user_id = ?", past, "u_weekly"); err != nil {
		t.Fatal(err)
	}
	acct, err = db.EnsureBillingAccount("u_weekly")
	if err != nil {
		t.Fatal(err)
	}
	if asFloat(acct["free_tokens"]) != 0 {
		t.Fatalf("free after next weekly reset = %v, want 0", acct["free_tokens"])
	}
}

func TestAdjustTokensSubtractsPaidFirstAndAdds(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "adjust-tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_adjust", Username: "adjust", DisplayName: "Adjust",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsureBillingAccount("u_adjust"); err != nil {
		t.Fatal(err)
	}
	result, err := db.AdjustTokens("u_adjust", -20, "admin_adjust", "", "u_admin", "")
	if err != nil || asFloat(result["balance"]) != 30 {
		t.Fatalf("subtract 20 = %#v, %v", result, err)
	}
	if _, err := db.GrantTokens("u_adjust", 5, "grant", "", "", "u_admin", ""); err != nil {
		t.Fatal(err)
	}
	result, err = db.AdjustTokens("u_adjust", -100, "admin_adjust", "", "u_admin", "")
	if err != nil || asFloat(result["balance"]) != 0 {
		t.Fatalf("clear all = %#v, %v", result, err)
	}
	result, err = db.AdjustTokens("u_adjust", 10, "admin_adjust", "", "u_admin", "")
	if err != nil || asFloat(result["balance"]) != 10 || asFloat(result["paid_balance"]) != 10 {
		t.Fatalf("add 10 = %#v, %v", result, err)
	}
}

func TestConsumeTokensSupportsFractionalPrices(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fractional.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_fraction", Username: "fraction", DisplayName: "Fraction",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	charge, err := db.ConsumeTokens("u_fraction", "assist:1", 0.3, "ai_assist")
	if err != nil {
		t.Fatal(err)
	}
	if charge.Cost != 0.3 || math.Abs(charge.Balance-49.7) > 0.0001 {
		t.Fatalf("fractional charge = %+v", charge)
	}
	balance, err := db.TokenBalance("u_fraction")
	if err != nil || math.Abs(balance-49.7) > 0.0001 {
		t.Fatalf("balance = %v, %v", balance, err)
	}
	ledger, err := db.ListTokenLedger("u_fraction", 1)
	if err != nil || len(ledger) != 1 {
		t.Fatalf("ledger = %+v, %v", ledger, err)
	}
	if math.Abs(asFloat(ledger[0]["delta"])+0.3) > 0.0001 {
		t.Fatalf("ledger delta = %v", ledger[0]["delta"])
	}
}

func TestLicensePayloadIncludesDailyNewCustomers(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "license-daily.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_license_daily", Username: "licensedaily", DisplayName: "License Daily",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TouchCustomer("u_license_daily", "whatsapp", "contact-new"); err != nil {
		t.Fatal(err)
	}
	license, err := db.LicenseForUser("u_license_daily")
	if err != nil {
		t.Fatal(err)
	}
	daily, ok := license["new_customers_today"].(map[string]any)
	if !ok {
		t.Fatalf("missing new_customers_today: %#v", license["new_customers_today"])
	}
	if asInt(daily["used"]) != 1 || asInt(daily["limit"]) != 5 {
		t.Fatalf("daily counter = %#v, want used=1 limit=5", daily)
	}
}

func TestNewCustomersTodayCountsFirstContactOnly(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "daily.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_daily", Username: "daily", DisplayName: "Daily",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	touch := func(contact string, at time.Time) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.TouchCustomerTx(tx, "u_daily", "zalo", contact, at); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, ICT())
	for index := 0; index < 3; index++ {
		touch(fmt.Sprintf("new-%d", index), now)
	}
	// A returning customer must not inflate today's new-customer count.
	touch("new-0", now.Add(time.Hour))
	used, err := db.NewCustomersToday("u_daily", now)
	if err != nil {
		t.Fatal(err)
	}
	if used != 3 {
		t.Fatalf("new customers today = %d, want 3", used)
	}
	limits := PlanLimitsFor("starter")
	if limits.NewCustomersPerDay != 20 {
		t.Fatalf("starter daily limit = %d, want 20", limits.NewCustomersPerDay)
	}
	if got := PlanLimitsFor("growth").NewCustomersPerDay; got != 40 {
		t.Fatalf("growth daily limit = %d, want 40", got)
	}
	enterprise := PlanLimitsFor("enterprise")
	if enterprise.NewCustomersPerDay != 60 {
		t.Fatalf("enterprise daily limit = %d, want 60", enterprise.NewCustomersPerDay)
	}
	if enterprise.MaxActiveCustomers != -1 || enterprise.MaxTotalCustomers != -1 {
		t.Fatalf("enterprise customer slots should stay unlimited: %+v", enterprise)
	}
	if limits.AILanes != 1 || PlanLimitsFor("growth").AILanes != 4 || enterprise.AILanes != 4 {
		t.Fatalf("ai lanes = starter %d, growth %d, enterprise %d; want 1, 4, 4",
			limits.AILanes, PlanLimitsFor("growth").AILanes, enterprise.AILanes)
	}
	if PlanLimitsFor("free").AILanes != 1 || UnlimitedPlanLimits().AILanes != -1 {
		t.Fatalf("free/admin ai lanes = %d/%d; want 1/-1",
			PlanLimitsFor("free").AILanes, UnlimitedPlanLimits().AILanes)
	}
}

func TestDailyCheckinFreePlanOncePerDay(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "checkin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_checkin", Username: "checkin", DisplayName: "Checkin",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	local := time.Now().In(ICT())
	day := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, ICT())
	first, err := db.ClaimDailyCheckin("u_checkin", day)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Claimed || first.Already || first.Amount != 10 || first.Balance != 60 {
		t.Fatalf("first check-in = %+v", first)
	}
	// Same ICT day, different wall clock / timezone expression: no second grant.
	again, err := db.ClaimDailyCheckin("u_checkin", day.Add(12*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !again.Already || again.Claimed || again.Balance != 60 {
		t.Fatalf("repeat check-in = %+v", again)
	}
	licenses, err := db.LicenseForUser("u_checkin")
	if err != nil {
		t.Fatal(err)
	}
	checkin := licenses["daily_checkin"].(map[string]any)
	if checkin["available"] != false || checkin["claimed_today"] != true || checkin["amount"] != 10.0 {
		t.Fatalf("license daily_checkin = %#v", checkin)
	}
	next, err := db.ClaimDailyCheckin("u_checkin", day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if !next.Claimed || next.Balance != 70 {
		t.Fatalf("next-day check-in = %+v", next)
	}
	count, err := db.Count("SELECT COUNT(*) AS c FROM token_ledger WHERE user_id = 'u_checkin' AND reason = 'daily_checkin'")
	if err != nil || count != 2 {
		t.Fatalf("check-in ledger rows = %d, %v; want 2", count, err)
	}
}

func TestDailyCheckinRejectsPaidPlan(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "checkin-paid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_checkin_paid", Username: "checkinpaid", DisplayName: "Checkin Paid",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimDailyCheckin("u_checkin_paid", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan("u_checkin_paid", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimDailyCheckin("u_checkin_paid", time.Now().UTC()); err != ErrDailyCheckinPaidPlan {
		t.Fatalf("paid check-in error = %v, want ErrDailyCheckinPaidPlan", err)
	}
}

func TestTouchCustomerKeepsFifteenActiveSlots(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "billing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_slots", Username: "slots", DisplayName: "Slots",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 16; index++ {
		contact := fmt.Sprintf("contact-%02d", index)
		if _, err := db.TouchCustomer("u_slots", "zalo", contact); err != nil {
			t.Fatal(err)
		}
	}
	active, _ := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = 'u_slots' AND slot_state = 'active'")
	locked, _ := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = 'u_slots' AND slot_state = 'locked'")
	if active != 15 || locked != 1 {
		t.Fatalf("active=%d locked=%d, want 15/1", active, locked)
	}
	oldest, _ := db.CustomerSlot("u_slots", "zalo", "contact-00")
	if oldest != "locked" {
		t.Fatalf("oldest slot = %s, want locked", oldest)
	}
	if _, err := db.TouchCustomer("u_slots", "zalo", "contact-00"); err != nil {
		t.Fatal(err)
	}
	promoted, _ := db.CustomerSlot("u_slots", "zalo", "contact-00")
	if promoted != "active" {
		t.Fatalf("promoted slot = %s, want active", promoted)
	}
	nextOldest, _ := db.CustomerSlot("u_slots", "zalo", "contact-01")
	if nextOldest != "locked" {
		t.Fatalf("next oldest slot = %s, want locked", nextOldest)
	}
}

func TestCatalogTierUpgradesCatalogueLimits(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u_catalog', 'catalog', 'Catalog', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, _, limits, err := db.PlanForUser("u_catalog"); err != nil {
		t.Fatalf("plan: %v", err)
	} else if limits.MaxProducts != 30 {
		t.Fatalf("free limits = %#v", limits)
	}
	if err := db.SetCatalogTier("u_catalog", "pro"); err != nil {
		t.Fatalf("set tier pro: %v", err)
	}
	_, _, limits, err := db.PlanForUser("u_catalog")
	if err != nil {
		t.Fatalf("plan after pro: %v", err)
	}
	if limits.MaxProducts != 60 {
		t.Fatalf("pro limits = %#v", limits)
	}
	if err := db.SetCatalogTier("u_catalog", "business"); err != nil {
		t.Fatalf("set tier business: %v", err)
	}
	license, err := db.LicenseForUser("u_catalog")
	if err != nil {
		t.Fatalf("license: %v", err)
	}
	if asString(license["catalog_tier"]) != "business" {
		t.Fatalf("license tier = %#v", license["catalog_tier"])
	}
	limitsMap, _ := license["limits"].(map[string]any)
	if asInt(limitsMap["max_products"]) != 150 {
		t.Fatalf("license limits = %#v", limitsMap)
	}
	if err := db.SetCatalogTier("u_catalog", "invalid"); err == nil {
		t.Fatal("invalid tier accepted")
	}
}

func newPurchaseTestUser(t *testing.T, db *DB, id, username string) {
	t.Helper()
	if _, err := db.CreateUser(CreateUserParams{
		ID: id, Username: username, DisplayName: username,
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPurchasePlanSpendsPaidTokensAndExtends(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "purchase-plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	newPurchaseTestUser(t, db, "u_buy_plan", "buyplan")
	if _, err := db.GrantTokens("u_buy_plan", 12000, "test", "", "", "admin", "grant:buy-plan"); err != nil {
		t.Fatal(err)
	}
	first, err := db.PurchasePlan("u_buy_plan", "starter", "buy:plan:1")
	if err != nil {
		t.Fatalf("first purchase: %v", err)
	}
	if first.TokensSpent != 3000 || first.Balance != 9000 {
		t.Fatalf("first purchase = %+v", first)
	}
	plan, status, limits, err := db.PlanForUser("u_buy_plan")
	if err != nil || plan != "starter" || status != "active" || limits.MaxBots != 1 {
		t.Fatalf("plan after purchase = %s %s %+v, %v", plan, status, limits, err)
	}
	firstExpiry, _ := ParseTime(first.ExpiresAt)
	second, err := db.PurchasePlan("u_buy_plan", "starter", "buy:plan:2")
	if err != nil {
		t.Fatalf("second purchase: %v", err)
	}
	secondExpiry, _ := ParseTime(second.ExpiresAt)
	if second.Balance != 6000 || !secondExpiry.After(firstExpiry) {
		t.Fatalf("second purchase = %+v, expiry %s -> %s", second, first.ExpiresAt, second.ExpiresAt)
	}
	replay, err := db.PurchasePlan("u_buy_plan", "starter", "buy:plan:2")
	if err != nil || !replay.Already || replay.Balance != 6000 {
		t.Fatalf("idempotent replay = %+v, %v", replay, err)
	}
	if _, err := db.PurchasePlan("u_buy_plan", "growth", "buy:plan:3"); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if _, err := db.PurchasePlan("u_buy_plan", "starter", "buy:plan:4"); err != ErrPlanDowngradeBlocked {
		t.Fatalf("downgrade error = %v", err)
	}
}

func TestPurchasePlanRejectsFreeTokens(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "purchase-free.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	newPurchaseTestUser(t, db, "u_free_only", "freeonly")
	if _, err := db.PurchasePlan("u_free_only", "starter", "buy:free:1"); err != ErrInsufficientPaidTokens {
		t.Fatalf("free-token purchase error = %v", err)
	}
	plan, _, _, err := db.PlanForUser("u_free_only")
	if err != nil || plan != "free" {
		t.Fatalf("plan after rejected purchase = %s, %v", plan, err)
	}
}

func TestExpiredPlanFallsBackToFree(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "expired-plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	newPurchaseTestUser(t, db, "u_expired", "expired")
	if _, err := db.GrantTokens("u_expired", 6000, "test", "", "", "admin", "grant:expired"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PurchasePlan("u_expired", "growth", "buy:expired:1"); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05+00:00")
	if _, err := db.Exec("UPDATE billing_accounts SET plan_expires_at = ? WHERE user_id = ?", past, "u_expired"); err != nil {
		t.Fatal(err)
	}
	plan, status, limits, err := db.PlanForUser("u_expired")
	if err != nil {
		t.Fatal(err)
	}
	if plan != "free" || status != "expired" || limits.MaxBots != 1 {
		t.Fatalf("expired plan = %s %s %+v", plan, status, limits)
	}
	if db.AISuiteEntitled("u_expired") {
		t.Fatal("expired plan still entitled to the AI suite")
	}
}

func TestPurchaseBotSlotsAddsToQuota(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "bot-slots.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	newPurchaseTestUser(t, db, "u_slots", "slots")
	if _, err := db.GrantTokens("u_slots", 9000, "test", "", "", "admin", "grant:slots"); err != nil {
		t.Fatal(err)
	}
	result, err := db.PurchaseBotSlots("u_slots", 2, "buy:slots:1")
	if err != nil {
		t.Fatalf("purchase slots: %v", err)
	}
	if result.TokensSpent != 6000 || result.Balance != 3050 {
		t.Fatalf("slot purchase = %+v", result)
	}
	slots, err := db.ActiveBotSlots("u_slots")
	if err != nil || slots != 2 {
		t.Fatalf("active slots = %d, %v", slots, err)
	}
	snapshot, err := db.BotQuotaSnapshot("u_slots")
	if err != nil {
		t.Fatal(err)
	}
	if asInt(snapshot["total_limit"]) != 3 || asInt(snapshot["extra_slots"]) != 2 {
		t.Fatalf("quota snapshot = %#v", snapshot)
	}
	decision, err := db.CanCreateBot("u_slots", "zalo")
	if err != nil || !decision.Allowed || decision.Limit != 3 {
		t.Fatalf("create decision = %+v, %v", decision, err)
	}
	past := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05+00:00")
	if _, err := db.Exec("UPDATE bot_slots SET expires_at = ? WHERE user_id = ?", past, "u_slots"); err != nil {
		t.Fatal(err)
	}
	snapshot, err = db.BotQuotaSnapshot("u_slots")
	if err != nil || asInt(snapshot["total_limit"]) != 1 {
		t.Fatalf("quota after slot expiry = %#v, %v", snapshot, err)
	}
}
