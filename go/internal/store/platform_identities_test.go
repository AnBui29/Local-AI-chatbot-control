package store

import "testing"

func seedIdentityBots(t *testing.T, db *DB) {
	t.Helper()
	now := Now()
	for _, user := range [][2]string{{"u1", "owner-one"}, {"u2", "owner-two"}} {
		if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'x', 'user', 'active', ?, ?)", user[0], user[1], user[1], now, now); err != nil {
			t.Fatalf("insert user %s: %v", user[0], err)
		}
	}
	for _, bot := range [][3]string{{"b1", "Zalo one", "u1"}, {"b2", "Zalo two", "u2"}} {
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
			"VALUES (?, ?, 'zalo', 'zca-js', 0, 'stopped', 'logged_out', ?, 'auth', ?, ?, ?)",
			bot[0], bot[1], bot[0]+"-inst", bot[2], now, now); err != nil {
			t.Fatalf("insert bot %s: %v", bot[0], err)
		}
	}
}

func TestClaimPlatformIdentityRejectsSecondBotUntilReleased(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)

	row, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil || conflict != nil || row == nil {
		t.Fatalf("first claim = %#v/%#v/%v", row, conflict, err)
	}
	if got := asString(row["bot_id"]); got != "b1" {
		t.Fatalf("claim bot = %q", got)
	}

	_, conflict, err = db.ClaimPlatformIdentity("b2", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if conflict == nil || conflict.HolderBotID != "b1" || conflict.HolderOwner != "owner-one" {
		t.Fatalf("conflict = %#v", conflict)
	}

	if err := db.ReleasePlatformIdentitiesForBot("b1", "", "bot_deleted"); err != nil {
		t.Fatalf("release: %v", err)
	}
	row, conflict, err = db.ClaimPlatformIdentity("b2", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil || conflict != nil || row == nil {
		t.Fatalf("claim after release = %#v/%#v/%v", row, conflict, err)
	}
	if got := asString(row["bot_id"]); got != "b2" {
		t.Fatalf("claim after release bot = %q", got)
	}
}

func TestClaimPlatformIdentityFlagsSameOwnerConflict(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, owner_id, created_at, updated_at) "+
		"VALUES ('b3', 'Zalo three', 'zalo', 'zca-js', 0, 'running', 'connected', 'b3-inst', 'auth', 'u1', ?, ?)", now, now); err != nil {
		t.Fatalf("insert b3: %v", err)
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}
	_, conflict, err := db.ClaimPlatformIdentity("b3", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil {
		t.Fatalf("same-owner claim: %v", err)
	}
	if conflict == nil || !conflict.SameOwner || conflict.HolderBotID != "b1" {
		t.Fatalf("conflict = %#v, want same-owner conflict with b1", conflict)
	}
}

func TestClaimPlatformIdentityRefreshesSameBotWithoutConflict(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)

	if _, conflict, err := db.ClaimPlatformIdentity("b1", "whatsapp", "84909000001", "Chủ", "+84909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}
	row, conflict, err := db.ClaimPlatformIdentity("b1", "whatsapp", "84909000001", "Chủ mới", "0909000001", "{}")
	if err != nil || conflict != nil || row == nil {
		t.Fatalf("refresh = %#v/%#v/%v", row, conflict, err)
	}
	if got := asString(row["display_name"]); got != "Chủ mới" {
		t.Fatalf("display_name = %q", got)
	}
	active, err := db.ActivePlatformIdentity("b1")
	if err != nil || active == nil || asString(active["identity_key"]) != "84909000001" {
		t.Fatalf("active = %#v/%v", active, err)
	}
}

func TestClaimPlatformIdentityKeepsDeletedHolderBound(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "messenger", "123456789", "Page A", "", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}
	if _, err := db.Exec("UPDATE bots SET deleted_at = ? WHERE id = 'b1'", Now()); err != nil {
		t.Fatal(err)
	}
	row, conflict, err := db.ClaimPlatformIdentity("b2", "messenger", "123456789", "Page A", "", "{}")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if row != nil || conflict == nil || conflict.HolderBotID != "b1" {
		t.Fatalf("claim = %#v/%#v, want conflict with b1", row, conflict)
	}
	active, err := db.ActivePlatformIdentity("b1")
	if err != nil || active == nil || asString(active["bot_id"]) != "b1" {
		t.Fatalf("deleted holder lost identity: %#v/%v", active, err)
	}
}

func TestListActivePlatformIdentitiesIncludesDeletedBotBindings(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}
	if _, err := db.Exec("UPDATE bots SET deleted_at = ? WHERE id = 'b1'", Now()); err != nil {
		t.Fatal(err)
	}
	items, err := db.ListActivePlatformIdentities()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if got := asString(items[0]["bot_name"]); got != "Zalo one" {
		t.Fatalf("bot_name = %q", got)
	}
	if got := asInt(items[0]["bot_deleted"]); got != 1 {
		t.Fatalf("bot_deleted = %d, want 1", got)
	}
}

func TestListAndReleasePlatformIdentityByID(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	row, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}")
	if err != nil || conflict != nil || row == nil {
		t.Fatalf("claim: %#v/%#v/%v", row, conflict, err)
	}
	items, err := db.ListActivePlatformIdentities()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if got := asString(items[0]["bot_name"]); got != "Zalo one" {
		t.Fatalf("bot_name = %q", got)
	}
	if got := asString(items[0]["owner_username"]); got != "owner-one" {
		t.Fatalf("owner_username = %q", got)
	}
	if err := db.ReleasePlatformIdentityByID(asString(row["id"]), "admin"); err != nil {
		t.Fatalf("release: %v", err)
	}
	items, _ = db.ListActivePlatformIdentities()
	if len(items) != 0 {
		t.Fatalf("items after release = %d", len(items))
	}
	if active, _ := db.ActivePlatformIdentity("b1"); active != nil {
		t.Fatalf("active after release = %#v", active)
	}
	if err := db.ReleasePlatformIdentityByID(asString(row["id"]), "admin"); err != ErrNotFound {
		t.Fatalf("second release = %v, want ErrNotFound", err)
	}
}

func TestReactivateRetainedIdentitiesRepairsPageChange(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	now := Now()
	if _, err := db.Exec("INSERT INTO platform_identities (id, platform, identity_key, bot_id, owner_id, display_name, phone, metadata_json, state, bound_at, updated_at, released_at, released_by) "+
		"VALUES ('pi_old', 'messenger', 'old-page', 'b1', 'u1', 'Old Page', '', '{}', 'released', ?, ?, ?, 'page_changed')",
		"2026-11-28T13:55:41+00:00", "2026-12-01T08:20:39+00:00", "2026-12-01T08:20:39+00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO platform_identities (id, platform, identity_key, bot_id, owner_id, display_name, phone, metadata_json, state, bound_at, updated_at, released_at, released_by) "+
		"VALUES ('pi_admin', 'messenger', 'admin-page', 'b2', 'u2', 'Admin Page', '', '{}', 'released', ?, ?, ?, 'admin')",
		now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "messenger", "new-page", "New Page", "", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim new page: %#v/%v", conflict, err)
	}
	if err := db.reactivateRetainedIdentities(); err != nil {
		t.Fatalf("reactivate: %v", err)
	}

	active, err := db.ActivePlatformIdentity("b1")
	if err != nil || active == nil || asString(active["identity_key"]) != "new-page" {
		t.Fatalf("active = %#v/%v, want new-page", active, err)
	}
	items, err := db.ListActivePlatformIdentities()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("active items = %d, want old-page and new-page", len(items))
	}
	admin, err := db.PlatformIdentityByID("pi_admin")
	if err != nil || admin == nil || asString(admin["state"]) != "released" {
		t.Fatalf("admin release changed: %#v/%v", admin, err)
	}
}

func TestReactivateRetainedIdentitiesRestoresDeletedBotBinding(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	if _, conflict, err := db.ClaimPlatformIdentity("b1", "zalo", "zalo-user-1", "Nguyễn A", "0909000001", "{}"); err != nil || conflict != nil {
		t.Fatalf("claim: %#v/%v", conflict, err)
	}
	if _, err := db.Exec("UPDATE bots SET deleted_at = ? WHERE id = 'b1'", Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.ReleasePlatformIdentitiesForBot("b1", "", "bot_deleted"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := db.reactivateRetainedIdentities(); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	active, err := db.ActivePlatformIdentity("b1")
	if err != nil || active == nil || asString(active["identity_key"]) != "zalo-user-1" {
		t.Fatalf("active = %#v/%v, want zalo-user-1", active, err)
	}
	items, err := db.ListActivePlatformIdentities()
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %d/%v, want 1", len(items), err)
	}
	if got := asInt(items[0]["bot_deleted"]); got != 1 {
		t.Fatalf("bot_deleted = %d, want 1", got)
	}
}

func TestBotIdentityConflictIsStoredAndCleared(t *testing.T) {
	db := newStoreTestDB(t)
	seedIdentityBots(t, db)
	if err := db.SetBotIdentityConflict("b1", `{"message":"conflict"}`); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetBotRaw("b1")
	if err != nil {
		t.Fatal(err)
	}
	if got := asString(raw["identity_conflict_json"]); got != `{"message":"conflict"}` {
		t.Fatalf("conflict json = %q", got)
	}
	if err := db.ClearBotIdentityConflict("b1"); err != nil {
		t.Fatal(err)
	}
	raw, _ = db.GetBotRaw("b1")
	if got := asString(raw["identity_conflict_json"]); got != "" {
		t.Fatalf("conflict json after clear = %q", got)
	}
}
