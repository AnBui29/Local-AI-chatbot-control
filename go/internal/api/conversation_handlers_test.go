package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"botcontrolplane/internal/store"
)

func TestRetryMessageRejectsInboundFailedStatus(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "retry.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatalf("disable foreign keys: %v", err)
	}
	now := store.Now()
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, "+
		"body, send_status, created_at) VALUES ('m_in_1', 'c_1', 'inbound', 'contact', 'text', "+
		"'khách gửi', 'failed', ?)", now); err != nil {
		t.Fatalf("insert inbound message: %v", err)
	}
	app := &App{DB: db}
	req := httptest.NewRequest(http.MethodPost, "/api/messages/m_in_1/retry", nil)
	req.SetPathValue("message_id", "m_in_1")
	c := &Ctx{App: app, W: httptest.NewRecorder(), R: req}
	apiErr := app.retryMessage(c)
	if apiErr == nil {
		t.Fatal("retryMessage accepted an inbound message")
	}
	if apiErr.Spec.Code != "MESSAGE_NOT_FAILED" {
		t.Fatalf("code = %q, want MESSAGE_NOT_FAILED", apiErr.Spec.Code)
	}
}

func TestListConversationsIncludesFeatureBlocked(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	for _, conversation := range [][2]string{
		{"conv1", "c1"},
		{"conv2", "c2"},
	} {
		if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) "+
			"VALUES (?, 'b1', ?, ?, 'whatsapp', 'open')",
			conversation[0], conversation[1], conversation[1]); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}
	if _, err := db.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES ('b1', 'c1', 'profanity_filter', 1, ?, ?, ?, 'chui')",
		now, now, featureBlockForever); err != nil {
		t.Fatalf("insert feature state: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/conversations?bot_id=b1", nil)
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.listConversations(c); apiErr != nil {
		t.Fatalf("listConversations: %v", apiErr)
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	byContact := map[string]map[string]any{}
	for _, item := range payload.Items {
		byContact[asString(item["contact_id"])] = item
	}
	blocked := byContact["c1"]
	if blocked == nil || !asBool(blocked["feature_blocked"]) {
		t.Fatalf("blocked item = %#v", blocked)
	}
	codes, _ := blocked["blocked_features"].([]any)
	if len(codes) != 1 || asString(codes[0]) != "profanity_filter" {
		t.Fatalf("blocked_features = %#v", blocked["blocked_features"])
	}
	if !asBool(blocked["feature_permanent_blocked"]) {
		t.Fatalf("feature_permanent_blocked = %#v, want true", blocked["feature_permanent_blocked"])
	}
	clean := byContact["c2"]
	if clean == nil || asBool(clean["feature_blocked"]) {
		t.Fatalf("clean item = %#v", clean)
	}
	if asBool(clean["feature_permanent_blocked"]) {
		t.Fatalf("clean feature_permanent_blocked = %#v, want false", clean["feature_permanent_blocked"])
	}
}

func TestListConversationsWithoutBotFilterKeepsBlockedFlagsPerBot(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b2', 'Bot 2', 'zalo', 'zca-js', 1, 'stopped', 'logged_out', 'zalo-02', 'auth', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	for _, conversation := range []struct {
		id, botID, contactID string
	}{
		{"conv_b1_c1", "b1", "c1"},
		{"conv_b2_c1", "b2", "c1"},
		{"conv_b2_c2", "b2", "c2"},
	} {
		if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) "+
			"VALUES (?, ?, ?, ?, 'zalo', 'open')",
			conversation.id, conversation.botID, conversation.contactID, conversation.contactID); err != nil {
			t.Fatalf("insert conversation: %v", err)
		}
	}
	for _, block := range []struct {
		botID, contactID, code string
	}{
		{"b1", "c1", "profanity_filter"},
		{"b2", "c1", "ai_auto_off"},
	} {
		if _, err := db.Exec("INSERT INTO bot_feature_state "+
			"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
			"VALUES (?, ?, ?, 1, ?, ?, ?, 'blocked')",
			block.botID, block.contactID, block.code, now, now, featureBlockForever); err != nil {
			t.Fatalf("insert feature state: %v", err)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.listConversations(c); apiErr != nil {
		t.Fatalf("listConversations: %v", apiErr)
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	byPair := map[string]map[string]any{}
	for _, item := range payload.Items {
		byPair[asString(item["bot_id"])+"/"+asString(item["contact_id"])] = item
	}
	for _, check := range []struct {
		key  string
		code string
	}{
		{"b1/c1", "profanity_filter"},
		{"b2/c1", "ai_auto_off"},
	} {
		item := byPair[check.key]
		if item == nil || !asBool(item["feature_blocked"]) {
			t.Fatalf("%s blocked item = %#v", check.key, item)
		}
		codes, _ := item["blocked_features"].([]any)
		if len(codes) != 1 || asString(codes[0]) != check.code {
			t.Fatalf("%s blocked_features = %#v, want %s", check.key, item["blocked_features"], check.code)
		}
	}
	if clean := byPair["b2/c2"]; clean == nil || asBool(clean["feature_blocked"]) {
		t.Fatalf("clean item = %#v", clean)
	}
}

func TestSetConversationAIFalseClearsFeatureBlocks(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('conv1', 'b1', 'c1', 'Khach A', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	now := store.Now()
	for _, row := range []struct {
		code    string
		blocked any
	}{
		{"profanity_filter", featureBlockForever},
		{"ai_auto_off", nil},
	} {
		if _, err := db.Exec("INSERT INTO bot_feature_state "+
			"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
			"VALUES ('b1', 'c1', ?, 1, ?, ?, ?, 'test')",
			row.code, now, now, row.blocked); err != nil {
			t.Fatalf("insert feature state: %v", err)
		}
	}

	req := httptest.NewRequest(http.MethodPatch, "/api/conversations/conv1/ai",
		bytes.NewReader([]byte(`{"blocked":false}`)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("conversation_id", "conv1")
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	if apiErr := app.setConversationAI(c); apiErr != nil {
		t.Fatalf("setConversationAI: %v", apiErr)
	}
	conversation, err := db.GetConversation("conv1")
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if asBool(conversation["ai_blocked"]) {
		t.Fatal("ai_blocked still true after unblock")
	}
	count, err := db.Count("SELECT COUNT(*) AS c FROM bot_feature_state WHERE bot_id = 'b1' AND contact_id = 'c1'")
	if err != nil {
		t.Fatalf("count feature state: %v", err)
	}
	if count != 0 {
		t.Fatalf("feature state rows = %d, want 0", count)
	}
}

func TestSetConversationAIRejectsChildWithoutSendPermission(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('conv1', 'b1', 'c1', 'Khach A', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	req := httptest.NewRequest(http.MethodPatch, "/api/conversations/conv1/ai",
		bytes.NewReader([]byte(`{"blocked":true}`)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("conversation_id", "conv1")
	rec := httptest.NewRecorder()
	c := &Ctx{
		App: app, W: rec, R: req,
		User: store.Row{
			"id": "u2", "role": "user",
			"parent_id": "parent-1", "permissions_json": `{}`,
		},
	}
	apiErr := app.setConversationAI(c)
	if apiErr == nil || apiErr.Spec.Code != "FORBIDDEN_SCOPE" {
		t.Fatalf("setConversationAI error = %#v, want FORBIDDEN_SCOPE", apiErr)
	}
	conversation, err := db.GetConversation("conv1")
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if asBool(conversation["ai_blocked"]) {
		t.Fatal("read-only child account changed ai_blocked")
	}
}

func TestSetConversationAIRejectsNonAdminPermanentUnblock(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	now := store.Now()
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, platform, state) " +
		"VALUES ('conv1', 'b1', 'c1', 'Khach A', 'whatsapp', 'open')"); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bot_feature_state "+
		"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, blocked_until, note) "+
		"VALUES ('b1', 'c1', 'profanity_filter', 2, ?, ?, ?, 'chửi 2 lần')",
		now, now, featureBlockForever); err != nil {
		t.Fatalf("insert feature state: %v", err)
	}
	if _, err := db.CreateAccessGrantWithExpiry("g_send", "b1", "u2", "u2",
		[]string{"send_messages"}, "", ""); err != nil {
		t.Fatalf("insert access grant: %v", err)
	}
	newReq := func(role string) *Ctx {
		req := httptest.NewRequest(http.MethodPatch, "/api/conversations/conv1/ai",
			bytes.NewReader([]byte(`{"blocked":false}`)))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("conversation_id", "conv1")
		return &Ctx{App: app, W: httptest.NewRecorder(), R: req, User: store.Row{"id": "u2", "role": role}}
	}
	apiErr := app.setConversationAI(newReq("user"))
	if apiErr == nil || apiErr.Spec.Code != "PERMANENT_BLOCK_ADMIN_ONLY" {
		t.Fatalf("non-admin permanent unblock = %#v, want PERMANENT_BLOCK_ADMIN_ONLY", apiErr)
	}
	if apiErr := app.setConversationAI(newReq("admin")); apiErr != nil {
		t.Fatalf("admin permanent unblock: %v", apiErr)
	}
	permanent, err := db.PermanentGuardBlock("b1", "c1")
	if err != nil || permanent {
		t.Fatalf("permanent block after admin unblock = %v/%v", permanent, err)
	}
}
