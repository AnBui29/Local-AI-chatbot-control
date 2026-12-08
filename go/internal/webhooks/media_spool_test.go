package webhooks

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupMediaSpoolRemovesOnlyOldFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "media_spool")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dir, "old.bin")
	newPath := filepath.Join(dir, "new.bin")
	if err := os.WriteFile(oldPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	removed, err := CleanupMediaSpool(root, 24*time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("removed = %d/%v", removed, err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("old spool file survived")
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("new spool file was removed: %v", err)
	}
}
