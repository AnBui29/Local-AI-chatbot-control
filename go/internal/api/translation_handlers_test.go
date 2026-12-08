package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"botcontrolplane/internal/store"
)

func TestMessageTranslationConfigAndGating(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedBillingUser(t, db, "u_trans_owner", "transowner")
	addOwnedBot(t, db, "b_trans", "u_trans_owner")
	if _, err := db.Exec("UPDATE bots SET plugins_json = ? WHERE id = 'b_trans'",
		`{"message_translate":{"enabled":true,"config":{"language":"English"}}}`); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, platform, state) " +
		"VALUES ('c_trans', 'b_trans', 'contact-trans', 'whatsapp', 'open')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at) "+
		"VALUES ('m_trans', 'c_trans', 'inbound', 'contact', 'text', 'Xin chào', ?)", now); err != nil {
		t.Fatal(err)
	}
	owner, err := db.GetUserRaw("u_trans_owner")
	if err != nil {
		t.Fatal(err)
	}

	configReq := httptest.NewRequest(http.MethodGet, "/api/bots/b_trans/translation", nil)
	configReq.SetPathValue("bot_id", "b_trans")
	configRec := httptest.NewRecorder()
	configCtx := &Ctx{App: app, W: configRec, R: configReq, User: owner}
	if apiErr := app.messageTranslationConfig(configCtx); apiErr != nil {
		t.Fatalf("config: %v", apiErr)
	}
	var config map[string]any
	if err := json.Unmarshal(configRec.Body.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	if config["enabled"] != true || config["language"] != "English" {
		t.Fatalf("config = %#v", config)
	}

	translateReq := httptest.NewRequest(http.MethodPost, "/api/messages/m_trans/translate", strings.NewReader("{}"))
	translateReq.SetPathValue("message_id", "m_trans")
	translateCtx := &Ctx{App: app, W: httptest.NewRecorder(), R: translateReq, User: owner}
	if apiErr := app.translateMessage(translateCtx); apiErr == nil || apiErr.Spec.Code != "ASSIST_NOT_CONFIGURED" {
		t.Fatalf("translate without provider = %#v, want ASSIST_NOT_CONFIGURED", apiErr)
	}

	if err := db.SetMessageTranslation("m_trans", "Hello", "English"); err != nil {
		t.Fatal(err)
	}
	hideReq := httptest.NewRequest(http.MethodPost, "/api/messages/m_trans/translation", strings.NewReader(`{"visible":false}`))
	hideReq.SetPathValue("message_id", "m_trans")
	hideCtx := &Ctx{App: app, W: httptest.NewRecorder(), R: hideReq, User: owner}
	if apiErr := app.setMessageTranslationVisibility(hideCtx); apiErr != nil {
		t.Fatalf("hide translation: %v", apiErr)
	}
	message, err := db.GetMessage("m_trans")
	if err != nil {
		t.Fatal(err)
	}
	if asBool(message["translation_visible"]) {
		t.Fatal("translation still visible")
	}
}
