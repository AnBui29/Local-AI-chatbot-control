package store_test

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/store"
)

func TestDeleteUserPurgesCredentialMaterial(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash := auth.HashPassword("Live-Password-2026")
	created, err := db.CreateUser(store.CreateUserParams{
		ID: "u_deleted", Username: "todelete", DisplayName: "To delete",
		PasswordHash: hash, Role: "user", Status: "active", Email: "user@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if asString(created["id"]) != "u_deleted" {
		t.Fatalf("created id = %v", created["id"])
	}
	if err := db.DeleteUser("u_deleted"); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetUserRaw("u_deleted")
	if err != nil || raw == nil {
		t.Fatalf("deleted row = %#v, %v", raw, err)
	}
	if asString(raw["deleted_at"]) == "" || asString(raw["status"]) != "disabled" {
		t.Fatalf("delete markers = %#v", raw)
	}
	if asString(raw["password_hash"]) != "!deleted" || asString(raw["email"]) != "" {
		t.Fatalf("credential material retained = %#v", raw)
	}
	if auth.VerifyPassword("Live-Password-2026", asString(raw["password_hash"])) {
		t.Fatal("deleted password hash still verifies")
	}
	if purged, err := db.PurgeDeletedUserSecrets(); err != nil || purged != 0 {
		t.Fatalf("second purge = %d, %v; want 0", purged, err)
	}
}

func TestPurgeDeletedUserSecretsCleansLegacyRows(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateUser(store.CreateUserParams{
		ID: "u_legacy", Username: "legacy", DisplayName: "Legacy",
		PasswordHash: auth.HashPassword("Live-Password-2026"), Role: "user", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteUser("u_legacy"); err != nil {
		t.Fatal(err)
	}
	// Simulate a row deleted by an older build that kept the hash and email.
	if _, err := db.Exec("UPDATE users SET password_hash = ?, email = ? WHERE id = ?",
		auth.HashPassword("Old-Password-2026"), "legacy@example.com", "u_legacy"); err != nil {
		t.Fatal(err)
	}
	purged, err := db.PurgeDeletedUserSecrets()
	if err != nil || purged != 1 {
		t.Fatalf("purge = %d, %v; want 1", purged, err)
	}
	raw, err := db.GetUserRaw("u_legacy")
	if err != nil || raw == nil {
		t.Fatalf("legacy row = %#v, %v", raw, err)
	}
	if asString(raw["password_hash"]) != "!deleted" || asString(raw["email"]) != "" {
		t.Fatalf("legacy material retained = %#v", raw)
	}
}

func asString(value any) string {
	if value == nil {
		return ""
	}
	return value.(string)
}
