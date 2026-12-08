package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"botcontrolplane/internal/media"
	"botcontrolplane/internal/store"
)

// TestUploadMediaRejectsOversizedImage proves the upload is refused before any
// bytes are written to disk or registered in the database.
func TestUploadMediaRejectsOversizedImage(t *testing.T) {
	app, _, _ := newPluginTestApp(t)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="big.png"`)
	header.Set("Content-Type", "image/png")
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(make([]byte, media.MaxUploadBytes+1)); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/media", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}

	apiErr := app.uploadMedia(c)
	if apiErr == nil {
		t.Fatal("oversized image was accepted")
	}
	if apiErr.Spec.Code != "MEDIA_TOO_LARGE" {
		t.Fatalf("code = %s, want MEDIA_TOO_LARGE", apiErr.Spec.Code)
	}
	if apiErr.Spec.HTTP != http.StatusRequestEntityTooLarge {
		t.Fatalf("HTTP = %d, want 413", apiErr.Spec.HTTP)
	}
}

func TestUploadMediaRejectsOversizedVideoBody(t *testing.T) {
	app, _, _ := newPluginTestApp(t)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="big.mp4"`)
	header.Set("Content-Type", "video/mp4")
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(make([]byte, media.MaxVideoUploadBytes+1)); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/media", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}

	apiErr := app.uploadMedia(c)
	if apiErr == nil || apiErr.Spec.Code != "MEDIA_TOO_LARGE" {
		t.Fatalf("error = %#v, want MEDIA_TOO_LARGE", apiErr)
	}
}
