package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/store"
)

func seedVerifiedProxy(t *testing.T, db *store.DB, userID string) string {
	t.Helper()
	proxyID := "px_" + userID
	err := db.SaveProxy(store.ProxyRecord{
		ID:      proxyID,
		OwnerID: userID,
		Label:   "Proxy test",
		Proxy: proxy.Proxy{
			Scheme: "http",
			Host:   "1.2.3.4",
			Port:   8080,
		},
		Status:      "verified",
		ExitIP:      "1.2.3.4",
		CountryCode: "VN",
		CountryName: "Vietnam",
		LatencyMS:   120,
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("seed proxy: %v", err)
	}
	return proxyID
}

func TestCreateBotSetsThirtyDayExpiry(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_expiry", "expiryuser")
	proxyID := seedVerifiedProxy(t, db, "u_expiry")
	_, c := testCtx(t, app, http.MethodPost, "/api/bots",
		[]byte(`{"platform":"zalo","name":"Expiry bot","terms_accepted":true,"business_account":true,"proxy_id":"`+proxyID+`"}`))
	c.User = store.Row{"id": "u_expiry", "username": "expiryuser", "role": "user"}
	if apiErr := app.createBot(c); apiErr != nil {
		t.Fatalf("createBot: %v", apiErr)
	}
	row, err := db.QueryOne("SELECT expires_at FROM bots WHERE owner_id = 'u_expiry'")
	if err != nil || row == nil {
		t.Fatalf("created bot: %v/%v", row, err)
	}
	parsed, ok := store.ParseTime(asString(row["expires_at"]))
	if !ok {
		t.Fatalf("expires_at = %q", asString(row["expires_at"]))
	}
	if left := time.Until(parsed); left < 29*24*time.Hour || left > 31*24*time.Hour {
		t.Fatalf("expiry left = %v, want about 30 days", left)
	}
}

func TestExtendBotPushesExpiry(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	soon := time.Now().UTC().Add(24 * time.Hour).Format(jsonx.TimeFormat)
	if _, err := db.Exec("UPDATE bots SET expires_at = ? WHERE id = 'b1'", soon); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/extend", []byte(`{}`))
	if apiErr := app.extendBot(c); apiErr != nil {
		t.Fatalf("extendBot: %v", apiErr)
	}
	raw, err := db.GetBotRaw("b1")
	if err != nil || raw == nil {
		t.Fatalf("reload bot: %v/%v", raw, err)
	}
	parsed, ok := store.ParseTime(asString(raw["expires_at"]))
	if !ok {
		t.Fatalf("expires_at = %q", asString(raw["expires_at"]))
	}
	if left := time.Until(parsed); left < 30*24*time.Hour || left > 32*24*time.Hour {
		t.Fatalf("expiry left = %v, want about 31 days", left)
	}
}

func TestCreateBotWritesCanonicalPaths(t *testing.T) {
	app, db, root := newPluginTestApp(t)
	app.Settings.Root = root
	app.Settings.BotsDir = filepath.Join(root, "data", "bots")
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u_creator', 'creator', 'Creator', 'x', 'admin', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	seedVerifiedProxy(t, db, "u_creator")
	_, c := testCtx(t, app, http.MethodPost, "/api/bots",
		[]byte(`{"platform":"zalo","name":"Path Bot","terms_accepted":true,"business_account":true,"proxy_id":"px_u_creator"}`))
	c.User = store.Row{"id": "u_creator", "username": "creator", "role": "admin"}
	if apiErr := app.createBot(c); apiErr != nil {
		t.Fatalf("createBot: %v", apiErr)
	}
	row, err := db.QueryOne("SELECT instance_id FROM bots WHERE owner_id = 'u_creator' AND name = 'Path Bot'")
	if err != nil || row == nil {
		t.Fatalf("created bot row: %v, %v", row, err)
	}
	instanceID := asString(row["instance_id"])
	instanceDir := filepath.Join(app.Settings.BotsDir, instanceID)
	raw, err := os.ReadFile(filepath.Join(instanceDir, "bot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if document["id"] != instanceID {
		t.Fatalf("bot.json id = %v, want %s", document["id"], instanceID)
	}
	paths, _ := document["paths"].(map[string]any)
	if paths == nil {
		t.Fatalf("paths = %#v", document["paths"])
	}
	if _, present := paths["media_dir"]; present {
		t.Fatal("new bot.json must not contain a per-bot media_dir")
	}
	for _, dir := range []string{
		filepath.Join(instanceDir, "auth"),
		filepath.Join(instanceDir, "logs"),
		filepath.Join(root, "data", "chat_media"),
	} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("missing directory %s: %v", dir, err)
		}
	}
}
