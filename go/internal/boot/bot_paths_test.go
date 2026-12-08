package boot

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/store"
)

func TestEnsureBotPathsCreatesCanonicalLayout(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "paths.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, worker_port, created_at, updated_at) "+
		"VALUES ('b_paths', 'Zalo', 'zalo', 'zca-js', 0, 'disabled', 'logged_out', 'zalo-paths', 'session', 5017, ?, ?)",
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, worker_port, created_at, updated_at, deleted_at) "+
		"VALUES ('b_gone', 'Gone', 'zalo', 'zca-js', 0, 'disabled', 'logged_out', 'zalo-gone', 'auth', 5018, ?, ?, ?)",
		now, now, now); err != nil {
		t.Fatal(err)
	}
	settings := &config.Settings{
		Root:    root,
		BotsDir: filepath.Join(root, "data", "bots"),
		LogDir:  filepath.Join(root, "data", "logs"),
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := EnsureBotPaths(settings, db, logger); err != nil {
		t.Fatal(err)
	}
	instanceDir := filepath.Join(settings.BotsDir, "zalo-paths")
	for _, dir := range []string{
		instanceDir,
		filepath.Join(instanceDir, "session"),
		filepath.Join(instanceDir, "logs"),
		filepath.Join(root, "data", "chat_media"),
	} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("missing directory %s: %v", dir, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(instanceDir, "bot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if document["id"] != "zalo-paths" || document["instance_id"] != nil {
		t.Fatalf("bot.json id = %v", document["id"])
	}
	paths, _ := document["paths"].(map[string]any)
	if paths == nil {
		t.Fatalf("paths = %#v", document["paths"])
	}
	if _, present := paths["media_dir"]; present {
		t.Fatal("new bot.json must not contain a per-bot media_dir")
	}
	if paths["auth_dir"] != "session" || paths["log_dir"] != "logs" {
		t.Fatalf("paths = %#v", paths)
	}
	if _, err := os.Stat(filepath.Join(settings.BotsDir, "zalo-gone", "bot.json")); !os.IsNotExist(err) {
		t.Fatalf("deleted bot was repaired: %v", err)
	}
}
