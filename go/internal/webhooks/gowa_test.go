package webhooks_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/api"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
	"botcontrolplane/internal/webhooks"
)

const (
	gowaBotID    = "b_gowa_01"
	gowaInstance = "shop-whatsapp-01"
	gowaSecret   = "gowa-test-secret"
	gowaChatID   = "628987654321@s.whatsapp.net"
)

type gowaFixture struct {
	root     string
	db       *store.DB
	hub      *realtime.Hub
	messages *messaging.Service
	service  *webhooks.Service
	secrets  *secrets.Store
}

// newGOWAFixture opens a temp SQLite database with one running WhatsApp bot and
// (when secretValue is not empty) the webhook secret used to sign deliveries.
func newGOWAFixture(t *testing.T, secretValue string) gowaFixture {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "gowa.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := jsonx.Now()
	if _, err := db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES (?, 'Bot GOWA', 'whatsapp', 'gowa', 1, 'running', 'connected', ?, 'auth', 5110, '[]', ?, ?)",
		gowaBotID, gowaInstance, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}

	hub := realtime.NewHub(nil)
	messages := messaging.New(db, hub, queue.New(nil), root, nil, nil)
	secretStore := secrets.New(root)
	if secretValue != "" {
		if err := secretStore.SetWebhookSecret(gowaInstance, "whatsapp", secretValue); err != nil {
			t.Fatalf("SetWebhookSecret: %v", err)
		}
	}
	return gowaFixture{
		root: root, db: db, hub: hub, messages: messages, secrets: secretStore,
		service: webhooks.New(db, hub, messages, root, secretStore),
	}
}

// gowaMessageEnvelope builds a realistic GOWA message delivery.
func gowaMessageEnvelope(messageID, body string, isFromMe bool) map[string]any {
	return map[string]any{
		"event":      "message",
		"device_id":  "628123456789@s.whatsapp.net",
		"session_id": gowaInstance,
		"payload": map[string]any{
			"id":                  messageID,
			"chat_id":             gowaChatID,
			"from":                gowaChatID,
			"sender_display_name": "Khách GOWA",
			"from_name":           "Khách",
			"timestamp":           "2026-10-20T00:00:00Z",
			"is_from_me":          isFromMe,
			"body":                body,
		},
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

func signGOWA(raw []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func gowaHeaders(signature string) http.Header {
	headers := http.Header{}
	if signature != "" {
		headers.Set("X-Hub-Signature-256", signature)
	}
	return headers
}

func countMessages(t *testing.T, db *store.DB) int {
	t.Helper()
	count, err := db.Count("SELECT COUNT(*) AS c FROM messages")
	if err != nil {
		t.Fatalf("count messages: %v", err)
	}
	return count
}

func TestIntakeGOWAValidMessage(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A1", "Xin chào, tôi cần tư vấn", false))

	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("IntakeGOWA error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if ignored, _ := result["ignored"].(bool); ignored {
		t.Fatalf("result = %v, want a stored message", result)
	}
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("result ok = %v, want true", result["ok"])
	}
	messageID := asString(result["message_id"])
	conversationID := asString(result["conversation_id"])
	if messageID == "" || conversationID == "" {
		t.Fatalf("result = %v, want message_id and conversation_id", result)
	}

	message, err := fixture.db.QueryOne("SELECT * FROM messages WHERE id = ?", messageID)
	if err != nil {
		t.Fatalf("query message: %v", err)
	}
	if message == nil {
		t.Fatalf("message %q not persisted", messageID)
	}
	if got := asString(message["body"]); got != "Xin chào, tôi cần tư vấn" {
		t.Fatalf("body = %q", got)
	}
	if got := asString(message["content_type"]); got != "text" {
		t.Fatalf("content_type = %q, want text", got)
	}
	if got := asString(message["direction"]); got != "inbound" {
		t.Fatalf("direction = %q, want inbound", got)
	}
	if got := asString(message["platform_message_id"]); got != "3EB0C127D7BACC83D6A1" {
		t.Fatalf("platform_message_id = %q", got)
	}
	if got := asString(message["conversation_id"]); got != conversationID {
		t.Fatalf("message conversation_id = %q, result %q", got, conversationID)
	}

	conversation, err := fixture.db.QueryOne("SELECT * FROM conversations WHERE id = ?", conversationID)
	if err != nil {
		t.Fatalf("query conversation: %v", err)
	}
	if conversation == nil {
		t.Fatalf("conversation %q not persisted", conversationID)
	}
	if got := asString(conversation["contact_id"]); got != gowaChatID {
		t.Fatalf("contact_id = %q, want %q", got, gowaChatID)
	}
	if got := asString(conversation["contact_name"]); got != "Khách GOWA" {
		t.Fatalf("contact_name = %q, want sender_display_name", got)
	}
	if got := asString(conversation["platform"]); got != "whatsapp" {
		t.Fatalf("platform = %q, want whatsapp", got)
	}
}

func TestIntakeGOWARejectsInvalidSignature(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A2", "Xin chào", false))

	cases := []struct {
		name      string
		signature string
	}{
		{"missing", ""},
		{"wrong", "sha256=" + strings.Repeat("0", 64)},
		{"not_sha256_prefix", hex.EncodeToString([]byte("bogus"))},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(testCase.signature), "192.0.2.10:54321")
			if apiErr == nil {
				t.Fatal("expected INVALID_SIGNATURE error")
			}
			if apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" || apiErr.Spec.HTTP != http.StatusUnauthorized {
				t.Fatalf("error = %s/%d, want WEBHOOK_SIGNATURE_INVALID/401", apiErr.Spec.Code, apiErr.Spec.HTTP)
			}
		})
	}
	if count := countMessages(t, fixture.db); count != 0 {
		t.Fatalf("messages = %d, want 0 after rejected signatures", count)
	}
}

func TestIntakeGOWARejectsMissingSecretFromRemote(t *testing.T) {
	fixture := newGOWAFixture(t, "")
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A3", "Xin chào", false))

	if _, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(""), "203.0.113.7:4000"); apiErr == nil ||
		apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("remote without secret: error = %v, want WEBHOOK_SIGNATURE_INVALID", apiErr)
	}
	t.Setenv("WEBHOOK_ALLOW_LOOPBACK", "true")
	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(""), "127.0.0.1:4000")
	if apiErr != nil {
		t.Fatalf("loopback without secret: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("loopback result = %v, want ok", result)
	}
}

func TestIntakeGOWAFromMeWithoutConversationIsIgnored(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A4", "Tin do bot gửi", true))

	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("IntakeGOWA error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("result = %v, want ok (ack events are accepted and recorded)", result)
	}
	if count := countMessages(t, fixture.db); count != 0 {
		t.Fatalf("messages = %d, want 0", count)
	}
}

func TestIntakeGOWAFromMeRecordsOperatorMessage(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	if _, _, err := fixture.db.GetOrCreateConversation(
		"c_gowa_from_me", gowaBotID, gowaChatID, "Khách GOWA", "whatsapp", "", jsonx.Now()); err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A6", "Dạ em gửi lại ạ", true))

	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("IntakeGOWA error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	messageID := asString(result["message_id"])
	message, err := fixture.db.GetMessage(messageID)
	if err != nil || message == nil {
		t.Fatalf("message = %#v/%v", message, err)
	}
	if got := asString(message["direction"]); got != "outbound" {
		t.Fatalf("direction = %q, want outbound", got)
	}
	if got := asString(message["source"]); got != "operator" {
		t.Fatalf("source = %q, want operator", got)
	}
	if got := asString(message["send_status"]); got != "sent" {
		t.Fatalf("send_status = %q, want sent", got)
	}
	if got := asString(message["platform_message_id"]); got != "3EB0C127D7BACC83D6A6" {
		t.Fatalf("platform_message_id = %q", got)
	}
	if depth := fixture.messages.Queue.Depth(queue.OutboundSend); depth != 0 {
		t.Fatalf("outbound queue depth = %d, want 0", depth)
	}
}

func TestIntakeGOWAFromMeDeduplicatesAppSendEcho(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	if _, _, err := fixture.db.GetOrCreateConversation(
		"c_gowa_echo", gowaBotID, gowaChatID, "Khách GOWA", "whatsapp", "", jsonx.Now()); err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}
	body := "Tin app vừa gửi"
	status := "pending"
	if _, err := fixture.db.InsertMessage(store.InsertMessageParams{
		MessageID: "m_app_send", ConversationID: "c_gowa_echo", Direction: "outbound",
		Source: "bot", ContentType: "text", Body: &body, SendStatus: &status,
	}); err != nil {
		t.Fatalf("InsertMessage: %v", err)
	}
	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A7", body, true))

	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("IntakeGOWA error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if duplicate, _ := result["duplicate"].(bool); !duplicate {
		t.Fatalf("result = %v, want duplicate", result)
	}
	if count := countMessages(t, fixture.db); count != 1 {
		t.Fatalf("messages = %d, want 1", count)
	}
	message, err := fixture.db.GetMessage("m_app_send")
	if err != nil || message == nil {
		t.Fatalf("message = %#v/%v", message, err)
	}
	if got := asString(message["platform_message_id"]); got != "3EB0C127D7BACC83D6A7" {
		t.Fatalf("platform_message_id = %q", got)
	}
}

func TestIntakeGOWAIgnoresNonMessageEvent(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	raw := mustJSON(t, map[string]any{
		"event":      "message.ack",
		"device_id":  "628123456789@s.whatsapp.net",
		"session_id": gowaInstance,
		"payload":    map[string]any{"id": "3EB0C127D7BACC83D6A5", "chat_id": gowaChatID},
	})

	// Authentication happens before event filtering: an unsigned event must be
	// rejected instead of acknowledged.
	if _, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(""), "203.0.113.7:4000"); apiErr == nil ||
		apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("unsigned non-message event = %v, want WEBHOOK_SIGNATURE_INVALID", apiErr)
	}
	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "203.0.113.7:4000")
	if apiErr != nil {
		t.Fatalf("non-message event error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("result = %v, want ok (ack events are accepted and recorded)", result)
	}
	if count := countMessages(t, fixture.db); count != 0 {
		t.Fatalf("messages = %d, want 0", count)
	}
}

func TestIntakeGOWAReaction(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	if _, _, err := fixture.db.GetOrCreateConversation(
		"c_gowa_reaction", gowaBotID, gowaChatID, "Khách GOWA", "whatsapp", "", jsonx.Now()); err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}
	if _, err := fixture.db.Exec(
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, platform_message_id, created_at, updated_at) "+
			"VALUES ('m_gowa_out', 'c_gowa_reaction', 'outbound', 'bot', 'text', 'Xin chào', 'wamid-out-1', ?, ?)",
		jsonx.Now(), jsonx.Now()); err != nil {
		t.Fatalf("insert outbound: %v", err)
	}

	raw := mustJSON(t, map[string]any{
		"event":      "message.reaction",
		"device_id":  "628123456789@s.whatsapp.net",
		"session_id": gowaInstance,
		"payload": map[string]any{
			"id": "wamid-out-1", "chat_id": gowaChatID, "from": gowaChatID,
			"reaction": "❤️", "timestamp": "2026-10-20T00:00:00Z",
		},
	})
	result, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "203.0.113.7:4000")
	if apiErr != nil {
		t.Fatalf("reaction event error: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if status := asString(result["status"]); status != "reaction" {
		t.Fatalf("status = %q, want reaction", status)
	}
	message, err := fixture.db.GetMessage("m_gowa_out")
	if err != nil || message == nil {
		t.Fatalf("message = %#v/%v", message, err)
	}
	if got := asString(message["reaction_emoji"]); got != "❤️" {
		t.Fatalf("reaction_emoji = %q, want ❤️", got)
	}
}

func TestIntakeGOWARejectsUnknownSession(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)

	unknown := gowaMessageEnvelope("3EB0C127D7BACC83D6A6", "Xin chào", false)
	unknown["session_id"] = "shop-whatsapp-99"
	raw := mustJSON(t, unknown)
	// The secret lookup is keyed by session id, so an unknown session has no
	// secret to verify against: reject as unauthenticated (this also removes the
	// 400-vs-401 oracle that enumerated valid instance ids).
	_, apiErr := fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr == nil || apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("unknown session error = %v, want WEBHOOK_SIGNATURE_INVALID", apiErr)
	}

	missing := gowaMessageEnvelope("3EB0C127D7BACC83D6A7", "Xin chào", false)
	delete(missing, "session_id")
	raw = mustJSON(t, missing)
	_, apiErr = fixture.service.IntakeGOWA(raw, gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr == nil || apiErr.Spec.Code != "INVALID_PAYLOAD" {
		t.Fatalf("missing session error = %v, want INVALID_PAYLOAD", apiErr)
	}

	if count := countMessages(t, fixture.db); count != 0 {
		t.Fatalf("messages = %d, want 0", count)
	}
}

func TestGOWAWebhookRoute(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)
	settings := &config.Settings{
		Root:        fixture.root,
		BotsDir:     filepath.Join(fixture.root, "bots"),
		FrontendDir: filepath.Join(fixture.root, "frontend"),
	}
	app := api.New(settings, fixture.db, fixture.hub, queue.New(nil), nil,
		fixture.messages, fixture.service, fixture.secrets, nil, nil, nil, nil, nil, nil)

	raw := mustJSON(t, gowaMessageEnvelope("3EB0C127D7BACC83D6A8", "Đặt lịch giúp tôi", false))

	post := func(signature string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/webhooks/whatsapp/gowa", bytes.NewReader(raw))
		request.RemoteAddr = "127.0.0.1:54321"
		if signature != "" {
			request.Header.Set("X-Hub-Signature-256", signature)
		}
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, request)
		return recorder
	}

	valid := post(signGOWA(raw, gowaSecret))
	if valid.Code != http.StatusOK {
		t.Fatalf("valid route status = %d body = %s", valid.Code, valid.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(valid.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if ok, _ := decoded["ok"].(bool); !ok {
		t.Fatalf("route response = %s, want ok true", valid.Body.String())
	}
	if messageID := asString(decoded["message_id"]); messageID == "" {
		t.Fatalf("route response = %s, want message_id", valid.Body.String())
	}

	invalid := post("sha256=" + strings.Repeat("a", 64))
	if invalid.Code != http.StatusUnauthorized {
		t.Fatalf("invalid route status = %d body = %s", invalid.Code, invalid.Body.String())
	}
	var failure map[string]any
	if err := json.Unmarshal(invalid.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	envelope, _ := failure["error"].(map[string]any)
	if code := asString(envelope["code"]); code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("error code = %q, want WEBHOOK_SIGNATURE_INVALID (%s)", code, invalid.Body.String())
	}
}

func asString(value any) string { return jsonx.AsString(value) }
