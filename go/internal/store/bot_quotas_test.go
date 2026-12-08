package store

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
)

func insertQuotaTestBot(t *testing.T, db *DB, ownerID, botID, platform string) {
	t.Helper()
	now := jsonx.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, ?, 'auth', ?, ?, ?)",
		botID, botID, platform, "test", botID, ownerID, now, now); err != nil {
		t.Fatal(err)
	}
}

func TestBotLimitIsOneTotalAcrossPlatforms(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quotas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_quota", Username: "quota", DisplayName: "Quota",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().AddDate(0, 0, 30).Format(jsonx.TimeFormat)
	if err := db.SetBotLimit("u_quota", 2, future, "admin"); err != nil {
		t.Fatal(err)
	}
	decision, err := db.CanCreateBot("u_quota", "zalo")
	if err != nil || !decision.Allowed || decision.Limit != 3 || decision.Used != 0 {
		t.Fatalf("initial decision = %+v, %v", decision, err)
	}
	insertQuotaTestBot(t, db, "u_quota", "b_quota_zalo_01", "zalo")
	decision, err = db.CanCreateBot("u_quota", "messenger")
	if err != nil || !decision.Allowed || decision.Limit != 3 || decision.Used != 1 {
		t.Fatalf("second platform should use the same total: %+v, %v", decision, err)
	}
	insertQuotaTestBot(t, db, "u_quota", "b_quota_messenger_01", "messenger")
	decision, err = db.CanCreateBot("u_quota", "whatsapp")
	if err != nil || !decision.Allowed || decision.Limit != 3 || decision.Used != 2 {
		t.Fatalf("custom limit stacks on the free plan's one bot: %+v, %v", decision, err)
	}
	insertQuotaTestBot(t, db, "u_quota", "b_quota_whatsapp_01", "whatsapp")
	decision, err = db.CanCreateBot("u_quota", "zalo")
	if err != nil || decision.Allowed || decision.Used != 3 {
		t.Fatalf("total should now be full: %+v, %v", decision, err)
	}
	snapshot, err := db.BotQuotaSnapshot("u_quota")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["configured"] != true || snapshot["active"] != true ||
		asInt(snapshot["total_limit"]) != 3 || asInt(snapshot["total_used"]) != 3 ||
		asInt(snapshot["custom_limit"]) != 2 ||
		asInt(snapshot["extra_bot_price"]) != ExtraBotPriceVND {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestCustomBotLimitAddsToPaidPlan(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quota-paid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_quota_paid", Username: "quotapaid", DisplayName: "Quota Paid",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan("u_quota_paid", "growth", "active", ""); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().AddDate(0, 0, 30).Format(jsonx.TimeFormat)
	if err := db.SetBotLimit("u_quota_paid", 2, future, "admin"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.BotQuotaSnapshot("u_quota_paid")
	if err != nil {
		t.Fatal(err)
	}
	if asInt(snapshot["total_limit"]) != 5 || asInt(snapshot["custom_limit"]) != 2 {
		t.Fatalf("growth plan should add the custom limit: %+v", snapshot)
	}
	decision, err := db.CanCreateBot("u_quota_paid", "zalo")
	if err != nil || !decision.Allowed || decision.Limit != 5 {
		t.Fatalf("paid plan decision = %+v, %v", decision, err)
	}
}

func TestExpiredBotLimitFallsBackToPlanTotal(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quota-expired.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_plan", Username: "plan", DisplayName: "Plan",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlan("u_plan", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	insertQuotaTestBot(t, db, "u_plan", "b_plan_zalo_01", "zalo")
	past := time.Now().UTC().Add(-time.Hour).Format(jsonx.TimeFormat)
	if err := db.SetBotLimit("u_plan", 1, past, "admin"); err != nil {
		t.Fatal(err)
	}
	decision, err := db.CanCreateBot("u_plan", "messenger")
	if err != nil || decision.Allowed || decision.Limit != 1 {
		t.Fatalf("expired custom limit should fall back to the starter plan's 1 bot: %+v, %v", decision, err)
	}
	snapshot, err := db.BotQuotaSnapshot("u_plan")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["configured"] != true || snapshot["active"] != false ||
		asInt(snapshot["total_limit"]) != 1 || asString(snapshot["source"]) != "expired" {
		t.Fatalf("expired snapshot = %+v", snapshot)
	}
}

func TestBotExpiryExtendAndDisable(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quota-expiry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_exp", Username: "expiry", DisplayName: "Expiry",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	insertQuotaTestBot(t, db, "u_exp", "b_exp", "zalo")

	expiresAt, err := db.ExtendBotExpiry("b_exp", BotLifetimeDays)
	if err != nil {
		t.Fatal(err)
	}
	parsed, ok := ParseTime(expiresAt)
	if !ok || time.Until(parsed) < 29*24*time.Hour {
		t.Fatalf("extended expiry = %q", expiresAt)
	}
	bots, err := db.ListBotExpiries("u_exp")
	if err != nil || len(bots) != 1 {
		t.Fatalf("bot expiries = %+v/%v", bots, err)
	}
	if asInt(bots[0]["days_left"]) < 29 || bots[0]["expired"] != false {
		t.Fatalf("bot expiry row = %+v", bots[0])
	}
	snapshot, err := db.BotQuotaSnapshot("u_exp")
	if err != nil {
		t.Fatal(err)
	}
	if list, ok := snapshot["bots"].([]map[string]any); !ok || len(list) != 1 {
		t.Fatalf("snapshot bots = %+v", snapshot["bots"])
	}

	if _, err := db.Exec("UPDATE bots SET enabled = 1, activity_status = 'running', expires_at = ? WHERE id = ?",
		time.Now().UTC().Add(-time.Minute).Format(jsonx.TimeFormat), "b_exp"); err != nil {
		t.Fatal(err)
	}
	expired, err := db.ExpiredBots(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, bot := range expired {
		if asString(bot["id"]) == "b_exp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expired bots = %+v, want b_exp", expired)
	}
	if err := db.DisableBot("b_exp", "hết hạn"); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetBotRaw("b_exp")
	if err != nil || raw == nil {
		t.Fatalf("reload bot: %+v/%v", raw, err)
	}
	if asBool(raw["enabled"]) || asString(raw["activity_status"]) != "disabled" {
		t.Fatalf("disabled bot = %+v", raw)
	}
}

func TestLoginFailureCounterResets(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quota-login.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_login", Username: "loginfail", DisplayName: "Login",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	insertQuotaTestBot(t, db, "u_login", "b_login", "zalo")
	for want := 1; want <= BotLoginFailureLimit; want++ {
		count, err := db.IncrementBotLoginFailure("b_login")
		if err != nil || count != want {
			t.Fatalf("failure count = %d/%v, want %d", count, err, want)
		}
	}
	if err := db.ResetBotLoginFailures("b_login"); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetBotRaw("b_login")
	if err != nil || raw == nil {
		t.Fatalf("reload bot: %+v/%v", raw, err)
	}
	if asInt(raw["login_failures"]) != 0 {
		t.Fatalf("login_failures = %v, want 0", raw["login_failures"])
	}
}

func TestBotLimitFallsBackToPlanTotal(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "quota-plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_plan2", Username: "plan2", DisplayName: "Plan",
		PasswordHash: "x", Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	insertQuotaTestBot(t, db, "u_plan2", "b_plan2_zalo_01", "zalo")
	decision, err := db.CanCreateBot("u_plan2", "messenger")
	if err != nil || decision.Allowed {
		t.Fatalf("free plan should be full at one bot: %+v, %v", decision, err)
	}
	snapshot, err := db.BotQuotaSnapshot("u_plan2")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["configured"] == true || asInt(snapshot["total_limit"]) != 1 || asInt(snapshot["total_used"]) != 1 {
		t.Fatalf("fallback snapshot = %+v", snapshot)
	}
}
