package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"botcontrolplane/internal/instancecfg"
)

func TestZaloBotPhotoIsSavedAsChatMedia(t *testing.T) {
	png := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "image/png")
		_, _ = writer.Write(png)
	}))
	defer server.Close()

	root := t.TempDir()
	worker := &Worker{cfg: &instancecfg.Config{BotRoot: root}}
	raw, mimeType, err := worker.downloadZaloBotPhoto(server.URL)
	if err != nil {
		t.Fatalf("download photo: %v", err)
	}
	if mimeType != "image/png" || !bytes.Equal(raw, png) {
		t.Fatalf("downloaded %q (%d bytes), want image/png", mimeType, len(raw))
	}
	name, err := worker.saveZaloBotPhoto("message-1", raw, mimeType)
	if err != nil {
		t.Fatalf("save photo: %v", err)
	}
	if name != "zalo-bot-message-1.png" {
		t.Fatalf("filename = %q", name)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "chat_media", name)); err != nil {
		t.Fatalf("saved photo missing: %v", err)
	}
}

func TestForwardZaloBotUpdateSendsPhotoAsChatMedia(t *testing.T) {
	png := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	}
	photoServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "image/png")
		_, _ = writer.Write(png)
	}))
	defer photoServer.Close()

	var forwarded map[string]any
	controlPlane := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewDecoder(request.Body).Decode(&forwarded)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"status":"ok"}`))
	}))
	defer controlPlane.Close()

	root := t.TempDir()
	worker := New(&instancecfg.Config{BotRoot: root, InstanceID: "test-zalo"}, 0)
	worker.controlPlaneURL = controlPlane.URL
	worker.forwardZaloBotUpdate(context.Background(), map[string]any{
		"event_name": "message.image.received",
		"message": map[string]any{
			"message_id": "msg-1-abc",
			"from":       map[string]any{"id": "chat-1", "display_name": "Ted", "avatar": "https://example.com/ted.jpg"},
			"chat":       map[string]any{"id": "chat-1", "chat_type": "PRIVATE"},
			"photo_url":  photoServer.URL,
			"caption":    "Ảnh sản phẩm",
		},
	}, map[string]time.Time{})

	if forwarded["contact_id"] != "user:chat-1" || forwarded["contact_name"] != "Ted" {
		t.Fatalf("forwarded contact = %v", forwarded)
	}
	if forwarded["content_type"] != "image/png" || forwarded["body"] != "Ảnh sản phẩm" {
		t.Fatalf("forwarded photo = %v", forwarded)
	}
	if forwarded["contact_avatar"] != "https://example.com/ted.jpg" {
		t.Fatalf("contact_avatar = %v", forwarded["contact_avatar"])
	}
	mediaPath, _ := forwarded["media_path"].(string)
	if mediaPath != "chat_media/zalo-bot-msg-1-abc.png" {
		t.Fatalf("media_path = %q", mediaPath)
	}
	if _, err := os.Stat(filepath.Join(root, "data", "chat_media", filepath.Base(mediaPath))); err != nil {
		t.Fatalf("forwarded photo missing: %v", err)
	}
}

func TestForwardZaloBotUpdateKeepsSeenUnmarkedUntilDelivered(t *testing.T) {
	var requests int32
	controlPlane := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		count := atomic.AddInt32(&requests, 1)
		writer.Header().Set("Content-Type", "application/json")
		if count == 1 {
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"status":"error"}`))
			return
		}
		_, _ = writer.Write([]byte(`{"status":"ok"}`))
	}))
	defer controlPlane.Close()

	worker := New(&instancecfg.Config{BotRoot: t.TempDir(), InstanceID: "test-zalo"}, 0)
	worker.controlPlaneURL = controlPlane.URL
	seen := map[string]time.Time{}
	update := map[string]any{
		"event_name": "message.text.received",
		"message": map[string]any{
			"message_id": "msg-retry-1",
			"from":       map[string]any{"id": "chat-1", "display_name": "Ted"},
			"chat":       map[string]any{"id": "chat-1", "chat_type": "PRIVATE"},
			"text":       "Xin chào",
		},
	}

	if err := worker.forwardZaloBotUpdate(context.Background(), update, seen); err == nil {
		t.Fatal("first delivery error = nil, want failure")
	}
	if _, ok := seen["msg-retry-1"]; ok {
		t.Fatal("failed delivery was marked seen")
	}
	if err := worker.forwardZaloBotUpdate(context.Background(), update, seen); err != nil {
		t.Fatalf("second delivery: %v", err)
	}
	if _, ok := seen["msg-retry-1"]; !ok {
		t.Fatal("delivered message was not marked seen")
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}
