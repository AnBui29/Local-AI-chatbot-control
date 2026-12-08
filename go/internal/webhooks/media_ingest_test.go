package webhooks_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

func TestMediaIngestJobStoresSpoolAndThenQueuesGuard(t *testing.T) {
	fixture := newMessengerFixture(t)
	spoolDir := filepath.Join(fixture.root, "data", "media_spool")
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(spoolDir, "in-test.bin")
	if err := os.WriteFile(spool, onePixelPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	status, message, err := fixture.service.Messages.IntakeInboundWithMedia(
		"messenger", messengerInstance, messengerPSID, "Khách", "", "", "image", "m-media-job",
		&store.InboundMedia{Source: "spool:" + spool, Kind: "image", MIME: "image/png"},
	)
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	messageID := jsonx.AsString(message["id"])
	payload, err := json.Marshal(map[string]any{
		"message_id": messageID, "platform": "messenger", "instance_id": messengerInstance,
		"kind": "image", "mime": "image/png", "source": "spool:" + spool,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", payload); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	message, err = fixture.db.GetMessage(messageID)
	if err != nil || message == nil {
		t.Fatalf("message: %#v/%v", message, err)
	}
	if got := jsonx.AsString(message["media_status"]); got != "ready" {
		t.Fatalf("media_status = %q", got)
	}
	ref := jsonx.AsString(message["media_ref"])
	if !strings.HasPrefix(ref, "chat_media/") {
		t.Fatalf("media_ref = %q", ref)
	}
	var topic string
	if err := fixture.db.QueryRow("SELECT topic FROM outbox WHERE dedupe_key = 'inbound:" + messageID + "'").Scan(&topic); err != nil {
		t.Fatal(err)
	}
	if topic != "inbound.guard" {
		t.Fatalf("guard topic = %q", topic)
	}
}

func TestMediaIngestSniffsBroadImageMIME(t *testing.T) {
	fixture := newMessengerFixture(t)
	spoolDir := filepath.Join(fixture.root, "data", "media_spool")
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(spoolDir, "in-broad-mime.bin")
	if err := os.WriteFile(spool, onePixelPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	status, message, err := fixture.service.Messages.IntakeInboundWithMedia(
		"messenger", messengerInstance, messengerPSID, "Khách", "", "", "image", "m-media-broad-mime",
		&store.InboundMedia{Source: "spool:" + spool, Kind: "image", MIME: "image"},
	)
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	messageID := jsonx.AsString(message["id"])
	payload, err := json.Marshal(map[string]any{
		"message_id": messageID, "platform": "messenger", "instance_id": messengerInstance,
		"kind": "image", "mime": "image", "source": "spool:" + spool,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", payload); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	message, err = fixture.db.GetMessage(messageID)
	if err != nil || message == nil {
		t.Fatalf("message: %#v/%v", message, err)
	}
	if got := jsonx.AsString(message["media_status"]); got != "ready" {
		t.Fatalf("media_status = %q, want ready", got)
	}
	if got := jsonx.AsString(message["content_type"]); got != "image/png" {
		t.Fatalf("content_type = %q, want image/png", got)
	}
}

func TestMediaIngestFailureKeepsMessageAndQueuesGuard(t *testing.T) {
	fixture := newMessengerFixture(t)
	status, message, err := fixture.service.Messages.IntakeInboundWithMedia(
		"messenger", messengerInstance, messengerPSID, "Khách", "", "", "image", "m-media-fail",
		&store.InboundMedia{Source: "spool:" + filepath.Join(fixture.root, "outside.bin"), Kind: "image", MIME: "image/png"},
	)
	if err != nil || status != "stored" {
		t.Fatalf("intake = %q/%v", status, err)
	}
	messageID := jsonx.AsString(message["id"])
	payload, err := json.Marshal(map[string]any{
		"message_id": messageID, "platform": "messenger", "instance_id": messengerInstance,
		"kind": "image", "source": "spool:" + filepath.Join(fixture.root, "outside.bin"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", payload); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	message, err = fixture.db.GetMessage(messageID)
	if err != nil || message == nil {
		t.Fatalf("message: %#v/%v", message, err)
	}
	if got := jsonx.AsString(message["media_status"]); got != "failed" {
		t.Fatalf("media_status = %q", got)
	}
	if body := jsonx.AsString(message["body"]); !strings.Contains(body, "[image]") {
		t.Fatalf("body placeholder = %q", body)
	}
	var state string
	if err := fixture.db.QueryRow("SELECT state FROM outbox WHERE dedupe_key = 'inbound:" + messageID + "'").Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Fatalf("guard state = %q", state)
	}
}

func TestMessengerWebhookACKsBeforeMediaDownload(t *testing.T) {
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		time.Sleep(1500 * time.Millisecond)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(onePixelPNG)
	}))
	defer server.Close()
	fixture := newMessengerFixture(t)
	item := map[string]any{
		"sender":    map[string]any{"id": messengerPSID},
		"recipient": map[string]any{"id": "page-id"},
		"timestamp": 1,
		"message": map[string]any{
			"mid": "mid-media-slow",
			"attachments": []any{map[string]any{
				"type":    "image",
				"payload": map[string]any{"url": server.URL + "/slow.jpg", "mime_type": "image/jpeg"},
			}},
		},
	}
	start := time.Now()
	fixture.deliver(t, messengerEntry(item))
	if elapsed := time.Since(start); elapsed > 900*time.Millisecond {
		t.Fatalf("webhook waited for media: %v", elapsed)
	}
	conversation, _ := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	rows, err := fixture.db.Query("SELECT media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 || jsonx.AsString(rows[0]["media_status"]) != "pending" {
		t.Fatalf("rows = %v/%v", rows, err)
	}
	select {
	case <-started:
		t.Fatal("media server was called inside the webhook")
	case <-time.After(100 * time.Millisecond):
	}
}
