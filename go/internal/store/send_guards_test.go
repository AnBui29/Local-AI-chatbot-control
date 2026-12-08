package store

import (
	"testing"
	"time"
)

func newSendGuardFixture(t *testing.T) (*DB, string) {
	t.Helper()
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
		"instance_id, auth_dir, owner_id, created_at, updated_at) VALUES ('b1', 'Bot', 'whatsapp', 'gowa', 0, "+
		"'disabled', 'logged_out', 'i1', 'auth', 'u1', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	return db, "u1"
}

func burst(t *testing.T, db *DB, owner string, at time.Time) ManualSendDecision {
	t.Helper()
	var decision ManualSendDecision
	for index := 0; index < ManualSendBurst+1; index++ {
		var err error
		decision, err = db.ReserveManualSend(owner, "b1", "whatsapp", "84900", "Khách A", at.Add(time.Duration(index)*time.Second))
		if err != nil {
			t.Fatalf("reserve %d: %v", index, err)
		}
		if index < ManualSendBurst && !decision.Allowed {
			t.Fatalf("message %d denied too early: %#v", index, decision)
		}
	}
	return decision
}

func TestManualSendGuardEscalatesPauseAndLock(t *testing.T) {
	db, owner := newSendGuardFixture(t)
	base := time.Now().UTC()

	first := burst(t, db, owner, base)
	if first.Allowed || first.State != ManualSendStatePaused || first.JustLocked {
		t.Fatalf("first violation = %#v", first)
	}
	if first.RetryAfter < 50 || first.RetryAfter > 61 {
		t.Fatalf("first pause retry = %d", first.RetryAfter)
	}
	if first.Strikes != 1 {
		t.Fatalf("first strikes = %d", first.Strikes)
	}

	denied, err := db.ReserveManualSend(owner, "b1", "whatsapp", "84900", "Khách A", base.Add(2*time.Second))
	if err != nil {
		t.Fatalf("reserve during pause: %v", err)
	}
	if denied.Allowed || denied.State != ManualSendStatePaused {
		t.Fatalf("message during pause = %#v", denied)
	}

	afterPause := base.Add(ManualSendPauseShort + 5*time.Second)
	second := burst(t, db, owner, afterPause)
	if second.Allowed || second.State != ManualSendStatePaused || second.Strikes != 2 {
		t.Fatalf("second violation = %#v", second)
	}
	if second.RetryAfter < 590 || second.RetryAfter > 601 {
		t.Fatalf("second pause retry = %d", second.RetryAfter)
	}

	afterLongPause := afterPause.Add(ManualSendPauseLong + 5*time.Second)
	third := burst(t, db, owner, afterLongPause)
	if third.Allowed || third.State != ManualSendStateLocked || !third.JustLocked || third.Strikes != 3 {
		t.Fatalf("third violation = %#v", third)
	}

	locked, err := db.ReserveManualSend(owner, "b1", "whatsapp", "84900", "Khách A", afterLongPause.Add(time.Minute))
	if err != nil {
		t.Fatalf("reserve while locked: %v", err)
	}
	if locked.Allowed || locked.State != ManualSendStateLocked || locked.JustLocked {
		t.Fatalf("locked attempt = %#v", locked)
	}

	guards, err := db.ListManualSendGuards(owner)
	if err != nil {
		t.Fatalf("list guards: %v", err)
	}
	if len(guards) != 1 || guards[0].State(afterLongPause) != ManualSendStateLocked {
		t.Fatalf("guards = %#v", guards)
	}
	security, err := db.ManualSendSecurity(owner, afterLongPause)
	if err != nil {
		t.Fatalf("security: %v", err)
	}
	if asString(security["status"]) != ManualSendStateLocked || asInt(security["locked"]) != 1 {
		t.Fatalf("security = %#v", security)
	}

	unlocked, err := db.UnlockManualSendGuard(guards[0].ID, afterLongPause.Add(time.Minute))
	if err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if unlocked.Strikes != 0 || unlocked.Locked() || unlocked.Paused(afterLongPause) {
		t.Fatalf("unlocked guard = %#v", unlocked)
	}
	clean, err := db.ManualSendSecurity(owner, afterLongPause.Add(time.Minute))
	if err != nil {
		t.Fatalf("clean security: %v", err)
	}
	if asString(clean["status"]) != ManualSendStateClean || asInt(clean["locked"]) != 0 {
		t.Fatalf("clean security = %#v", clean)
	}
	if _, err := db.UnlockManualSendGuard("missing", afterLongPause); err != ErrManualSendGuardNotFound {
		t.Fatalf("unlock missing error = %v", err)
	}
}

func TestManualSendGuardStrikeDecay(t *testing.T) {
	db, owner := newSendGuardFixture(t)
	base := time.Now().UTC()
	first := burst(t, db, owner, base)
	if first.Strikes != 1 {
		t.Fatalf("first strikes = %d", first.Strikes)
	}
	later := base.Add(ManualSendStrikeDecay + time.Minute)
	second := burst(t, db, owner, later)
	if second.Strikes != 1 || second.State != ManualSendStatePaused {
		t.Fatalf("strikes did not decay: %#v", second)
	}
}

func TestManualSendGuardIsPerContact(t *testing.T) {
	db, owner := newSendGuardFixture(t)
	base := time.Now().UTC()
	burst(t, db, owner, base)
	other, err := db.ReserveManualSend(owner, "b1", "whatsapp", "84901", "Khách B", base.Add(time.Second))
	if err != nil {
		t.Fatalf("other contact: %v", err)
	}
	if !other.Allowed {
		t.Fatalf("other contact was blocked: %#v", other)
	}
}
