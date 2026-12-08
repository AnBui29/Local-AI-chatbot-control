package botmanager

import (
	"testing"

	"botcontrolplane/internal/config"
	"botcontrolplane/internal/secrets"
)

func TestWebhookSecretIsGeneratedOncePerPlatform(t *testing.T) {
	root := t.TempDir()
	manager := &Manager{Settings: &config.Settings{Root: root}}

	first, err := manager.webhookSecret("zalo-01", "zalo")
	if err != nil || first == "" {
		t.Fatalf("zalo webhook secret was not generated: %q/%v", first, err)
	}
	if second, err := manager.webhookSecret("zalo-01", "zalo"); err != nil || second != first {
		t.Fatalf("secret changed between starts: %q/%v != %q", second, err, first)
	}
	if stored := secrets.New(root).GetWebhookSecret("zalo-01", "zalo"); stored != first {
		t.Fatalf("stored secret = %q, want %q", stored, first)
	}

	whatsapp, err := manager.webhookSecret("wa-01", "whatsapp")
	if err != nil || whatsapp == "" || whatsapp == first {
		t.Fatalf("platform secrets must be independent, got %q/%v", whatsapp, err)
	}
}
