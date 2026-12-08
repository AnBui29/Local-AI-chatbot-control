package store

import (
	"path/filepath"
	"testing"
	"time"
)

func newEmailTokenTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "email.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_mail", Username: "mailuser", DisplayName: "Mail User",
		PasswordHash: "x", Role: "user", Email: "user@example.com",
	}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return db
}

func TestEmailTokenSingleUseAndKind(t *testing.T) {
	db := newEmailTokenTestDB(t)
	if err := db.CreateEmailToken("u_mail", EmailTokenReset, "hash-reset", "user@example.com", time.Minute); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if row, err := db.ConsumeEmailToken("hash-reset", EmailTokenVerify); err != nil || row != nil {
		t.Fatalf("wrong kind = %v, %v; want nil", row, err)
	}
	row, err := db.ConsumeEmailToken("hash-reset", EmailTokenReset)
	if err != nil || row == nil {
		t.Fatalf("consume = %v, %v", row, err)
	}
	if again, err := db.ConsumeEmailToken("hash-reset", EmailTokenReset); err != nil || again != nil {
		t.Fatalf("replay = %v, %v; want nil", again, err)
	}
}

func TestEmailTokenExpiryAndReplacement(t *testing.T) {
	db := newEmailTokenTestDB(t)
	if err := db.CreateEmailToken("u_mail", EmailTokenReset, "hash-old", "user@example.com", -time.Minute); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if row, err := db.ConsumeEmailToken("hash-old", EmailTokenReset); err != nil || row != nil {
		t.Fatalf("expired = %v, %v; want nil", row, err)
	}
	if err := db.CreateEmailToken("u_mail", EmailTokenReset, "hash-1", "user@example.com", time.Minute); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if err := db.CreateEmailToken("u_mail", EmailTokenReset, "hash-2", "user@example.com", time.Minute); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if row, err := db.ConsumeEmailToken("hash-1", EmailTokenReset); err != nil || row != nil {
		t.Fatalf("replaced token = %v, %v; want nil", row, err)
	}
	if age, ok := db.LatestEmailTokenAge("u_mail", EmailTokenReset); !ok || age < 0 || age > time.Minute {
		t.Fatalf("age = %v, %v", age, ok)
	}
}

func TestUserEmailFields(t *testing.T) {
	db := newEmailTokenTestDB(t)
	raw, err := db.GetUserByEmail("user@example.com")
	if err != nil || raw == nil {
		t.Fatalf("GetUserByEmail = %v, %v", raw, err)
	}
	if asInt(raw["email_verified"]) != 0 {
		t.Fatalf("new email must start unverified: %v", raw["email_verified"])
	}
	if err := db.MarkEmailVerified("u_mail"); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	mapped, err := db.GetUser("u_mail")
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if mapped["email"] != "user@example.com" || mapped["email_verified"] != true {
		t.Fatalf("mapped = %v / %v", mapped["email"], mapped["email_verified"])
	}
	if err := db.SetUserEmail("u_mail", "new@example.com", false); err != nil {
		t.Fatalf("SetUserEmail: %v", err)
	}
	if old, err := db.GetUserByEmail("user@example.com"); err != nil || old != nil {
		t.Fatalf("old email still resolves = %v, %v", old, err)
	}
}

func TestPurgeEmailTokens(t *testing.T) {
	db := newEmailTokenTestDB(t)
	if err := db.CreateEmailToken("u_mail", EmailTokenVerify, "hash-live", "user@example.com", time.Hour); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if err := db.CreateEmailToken("u_mail", EmailTokenReset, "hash-dead", "user@example.com", -time.Hour); err != nil {
		t.Fatalf("CreateEmailToken: %v", err)
	}
	if err := db.PurgeEmailTokens(); err != nil {
		t.Fatalf("PurgeEmailTokens: %v", err)
	}
	count, err := db.Count("SELECT COUNT(*) AS c FROM email_tokens")
	if err != nil || count != 1 {
		t.Fatalf("count = %d, %v; want 1", count, err)
	}
}
