package webhooks_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
)

var onePixelPNG, _ = base64.StdEncoding.DecodeString(
	"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")

func TestWebhookIngestsMediaPath(t *testing.T) {
	fixture := newMessengerFixture(t)
	dir := filepath.Join(fixture.root, "data", "chat_media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "zalo-in-test.png"
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, onePixelPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.deliver(t, map[string]any{
		"contact_id":          messengerPSID,
		"platform_message_id": "m-media-path",
		"body":                "",
		"content_type":        "image/png",
		"media_path":          "chat_media/" + name,
	})
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation: %v", err)
	}
	rows, err := fixture.db.Query("SELECT id, content_type, media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v, err = %v", rows, err)
	}
	if got := jsonx.AsString(rows[0]["media_status"]); got != "pending" {
		t.Fatalf("media_status = %q, want pending", got)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("temporary upload was not removed: %v", err)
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
		t.Fatalf("rows after media = %v, err = %v", rows, err)
	}
	if ref := jsonx.AsString(rows[0]["media_ref"]); !strings.HasPrefix(ref, "chat_media/") {
		t.Fatalf("media_ref = %q", ref)
	}
	if got := jsonx.AsString(rows[0]["content_type"]); !strings.HasPrefix(got, "image/") {
		t.Fatalf("content_type = %q", got)
	}
	if got := jsonx.AsString(rows[0]["media_status"]); got != "ready" {
		t.Fatalf("media_status = %q, want ready", got)
	}
}

func TestWebhookIngestsLegacyBotMediaPath(t *testing.T) {
	fixture := newMessengerFixture(t)
	dir := filepath.Join(fixture.root, "data", "bots", messengerInstance, "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "zalo-in-legacy.png"
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, onePixelPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.deliver(t, map[string]any{
		"contact_id":          messengerPSID,
		"platform_message_id": "m-legacy-media-path",
		"body":                "[Image] [image]",
		"content_type":        "image/png",
		"media_path":          "chat_media/" + name,
	})
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation: %v", err)
	}
	rows, err := fixture.db.Query("SELECT id, body, content_type, media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v, err = %v", rows, err)
	}
	if got := jsonx.AsString(rows[0]["media_status"]); got != "pending" {
		t.Fatalf("media_status = %q, want pending", got)
	}
	if got := jsonx.AsString(rows[0]["body"]); got != "" {
		t.Fatalf("body = %q, want the generic label stripped", got)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("legacy media file was not removed: %v", err)
	}
	var payload string
	if err := fixture.db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'media.ingest'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", []byte(payload)); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	var mediaRef, status, contentType string
	if err := fixture.db.QueryRow("SELECT media_ref, media_status, content_type FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"])).Scan(&mediaRef, &status, &contentType); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mediaRef, "chat_media/") || status != "ready" || !strings.HasPrefix(contentType, "image/") {
		t.Fatalf("media_ref/status/content_type = %q/%q/%q", mediaRef, status, contentType)
	}
}

func TestZaloWebhookIngestsLegacyBotMediaPath(t *testing.T) {
	fixture := newMessengerFixture(t)
	now := jsonx.Now()
	if _, err := fixture.db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES ('b_zalo_01', 'Zalo', 'zalo', 'zca-js', 1, 'running', 'connected', 'zalo-01', 'auth', 5010, '[]', ?, ?)",
		now, now,
	); err != nil {
		t.Fatalf("insert zalo bot: %v", err)
	}
	if err := fixture.service.Secrets.SetWebhookSecret("zalo-01", "zalo", "zalo-secret"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(fixture.root, "data", "bots", "zalo-01", "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "zalo-in-real-route.png"
	if err := os.WriteFile(filepath.Join(dir, name), onePixelPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"instance_id":         "zalo-01",
		"contact_id":          "user:123",
		"contact_name":        "Khách",
		"body":                "[Image] [image]",
		"platform_message_id": "zmid-media-1",
		"content_type":        "image/png",
		"media_path":          "chat_media/" + name,
		"thread_type":         "user",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	result, apiErr := fixture.service.Handle("zalo", "zalo-01", payload,
		map[string]string{"X-Zalo-JS-Secret": "zalo-secret"}, "", raw)
	if apiErr != nil {
		t.Fatalf("Handle: %v", apiErr)
	}
	if result["status"] != "stored" {
		t.Fatalf("status = %v", result["status"])
	}
	conversation, err := fixture.db.GetConversationByContact("b_zalo_01", "user:123")
	if err != nil || conversation == nil {
		t.Fatalf("conversation: %v", err)
	}
	rows, err := fixture.db.Query("SELECT id, body, content_type, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v, err = %v", rows, err)
	}
	if got := jsonx.AsString(rows[0]["body"]); got != "" {
		t.Fatalf("body = %q, want the generic label stripped", got)
	}
	if got := jsonx.AsString(rows[0]["content_type"]); got != "image" {
		t.Fatalf("content_type = %q, want image", got)
	}
	if got := jsonx.AsString(rows[0]["media_status"]); got != "pending" {
		t.Fatalf("media_status = %q, want pending", got)
	}
	var jobPayload string
	if err := fixture.db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'media.ingest'").Scan(&jobPayload); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", []byte(jobPayload)); err != nil {
		t.Fatalf("HandleMediaJob: %v", err)
	}
	var mediaRef, status, contentType string
	if err := fixture.db.QueryRow("SELECT media_ref, media_status, content_type FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"])).Scan(&mediaRef, &status, &contentType); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mediaRef, "chat_media/") || status != "ready" || !strings.HasPrefix(contentType, "image/") {
		t.Fatalf("media_ref/status/content_type = %q/%q/%q", mediaRef, status, contentType)
	}
}

func TestWebhookMediaDataIsSpooledBeforeIntake(t *testing.T) {
	fixture := newMessengerFixture(t)
	fixture.deliver(t, map[string]any{
		"contact_id":          messengerPSID,
		"platform_message_id": "m-media-data",
		"body":                "",
		"content_type":        "image/png",
		"media_data":          "data:image/png;base64," + base64.StdEncoding.EncodeToString(onePixelPNG),
	})
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation: %v", err)
	}
	rows, err := fixture.db.Query("SELECT media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if err != nil || len(rows) != 1 || jsonx.AsString(rows[0]["media_status"]) != "pending" {
		t.Fatalf("rows = %v/%v", rows, err)
	}
	var payload string
	if err := fixture.db.QueryRow("SELECT payload_json FROM outbox WHERE topic = 'media.ingest'").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.HandleMediaJob("media.ingest", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	var mediaRef, status string
	if err := fixture.db.QueryRow("SELECT media_ref, media_status FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"])).Scan(&mediaRef, &status); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mediaRef, "chat_media/") || status != "ready" {
		t.Fatalf("media_ref/status = %q/%q", mediaRef, status)
	}
}

func TestWebhookMediaPathP95Under100ms(t *testing.T) {
	fixture := newMessengerFixture(t)
	dir := filepath.Join(fixture.root, "data", "chat_media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	durations := make([]time.Duration, 0, 20)
	for index := 0; index < 20; index++ {
		name := fmt.Sprintf("p95-%d.png", index)
		if err := os.WriteFile(filepath.Join(dir, name), onePixelPNG, 0o644); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		fixture.deliver(t, map[string]any{
			"contact_id":          messengerPSID,
			"platform_message_id": fmt.Sprintf("m-p95-%d", index),
			"content_type":        "image/png",
			"media_path":          "chat_media/" + name,
		})
		durations = append(durations, time.Since(started))
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p95 := durations[len(durations)*95/100]
	t.Logf("webhook media p95 = %s over %d requests", p95, len(durations))
	if p95 > 100*time.Millisecond {
		t.Fatalf("p95 = %s, want <100ms", p95)
	}
}

func TestWebhookRejectsMediaPathTraversal(t *testing.T) {
	fixture := newMessengerFixture(t)
	dir := filepath.Join(fixture.root, "data", "chat_media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(fixture.root, "data", "evil.png")
	if err := os.WriteFile(outside, onePixelPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.deliver(t, map[string]any{
		"contact_id":          messengerPSID,
		"platform_message_id": "m-traversal",
		"body":                "ảnh",
		"content_type":        "image/png",
		"media_path":          "chat_media/../evil.png",
	})
	conversation, _ := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	rows, _ := fixture.db.Query("SELECT media_ref FROM messages WHERE conversation_id = ?",
		jsonx.AsString(conversation["id"]))
	if len(rows) != 1 || jsonx.AsString(rows[0]["media_ref"]) != "" {
		t.Fatalf("traversal was accepted: %v", rows)
	}
}
