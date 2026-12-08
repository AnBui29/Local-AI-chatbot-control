package store

import (
	"testing"
	"time"
)

func newAuthSessionParams(id, device, token string) AuthSessionParams {
	now := time.Now().UTC().Format(time.RFC3339)
	return AuthSessionParams{
		ID:             id,
		UserID:         "u_test",
		TokenHash:      token,
		DeviceID:       device,
		DeviceKeyHash:  "key-" + device,
		SessionVersion: 1,
		DeviceLabel:    device,
		CreatedAt:      now,
		ExpiresAt:      time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}
}

func TestCreateAuthSessionCapsAtTwoAndEvictsOldest(t *testing.T) {
	db := newStoreTestDB(t)
	first, evicted, err := db.CreateAuthSession(newAuthSessionParams("s1", "device-1", "tok-1"), 2)
	if err != nil || first != "s1" || len(evicted) != 0 {
		t.Fatalf("first session = %q evicted=%v err=%v", first, evicted, err)
	}
	if _, _, err := db.CreateAuthSession(newAuthSessionParams("s2", "device-2", "tok-2"), 2); err != nil {
		t.Fatalf("second session: %v", err)
	}
	third, evicted, err := db.CreateAuthSession(newAuthSessionParams("s3", "device-3", "tok-3"), 2)
	if err != nil || third != "s3" {
		t.Fatalf("third session = %q err=%v", third, err)
	}
	if len(evicted) != 1 || evicted[0] != "s1" {
		t.Fatalf("evicted = %v, want [s1]", evicted)
	}
	rows, err := db.ListAuthSessions("u_test")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("active sessions = %d, want 2", len(rows))
	}
	old, err := db.GetAuthSession("s1")
	if err != nil || old == nil || asString(old["revoked_at"]) == "" {
		t.Fatalf("oldest session not revoked: %+v err=%v", old, err)
	}
}

func TestCreateAuthSessionReusesSameDeviceSlot(t *testing.T) {
	db := newStoreTestDB(t)
	if _, _, err := db.CreateAuthSession(newAuthSessionParams("s1", "device-1", "tok-1"), 2); err != nil {
		t.Fatalf("first session: %v", err)
	}
	if _, _, err := db.CreateAuthSession(newAuthSessionParams("s2", "device-2", "tok-2"), 2); err != nil {
		t.Fatalf("second session: %v", err)
	}
	again, evicted, err := db.CreateAuthSession(newAuthSessionParams("s3", "device-1", "tok-3"), 2)
	if err != nil || again != "s1" || len(evicted) != 0 {
		t.Fatalf("re-login = %q evicted=%v err=%v", again, evicted, err)
	}
	rows, err := db.ListAuthSessions("u_test")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("active sessions = %d, want 2", len(rows))
	}
	old, _ := db.GetAuthSession("s1")
	if old == nil || asString(old["token_hash"]) != "tok-3" {
		t.Fatalf("same-device token not rotated: %+v", old)
	}
}

func TestPruneExpiredAuthSessions(t *testing.T) {
	db := newStoreTestDB(t)
	expired := newAuthSessionParams("s_expired", "device-expired", "tok-expired")
	expired.ExpiresAt = "2000-01-01T00:00:00+00:00"
	live := newAuthSessionParams("s_live", "device-live", "tok-live")
	live.ExpiresAt = "2999-01-01T00:00:00+00:00"
	if _, _, err := db.CreateAuthSession(expired, 2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreateAuthSession(live, 2); err != nil {
		t.Fatal(err)
	}
	removed, err := db.PruneExpiredAuthSessions(Now())
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d, %v; want 1", removed, err)
	}
	row, err := db.QueryOne("SELECT id FROM auth_sessions WHERE id = ?", "s_live")
	if err != nil || row == nil {
		t.Fatalf("live session missing: %#v %v", row, err)
	}
	if row, _ := db.QueryOne("SELECT id FROM auth_sessions WHERE id = ?", "s_expired"); row != nil {
		t.Fatal("expired session retained")
	}
}
