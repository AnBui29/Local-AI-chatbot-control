package webhooks

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/canonical"
)

func TestSpoolCanonicalMediaZaloDataIsStable(t *testing.T) {
	service := &Service{BotRoot: t.TempDir()}
	raw := []byte("not-a-real-png")
	part := canonical.Part{
		Kind:     canonical.PartImage,
		MediaRef: "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw),
		MIME:     "image/png",
	}
	source, kind, mime, err := service.spoolCanonicalMedia("zalo", "z1", canonical.Event{}, part)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "image" || mime != "image/png" || !strings.HasPrefix(source, "spool:") {
		t.Fatalf("source/kind/mime = %q/%q/%q", source, kind, mime)
	}
	path := strings.TrimPrefix(source, "spool:")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("spool file: %v", err)
	}
	if string(got) != string(raw) {
		t.Fatalf("spool bytes = %q", got)
	}
}

func TestPreferredMediaMIMEUsesDownloadedTypeForBroadWebhookValue(t *testing.T) {
	cases := []struct{ declared, downloaded, want string }{
		{"image", "image/jpeg", "image/jpeg"},
		{"", "image/png", "image/png"},
		{"application/octet-stream", "image/gif", "image/gif"},
		{"image/webp", "image/jpeg", "image/webp"},
		{"image", "", "image"},
	}
	for _, testCase := range cases {
		if got := preferredMediaMIME(testCase.declared, testCase.downloaded); got != testCase.want {
			t.Fatalf("preferredMediaMIME(%q, %q) = %q, want %q",
				testCase.declared, testCase.downloaded, got, testCase.want)
		}
	}
}

func TestSpoolCanonicalMediaZaloReadsLegacyBotMedia(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "bots", "z1", "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := []byte("\xff\xd8\xff\xe0JFIF legacy image")
	if err := os.WriteFile(filepath.Join(dir, "zalo-in-legacy.jpg"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	service := &Service{BotRoot: root}
	part := canonical.Part{
		Kind:     canonical.PartImage,
		MediaRef: "chat_media/zalo-in-legacy.jpg",
		MIME:     "image/jpeg",
	}
	source, kind, mime, err := service.spoolCanonicalMedia("zalo", "z1", canonical.Event{}, part)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "image" || mime != "image/jpeg" || !strings.HasPrefix(source, "spool:") {
		t.Fatalf("source/kind/mime = %q/%q/%q", source, kind, mime)
	}
	got, err := os.ReadFile(strings.TrimPrefix(source, "spool:"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(raw) {
		t.Fatalf("spooled bytes differ: %q", got)
	}
}

func TestStripGenericMediaPlaceholders(t *testing.T) {
	cases := []struct{ body, want string }{
		{"[Image] [image]", ""},
		{"[image]", ""},
		{"[Video] [video]", ""},
		{"ảnh đẹp", "ảnh đẹp"},
		{"[Image] ảnh đẹp", "[Image] ảnh đẹp"},
		{"", ""},
	}
	for _, testCase := range cases {
		if got := stripGenericMediaPlaceholders(testCase.body); got != testCase.want {
			t.Fatalf("stripGenericMediaPlaceholders(%q) = %q, want %q", testCase.body, got, testCase.want)
		}
	}
}

func TestSpoolCanonicalMediaRejectsUnsafePaths(t *testing.T) {
	service := &Service{BotRoot: t.TempDir()}
	part := canonical.Part{Kind: canonical.PartImage, MediaRef: "chat_media/../evil.png", MIME: "image/png"}
	if _, _, _, err := service.spoolCanonicalMedia("zalo", "z1", canonical.Event{}, part); err == nil {
		t.Fatal("path traversal was accepted")
	}
	urlPart := canonical.Part{Kind: canonical.PartImage, MediaRef: "file:///etc/passwd", MIME: "image/png"}
	if _, _, _, err := service.spoolCanonicalMedia("messenger", "m1", canonical.Event{}, urlPart); err == nil {
		t.Fatal("non-http URL was accepted")
	}
}
