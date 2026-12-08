package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// TestGetBotQRTTLRoundTrip checks that GET /api/bots/{id} reports the
// qr_ttl_seconds patchBot persisted into bot.json (the value used to be
// hard-coded to 120, so a saved TTL never came back).
func TestGetBotQRTTLRoundTrip(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 0, 'stopped', 'logged_out', 'wa-01', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	settings := &config.Settings{
		BotsDir:              filepath.Join(root, "bots"),
		PublicWebhookBaseURL: "http://127.0.0.1:3000",
	}
	app := &App{Settings: settings, DB: db}

	if got := callGetBot(t, app, "b1")["qr_ttl_seconds"]; got != float64(120) {
		t.Fatalf("qr_ttl_seconds without bot.json = %v, want the 120 fallback", got)
	}

	// patchBot writes {"qr_ttl_seconds": N} at the top level of bot.json.
	instanceDir := filepath.Join(settings.BotsDir, "wa-01")
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		t.Fatalf("mkdir instance dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "bot.json"),
		[]byte("{\n  \"qr_ttl_seconds\": 300\n}\n"), 0o644); err != nil {
		t.Fatalf("write bot.json: %v", err)
	}
	if got := callGetBot(t, app, "b1")["qr_ttl_seconds"]; got != float64(300) {
		t.Fatalf("qr_ttl_seconds with bot.json = %v, want 300", got)
	}
}

func callGetBot(t *testing.T, app *App, botID string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/bots/"+botID, nil)
	req.SetPathValue("bot_id", botID)
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req}
	c.User = store.Row{"id": "u1", "role": "admin"}
	if apiErr := app.getBot(c); apiErr != nil {
		t.Fatalf("getBot: %v", apiErr)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode getBot response: %v (%s)", err, rec.Body.String())
	}
	return payload
}

func TestSetBotLoginModeResetsStaleState(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b_mode', 'Zalo Mode', 'zalo', 'zca-js', 0, 'stopped', 'connected', 'zalo-mode', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE bots SET login_mode = 'token', startup_progress = 100, " +
		"startup_stage = 'connected', login_failures = 3, identity_conflict_json = '{}' WHERE id = 'b_mode'"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ClaimPlatformIdentity("b_mode", "zalo", "zalo-user-1", "Tài khoản cũ", "", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := app.Secrets.SetInstanceSecret("zalo-mode", secrets.ZaloBotTokenField, "123456:old-token"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPut, "/api/bots/b_mode/login-mode", bytes.NewReader([]byte(`{"mode":"qr"}`)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("bot_id", "b_mode")
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.setBotLoginMode(c); apiErr != nil {
		t.Fatalf("setBotLoginMode: %v", apiErr)
	}

	raw, err := db.GetBotRaw("b_mode")
	if err != nil {
		t.Fatal(err)
	}
	if got := asString(raw["login_mode"]); got != "qr" {
		t.Fatalf("login_mode = %q, want qr", got)
	}
	if got := asString(raw["login_status"]); got != "logged_out" {
		t.Fatalf("login_status = %q, want logged_out", got)
	}
	if got := asInt(raw["startup_progress"]); got != 0 {
		t.Fatalf("startup_progress = %d, want 0", got)
	}
	if got := asInt(raw["login_failures"]); got != 0 {
		t.Fatalf("login_failures = %d, want 0", got)
	}
	if got := asString(raw["identity_conflict_json"]); got != "" {
		t.Fatalf("identity_conflict_json = %q, want empty", got)
	}
	if active, err := db.ActivePlatformIdentity("b_mode"); err != nil || active != nil {
		t.Fatalf("active identity = %#v/%v, want released", active, err)
	}
	if app.Secrets.InstanceSecretConfigured("zalo-mode", secrets.ZaloBotTokenField) {
		t.Fatal("old token secret was not cleared")
	}
}

func newPluginTestApp(t *testing.T) (*App, *store.DB, string) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	_, err = db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'stopped', 'logged_out', 'wa-01', 'auth', ?, ?, ?)",
		`{"web_search":{"enabled":true,"config":{"provider":"tavily","api_key":"old-secret"}}}`, now, now)
	if err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	settings := &config.Settings{BotsDir: filepath.Join(root, "bots")}
	app := &App{
		Settings: settings,
		DB:       db,
		Features: features.New("../../.."),
		Hub:      realtime.NewHub(func(string) string { return "u1" }),
		Secrets:  secrets.New(root),
	}
	return app, db, root
}

func testCtx(t *testing.T, app *App, method, target string, body []byte) (*httptest.ResponseRecorder, *Ctx) {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("bot_id", "b1")
	req.SetPathValue("code", "web_search")
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	return rec, c
}

func TestPatchBotFeatureFlagsValidatesAndPersists(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	_, c := testCtx(t, app, http.MethodPatch, "/api/bots/b1",
		[]byte(`{"feature_flags":{"guard_async":false}}`))
	if apiErr := app.patchBot(c); apiErr != nil {
		t.Fatalf("patch feature flags: %v", apiErr)
	}
	raw, err := db.GetBotRaw("b1")
	if err != nil {
		t.Fatal(err)
	}
	if got := asString(raw["feature_flags_json"]); got != `{"guard_async":false}` {
		t.Fatalf("feature_flags_json = %q", got)
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1",
		[]byte(`{"feature_flags":{"unknown_flag":true}}`))
	apiErr := app.patchBot(c)
	if apiErr == nil || apiErr.Spec.Code != "VALIDATION_FEATURE_CONFIG" {
		t.Fatalf("unknown flag error = %#v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1",
		[]byte(`{"feature_flags":{"guard_async":false}}`))
	c.User = store.Row{"id": "u2", "role": "user"}
	if apiErr := app.patchBot(c); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN" {
		t.Fatalf("non-admin flag error = %#v", apiErr)
	}
}

func TestPluginSecretConflictDoesNotRotateSecret(t *testing.T) {
	app, db, root := newPluginTestApp(t)
	_, c := testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"config":{"api_key":"first-secret"},"revision":0}`))
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("first patch: %v", apiErr)
	}
	if got := secrets.New(root).GetPluginSecret("b1", "web_search", "api_key"); got != "first-secret" {
		t.Fatalf("first secret = %q", got)
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"config":{"api_key":"second-secret"},"revision":0}`))
	apiErr := app.patchBotPlugin(c)
	if apiErr == nil || apiErr.Spec.Code != "CONFIG_CONFLICT" {
		t.Fatalf("stale patch error = %#v", apiErr)
	}
	if got := secrets.New(root).GetPluginSecret("b1", "web_search", "api_key"); got != "first-secret" {
		t.Fatalf("conflict rotated secret to %q", got)
	}

	events, err := db.ListEvents(store.EventFilter{Type: "bot.plugin_secret_updated", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("secret audit events = %d", len(events))
	}
	if description := asString(events[0]["description"]); strings.Contains(description, "first-secret") ||
		strings.Contains(description, "second-secret") {
		t.Fatalf("audit leaked secret: %s", description)
	}
}

func TestPluginRetryAliasIsNormalizedAndConflictRejected(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	_, c := testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/retry_failed",
		[]byte(`{"config":{"max_attempts":4,"delay_seconds":3}}`))
	c.R.SetPathValue("code", "retry_failed")
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("patch alias: %v", apiErr)
	}
	var raw string
	if err := db.QueryRow("SELECT plugins_json FROM bots WHERE id = 'b1'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plugins map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &plugins); err != nil {
		t.Fatal(err)
	}
	entry := plugins["retry_failed"]
	config := entry["config"].(map[string]any)
	if got := config["max_retries"]; got != float64(4) {
		t.Fatalf("max_retries = %#v", got)
	}
	if _, exists := config["max_attempts"]; exists {
		t.Fatal("old alias was persisted")
	}
	if got := entry["config_version"]; got != float64(2) {
		t.Fatalf("config_version = %#v", got)
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/retry_failed",
		[]byte(`{"config":{"max_attempts":4,"max_retries":2}}`))
	c.R.SetPathValue("code", "retry_failed")
	apiErr := app.patchBotPlugin(c)
	if apiErr == nil || apiErr.Spec.Code != "VALIDATION_FEATURE_CONFIG" {
		t.Fatalf("alias conflict error = %#v", apiErr)
	}
}

func TestPluginSecretIsRedactedAndWriteOnly(t *testing.T) {
	app, db, root := newPluginTestApp(t)

	// GET /plugins is the UI source of truth; it must not return the stored key.
	rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b1/plugins", nil)
	if apiErr := app.listBotPlugins(c); apiErr != nil {
		t.Fatalf("listBotPlugins: %v", apiErr)
	}
	if strings.Contains(rec.Body.String(), "old-secret") {
		t.Fatalf("GET leaked old secret: %s", rec.Body.String())
	}
	var listPayload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listPayload); err != nil {
		t.Fatal(err)
	}
	var web map[string]any
	for _, raw := range listPayload["items"].([]any) {
		item := raw.(map[string]any)
		if item["code"] == "web_search" {
			web = item
		}
	}
	if web == nil {
		t.Fatal("web_search item missing")
	}
	config := web["config"].(map[string]any)
	if _, present := config["api_key"]; present {
		t.Fatalf("GET config contains api_key: %#v", config)
	}
	if configured := web["secret_configured"].(map[string]any); configured["api_key"] != true {
		t.Fatalf("secret_configured = %#v", configured)
	}
	schema := web["config_schema"].(map[string]any)
	if apiKey := schema["api_key"].(map[string]any); apiKey["secret"] != true || apiKey["default"] != "" {
		t.Fatalf("config_schema api_key = %#v", apiKey)
	}

	// A new value is accepted but never echoed; bot.json is redacted too.
	rec, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"config":{"api_key":"new-secret"}}`))
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("patchBotPlugin(new): %v", apiErr)
	}
	if strings.Contains(rec.Body.String(), "new-secret") || strings.Contains(rec.Body.String(), "old-secret") {
		t.Fatalf("PATCH leaked secret: %s", rec.Body.String())
	}
	raw, err := os.ReadFile(filepath.Join(root, "bots", "wa-01", "bot.json"))
	if err != nil {
		t.Fatalf("read bot.json: %v", err)
	}
	if strings.Contains(string(raw), "new-secret") || strings.Contains(string(raw), "old-secret") {
		t.Fatalf("bot.json leaked secret: %s", raw)
	}
	stored, err := db.GetBotPlugins("b1")
	if err != nil {
		t.Fatal(err)
	}
	storedConfig := stored["web_search"].(map[string]any)["config"].(map[string]any)
	if _, present := storedConfig["api_key"]; present {
		t.Fatalf("plaintext secret still in plugins_json: %#v", storedConfig)
	}
	if got := secrets.New(root).GetPluginSecret("b1", "web_search", "api_key"); got != "new-secret" {
		t.Fatalf("stored secret = %v", got)
	}

	// Empty PATCH means "keep existing", not "erase".
	rec, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"config":{"api_key":""}}`))
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("patchBotPlugin(empty): %v", apiErr)
	}
	if got := secrets.New(root).GetPluginSecret("b1", "web_search", "api_key"); got != "new-secret" {
		t.Fatalf("empty PATCH erased secret: %v", got)
	}
}

func TestPluginPatchCASConflict(t *testing.T) {
	app, _, _ := newPluginTestApp(t)

	rec, c := testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"enabled":false,"revision":0}`))
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("first CAS: %v", apiErr)
	}
	if !strings.Contains(rec.Body.String(), `"revision":1`) {
		t.Fatalf("first CAS response = %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"enabled":true,"revision":0}`))
	apiErr := app.patchBotPlugin(c)
	if apiErr == nil || apiErr.Spec.Code != "CONFIG_CONFLICT" {
		t.Fatalf("stale CAS = %v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/plugins/web_search",
		[]byte(`{"enabled":true,"revision":1}`))
	if apiErr := app.patchBotPlugin(c); apiErr != nil {
		t.Fatalf("current CAS: %v", apiErr)
	}
}

func TestPublicBotDoesNotReturnPluginsJSON(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	bot, err := db.GetBot("b1")
	if err != nil {
		t.Fatal(err)
	}
	public := app.publicBot(bot, true)
	if _, present := public["plugins_json"]; present {
		t.Fatalf("publicBot leaked plugins_json: %#v", public)
	}
}

func TestListBlockedFeaturesIncludesWarnedCustomers(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	if _, err := db.Exec("UPDATE bots SET plugins_json = ? WHERE id = 'b1'",
		`{"profanity_filter":{"enabled":true,"config":{"threshold":3,"window_minutes":1440}}}`); err != nil {
		t.Fatalf("set plugins_json: %v", err)
	}
	now := time.Now().UTC()
	stamp := func(offset time.Duration) string {
		return now.Add(offset).Format("2006-01-02T15:04:05+00:00")
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('conv1', 'b1', 'c1', 'Khach A', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	insert := func(contact string, counter int, windowStart string, blockedUntil any, note string) {
		t.Helper()
		if _, err := db.Exec("INSERT INTO bot_feature_state "+
			"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
			"VALUES ('b1', ?, 'profanity_filter', ?, ?, ?, ?, ?)",
			contact, counter, windowStart, stamp(0), blockedUntil, note); err != nil {
			t.Fatalf("insert feature state: %v", err)
		}
	}
	insert("c1", 2, stamp(-time.Hour), featureBlockForever, "chui 2 lan")
	insert("c2", 1, stamp(-time.Hour), nil, "chui: du")
	insert("c3", 1, stamp(-30*24*time.Hour), nil, "chui: du")

	rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b1/features/blocked?feature_code=profanity_filter", nil)
	if apiErr := app.listBlockedFeatures(c); apiErr != nil {
		t.Fatalf("listBlockedFeatures: %v", apiErr)
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if len(payload.Items) != 2 {
		t.Fatalf("items = %d, want 2 (blocked + active warning; expired warning hidden): %s",
			len(payload.Items), rec.Body.String())
	}
	byContact := map[string]map[string]any{}
	for _, item := range payload.Items {
		byContact[asString(item["contact_id"])] = item
	}
	blocked := byContact["c1"]
	if blocked == nil || asString(blocked["state"]) != "blocked" || !asBool(blocked["permanent"]) {
		t.Fatalf("blocked row = %#v", blocked)
	}
	if got := asString(blocked["contact_name"]); got != "Khach A" {
		t.Fatalf("blocked contact_name = %q, want Khach A", got)
	}
	warned := byContact["c2"]
	if warned == nil || asString(warned["state"]) != "warned" || asInt(warned["threshold"]) != 3 {
		t.Fatalf("warned row = %#v", warned)
	}
	if _, present := byContact["c3"]; present {
		t.Fatal("expired warning should not be listed")
	}
}

func TestUnblockFeatureContactsBulk(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	for _, contact := range []string{"c1", "c2", "c3"} {
		if _, err := db.Exec("INSERT INTO bot_feature_state "+
			"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
			"VALUES ('b1', ?, 'profanity_filter', 1, ?, ?, ?, 'test')",
			contact, now, now, featureBlockForever); err != nil {
			t.Fatalf("insert feature state: %v", err)
		}
	}

	rec, c := testCtx(t, app, http.MethodDelete, "/api/bots/b1/features/profanity_filter/blocks",
		[]byte(`{"contact_ids":["c1","c3"]}`))
	c.R.SetPathValue("feature_code", "profanity_filter")
	if apiErr := app.unblockFeatureContacts(c); apiErr != nil {
		t.Fatalf("unblockFeatureContacts: %v", apiErr)
	}
	var payload struct {
		Unblocked float64 `json:"unblocked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if payload.Unblocked != 2 {
		t.Fatalf("unblocked = %v, want 2", payload.Unblocked)
	}
	remaining, err := db.Query("SELECT contact_id FROM bot_feature_state WHERE bot_id = 'b1'")
	if err != nil {
		t.Fatalf("query remaining: %v", err)
	}
	if len(remaining) != 1 || asString(remaining[0]["contact_id"]) != "c2" {
		t.Fatalf("remaining = %#v", remaining)
	}
}

func TestStartBotRejectsConcurrentLifecycleCommand(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	app.lifecycle = newLifecycleGate()
	if !app.lifecycle.tryAcquire("b1") {
		t.Fatal("failed to hold the lifecycle gate")
	}
	defer app.lifecycle.release("b1")

	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/start", []byte(`{}`))
	apiErr := app.startBot(c)
	if apiErr == nil || apiErr.Spec.Code != "BOT_ACTION_PENDING" {
		t.Fatalf("duplicate start error = %#v, want BOT_ACTION_PENDING", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/login", []byte(`{}`))
	apiErr = app.loginBot(c)
	if apiErr == nil || apiErr.Spec.Code != "BOT_ACTION_PENDING" {
		t.Fatalf("duplicate login error = %#v, want BOT_ACTION_PENDING", apiErr)
	}
}
