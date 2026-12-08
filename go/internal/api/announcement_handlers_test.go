package api

import (
	"net/http"
	"testing"

	"botcontrolplane/internal/store"
)

func TestAnnouncementHandlersCRUD(t *testing.T) {
	app, _, _ := newPluginTestApp(t)

	rec, c := testCtx(t, app, http.MethodPost, "/api/announcements",
		[]byte(`{"title":"Bảo trì","body":"Hệ thống bảo trì tối nay."}`))
	if apiErr := app.createAnnouncement(c); apiErr != nil {
		t.Fatalf("create announcement: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ := payload["announcement"].(map[string]any)
	if announcement == nil || announcement["title"] != "Bảo trì" {
		t.Fatalf("create response = %s", rec.Body.String())
	}
	announcementID, _ := announcement["id"].(string)
	if announcementID == "" || announcement["active"] != true {
		t.Fatalf("expected an active announcement: %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodGet, "/api/announcements/active", nil)
	if apiErr := app.listActiveAnnouncements(c); apiErr != nil {
		t.Fatalf("list active announcements: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if items, _ := payload["items"].([]any); len(items) != 1 {
		t.Fatalf("active list response = %s", rec.Body.String())
	}

	// Normal users can read the live banner but not the management list.
	_, c = testCtx(t, app, http.MethodGet, "/api/announcements", nil)
	c.User["role"] = "user"
	if apiErr := app.listAnnouncements(c); apiErr == nil || apiErr.Spec.Code != "FORBIDDEN" {
		t.Fatalf("non-admin list error = %#v", apiErr)
	}

	rec, c = testCtx(t, app, http.MethodPatch, "/api/announcements/"+announcementID,
		[]byte(`{"enabled":false}`))
	c.R.SetPathValue("announcement_id", announcementID)
	if apiErr := app.patchAnnouncement(c); apiErr != nil {
		t.Fatalf("disable announcement: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ = payload["announcement"].(map[string]any)
	if announcement == nil || announcement["enabled"] != false {
		t.Fatalf("patch response = %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/announcements/"+announcementID,
		[]byte(`{"title":"","body":""}`))
	c.R.SetPathValue("announcement_id", announcementID)
	if apiErr := app.patchAnnouncement(c); apiErr == nil || apiErr.Spec.Code != "VALIDATION_ANNOUNCEMENT" {
		t.Fatalf("empty announcement error = %#v", apiErr)
	}

	rec, c = testCtx(t, app, http.MethodDelete, "/api/announcements/"+announcementID, nil)
	c.R.SetPathValue("announcement_id", announcementID)
	if apiErr := app.deleteAnnouncement(c); apiErr != nil {
		t.Fatalf("delete announcement: %v", apiErr)
	}
	if deleted, _ := decodeConfigResponse(t, rec.Body.Bytes())["deleted"].(string); deleted != announcementID {
		t.Fatalf("delete response = %s", rec.Body.String())
	}
}

func TestAnnouncementRepeatDailyAPI(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	rec, c := testCtx(t, app, http.MethodPost, "/api/announcements",
		[]byte(`{"title":"Lịch nghỉ","body":"Nghỉ lễ.","repeat_daily":true}`))
	if apiErr := app.createAnnouncement(c); apiErr != nil {
		t.Fatalf("create repeating announcement: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ := payload["announcement"].(map[string]any)
	if announcement == nil || announcement["repeat_daily"] != true {
		t.Fatalf("create response = %s", rec.Body.String())
	}
	announcementID, _ := announcement["id"].(string)
	if _, err := db.Exec("UPDATE announcements SET expires_at = ? WHERE id = ?",
		"2000-01-01T00:00:00+00:00", announcementID); err != nil {
		t.Fatalf("expire row: %v", err)
	}
	rec, c = testCtx(t, app, http.MethodGet, "/api/announcements/active", nil)
	if apiErr := app.listActiveAnnouncements(c); apiErr != nil {
		t.Fatalf("list active: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if items, _ := payload["items"].([]any); len(items) != 1 {
		t.Fatalf("expired repeating announcement must stay active: %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodPatch, "/api/announcements/"+announcementID,
		[]byte(`{"repeat_daily":false}`))
	c.R.SetPathValue("announcement_id", announcementID)
	if apiErr := app.patchAnnouncement(c); apiErr != nil {
		t.Fatalf("disable repeat: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ = payload["announcement"].(map[string]any)
	if announcement == nil || announcement["repeat_daily"] != false {
		t.Fatalf("patch response = %s", rec.Body.String())
	}
	if announcement["active"] != true {
		t.Fatalf("turning repeat off should leave one final window: %s", rec.Body.String())
	}
}

func TestAnnouncementPermanentTokenAPI(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec(
		"INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
			"VALUES ('u_perm_api', 'permapi', 'Perm API', 'x', 'user', 'active', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	rec, c := testCtx(t, app, http.MethodPost, "/api/announcements",
		[]byte(`{"title":"Token vĩnh viễn","body":"Nhận một lần","token_pool":{"enabled":true,"mode":"permanent","per_user":10}}`))
	if apiErr := app.createAnnouncement(c); apiErr != nil {
		t.Fatalf("create permanent announcement: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ := payload["announcement"].(map[string]any)
	pool, _ := announcement["token_pool"].(map[string]any)
	if pool == nil || pool["mode"] != "permanent" || pool["total_tokens"] != float64(0) || pool["per_user"] != float64(10) {
		t.Fatalf("create response pool = %s", rec.Body.String())
	}
	announcementID, _ := announcement["id"].(string)

	rec, c = testCtx(t, app, http.MethodGet, "/api/announcements/active", nil)
	c.User = store.Row{"id": "u_perm_api", "role": "user", "username": "permapi"}
	if apiErr := app.listActiveAnnouncements(c); apiErr != nil {
		t.Fatalf("list active: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("active items = %s", rec.Body.String())
	}
	item, _ := items[0].(map[string]any)
	activePool, _ := item["token_pool"].(map[string]any)
	if activePool == nil || activePool["mode"] != "permanent" || activePool["can_claim"] != true {
		t.Fatalf("permanent pool can_claim = %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodPost, "/api/announcements/"+announcementID+"/claim-tokens", nil)
	c.R.SetPathValue("announcement_id", announcementID)
	c.User = store.Row{"id": "u_perm_api", "role": "user", "username": "permapi"}
	if apiErr := app.claimAnnouncementTokens(c); apiErr != nil {
		t.Fatalf("claim permanent tokens: %v", apiErr)
	}
	claim := decodeConfigResponse(t, rec.Body.Bytes())
	if claim["already"] != false || claim["amount"] != float64(10) {
		t.Fatalf("permanent claim = %#v", claim)
	}

	rec, c = testCtx(t, app, http.MethodGet, "/api/announcements/active", nil)
	c.User = store.Row{"id": "u_perm_api", "role": "user", "username": "permapi"}
	if apiErr := app.listActiveAnnouncements(c); apiErr != nil {
		t.Fatalf("list active after claim: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	items, _ = payload["items"].([]any)
	item, _ = items[0].(map[string]any)
	activePool, _ = item["token_pool"].(map[string]any)
	if activePool == nil || activePool["claimed_by_me"] != true || activePool["can_claim"] != false {
		t.Fatalf("permanent pool after claim = %s", rec.Body.String())
	}
}

func TestAnnouncementTokenPoolAPI(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec(
		"INSERT INTO users (id, username, display_name, password_hash, role, status, created_at, updated_at) "+
			"VALUES ('u_pool_api', 'poolapi', 'Pool API', 'x', 'user', 'active', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	rec, c := testCtx(t, app, http.MethodPost, "/api/announcements",
		[]byte(`{"title":"Phát token","body":"Nhận ngay","token_pool":{"enabled":true,"total_tokens":20,"per_user":10}}`))
	if apiErr := app.createAnnouncement(c); apiErr != nil {
		t.Fatalf("create announcement with pool: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	announcement, _ := payload["announcement"].(map[string]any)
	pool, _ := announcement["token_pool"].(map[string]any)
	if pool == nil || pool["total_tokens"] != float64(20) || pool["per_user"] != float64(10) {
		t.Fatalf("create response pool = %s", rec.Body.String())
	}
	announcementID, _ := announcement["id"].(string)

	claim := func() map[string]any {
		rec, c := testCtx(t, app, http.MethodPost, "/api/announcements/"+announcementID+"/claim-tokens", nil)
		c.R.SetPathValue("announcement_id", announcementID)
		c.User = store.Row{"id": "u_pool_api", "role": "user", "username": "poolapi"}
		if apiErr := app.claimAnnouncementTokens(c); apiErr != nil {
			t.Fatalf("claim tokens: %v", apiErr)
		}
		return decodeConfigResponse(t, rec.Body.Bytes())
	}
	first := claim()
	if first["already"] != false || first["amount"] != float64(10) {
		t.Fatalf("first claim = %#v", first)
	}
	second := claim()
	if second["already"] != true || second["amount"] != float64(10) {
		t.Fatalf("second claim = %#v", second)
	}
	balance, err := db.TokenBalance("u_pool_api")
	if err != nil || balance < 60 {
		t.Fatalf("balance = %v/%v, want at least 60", balance, err)
	}
}
