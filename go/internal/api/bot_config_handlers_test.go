package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeConfigResponse(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode response: %v (%s)", err, body)
	}
	return payload
}

func TestBotConfigHandlersListActivateRename(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	rec, c := testCtx(t, app, http.MethodGet, "/api/bots/b1/configs", nil)
	if apiErr := app.listBotConfigs(c); apiErr != nil {
		t.Fatalf("list configs: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	items, _ := payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("config count = %d, want 3 (%s)", len(items), rec.Body.String())
	}
	if payload["active_config_id"] != "b1-cfg-1" {
		t.Fatalf("active config = %v", payload["active_config_id"])
	}

	rec, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-2/activate", []byte(`{}`))
	c.R.SetPathValue("config_id", "b1-cfg-2")
	if apiErr := app.activateBotConfig(c); apiErr != nil {
		t.Fatalf("activate config: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if payload["active_config_id"] != "b1-cfg-2" {
		t.Fatalf("activate response = %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/configs/b1-cfg-2", []byte(`{"name":"Bán hàng"}`))
	c.R.SetPathValue("config_id", "b1-cfg-2")
	if apiErr := app.renameBotConfig(c); apiErr != nil {
		t.Fatalf("rename config: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if payload["name"] != "Bán hàng" {
		t.Fatalf("rename response = %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/bots/b1/configs/b1-cfg-2", []byte(`{"name":"   "}`))
	c.R.SetPathValue("config_id", "b1-cfg-2")
	if apiErr := app.renameBotConfig(c); apiErr == nil || apiErr.Spec.Code != "BOT_CONFIG_NAME_INVALID" {
		t.Fatalf("empty name error = %#v", apiErr)
	}
}

func insertCopyTestBot(t *testing.T, app *App, botID, ownerID string) {
	t.Helper()
	now := "2026-10-24T00:00:00+00:00"
	var owner any
	if ownerID != "" {
		owner = ownerID
	}
	if _, err := app.DB.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
		"instance_id, auth_dir, owner_id, created_at, updated_at) VALUES (?, ?, 'whatsapp', 'gowa', 0, 'disabled', "+
		"'logged_out', ?, 'auth', ?, ?, ?)", botID, botID, botID+"-instance", owner, now, now); err != nil {
		t.Fatalf("insert %s: %v", botID, err)
	}
	if err := app.DB.EnsureBotConfigs(botID); err != nil {
		t.Fatalf("ensure configs %s: %v", botID, err)
	}
}

func TestCopyBotConfigHandlers(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := "2026-10-24T00:00:00+00:00"
	for _, user := range [][2]string{{"u1", "owner1"}, {"u2", "owner2"}} {
		if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'x', 'user', ?, ?)", user[0], user[1], user[0], now, now); err != nil {
			t.Fatalf("insert user %s: %v", user[0], err)
		}
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u1' WHERE id = 'b1'"); err != nil {
		t.Fatalf("set owner: %v", err)
	}
	insertCopyTestBot(t, app, "b2", "u1")
	insertCopyTestBot(t, app, "b3", "u2")

	_, c := testCtx(t, app, http.MethodGet,
		"/api/bots/b1/configs/b1-cfg-1/copy-preview?target_bot_id=b2&target_slot=2", nil)
	c.R.SetPathValue("config_id", "b1-cfg-1")
	rec := c.W.(*httptest.ResponseRecorder)
	if apiErr := app.previewBotConfigCopy(c); apiErr != nil {
		t.Fatalf("preview: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	target, _ := payload["target"].(map[string]any)
	if target == nil || target["has_data"] != false {
		t.Fatalf("empty target preview = %s", rec.Body.String())
	}

	if err := app.Secrets.SetPluginSecret("b1", "web_search", "api_key", "dpapi-secret-value"); err != nil {
		t.Fatalf("seed plugin secret: %v", err)
	}
	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b2","target_slot":2,"copy_name":true,"overwrite":true}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	rec = c.W.(*httptest.ResponseRecorder)
	if apiErr := app.copyBotConfig(c); apiErr != nil {
		t.Fatalf("copy: %v", apiErr)
	}
	if strings.Contains(rec.Body.String(), "old-secret") || strings.Contains(rec.Body.String(), "dpapi-secret-value") {
		t.Fatalf("copy response leaked a plugin secret: %s", rec.Body.String())
	}
	if got := app.Secrets.GetPluginSecret("b2", "web_search", "api_key"); got != "dpapi-secret-value" {
		t.Fatalf("plugin secret was not copied, got %q", got)
	}
	copied, err := db.GetBotConfig("b2", "b2-cfg-2")
	if err != nil || copied == nil {
		t.Fatalf("target config missing: %v", err)
	}
	if !strings.Contains(asString(copied["plugins_json"]), "web_search") {
		t.Fatalf("plugins were not copied: %s", asString(copied["plugins_json"]))
	}

	// A second copy into the now-populated slot requires overwrite.
	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b2","target_slot":2,"overwrite":false}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	if apiErr := app.copyBotConfig(c); apiErr == nil || apiErr.Spec.Code != "CONFIG_COPY_OVERWRITE_REQUIRED" {
		t.Fatalf("overwrite required error = %#v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b1","target_slot":1,"overwrite":true}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	if apiErr := app.copyBotConfig(c); apiErr == nil || apiErr.Spec.Code != "CONFIG_COPY_SAME_TARGET" {
		t.Fatalf("same target error = %#v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b3","target_slot":2,"overwrite":true}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	if apiErr := app.copyBotConfig(c); apiErr == nil || apiErr.Spec.Code != "CONFIG_COPY_OWNER_MISMATCH" {
		t.Fatalf("owner mismatch error = %#v", apiErr)
	}

	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b2","target_slot":9,"overwrite":true}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	if apiErr := app.copyBotConfig(c); apiErr == nil || apiErr.Spec.Code != "VALIDATION_CONFIG_SLOT" {
		t.Fatalf("invalid slot error = %#v", apiErr)
	}

	// copy-all: b2 slot 2 already has data, so overwrite is required first.
	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/copy-all",
		[]byte(`{"target_bot_id":"b2","overwrite":false}`))
	if apiErr := app.copyAllBotConfigs(c); apiErr == nil || apiErr.Spec.Code != "CONFIG_COPY_OVERWRITE_REQUIRED" {
		t.Fatalf("copy-all overwrite error = %#v", apiErr)
	}
	rec, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/copy-all",
		[]byte(`{"target_bot_id":"b2","copy_names":true,"overwrite":true}`))
	if apiErr := app.copyAllBotConfigs(c); apiErr != nil {
		t.Fatalf("copy-all: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	items, _ := payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("copy-all response = %s", rec.Body.String())
	}
}

func TestCopyBotConfigHandlersRequireAccessAndReturnLabelStatsShape(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	insertCopyTestBot(t, app, "b2", "")
	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy",
		[]byte(`{"target_bot_id":"b2","target_slot":2,"overwrite":true}`))
	c.R.SetPathValue("config_id", "b1-cfg-1")
	c.User["role"] = "user"
	c.User["id"] = "u9"
	// The API hides bots a user cannot access, so denial is BOT_NOT_FOUND
	// rather than FORBIDDEN, matching every other bot endpoint.
	if apiErr := app.copyBotConfig(c); apiErr == nil ||
		(apiErr.Spec.Code != "FORBIDDEN" && apiErr.Spec.Code != "BOT_NOT_FOUND") {
		t.Fatalf("unauthorized copy error = %#v", apiErr)
	}

	rec, c := testCtx(t, app, http.MethodGet, "/api/analytics/customers", nil)
	c.User["role"] = "admin"
	c.User["id"] = "u1"
	if apiErr := app.customerAnalytics(c); apiErr != nil {
		t.Fatalf("analytics: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	if _, ok := payload["label_stats"]; !ok {
		t.Fatalf("analytics response missing label_stats: %s", rec.Body.String())
	}
	if stats, ok := payload["label_stats"].([]any); !ok || len(stats) != 0 {
		t.Fatalf("label_stats shape = %#v", payload["label_stats"])
	}
}

func TestRegisterRoutesIncludesConfigCopy(t *testing.T) {
	mux := http.NewServeMux()
	app := &App{mux: mux}
	app.registerRoutes()
	cases := []struct{ method, path string }{
		{http.MethodGet, "/api/bots/b1/configs/b1-cfg-1/copy-preview"},
		{http.MethodPost, "/api/bots/b1/configs/b1-cfg-1/copy"},
		{http.MethodPost, "/api/bots/b1/configs/copy-all"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if _, pattern := mux.Handler(req); pattern == "" {
			t.Fatalf("%s %s is not routed", tc.method, tc.path)
		}
	}
}
