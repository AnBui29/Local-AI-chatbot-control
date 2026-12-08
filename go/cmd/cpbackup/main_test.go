package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEncryptDecryptSnapshotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	plainPath := filepath.Join(dir, "snapshot.db")
	want := []byte("sqlite-snapshot-bytes")
	if err := os.WriteFile(plainPath, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := encryptSnapshot(plainPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plainPath); !os.IsNotExist(err) {
		t.Fatalf("plaintext snapshot still exists: %v", err)
	}
	plainPath = filepath.Join(dir, "restore.db")
	if err := decryptSnapshot(filepath.Join(dir, "snapshot.db.dpapi"), plainPath); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("restored %q, want %q", got, want)
	}
	if err := decryptSnapshot(filepath.Join(dir, "snapshot.db.dpapi"), plainPath); err == nil {
		t.Fatal("decrypt overwrote an existing destination")
	}
}
