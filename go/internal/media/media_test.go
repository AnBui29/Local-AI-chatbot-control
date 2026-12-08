package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testImage(width, height int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / max(1, width-1)),
				G: uint8((y * 255) / max(1, height-1)),
				B: uint8((x ^ y) & 0xFF),
				A: 255,
			})
		}
	}
	return img
}

func encodeTestJPEG(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestProcessSniffsGenericImageMediaType(t *testing.T) {
	root := t.TempDir()
	raw := encodeTestJPEG(t, testImage(32, 24), 80)
	stored, err := Process(root, raw, "image", DefaultOptions())
	if err != nil {
		t.Fatalf("Process with generic image media type: %v", err)
	}
	if stored.ContentType != "image/jpeg" {
		t.Fatalf("ContentType = %q, want image/jpeg", stored.ContentType)
	}
	if stored.MediaRef == "" || stored.MediaPreviewRef == "" {
		t.Fatalf("missing refs: %#v", stored)
	}
	if _, statErr := os.Stat(Resolve(root, stored.MediaRef)); statErr != nil {
		t.Fatalf("display file missing: %v", statErr)
	}
}

func TestProcessSniffsGenericWebPMediaType(t *testing.T) {
	root := t.TempDir()
	raw := []byte("RIFF\x24\x00\x00\x00WEBPVP8 " + strings.Repeat("x", 32))
	stored, err := Process(root, raw, "image", DefaultOptions())
	if err != nil {
		t.Fatalf("Process generic WebP: %v", err)
	}
	if stored.ContentType != "image/webp" {
		t.Fatalf("ContentType = %q, want image/webp", stored.ContentType)
	}
	if !stored.Passthrough {
		t.Fatal("expected WebP passthrough")
	}
}

func TestFitEdgeLongestSide(t *testing.T) {
	cases := []struct {
		w, h, edge, wantW, wantH int
	}{
		{4000, 3000, 1600, 1600, 1200},
		{3000, 4000, 1600, 1200, 1600},
		{4000, 1000, 1600, 1600, 400},
		{800, 600, 2048, 800, 600},
		{1000, 1000, 720, 720, 720},
	}
	for _, tc := range cases {
		gotW, gotH := fitEdge(tc.w, tc.h, tc.edge)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Errorf("fitEdge(%d,%d,%d) = %dx%d, want %dx%d", tc.w, tc.h, tc.edge, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
}

func TestApplyOrientationRotate90(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 3))
	colors := []color.NRGBA{
		{1, 0, 0, 255}, {2, 0, 0, 255},
		{3, 0, 0, 255}, {4, 0, 0, 255},
		{5, 0, 0, 255}, {6, 0, 0, 255},
	}
	for y := 0; y < 3; y++ {
		for x := 0; x < 2; x++ {
			src.SetNRGBA(x, y, colors[y*2+x])
		}
	}
	got := applyOrientation(src, 6)
	if got.Bounds().Dx() != 3 || got.Bounds().Dy() != 2 {
		t.Fatalf("size = %dx%d, want 3x2", got.Bounds().Dx(), got.Bounds().Dy())
	}
	// 90Â° clockwise: dst(0,0) is the bottom-left source pixel.
	if pixel := got.NRGBAAt(0, 0); pixel.R != 5 {
		t.Fatalf("dst(0,0).R = %d, want 5", pixel.R)
	}
	if pixel := got.NRGBAAt(2, 1); pixel.R != 2 {
		t.Fatalf("dst(2,1).R = %d, want 2", pixel.R)
	}
}

func TestSaveBytesDerivativesAndDedupe(t *testing.T) {
	root := t.TempDir()
	raw := encodeTestJPEG(t, testImage(3000, 2000), 95)
	first, err := SaveBytes(root, raw, "image/jpeg")
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if !strings.HasSuffix(first.MediaRef, "/display.jpg") {
		t.Fatalf("media_ref = %q", first.MediaRef)
	}
	if !strings.HasSuffix(first.MediaPreviewRef, "/thumb.jpg") {
		t.Fatalf("preview = %q", first.MediaPreviewRef)
	}
	if !strings.HasSuffix(first.MediaSendRef, "/send.jpg") {
		t.Fatalf("send_ref = %q", first.MediaSendRef)
	}
	if first.Width != 1600 || first.Height != 1067 {
		t.Fatalf("display = %dx%d, want 1600x1067", first.Width, first.Height)
	}
	if first.SendWidth > 1280 || first.SendHeight > 1280 {
		t.Fatalf("send = %dx%d exceeds 1280", first.SendWidth, first.SendHeight)
	}
	if first.SendSize == 0 || int64(first.SendSize) > 1536*1024 {
		t.Fatalf("send size = %d, want <= 1.5MB", first.SendSize)
	}
	if first.PreviewSize == 0 {
		t.Fatal("thumb size = 0")
	}
	dir := filepath.Dir(Resolve(root, first.MediaRef))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "original") {
			t.Fatalf("original file was retained: %s", entry.Name())
		}
	}
	second, err := SaveBytes(root, raw, "image/jpeg")
	if err != nil {
		t.Fatalf("SaveBytes second: %v", err)
	}
	if second.MediaRef != first.MediaRef || second.SHA256 != first.SHA256 {
		t.Fatalf("dedupe refs differ: %+v vs %+v", second, first)
	}
	if second.Size == 0 || second.SendSize == 0 || second.PreviewSize == 0 {
		t.Fatalf("cached sizes not filled: %+v", second)
	}
}

func TestSaveBytesPortraitLongEdge(t *testing.T) {
	root := t.TempDir()
	raw := encodeTestJPEG(t, testImage(1200, 3000), 90)
	stored, err := SaveBytes(root, raw, "image/jpeg")
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if stored.Width != 640 || stored.Height != 1600 {
		t.Fatalf("display = %dx%d, want 640x1600", stored.Width, stored.Height)
	}
	if stored.SendWidth != 512 || stored.SendHeight != 1280 {
		t.Fatalf("send = %dx%d, want 512x1280", stored.SendWidth, stored.SendHeight)
	}
}

func TestPassthroughWebP(t *testing.T) {
	root := t.TempDir()
	raw := []byte("RIFF\x24\x00\x00\x00WEBPVP8 " + strings.Repeat("x", 32))
	stored, err := SaveBytes(root, raw, "image/webp")
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if !stored.Passthrough {
		t.Fatal("expected passthrough for WebP")
	}
	if !strings.HasSuffix(stored.MediaRef, "/display.webp") {
		t.Fatalf("media_ref = %q", stored.MediaRef)
	}
}

func TestEnsureSendFileCompressesLegacy(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "chat_media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := encodeTestJPEG(t, testImage(3000, 2000), 95)
	legacy := filepath.Join(dir, "legacy.jpg")
	if err := os.WriteFile(legacy, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	path, contentType, err := EnsureSendFile(root, "chat_media/legacy.jpg", 256*1024)
	if err != nil {
		t.Fatalf("EnsureSendFile: %v", err)
	}
	if contentType != "image/jpeg" {
		t.Fatalf("content type = %q", contentType)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() > 256*1024 {
		t.Fatalf("compressed size = %d, want <= 256KB", info.Size())
	}
}

func TestTIFFOrientation(t *testing.T) {
	// Little-endian TIFF header with one IFD entry (tag 0x0112, SHORT, value 6).
	tiff := make([]byte, 8+2+12+4)
	copy(tiff[:2], "II")
	binary.LittleEndian.PutUint16(tiff[2:4], 42)
	binary.LittleEndian.PutUint32(tiff[4:8], 8)
	binary.LittleEndian.PutUint16(tiff[8:10], 1)
	binary.LittleEndian.PutUint16(tiff[10:12], 0x0112)
	binary.LittleEndian.PutUint16(tiff[12:14], 3)
	binary.LittleEndian.PutUint32(tiff[14:18], 1)
	binary.LittleEndian.PutUint16(tiff[18:20], 6)
	if got := tiffOrientation(tiff); got != 6 {
		t.Fatalf("orientation = %d, want 6", got)
	}
}
