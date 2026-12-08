package ai

// Part 4 (goal step 4): vision input blocks, ported from brain/vision.py.
// Customer images stored under data/chat_media are normalised to JPEG (max
// 1280px) and passed to the Responses API as input_image blocks.

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"strings"

	"botcontrolplane/internal/media"
	"botcontrolplane/internal/store"
)

const (
	visionMaxSourceBytes = 12 * 1024 * 1024
	visionMaxEdge        = 1024
	visionJPEGQuality    = 75
	visionFallbackBytes  = 4 * 1024 * 1024
)

// collectVisionImages returns input_image blocks for at most maxImages inbound
// customer images that still exist on disk.
func (b *Brain) collectVisionImages(botRoot string, messages []store.Row, maxImages int, detail string) []map[string]any {
	if maxImages < 1 {
		maxImages = 2
	}
	if maxImages > 4 {
		maxImages = 4
	}
	if detail != "high" && detail != "low" {
		detail = "auto"
	}
	selected := []map[string]any{}
	for _, message := range messages {
		if asString(message["direction"]) != "inbound" {
			continue
		}
		contentType := strings.ToLower(strings.TrimSpace(strings.SplitN(asString(message["content_type"]), ";", 2)[0]))
		if contentType != "image" && contentType != "sticker" && !strings.HasPrefix(contentType, "image/") {
			continue
		}
		reference := strings.TrimSpace(asString(message["media_ref"]))
		if reference == "" || !strings.HasPrefix(strings.ReplaceAll(reference, "\\", "/"), "chat_media/") {
			continue
		}
		path := media.Resolve(botRoot, reference)
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) == 0 || len(raw) > visionMaxSourceBytes {
			continue
		}
		dataURL, mime := imageDataURL(raw)
		if dataURL == "" {
			continue
		}
		label := "Ảnh khách gửi:"
		if mime == "image/gif" {
			label = "GIF khách gửi (khung hình đầu):"
		}
		selected = append(selected, map[string]any{
			"message_id": asString(message["id"]),
			"data_url":   dataURL,
			"mime":       mime,
			"detail":     detail,
			"label":      label,
		})
	}
	if len(selected) > maxImages {
		selected = selected[len(selected)-maxImages:]
	}
	return selected
}

// visionInput wraps the prompt plus image blocks into the Responses input shape.
func visionInput(prompt string, images []map[string]any) any {
	if len(images) == 0 {
		return prompt
	}
	content := []any{map[string]any{"type": "input_text", "text": prompt}}
	for _, image := range images {
		content = append(content, map[string]any{"type": "input_text", "text": asString(image["label"])})
		content = append(content, map[string]any{
			"type": "input_image", "image_url": asString(image["data_url"]), "detail": asString(image["detail"]),
		})
	}
	return []any{map[string]any{"role": "user", "content": content}}
}

func imageDataURL(raw []byte) (string, string) {
	if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		img = resizeNearest(img, visionMaxEdge)
		var buffer bytes.Buffer
		if jpeg.Encode(&buffer, img, &jpeg.Options{Quality: visionJPEGQuality}) == nil {
			return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buffer.Bytes()), "image/jpeg"
		}
	}
	// Fallback: pass the original bytes when they are a supported, small image.
	if len(raw) > visionFallbackBytes {
		return "", ""
	}
	mime := strings.SplitN(http.DetectContentType(raw), ";", 2)[0]
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), mime
	}
	return "", ""
}

// resizeNearest shrinks an image to maxEdge on its longest side. Nearest-neighbour
// avoids a golang.org/x/image dependency; the model only needs the picture.
func resizeNearest(src image.Image, maxEdge int) image.Image {
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return src
	}
	if width <= maxEdge && height <= maxEdge {
		return src
	}
	scaleW := float64(maxEdge) / float64(width)
	scaleH := float64(maxEdge) / float64(height)
	scale := scaleW
	if scaleH < scale {
		scale = scaleH
	}
	newW := int(float64(width) * scale)
	newH := int(float64(height) * scale)
	if newW < 1 {
		newW = 1
	}
	if newH < 1 {
		newH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	for y := 0; y < newH; y++ {
		sourceY := bounds.Min.Y + y*height/newH
		for x := 0; x < newW; x++ {
			sourceX := bounds.Min.X + x*width/newW
			dst.Set(x, y, src.At(sourceX, sourceY))
		}
	}
	return dst
}
