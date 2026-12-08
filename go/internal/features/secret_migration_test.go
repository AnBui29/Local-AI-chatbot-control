package features

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

func TestMigratePluginSecretsMovesPlaintextToDPAPI(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, plugins_json, created_at, updated_at) "+
		"VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 1, 'running', 'connected', 'wa-01', 'auth', ?, ?, ?)",
		`{"web_search":{"enabled":true,"config":{"provider":"tavily","api_key":"plain-secret"}}}`,
		now, now); err != nil {
		t.Fatal(err)
	}
	botsDir := filepath.Join(root, "bots")
	instanceDir := filepath.Join(botsDir, "wa-01")
	if err := os.MkdirAll(instanceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instanceDir, "bot.json"),
		[]byte(`{"id":"wa-01","plugins":{"web_search":{"enabled":true,"config":{"api_key":"plain-secret"}}}}`),
		0o644); err != nil {
		t.Fatal(err)
	}
	registry := New("../../..")
	secretStore := secrets.New(root)
	migrated, err := MigratePluginSecrets(db, registry, botsDir, secretStore)
	if err != nil {
		t.Fatal(err)
	}
	if migrated != 1 {
		t.Fatalf("migrated = %d", migrated)
	}
	stored, err := db.GetBotPlugins("b1")
	if err != nil {
		t.Fatal(err)
	}
	config := stored["web_search"].(map[string]any)["config"].(map[string]any)
	if _, present := config["api_key"]; present {
		t.Fatalf("plaintext kept in plugins_json: %#v", config)
	}
	if config["secret_ref"] == "" {
		t.Fatalf("secret_ref missing: %#v", config)
	}
	if got := secretStore.GetPluginSecret("b1", "web_search", "api_key"); got != "plain-secret" {
		t.Fatalf("secret store = %q", got)
	}
	raw, err := os.ReadFile(filepath.Join(instanceDir, "bot.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "plain-secret") {
		t.Fatalf("bot.json still leaks plaintext: %s", raw)
	}
}
