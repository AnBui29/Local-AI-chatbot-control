package webhooks_test

import (
	"path/filepath"
	"testing"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
	"botcontrolplane/internal/webhooks"
)

const (
	zaloSelfBotID    = "b_zalo_self_01"
	zaloSelfInstance = "shop-zalo-self-01"
	zaloSelfSecret   = "zalo-self-secret"
	zaloSelfContact  = "user:555"
)

type zaloSelfFixture struct {
	db       *store.DB
	hub      *realtime.Hub
	messages *messaging.Service
	service  *webhooks.Service
}

func newZaloSelfFixture(t *testing.T) zaloSelfFixture {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "zalo-self.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := jsonx.Now()
	if _, err := db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES (?, 'Bot Zalo Self', 'zalo', 'zca-js', 1, 'running', 'connected', ?, 'auth', 5111, '[]', ?, ?)",
		zaloSelfBotID, zaloSelfInstance, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}

	hub := realtime.NewHub(nil)
	messages := messaging.New(db, hub, queue.New(nil), root, nil, nil)
	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret(zaloSelfInstance, "zalo", zaloSelfSecret); err != nil {
		t.Fatalf("SetWebhookSecret: %v", err)
	}
	return zaloSelfFixture{
		db: db, hub: hub, messages: messages,
		service: webhooks.New(db, hub, messages, root, secretStore),
	}
}

func zaloSelfPayload(messageID, body string) map[string]any {
	return map[string]any{
		"kind":                "self_message",
		"instance_id":         zaloSelfInstance,
		"contact_id":          zaloSelfContact,
		"thread_type":         "user",
		"body":                body,
		"platform_message_id": messageID,
		"content_type":        "text",
	}
}

func (f zaloSelfFixture) deliver(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	raw := mustJSON(t, payload)
	result, apiErr := f.service.Handle("zalo", zaloSelfInstance, payload,
		map[string]string{"X-Zalo-JS-Secret": zaloSelfSecret}, "", raw)
	if apiErr != nil {
		t.Fatalf("Handle: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	return result
}

func TestZaloSelfMessageRecordsOperatorOutbound(t *testing.T) {
	fixture := newZaloSelfFixture(t)
	if _, _, err := fixture.db.GetOrCreateConversation(
		"c_zalo_self", zaloSelfBotID, zaloSelfContact, "Khách Zalo", "zalo", "", jsonx.Now()); err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	result := fixture.deliver(t, zaloSelfPayload("zmid-self-1", "Dạ em gửi lại ạ"))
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
	if got := asString(message["platform_message_id"]); got != "zmid-self-1" {
		t.Fatalf("platform_message_id = %q", got)
	}
	if depth := fixture.messages.Queue.Depth(queue.AIReply); depth != 0 {
		t.Fatalf("ai queue depth = %d, want 0", depth)
	}
	if depth := fixture.messages.Queue.Depth(queue.OutboundSend); depth != 0 {
		t.Fatalf("outbound queue depth = %d, want 0", depth)
	}
}

func TestZaloSelfMessageDeduplicatesAppSendEcho(t *testing.T) {
	fixture := newZaloSelfFixture(t)
	if _, _, err := fixture.db.GetOrCreateConversation(
		"c_zalo_echo", zaloSelfBotID, zaloSelfContact, "Khách Zalo", "zalo", "", jsonx.Now()); err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}
	body := "Tin app vừa gửi"
	status := "pending"
	if _, err := fixture.db.InsertMessage(store.InsertMessageParams{
		MessageID: "m_zalo_app_send", ConversationID: "c_zalo_echo", Direction: "outbound",
		Source: "bot", ContentType: "text", Body: &body, SendStatus: &status,
	}); err != nil {
		t.Fatalf("InsertMessage: %v", err)
	}

	result := fixture.deliver(t, zaloSelfPayload("zmid-self-echo", body))
	if duplicate, _ := result["duplicate"].(bool); !duplicate {
		t.Fatalf("result = %v, want duplicate", result)
	}
	if count := countMessages(t, fixture.db); count != 1 {
		t.Fatalf("messages = %d, want 1", count)
	}
	message, err := fixture.db.GetMessage("m_zalo_app_send")
	if err != nil || message == nil {
		t.Fatalf("message = %#v/%v", message, err)
	}
	if got := asString(message["platform_message_id"]); got != "zmid-self-echo" {
		t.Fatalf("platform_message_id = %q", got)
	}
}

func TestZaloSelfMessageWithoutConversationIsIgnored(t *testing.T) {
	fixture := newZaloSelfFixture(t)
	result := fixture.deliver(t, zaloSelfPayload("zmid-self-2", "Xin chào"))
	if got := asString(result["status"]); got != "ignored" {
		t.Fatalf("status = %q, want ignored", got)
	}
	if count := countMessages(t, fixture.db); count != 0 {
		t.Fatalf("messages = %d, want 0", count)
	}
}
