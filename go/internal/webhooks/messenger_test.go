package webhooks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	messengerInstance = "page-01"
	messengerSecret   = "meta-app-secret"
	messengerPSID     = "psid-123"
)

type messengerFixture struct {
	root    string
	db      *store.DB
	service *webhooks.Service
}

func newMessengerFixture(t *testing.T) messengerFixture {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "messenger.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := jsonx.Now()
	if _, err := db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES ('b_messenger_01', 'Page', 'messenger', 'graph', 1, 'running', 'connected', ?, 'auth', 0, '[]', ?, ?)",
		messengerInstance, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	hub := realtime.NewHub(nil)
	messages := messaging.New(db, hub, queue.New(nil), root, nil, nil)
	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret(messengerInstance, "messenger", messengerSecret); err != nil {
		t.Fatalf("SetWebhookSecret: %v", err)
	}
	return messengerFixture{root: root, db: db, service: webhooks.New(db, hub, messages, root, secretStore)}
}

func messengerEntry(item map[string]any) map[string]any {
	return map[string]any{
		"object": "page",
		"entry": []any{map[string]any{
			"id": "page-id", "time": 1, "messaging": []any{item},
		}},
	}
}

func messengerMessage(mid, text string, echo bool) map[string]any {
	return map[string]any{
		"sender":    map[string]any{"id": messengerPSID},
		"recipient": map[string]any{"id": "page-id"},
		"timestamp": 1,
		"message": map[string]any{
			"mid": mid, "text": text, "is_echo": echo,
		},
	}
}

func (f messengerFixture) deliver(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(messengerSecret))
	mac.Write(raw)
	headers := map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
	result, apiErr := f.service.Handle("messenger", messengerInstance, payload, headers, "127.0.0.1:1", raw)
	if apiErr != nil {
		t.Fatalf("Handle: %v", apiErr)
	}
	return result
}

func TestMessengerWebhookStoresInboundAndWindow(t *testing.T) {
	fixture := newMessengerFixture(t)
	result := fixture.deliver(t, messengerEntry(messengerMessage("mid-1", "Xin chào", false)))
	if result["messages"] != 1 {
		t.Fatalf("messages = %v, want 1", result["messages"])
	}
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation not created: %v", err)
	}
	if conversation["window_expires_at"] == nil || conversation["window_expires_at"] == "" {
		t.Fatal("window_expires_at not set")
	}
	rows, err := fixture.db.Query("SELECT body, platform_message_id FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("messages = %v, err = %v", rows, err)
	}
	if jsonx.AsString(rows[0]["body"]) != "Xin chào" {
		t.Fatalf("body = %v", rows[0]["body"])
	}
}

func TestMessengerWebhookDropsEcho(t *testing.T) {
	fixture := newMessengerFixture(t)
	result := fixture.deliver(t, messengerEntry(messengerMessage("mid-echo", "bot trả lời", true)))
	if result["messages"] != 0 {
		t.Fatalf("echo produced messages: %v", result)
	}
}

func TestMessengerWebhookIgnoresDuplicates(t *testing.T) {
	fixture := newMessengerFixture(t)
	fixture.deliver(t, messengerEntry(messengerMessage("mid-dup", "một", false)))
	fixture.deliver(t, messengerEntry(messengerMessage("mid-dup", "một", false)))
	conversation, _ := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	rows, _ := fixture.db.Query("SELECT id FROM messages WHERE conversation_id = ?", jsonx.AsString(conversation["id"]))
	if len(rows) != 1 {
		t.Fatalf("duplicate stored %d messages", len(rows))
	}
}

func TestMessengerWebhookDownloadsImage(t *testing.T) {
	image := []byte("\xFF\xD8\xFF\xE0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xFF\xD9")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(image)
	}))
	defer server.Close()
	fixture := newMessengerFixture(t)
	item := map[string]any{
		"sender":    map[string]any{"id": messengerPSID},
		"recipient": map[string]any{"id": "page-id"},
		"timestamp": 1,
		"message": map[string]any{
			"mid": "mid-media",
			"attachments": []any{map[string]any{
				"type": "image",
				"payload": map[string]any{
					"url":       server.URL + "/photo.jpg",
					"mime_type": "image/jpeg",
				},
			}},
		},
	}
	fixture.deliver(t, messengerEntry(item))
	conversation, _ := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	rows, err := fixture.db.Query("SELECT id, content_type, media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v err = %v", rows, err)
	}
	if jsonx.AsString(rows[0]["media_status"]) != "pending" {
		t.Fatalf("media_status = %v", rows[0]["media_status"])
	}
	var payload string
	if err := fixture.db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'media.ingest'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", []byte(payload)); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	rows, err = fixture.db.Query("SELECT content_type, media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after media = %v err = %v", rows, err)
	}
	if jsonx.AsString(rows[0]["media_ref"]) == "" {
		t.Fatalf("media_ref empty: %v", rows[0])
	}
	if jsonx.AsString(rows[0]["media_status"]) != "ready" {
		t.Fatalf("media_status after = %v", rows[0]["media_status"])
	}
	if jsonx.AsString(rows[0]["content_type"]) != "image/jpeg" {
		t.Fatalf("content_type = %v", rows[0]["content_type"])
	}
}

func TestMessengerWebhookPostback(t *testing.T) {
	fixture := newMessengerFixture(t)
	item := map[string]any{
		"sender":    map[string]any{"id": messengerPSID},
		"recipient": map[string]any{"id": "page-id"},
		"timestamp": 123,
		"postback":  map[string]any{"title": "Bắt đầu", "payload": "START"},
	}
	fixture.deliver(t, messengerEntry(item))
	conversation, _ := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	rows, _ := fixture.db.Query("SELECT body FROM messages WHERE conversation_id = ?", jsonx.AsString(conversation["id"]))
	if len(rows) != 1 || jsonx.AsString(rows[0]["body"]) != "Bắt đầu" {
		t.Fatalf("postback rows = %v", rows)
	}
}

func TestMessengerDeliveryMarksSent(t *testing.T) {
	fixture := newMessengerFixture(t)
	now := jsonx.Now()
	_, err := fixture.db.Exec(
		"INSERT INTO conversations (id, bot_id, contact_id, platform, contact_name, state, unread_count, last_message_at) "+
			"VALUES ('c_delivery', 'b_messenger_01', ?, 'messenger', 'Khách', 'replied', 0, ?)",
		messengerPSID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.db.Exec(
		"INSERT INTO messages (id, conversation_id, direction, source, content_type, body, send_status, platform_message_id, created_at) "+
			"VALUES ('m_delivery', 'c_delivery', 'outbound', 'bot', 'text', 'hello', 'sent', 'mid-out', ?)", now)
	if err != nil {
		t.Fatal(err)
	}
	item := map[string]any{
		"sender":    map[string]any{"id": messengerPSID},
		"recipient": map[string]any{"id": "page-id"},
		"timestamp": 2,
		"delivery":  map[string]any{"mids": []any{"mid-out"}, "watermark": 2},
	}
	fixture.deliver(t, messengerEntry(item))
	row, err := fixture.db.GetMessage("m_delivery")
	if err != nil || row == nil {
		t.Fatalf("get message: %v", err)
	}
	if got := fmt.Sprint(row["send_status"]); got != "delivered" {
		t.Fatalf("send_status = %q, want delivered", got)
	}
}
