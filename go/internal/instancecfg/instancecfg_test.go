package instancecfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaDirIsSharedChatMedia(t *testing.T) {
	root := t.TempDir()
	cfg := &Config{
		BotRoot:     root,
		InstanceDir: filepath.Join(root, "data", "bots", "bot-1"),
		Paths:       Paths{MediaDir: "media"},
	}
	want := filepath.Join(root, "data", "chat_media")
	if got := cfg.MediaDir(); got != want {
		t.Fatalf("MediaDir() = %q, want %q", got, want)
	}
}

func TestDefaultDocumentUsesNoPerBotMediaDir(t *testing.T) {
	document := DefaultDocument(BotDefaults{
		InstanceID: "zalo-1", Name: "Zalo", Platform: "zalo", Transport: "zca-js",
		LoginStatus: "logged_out", OwnerID: "u1", AuthDir: "custom-auth",
		Enabled: true, WorkerPort: 5010,
	})
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatalf("paths = %#v", document["paths"])
	}
	if _, present := paths["media_dir"]; present {
		t.Fatal("new bot.json must not write a per-bot media_dir")
	}
	if paths["auth_dir"] != "custom-auth" || paths["log_dir"] != "logs" {
		t.Fatalf("paths = %#v", paths)
	}
	if paths["prompt_file"] != "../../../workers/zalo/prompt.txt" {
		t.Fatalf("prompt_file = %v", paths["prompt_file"])
	}
}

func TestEnsureInstanceLayoutCreatesAllDirectories(t *testing.T) {
	root := t.TempDir()
	instanceDir := filepath.Join(root, "data", "bots", "bot-2")
	document := DefaultDocument(BotDefaults{
		InstanceID: "bot-2", Platform: "whatsapp", Transport: "gowa",
		AuthDir: "session", WorkerPort: 5110,
	})
	if err := EnsureInstanceLayout(instanceDir, root, document); err != nil {
		t.Fatal(err)
	}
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
}

func TestWriteBotJSONIfMissingNeverOverwrites(t *testing.T) {
	instanceDir := t.TempDir()
	document := DefaultDocument(BotDefaults{InstanceID: "bot-3", Platform: "zalo", Transport: "zca-js"})
	created, err := WriteBotJSONIfMissing(instanceDir, document)
	if err != nil || !created {
		t.Fatalf("first write = %v, %v", created, err)
	}
	target := filepath.Join(instanceDir, "bot.json")
	custom := []byte(`{"id":"bot-3","name":"custom"}`)
	if err := os.WriteFile(target, custom, 0o644); err != nil {
		t.Fatal(err)
	}
	created, err = WriteBotJSONIfMissing(instanceDir, document)
	if err != nil || created {
		t.Fatalf("second write = %v, %v", created, err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "custom") {
		t.Fatalf("existing bot.json was overwritten: %s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
}
