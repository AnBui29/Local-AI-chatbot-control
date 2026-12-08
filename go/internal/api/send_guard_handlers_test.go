package api

import (
	"net/http"
	"testing"

	"botcontrolplane/internal/store"
)

func TestSendGuardUnlockIsOwnerScoped(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u1', 'owner', 'Owner', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	if _, err := db.Exec("UPDATE bots SET owner_id = 'u1' WHERE id = 'b1'"); err != nil {
		t.Fatalf("set owner: %v", err)
	}
	guardID := "msg_test"
	if _, err := db.Exec("INSERT INTO manual_send_guards "+
		"(id, owner_id, bot_id, platform, contact_id, contact_name, strikes, window_started_at, window_count, "+
		"last_sent_at, last_violation_at, paused_until, locked_at, lock_reason, created_at, updated_at) "+
		"VALUES (?, 'u1', 'b1', 'whatsapp', '84900', 'Khách A', 3, '', 0, '', ?, '', ?, ?, ?, ?)",
		guardID, now, now, store.ManualSendLockReason, now, now); err != nil {
		t.Fatalf("insert guard: %v", err)
	}

	license, err := db.LicenseForUser("u1")
	if err != nil {
		t.Fatalf("license: %v", err)
	}
	security, _ := license["security"].(store.Row)
	if security == nil || security["status"] != store.ManualSendStateLocked {
		t.Fatalf("license security = %#v", license["security"])
	}

	_, c := testCtx(t, app, http.MethodPost, "/api/security/send-guards/"+guardID+"/unlock", []byte(`{}`))
	c.R.SetPathValue("guard_id", guardID)
	c.User["role"] = "user"
	c.User["id"] = "u2"
	if apiErr := app.unlockSendGuard(c); apiErr == nil || apiErr.Spec.Code != "SEND_GUARD_NOT_FOUND" {
		t.Fatalf("other user unlock error = %#v", apiErr)
	}

	rec, c := testCtx(t, app, http.MethodPost, "/api/security/send-guards/"+guardID+"/unlock", []byte(`{}`))
	c.R.SetPathValue("guard_id", guardID)
	c.User["role"] = "user"
	c.User["id"] = "u1"
	c.User["username"] = "owner"
	if apiErr := app.unlockSendGuard(c); apiErr != nil {
		t.Fatalf("owner unlock: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	guard, _ := payload["guard"].(map[string]any)
	if guard == nil || guard["state"] == store.ManualSendStateLocked {
		t.Fatalf("unlock response = %s", rec.Body.String())
	}
	updated, err := db.GetManualSendGuardByID(guardID)
	if err != nil || updated == nil || updated.Strikes != 0 || updated.Locked() {
		t.Fatalf("guard after unlock = %#v, %v", updated, err)
	}

	// Admins may unlock another owner's guard.
	_, c = testCtx(t, app, http.MethodPost, "/api/security/send-guards/"+guardID+"/unlock", []byte(`{}`))
	if _, err := db.Exec("UPDATE manual_send_guards SET strikes = 1, locked_at = ? WHERE id = ?", now, guardID); err != nil {
		t.Fatalf("relock: %v", err)
	}
	c.R.SetPathValue("guard_id", guardID)
	c.User["role"] = "admin"
	c.User["id"] = "admin"
	if apiErr := app.unlockSendGuard(c); apiErr != nil {
		t.Fatalf("admin unlock: %v", apiErr)
	}
}
