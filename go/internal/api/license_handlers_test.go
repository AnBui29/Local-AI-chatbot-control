package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/store"
)

func seedBillingUser(t *testing.T, db *store.DB, id, username string) {
	t.Helper()
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: id, Username: username, DisplayName: username,
		PasswordHash: auth.HashPassword("Test-Password-2026!"), Role: "user", Status: "active",
	}); err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
}

func TestDailyCheckinEndpointIsIdempotent(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_checkin_api", "checkinapi")

	rec, c := testCtx(t, app, http.MethodPost, "/api/billing/checkin", []byte(`{}`))
	c.User = store.Row{"id": "u_checkin_api", "role": "user"}
	if apiErr := app.claimDailyCheckin(c); apiErr != nil {
		t.Fatalf("first check-in: %v", apiErr)
	}
	var first map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	checkin, _ := first["checkin"].(map[string]any)
	if checkin["claimed"] != true || checkin["already"] != false {
		t.Fatalf("first check-in payload = %#v", first)
	}
	balance, err := db.TokenBalance("u_checkin_api")
	if err != nil || balance != 60 {
		t.Fatalf("balance after first check-in = %v, %v; want 60", balance, err)
	}

	rec, c = testCtx(t, app, http.MethodPost, "/api/billing/checkin", []byte(`{}`))
	c.User = store.Row{"id": "u_checkin_api", "role": "user"}
	if apiErr := app.claimDailyCheckin(c); apiErr != nil {
		t.Fatalf("repeat check-in: %v", apiErr)
	}
	var second map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	checkin, _ = second["checkin"].(map[string]any)
	if checkin["claimed"] != false || checkin["already"] != true {
		t.Fatalf("repeat check-in payload = %#v", second)
	}
	balance, err = db.TokenBalance("u_checkin_api")
	if err != nil || balance != 60 {
		t.Fatalf("balance after repeat = %v, %v; want 60", balance, err)
	}
}

func TestDailyCheckinEndpointRejectsPaidPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_checkin_paid_api", "checkinpaidapi")
	if err := db.SetPlan("u_checkin_paid_api", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/billing/checkin", []byte(`{}`))
	c.User = store.Row{"id": "u_checkin_paid_api", "role": "user"}
	apiErr := app.claimDailyCheckin(c)
	if apiErr == nil || apiErr.Spec.Code != "DAILY_CHECKIN_UNAVAILABLE" {
		t.Fatalf("paid check-in error = %#v", apiErr)
	}
}

func TestLicenseGrantAndAccessFlow(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u2", "operator2")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b2', 'Bot 2', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'zalo-02', 'auth', 'u2', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}

	_, c := testCtx(t, app, http.MethodPut, "/api/users/u2/plan", []byte(`{"plan":"starter","days":30}`))
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.setUserPlan(c); apiErr != nil {
		t.Fatalf("set plan: %v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/users/u2/tokens", []byte(`{"units":50,"days":365}`))
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	c.R.Header.Set("Idempotency-Key", "test-grant-1")
	if apiErr := app.grantUserTokens(c); apiErr != nil {
		t.Fatalf("grant tokens: %v", apiErr)
	}
	// Replaying the same idempotency key must not double-credit.
	_, c = testCtx(t, app, http.MethodPost, "/api/users/u2/tokens", []byte(`{"units":50,"days":365}`))
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	c.R.Header.Set("Idempotency-Key", "test-grant-1")
	if apiErr := app.grantUserTokens(c); apiErr != nil {
		t.Fatalf("replay grant tokens: %v", apiErr)
	}
	balance, err := db.TokenBalance("u2")
	if err != nil {
		t.Fatal(err)
	}
	// A paid plan disables the free bucket: only the 50 granted tokens remain.
	if balance != 50 {
		t.Fatalf("balance = %v, want 50", balance)
	}
	license, err := db.LicenseForUser("u2")
	if err != nil {
		t.Fatal(err)
	}
	tokens := license["tokens"].(map[string]any)
	freeRemaining, _ := tokens["free_remaining"].(float64)
	if freeRemaining != 0 || tokens["free_disabled"] != true {
		t.Fatalf("paid tokens = %#v, want free disabled and zero", tokens)
	}

	_, c = testCtx(t, app, http.MethodPut, "/api/users/u2/access", []byte(`{"bot_ids":["b1"],"days":5}`))
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putUserAccess(c); apiErr != nil {
		t.Fatalf("put access: %v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodGet, "/api/users/u2/access", nil)
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.listUserAccess(c); apiErr != nil {
		t.Fatalf("list access: %v", apiErr)
	}
	allowed, err := db.HasBotGrant("u2", "operator2", "b1")
	if err != nil || !allowed {
		t.Fatalf("HasBotGrant = %v, %v", allowed, err)
	}
	seedBillingUser(t, db, "u3", "operator3")
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b3', 'Other owner', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'zalo-03', 'auth', 'u3', ?, ?)",
		store.Now(), store.Now()); err != nil {
		t.Fatal(err)
	}
	rec, c := testCtx(t, app, http.MethodGet, "/api/users/u2/access", nil)
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u2", "username": "operator2", "role": "user"}
	if apiErr := app.listUserAccess(c); apiErr != nil {
		t.Fatalf("self list access: %v", apiErr)
	}
	if strings.Contains(rec.Body.String(), `"b3"`) {
		t.Fatalf("self access leaked another owner's bot: %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodGet, "/api/bots", nil)
	c.User = store.Row{"id": "u2", "username": "operator2", "role": "user"}
	if apiErr := app.listBots(c); apiErr != nil {
		t.Fatalf("list bots: %v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodGet, "/api/users/u2/license", nil)
	c.R.SetPathValue("user_id", "u2")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.getUserLicense(c); apiErr != nil {
		t.Fatalf("get license: %v", apiErr)
	}
}

func TestBotQuotaAccessFlow(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_quota_api", "quotaapi")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b_quota_1', 'Quota 1', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'quotaapi-zalo-01', 'auth', 'u_quota_api', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPut, "/api/users/u_quota_api/access",
		[]byte(`{"total":3,"days":30}`))
	c.R.SetPathValue("user_id", "u_quota_api")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putUserAccess(c); apiErr != nil {
		t.Fatalf("put quota access: %v", apiErr)
	}
	snapshot, err := db.BotQuotaSnapshot("u_quota_api")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["configured"] != true || asInt(snapshot["total_limit"]) != 4 || asInt(snapshot["total_used"]) != 1 ||
		asInt(snapshot["custom_limit"]) != 3 {
		t.Fatalf("quota snapshot = %+v", snapshot)
	}
	decision, err := db.CanCreateBot("u_quota_api", "zalo")
	if err != nil || !decision.Allowed || decision.Limit != 4 {
		t.Fatalf("total should have room on zalo: %+v, %v", decision, err)
	}
	decision, err = db.CanCreateBot("u_quota_api", "messenger")
	if err != nil || !decision.Allowed || decision.Limit != 4 {
		t.Fatalf("total should have the same room on messenger: %+v, %v", decision, err)
	}
	_, c = testCtx(t, app, http.MethodPut, "/api/users/u_quota_api/access",
		[]byte(`{"total":0,"days":30}`))
	c.R.SetPathValue("user_id", "u_quota_api")
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putUserAccess(c); apiErr != nil {
		t.Fatalf("put blocked quota access: %v", apiErr)
	}
	decision, err = db.CanCreateBot("u_quota_api", "whatsapp")
	if err != nil || decision.Allowed || decision.Limit != 0 || decision.Used != 1 {
		t.Fatalf("zero custom limit should block every platform: %+v, %v", decision, err)
	}

	_, c = testCtx(t, app, http.MethodGet, "/api/users/u_quota_api/access", nil)
	c.R.SetPathValue("user_id", "u_quota_api")
	c.Raw = store.Row{"id": "u_quota_api", "username": "quotaapi", "role": "user"}
	if apiErr := app.listUserAccess(c); apiErr != nil {
		t.Fatalf("self list quota access: %v", apiErr)
	}
}

func TestCreateBotRejectsQuotaExhaustedOwner(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_quota_blocked", "quotablocked")
	future := "2099-01-01T00:00:00+00:00"
	if err := db.SetBotLimit("u_quota_blocked", 0, future, "admin"); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/bots",
		[]byte(`{"platform":"zalo","name":"Blocked bot","terms_accepted":true,"business_account":true}`))
	c.User = store.Row{"id": "u_quota_blocked", "username": "quotablocked", "role": "user"}
	apiErr := app.createBot(c)
	if apiErr == nil || apiErr.Spec.Code != "BOT_QUOTA_REACHED" {
		t.Fatalf("createBot error = %+v, want BOT_QUOTA_REACHED", apiErr)
	}
}

func TestCreateBotRequiresConsent(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_consent", "consentuser")
	cases := []struct {
		name string
		body string
	}{
		{"terms", `{"platform":"zalo","name":"No consent"}`},
		{"business", `{"platform":"zalo","name":"No business","terms_accepted":true}`},
		{"messenger 24h", `{"platform":"messenger","name":"No 24h","terms_accepted":true,"business_account":true}`},
	}
	for _, tc := range cases {
		_, c := testCtx(t, app, http.MethodPost, "/api/bots", []byte(tc.body))
		c.User = store.Row{"id": "u_consent", "username": "consentuser", "role": "user"}
		apiErr := app.createBot(c)
		if apiErr == nil || apiErr.Spec.Code != "BOT_CONSENT_REQUIRED" {
			t.Fatalf("%s: createBot error = %+v, want BOT_CONSENT_REQUIRED", tc.name, apiErr)
		}
	}
}

func TestAISuiteGateIsPlanBased(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u4", "suiteowner")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, plugins_json, created_at, updated_at) "+
		"VALUES ('b4', 'Bot 4', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'zalo-04', 'auth', 'u4', '{}', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}

	_, c := testCtx(t, app, http.MethodPut, "/api/bots/b4/ai-suite", []byte(`{"enabled":true}`))
	c.R.SetPathValue("bot_id", "b4")
	c.User = store.Row{"id": "u4", "username": "suiteowner", "role": "user"}
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.setBotAISuite(c); apiErr == nil || apiErr.Spec.Code != "AI_SUITE_REQUIRED" {
		t.Fatalf("free suite error = %#v", apiErr)
	}

	// A paid plan unlocks suite plugins on its own; the per-bot switch is no
	// longer a prerequisite.
	if err := db.SetPlan("u4", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b4/plugins/web_search", []byte(`{"enabled":true,"revision":0}`))
	c.R.SetPathValue("bot_id", "b4")
	c.R.SetPathValue("code", "web_search")
	c.User = store.Row{"id": "u4", "username": "suiteowner", "role": "user"}
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("paid enable suite plugin: %v", apiErr)
	}

	// Turning the per-bot switch off must not relock a paid plan.
	_, c = testCtx(t, app, http.MethodPut, "/api/bots/b4/ai-suite", []byte(`{"enabled":false}`))
	c.R.SetPathValue("bot_id", "b4")
	c.User = store.Row{"id": "u4", "username": "suiteowner", "role": "user"}
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.setBotAISuite(c); apiErr != nil {
		t.Fatalf("disable suite: %v", apiErr)
	}
	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b4/plugins/web_search", []byte(`{"enabled":true,"revision":1}`))
	c.R.SetPathValue("bot_id", "b4")
	c.R.SetPathValue("code", "web_search")
	c.User = store.Row{"id": "u4", "username": "suiteowner", "role": "user"}
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("paid suite plugin after switch off: %v", apiErr)
	}

	// Downgrading to free locks suite plugins again.
	if err := db.SetPlan("u4", "free", "active", ""); err != nil {
		t.Fatal(err)
	}
	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b4/plugins/web_search", []byte(`{"enabled":true,"revision":2}`))
	c.R.SetPathValue("bot_id", "b4")
	c.R.SetPathValue("code", "web_search")
	c.User = store.Row{"id": "u4", "username": "suiteowner", "role": "user"}
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.patchBotPlugin(c); apiErr == nil || apiErr.Spec.Code != "AI_SUITE_REQUIRED" {
		t.Fatalf("free suite plugin error = %#v", apiErr)
	}
}

func TestAIConcurrencyLanesFollowPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_lanes", "lanesowner")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, plugins_json, created_at, updated_at) "+
		"VALUES ('b_lanes', 'Bot Lanes', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', "+
		"'zalo-lanes', 'auth', 'u_lanes', '{}', ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}
	patch := func(body string) *apierr.Error {
		t.Helper()
		_, c := testCtx(t, app, http.MethodPatch, "/api/bots/b_lanes/plugins/ai_concurrency", []byte(body))
		c.R.SetPathValue("bot_id", "b_lanes")
		c.R.SetPathValue("code", "ai_concurrency")
		c.User = store.Row{"id": "u_lanes", "username": "lanesowner", "role": "user"}
		return app.patchBotPlugin(c)
	}
	lanes := func() int {
		t.Helper()
		rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b_lanes/plugins", nil)
		c.R.SetPathValue("bot_id", "b_lanes")
		c.User = store.Row{"id": "u_lanes", "username": "lanesowner", "role": "user"}
		if apiErr := app.listBotPlugins(c); apiErr != nil {
			t.Fatalf("list plugins: %v", apiErr)
		}
		var payload struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		for _, item := range payload.Items {
			if asString(item["code"]) == "ai_concurrency" {
				schema, _ := item["config_schema"].(map[string]any)
				spec, _ := schema["max_concurrent"].(map[string]any)
				if asString(spec["style"]) != "segmented" {
					t.Fatalf("max_concurrent style = %#v, want segmented", spec["style"])
				}
				return asInt(item["plan_max_concurrent"])
			}
		}
		t.Fatal("ai_concurrency item missing")
		return 0
	}

	if err := db.SetPlan("u_lanes", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}
	if apiErr := patch(`{"config":{"max_concurrent":2},"revision":0}`); apiErr == nil || apiErr.Spec.Code != "AI_LANES_LIMIT" {
		t.Fatalf("starter 2 lanes error = %#v, want AI_LANES_LIMIT", apiErr)
	}
	if apiErr := patch(`{"config":{"max_concurrent":1},"revision":0}`); apiErr != nil {
		t.Fatalf("starter 1 lane: %v", apiErr)
	}
	if got := lanes(); got != 1 {
		t.Fatalf("starter plan cap = %d, want 1", got)
	}

	if err := db.SetPlan("u_lanes", "growth", "active", ""); err != nil {
		t.Fatal(err)
	}
	if got := lanes(); got != 4 {
		t.Fatalf("growth plan cap = %d, want 4", got)
	}
	if apiErr := patch(`{"config":{"max_concurrent":4},"revision":1}`); apiErr != nil {
		t.Fatalf("growth 4 lanes: %v", apiErr)
	}
}

func TestAdminAISuiteBypassesBotOwnerPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_free_owner", "freeowner")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, plugins_json, created_at, updated_at) "+
		"VALUES ('b_admin_suite', 'Admin Suite', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', "+
		"'zalo-admin-suite', 'auth', 'u_free_owner', '{}', ?, ?)", now, now); err != nil {
		t.Fatal(err)
	}

	_, c := testCtx(t, app, http.MethodPut, "/api/bots/b_admin_suite/ai-suite", []byte(`{"enabled":true}`))
	c.R.SetPathValue("bot_id", "b_admin_suite")
	c.User = store.Row{"id": "u_admin", "username": "admin", "role": "admin"}
	c.Raw = store.Row{"id": "u_admin", "username": "admin"}
	if apiErr := app.setBotAISuite(c); apiErr != nil {
		t.Fatalf("admin enable suite on free owner's bot: %v", apiErr)
	}
	raw, err := db.GetBotRaw("b_admin_suite")
	if err != nil || !asBool(raw["ai_suite_enabled"]) {
		t.Fatalf("ai_suite_enabled = %v, %v", raw["ai_suite_enabled"], err)
	}

	rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b_admin_suite/plugins", nil)
	c.R.SetPathValue("bot_id", "b_admin_suite")
	c.User = store.Row{"id": "u_admin", "username": "admin", "role": "admin"}
	if apiErr := app.listBotPlugins(c); apiErr != nil {
		t.Fatalf("admin list plugins: %v", apiErr)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	suite, _ := payload["ai_suite"].(map[string]any)
	if asString(suite["source"]) != "admin" || !asBool(suite["entitled"]) || asInt(suite["slots_total"]) != -1 {
		t.Fatalf("admin suite = %+v", suite)
	}
	items, _ := payload["items"].([]any)
	found := false
	for _, rawItem := range items {
		item, _ := rawItem.(map[string]any)
		if asString(item["code"]) == "web_search" {
			found = true
			if asBool(item["locked"]) {
				t.Fatalf("admin still sees suite plugin locked: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("web_search plugin was not returned")
	}
}

func TestDeleteUserTransfersOwnedBots(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u1", "adminqa")
	seedBillingUser(t, db, "u5", "deleteowner")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b5', 'Bot 5', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'zalo-05', 'auth', 'u5', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodDelete, "/api/users/u5?confirm=1", nil)
	c.R.SetPathValue("user_id", "u5")
	c.Raw = store.Row{"id": "u1", "username": "admin", "role": "admin"}
	if apiErr := app.deleteUser(c); apiErr != nil {
		t.Fatalf("delete user: %v", apiErr)
	}
	bot, err := db.GetBotRaw("b5")
	if err != nil || asString(bot["owner_id"]) != "u1" {
		t.Fatalf("bot owner = %v, %v", bot["owner_id"], err)
	}
	user, err := db.GetUserRaw("u5")
	if err != nil || asString(user["deleted_at"]) == "" {
		t.Fatalf("user deleted_at = %v, %v", user["deleted_at"], err)
	}
}

func TestAPIKeyCreateAuthenticateAndRevoke(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u3", "apiowner")
	if err := db.SetPlan("u3", "starter", "active", ""); err != nil {
		t.Fatal(err)
	}

	rec, c := testCtx(t, app, http.MethodPost, "/api/api-keys", []byte(`{"name":"website"}`))
	c.Raw = store.Row{"id": "u3", "username": "apiowner", "role": "user"}
	if apiErr := app.createAPIKey(c); apiErr != nil {
		t.Fatalf("create key: %v", apiErr)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode key response: %v", err)
	}
	rawKey := asString(body["key"])
	if rawKey == "" {
		t.Fatal("created key is empty")
	}

	_, c = testCtx(t, app, http.MethodGet, "/api/v1/me", nil)
	c.R.Header.Set("Authorization", "Bearer "+rawKey)
	if apiErr := app.apiV1Me(c); apiErr != nil {
		t.Fatalf("api v1 me: %v", apiErr)
	}

	keyID := asString(body["id"])
	_, c = testCtx(t, app, http.MethodDelete, "/api/api-keys/"+keyID, nil)
	c.Raw = store.Row{"id": "u3", "username": "apiowner", "role": "user"}
	c.R.SetPathValue("key_id", keyID)
	if apiErr := app.revokeAPIKey(c); apiErr != nil {
		t.Fatalf("revoke key: %v", apiErr)
	}
	_, c = testCtx(t, app, http.MethodGet, "/api/v1/me", nil)
	c.R.Header.Set("Authorization", "Bearer "+rawKey)
	if apiErr := app.apiV1Me(c); apiErr == nil || apiErr.Spec.Code != "API_KEY_INVALID" {
		t.Fatalf("revoked key error = %#v", apiErr)
	}
}

func TestGrantTokensSetsCatalogTier(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u_buyer', 'buyer', 'Buyer', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert buyer: %v", err)
	}
	rec, c := testCtx(t, app, http.MethodPost, "/api/users/u_buyer/tokens",
		[]byte(`{"units":6000,"days":365,"catalog_tier":"pro","reason":"admin"}`))
	c.R.SetPathValue("user_id", "u_buyer")
	if apiErr := app.grantUserTokens(c); apiErr != nil {
		t.Fatalf("grant: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	license, _ := payload["license"].(map[string]any)
	if license == nil || license["catalog_tier"] != "pro" {
		t.Fatalf("grant response license = %s", rec.Body.String())
	}
	_, _, limits, err := db.PlanForUser("u_buyer")
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if limits.MaxProducts != 60 {
		t.Fatalf("granted limits = %#v", limits)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/users/u_buyer/tokens",
		[]byte(`{"units":100,"catalog_tier":"nope"}`))
	c.R.SetPathValue("user_id", "u_buyer")
	if apiErr := app.grantUserTokens(c); apiErr == nil || apiErr.Spec.Code != "LICENSE_INVALID" {
		t.Fatalf("invalid tier error = %#v", apiErr)
	}
}

func TestSetUserCatalogTierHandler(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u_pack', 'pack', 'Pack', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	rec, c := testCtx(t, app, http.MethodPut, "/api/users/u_pack/catalog-tier", []byte(`{"tier":"business"}`))
	c.R.SetPathValue("user_id", "u_pack")
	if apiErr := app.setUserCatalogTier(c); apiErr != nil {
		t.Fatalf("set tier: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	license, _ := payload["license"].(map[string]any)
	if license == nil || license["catalog_tier"] != "business" {
		t.Fatalf("response license = %s", rec.Body.String())
	}
	_, _, limits, err := db.PlanForUser("u_pack")
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if limits.MaxProducts != 150 {
		t.Fatalf("limits = %#v", limits)
	}
	_, c = testCtx(t, app, http.MethodPut, "/api/users/u_pack/catalog-tier", []byte(`{"tier":"nope"}`))
	c.R.SetPathValue("user_id", "u_pack")
	if apiErr := app.setUserCatalogTier(c); apiErr == nil || apiErr.Spec.Code != "LICENSE_INVALID" {
		t.Fatalf("invalid tier error = %#v", apiErr)
	}
}

func TestPurchasePlanEndpoint(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_buy_api", "buyapi")
	if _, err := db.GrantTokens("u_buy_api", 9000, "test", "", "", "admin", "grant:buy-api"); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"plan":"starter","request_id":"req-buy-api-1"}`)
	rec, c := testCtx(t, app, http.MethodPost, "/api/billing/plans/purchase", body)
	c.User = store.Row{"id": "u_buy_api", "role": "user"}
	if apiErr := app.purchasePlan(c); apiErr != nil {
		t.Fatalf("purchase plan: %v", apiErr)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	license, _ := payload["license"].(map[string]any)
	if license == nil || license["plan"] != "starter" || license["plan_status"] != "active" {
		t.Fatalf("license = %#v", license)
	}
	tokens, _ := license["tokens"].(map[string]any)
	if asFloatValue(tokens["paid_balance"]) != 6000 {
		t.Fatalf("paid balance = %#v", tokens["paid_balance"])
	}
	purchase, _ := payload["purchase"].(map[string]any)
	if asFloatValue(purchase["tokens_spent"]) != 3000 {
		t.Fatalf("purchase = %#v", purchase)
	}

	rec, c = testCtx(t, app, http.MethodPost, "/api/billing/plans/purchase", body)
	c.User = store.Row{"id": "u_buy_api", "role": "user"}
	if apiErr := app.purchasePlan(c); apiErr != nil {
		t.Fatalf("replay: %v", apiErr)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	purchase, _ = payload["purchase"].(map[string]any)
	if purchase["already"] != true {
		t.Fatalf("replay purchase = %#v", purchase)
	}
	tokens, _ = payload["license"].(map[string]any)["tokens"].(map[string]any)
	if asFloatValue(tokens["paid_balance"]) != 6000 {
		t.Fatalf("replay charged again: %#v", tokens)
	}
}

func TestPurchasePlanEndpointRejectsInsufficientTokens(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_buy_broke", "buybroke")
	_, c := testCtx(t, app, http.MethodPost, "/api/billing/plans/purchase",
		[]byte(`{"plan":"starter","request_id":"req-buy-broke-1"}`))
	c.User = store.Row{"id": "u_buy_broke", "role": "user"}
	apiErr := app.purchasePlan(c)
	if apiErr == nil || apiErr.Spec.Code != "INSUFFICIENT_TOKENS" {
		t.Fatalf("insufficient error = %#v", apiErr)
	}
}

func TestPurchaseBotSlotsEndpoint(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_slots_api", "slotsapi")
	if _, err := db.GrantTokens("u_slots_api", 9000, "test", "", "", "admin", "grant:slots-api"); err != nil {
		t.Fatal(err)
	}
	rec, c := testCtx(t, app, http.MethodPost, "/api/billing/bot-slots/purchase",
		[]byte(`{"quantity":2,"request_id":"req-slots-api-1"}`))
	c.User = store.Row{"id": "u_slots_api", "role": "user"}
	if apiErr := app.purchaseBotSlots(c); apiErr != nil {
		t.Fatalf("purchase slots: %v", apiErr)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	license, _ := payload["license"].(map[string]any)
	bots, _ := license["bots"].(map[string]any)
	if bots == nil || asFloatValue(bots["total_limit"]) != 3 || asFloatValue(bots["extra_slots"]) != 2 {
		t.Fatalf("bots = %#v", bots)
	}
	tokens, _ := license["tokens"].(map[string]any)
	if asFloatValue(tokens["paid_balance"]) != 3000 {
		t.Fatalf("tokens = %#v", tokens)
	}
}

func TestPurchaseEndpointsRequireRequestID(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_req_api", "reqapi")
	_, c := testCtx(t, app, http.MethodPost, "/api/billing/plans/purchase",
		[]byte(`{"plan":"starter"}`))
	c.User = store.Row{"id": "u_req_api", "role": "user"}
	apiErr := app.purchasePlan(c)
	if apiErr == nil || apiErr.Spec.Code != "VALIDATION_BODY_INVALID" {
		t.Fatalf("missing request id error = %#v", apiErr)
	}
}

func asFloatValue(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	}
	return 0
}
