package webhooks_test

import (
	"encoding/json"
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

func newSecurityService(t *testing.T) (string, *webhooks.Service) {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "security.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	hub := realtime.NewHub(nil)
	messages := messaging.New(db, hub, queue.New(nil), root, nil, nil)
	return root, webhooks.New(db, hub, messages, root, secrets.New(root))
}

func TestWebhookRejectsUnsignedDeliveryWhenSecretIsMissing(t *testing.T) {
	_, service := newSecurityService(t)
	payload := map[string]any{
		"instance_id": "never-started", "contact_id": "user:1", "body": "hello",
	}
	raw, _ := json.Marshal(payload)
	_, apiErr := service.Handle("zalo", "never-started", payload,
		map[string]string{"X-Zalo-JS-Secret": "guessed"}, "127.0.0.1:4444", raw)
	if apiErr == nil || apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("missing secret error = %v, want WEBHOOK_SIGNATURE_INVALID", apiErr)
	}
}

func TestZaloWebhookRequiresSharedSecret(t *testing.T) {
	root, service := newSecurityService(t)
	now := jsonx.Now()
	if _, err := service.DB.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES ('b_zalo_sec', 'Zalo', 'zalo', 'zca-js', 1, 'running', 'connected', "+
			"'zalo-sec-01', 'auth', 0, '[]', ?, ?)", now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret("zalo-sec-01", "zalo", "zalo-token"); err != nil {
		t.Fatalf("SetWebhookSecret: %v", err)
	}
	// Rebuild the service so it sees the secret immediately (the cache is only
	// populated after the first read).
	hub := realtime.NewHub(nil)
	messages := messaging.New(service.DB, hub, queue.New(nil), root, nil, nil)
	service = webhooks.New(service.DB, hub, messages, root, secretStore)

	payload := map[string]any{
		"instance_id": "zalo-sec-01", "contact_id": "user:42", "contact_name": "Khách",
		"body": "xin chào", "platform_message_id": "zalo-msg-1", "thread_type": "user",
	}
	raw, _ := json.Marshal(payload)
	if _, apiErr := service.Handle("zalo", "zalo-sec-01", payload,
		map[string]string{"X-Zalo-JS-Secret": "wrong"}, "127.0.0.1:4444", raw); apiErr == nil ||
		apiErr.Spec.Code != "WEBHOOK_SIGNATURE_INVALID" {
		t.Fatalf("wrong token error = %v, want WEBHOOK_SIGNATURE_INVALID", apiErr)
	}

	result, apiErr := service.Handle("zalo", "zalo-sec-01", payload,
		map[string]string{"X-Zalo-JS-Secret": "zalo-token"}, "127.0.0.1:4444", raw)
	if apiErr != nil {
		t.Fatalf("valid token: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if result["message_id"] == nil || jsonx.AsString(result["message_id"]) == "" {
		t.Fatalf("valid token result = %#v, want message_id", result)
	}
}

func TestZaloStickerWebhookIsIgnored(t *testing.T) {
	root, service := newSecurityService(t)
	now := jsonx.Now()
	if _, err := service.DB.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES ('b_zalo_sticker', 'Zalo', 'zalo', 'zca-js', 1, 'running', 'connected', "+
			"'zalo-sticker-01', 'auth', 0, '[]', ?, ?)", now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret("zalo-sticker-01", "zalo", "zalo-token"); err != nil {
		t.Fatalf("SetWebhookSecret: %v", err)
	}
	hub := realtime.NewHub(nil)
	messages := messaging.New(service.DB, hub, queue.New(nil), root, nil, nil)
	service = webhooks.New(service.DB, hub, messages, root, secretStore)

	payload := map[string]any{
		"instance_id": "zalo-sticker-01", "contact_id": "user:42", "contact_name": "Khách",
		"body": `{"id":42833,"catId":11752,"type":3}`, "platform_message_id": "zalo-sticker-1",
		"thread_type": "user",
	}
	raw, _ := json.Marshal(payload)
	result, apiErr := service.Handle("zalo", "zalo-sticker-01", payload,
		map[string]string{"X-Zalo-JS-Secret": "zalo-token"}, "127.0.0.1:4444", raw)
	if apiErr != nil {
		t.Fatalf("sticker webhook: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if result["status"] != "ignored" || result["reason"] != "sticker" {
		t.Fatalf("sticker result = %#v, want ignored/sticker", result)
	}
	count, err := service.DB.Count("SELECT COUNT(*) AS c FROM messages WHERE platform_message_id = ?", "zalo-sticker-1")
	if err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if count != 0 {
		t.Fatalf("sticker rows stored = %d, want 0", count)
	}
}

func TestZaloGroupWebhookIsIgnored(t *testing.T) {
	root, service := newSecurityService(t)
	now := jsonx.Now()
	if _, err := service.DB.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES ('b_zalo_group', 'Zalo', 'zalo', 'zca-js', 1, 'running', 'connected', "+
			"'zalo-group-01', 'auth', 0, '[]', ?, ?)", now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret("zalo-group-01", "zalo", "zalo-token"); err != nil {
		t.Fatalf("SetWebhookSecret: %v", err)
	}
	hub := realtime.NewHub(nil)
	messages := messaging.New(service.DB, hub, queue.New(nil), root, nil, nil)
	service = webhooks.New(service.DB, hub, messages, root, secretStore)

	payload := map[string]any{
		"instance_id": "zalo-group-01", "contact_id": "group:999", "contact_name": "Nhóm",
		"body": "giá bao nhiêu", "platform_message_id": "zalo-group-1", "thread_type": "group",
	}
	raw, _ := json.Marshal(payload)
	result, apiErr := service.Handle("zalo", "zalo-group-01", payload,
		map[string]string{"X-Zalo-JS-Secret": "zalo-token"}, "127.0.0.1:4444", raw)
	if apiErr != nil {
		t.Fatalf("group webhook: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if result["status"] != "ignored" {
		t.Fatalf("group result = %#v, want ignored", result)
	}
	count, err := service.DB.Count("SELECT COUNT(*) AS c FROM messages WHERE platform_message_id = ?", "zalo-group-1")
	if err != nil {
		t.Fatalf("count messages: %v", err)
	}
	if count != 0 {
		t.Fatalf("group rows stored = %d, want 0", count)
	}
}

func TestMessengerChallengeFailsWithoutVerifyToken(t *testing.T) {
	root, service := newSecurityService(t)
	challenge, ok := service.VerifyMessenger(map[string]string{
		"hub.mode": "subscribe", "hub.verify_token": "anything",
		"hub.challenge": "challenge-1", "instance_id": "unconfigured",
	})
	if ok || challenge != "" {
		t.Fatalf("empty verify token accepted: challenge=%q ok=%v", challenge, ok)
	}

	secretStore := secrets.New(root)
	if err := secretStore.SetWebhookSecret("page-01", "messenger", "verify-123"); err != nil {
		t.Fatal(err)
	}
	hub := realtime.NewHub(nil)
	messages := messaging.New(service.DB, hub, queue.New(nil), root, nil, nil)
	service = webhooks.New(service.DB, hub, messages, root, secretStore)
	challenge, ok = service.VerifyMessenger(map[string]string{
		"hub.mode": "subscribe", "hub.verify_token": "verify-123",
		"hub.challenge": "challenge-2", "instance_id": "page-01",
	})
	if !ok || challenge != "challenge-2" {
		t.Fatalf("correct verify token rejected: challenge=%q ok=%v", challenge, ok)
	}
}
