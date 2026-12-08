package store

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
)

func TestSubAccountsLifecycle(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "subaccounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.CreateUser(CreateUserParams{
		ID: "u_parent", Username: "parent", DisplayName: "Parent",
		PasswordHash: "hash", Role: "user",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSubLimit("u_parent", 2); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().AddDate(0, 0, SubAccountLifetimeDays).Format(jsonx.TimeFormat)
	if _, err := db.CreateSubAccount(SubAccountParams{
		ID: "u_child", Username: "child", DisplayName: "Child", PasswordHash: "hash",
		ParentID: "u_parent", PermissionsJSON: `{"scope":"selected","bot_ids":["b1"],"can_send":true}`,
		ExpiresAt: expires, BotIDs: []string{"b1"}, CanSend: true,
	}); err != nil {
		t.Fatal(err)
	}

	used, err := db.CountSubAccounts("u_parent")
	if err != nil || used != 1 {
		t.Fatalf("used = %d, err = %v", used, err)
	}
	accounts, err := db.ListSubAccounts("u_parent")
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %v, err = %v", accounts, err)
	}
	if asString(accounts[0]["sub_state"]) != "active" {
		t.Fatalf("sub_state = %q", asString(accounts[0]["sub_state"]))
	}

	// Simulate the 30-day window lapsing.
	affected, err := db.ExpireSubAccounts(time.Now().UTC().AddDate(0, 0, 31).Format(jsonx.TimeFormat))
	if err != nil || affected != 1 {
		t.Fatalf("expire = %d, err = %v", affected, err)
	}
	child, err := db.GetUserRaw("u_child")
	if err != nil || asString(child["sub_state"]) != "expired" {
		t.Fatalf("child = %v, err = %v", child, err)
	}

	// Admin approval restarts the clock.
	if err := db.ApproveSubAccount("u_child", time.Now().UTC().AddDate(0, 0, SubAccountLifetimeDays).Format(jsonx.TimeFormat)); err != nil {
		t.Fatal(err)
	}
	child, _ = db.GetUserRaw("u_child")
	if asString(child["sub_state"]) != "active" {
		t.Fatalf("approved sub_state = %q", asString(child["sub_state"]))
	}

	// Deleting the child frees the quota slot.
	if err := db.DeleteSubAccount("u_parent", "u_child"); err != nil {
		t.Fatal(err)
	}
	used, _ = db.CountSubAccounts("u_parent")
	if used != 0 {
		t.Fatalf("used after delete = %d", used)
	}
}
