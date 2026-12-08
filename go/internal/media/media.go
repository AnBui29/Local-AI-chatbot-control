// Package media stores chat attachments under data/chat_media.
//
// Every raster image is normalised once and stored as content-addressed
// derivatives: display (high quality for the web UI), send (optimised for the
// platform) and thumb (lists). The uploaded original is discarded unless
// Options.KeepOriginal is set.
package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"botcontrolplane/internal/jsonx"
)

const MaxUploadBytes = 12 * 1024 * 1024

// MaxVideoUploadBytes bounds non-image attachments (video/audio/pdf) before
// transcoding. Images are capped at MaxUploadBytes by SaveBytes.
const MaxVideoUploadBytes = 64 * 1024 * 1024

// MaxServeBytes caps a single media response. Media streams are excluded from
// the global in-flight pool, so without a size cap one valid ticket could pin a
// connection for a very long time.
const MaxServeBytes = 64 * 1024 * 1024

var allowedMIME = map[string]string{
	"image/jpeg": ".jpg",
	"image/jpg":  ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// Options controls the derivative sizes. The zero value is replaced by
// DefaultOptions so callers can keep using SaveBytes with sensible defaults.
type Options struct {
	DisplayEdge    int
	SendEdge       int
	ThumbEdge      int
	DisplayQuality int
	SendQuality    int
	ThumbQuality   int
	SendMaxBytes   int64
	MaxPixels      int
	KeepOriginal   bool
}

func DefaultOptions() Options {
	return Options{
		DisplayEdge:    1600,
		SendEdge:       1280,
		ThumbEdge:      480,
		DisplayQuality: 90,
		SendQuality:    80,
		ThumbQuality:   72,
		SendMaxBytes:   1536 * 1024,
		MaxPixels:      40_000_000,
	}
}

func normalizeOptions(options Options) Options {
	defaults := DefaultOptions()
	if options.DisplayEdge <= 0 {
		options.DisplayEdge = defaults.DisplayEdge
	}
	if options.SendEdge <= 0 {
		options.SendEdge = defaults.SendEdge
	}
	if options.ThumbEdge <= 0 {
		options.ThumbEdge = defaults.ThumbEdge
	}
	if options.DisplayQuality <= 0 || options.DisplayQuality > 100 {
		options.DisplayQuality = defaults.DisplayQuality
	}
	if options.SendQuality <= 0 || options.SendQuality > 100 {
		options.SendQuality = defaults.SendQuality
	}
	if options.ThumbQuality <= 0 || options.ThumbQuality > 100 {
		options.ThumbQuality = defaults.ThumbQuality
	}
	if options.SendMaxBytes <= 0 {
		options.SendMaxBytes = defaults.SendMaxBytes
	}
	if options.MaxPixels <= 0 {
		options.MaxPixels = defaults.MaxPixels
	}
	return options
}

type Stored struct {
	MediaRef        string `json:"media_ref"`         // display derivative (UI)
	MediaPreviewRef string `json:"media_preview_ref"` // thumbnail
	MediaSendRef    string `json:"media_send_ref"`    // derivative for platforms
	ContentType     string `json:"content_type"`
	Size            int    `json:"size"`         // display bytes
	PreviewSize     int    `json:"preview_size"` // thumb bytes
	SendSize        int    `json:"send_size"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	SendWidth       int    `json:"send_width"`
	SendHeight      int    `json:"send_height"`
	SHA256          string `json:"sha256"`
	Passthrough     bool   `json:"passthrough"`
}

type meta struct {
	ContentType string `json:"content_type"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SendWidth   int    `json:"send_width"`
	SendHeight  int    `json:"send_height"`
	SHA256      string `json:"sha256"`
	Passthrough bool   `json:"passthrough"`
	DisplayName string `json:"display_name"`
	SendName    string `json:"send_name"`
	ThumbName   string `json:"thumb_name"`
}

var hashLocks sync.Map

func lockHash(sum string) func() {
	value, _ := hashLocks.LoadOrStore(sum, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func Root(botRoot string) string {
	return filepath.Join(botRoot, "data", "chat_media")
}

// SaveBytes validates and writes derivatives with the default options.
func SaveBytes(botRoot string, raw []byte, contentType string) (Stored, error) {
	return Process(botRoot, raw, contentType, DefaultOptions())
}

// Process stores one image and returns references for the display, send and
// thumbnail variants. Repeated uploads of the same bytes reuse the folder.
func Process(botRoot string, raw []byte, contentType string, options Options) (Stored, error) {
	options = normalizeOptions(options)
	contentType = normalizeContentType(raw, contentType)
	extension, allowed := allowedMIME[contentType]
	if !allowed {
		return Stored{}, errors.New("Chỉ hỗ trợ ảnh JPG, PNG, GIF và WebP.")
	}
	if len(raw) == 0 || len(raw) > MaxUploadBytes {
		return Stored{}, errors.New("Ảnh phải nhỏ hơn hoặc bằng 12 MB.")
	}

	digest := sha256.Sum256(raw)
	sum := hex.EncodeToString(digest[:])
	unlock := lockHash(sum)
	defer unlock()

	dir := filepath.Join(Root(botRoot), sum[:2], sum)
	if cached, ok := readCached(botRoot, dir, sum); ok {
		return cached, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Stored{}, err
	}

	config, format, configErr := image.DecodeConfig(bytes.NewReader(raw))
	if configErr != nil {
		return storePassthrough(botRoot, dir, sum, raw, extension, contentType)
	}
	if config.Width <= 0 || config.Height <= 0 {
		return Stored{}, errors.New("Ảnh không hợp lệ.")
	}
	if config.Width*config.Height > options.MaxPixels {
		return Stored{}, errors.New("Ảnh có độ phân giải quá lớn (tối đa 40 MP).")
	}

	// GIF can be animated; re-encoding would drop frames. Pass it through and
	// only derive a thumbnail from the first frame.
	if format == "gif" {
		return storeAnimated(botRoot, dir, sum, raw, extension, contentType, config.Width, config.Height, options)
	}

	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return storePassthrough(botRoot, dir, sum, raw, extension, contentType)
	}
	upright := applyOrientation(decoded, exifOrientation(raw))
	width, height := upright.Bounds().Dx(), upright.Bounds().Dy()

	displayWidth, displayHeight := fitEdge(width, height, options.DisplayEdge)
	displayImage := resizeNRGBA(upright, displayWidth, displayHeight)
	var displayBytes []byte
	displayExt := ".jpg"
	displayType := "image/jpeg"
	if hasAlpha(upright) {
		displayBytes, err = encodePNG(displayImage)
		displayExt = ".png"
		displayType = "image/png"
	} else {
		displayBytes, err = encodeJPEG(displayImage, options.DisplayQuality)
	}
	if err != nil {
		return Stored{}, err
	}

	sendBytes, sendWidth, sendHeight, err := encodeSend(upright, options)
	if err != nil {
		return Stored{}, err
	}
	thumbWidth, thumbHeight := fitEdge(width, height, options.ThumbEdge)
	thumbImage := resizeNRGBA(upright, thumbWidth, thumbHeight)
	thumbBytes, err := encodeJPEG(thumbImage, options.ThumbQuality)
	if err != nil {
		return Stored{}, err
	}

	displayName := "display" + displayExt
	sendName := "send.jpg"
	thumbName := "thumb.jpg"
	if err := writeAtomic(filepath.Join(dir, displayName), displayBytes); err != nil {
		return Stored{}, err
	}
	if err := writeAtomic(filepath.Join(dir, sendName), sendBytes); err != nil {
		return Stored{}, err
	}
	if err := writeAtomic(filepath.Join(dir, thumbName), thumbBytes); err != nil {
		return Stored{}, err
	}
	if options.KeepOriginal {
		_ = writeAtomic(filepath.Join(dir, "original"+extension), raw)
	}
	record := meta{
		ContentType: displayType, Width: displayWidth, Height: displayHeight,
		SendWidth: sendWidth, SendHeight: sendHeight, SHA256: sum,
		DisplayName: displayName, SendName: sendName, ThumbName: thumbName,
	}
	if err := writeMeta(dir, record); err != nil {
		return Stored{}, err
	}
	return storedFromMeta(botRoot, sum[:2], sum, record, displayBytes, thumbBytes, sendBytes), nil
}

func encodeSend(upright *image.NRGBA, options Options) ([]byte, int, int, error) {
	width, height := upright.Bounds().Dx(), upright.Bounds().Dy()
	fits := func(edge int) (int, int) { return fitEdge(width, height, edge) }
	sendWidth, sendHeight := fits(options.SendEdge)
	imageToSend := resizeNRGBA(upright, sendWidth, sendHeight)
	data, err := encodeJPEG(imageToSend, options.SendQuality)
	if err != nil {
		return nil, 0, 0, err
	}
	// Progressive fallback: quality first, then dimensions. WhatsApp and Zalo
	// both re-encode, so a smaller-but-clean image beats a huge upload.
	if int64(len(data)) > options.SendMaxBytes {
		data, err = encodeJPEG(imageToSend, 72)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	if int64(len(data)) > options.SendMaxBytes {
		sendWidth, sendHeight = fits(1280)
		imageToSend = resizeNRGBA(upright, sendWidth, sendHeight)
		data, err = encodeJPEG(imageToSend, 78)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	if int64(len(data)) > options.SendMaxBytes {
		data, err = encodeJPEG(imageToSend, 65)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	return data, sendWidth, sendHeight, nil
}

func storeAnimated(botRoot, dir, sum string, raw []byte, extension, contentType string, width, height int, options Options) (Stored, error) {
	displayName := "display" + extension
	sendName := "send" + extension
	if err := writeAtomic(filepath.Join(dir, displayName), raw); err != nil {
		return Stored{}, err
	}
	if err := writeAtomic(filepath.Join(dir, sendName), raw); err != nil {
		return Stored{}, err
	}
	thumbName := ""
	thumbBytes := []byte(nil)
	if decoded, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		upright := applyOrientation(decoded, 1)
		tw, th := fitEdge(width, height, options.ThumbEdge)
		thumbBytes, err = encodeJPEG(resizeNRGBA(upright, tw, th), options.ThumbQuality)
		if err == nil {
			thumbName = "thumb.jpg"
			if err := writeAtomic(filepath.Join(dir, thumbName), thumbBytes); err != nil {
				return Stored{}, err
			}
		}
	}
	record := meta{
		ContentType: contentType, Width: width, Height: height,
		SendWidth: width, SendHeight: height, SHA256: sum,
		DisplayName: displayName, SendName: sendName, ThumbName: thumbName,
	}
	if err := writeMeta(dir, record); err != nil {
		return Stored{}, err
	}
	return storedFromMeta(botRoot, sum[:2], sum, record, raw, thumbBytes, raw), nil
}

func storePassthrough(botRoot, dir, sum string, raw []byte, extension, contentType string) (Stored, error) {
	displayName := "display" + extension
	sendName := "send" + extension
	if err := writeAtomic(filepath.Join(dir, displayName), raw); err != nil {
		return Stored{}, err
	}
	if err := writeAtomic(filepath.Join(dir, sendName), raw); err != nil {
		return Stored{}, err
	}
	if contentType == "image/webp" {
		// The standard library cannot decode WebP; keep the bytes and let the
		// UI display them. A Pillow fallback can backfill derivatives later.
	}
	record := meta{
		ContentType: contentType, SHA256: sum, Passthrough: true,
		DisplayName: displayName, SendName: sendName,
	}
	if err := writeMeta(dir, record); err != nil {
		return Stored{}, err
	}
	return storedFromMeta(botRoot, sum[:2], sum, record, raw, nil, raw), nil
}

func readCached(botRoot, dir, sum string) (Stored, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return Stored{}, false
	}
	var record meta
	if err := json.Unmarshal(raw, &record); err != nil || record.DisplayName == "" {
		return Stored{}, false
	}
	if _, err := os.Stat(filepath.Join(dir, record.DisplayName)); err != nil {
		return Stored{}, false
	}
	return storedFromMeta(botRoot, sum[:2], sum, record, nil, nil, nil), true
}

func storedFromMeta(botRoot, prefix, sum string, record meta, display, thumb, send []byte) Stored {
	base := "chat_media/" + prefix + "/" + sum + "/"
	stored := Stored{
		MediaRef:        base + record.DisplayName,
		ContentType:     record.ContentType,
		Width:           record.Width,
		Height:          record.Height,
		SendWidth:       record.SendWidth,
		SendHeight:      record.SendHeight,
		SHA256:          sum,
		Passthrough:     record.Passthrough,
		MediaSendRef:    base + record.SendName,
		MediaPreviewRef: "",
	}
	if record.ThumbName != "" {
		stored.MediaPreviewRef = base + record.ThumbName
	} else {
		stored.MediaPreviewRef = stored.MediaRef
	}
	stored.Size = len(display)
	stored.PreviewSize = len(thumb)
	stored.SendSize = len(send)
	if stored.Size == 0 {
		stored.Size = fileSize(botRoot, stored.MediaRef)
	}
	if stored.PreviewSize == 0 {
		stored.PreviewSize = fileSize(botRoot, stored.MediaPreviewRef)
	}
	if stored.SendSize == 0 {
		stored.SendSize = fileSize(botRoot, stored.MediaSendRef)
	}
	return stored
}

func fileSize(botRoot, reference string) int {
	target := Resolve(botRoot, reference)
	if target == "" {
		return 0
	}
	info, err := os.Stat(target)
	if err != nil {
		return 0
	}
	return int(info.Size())
}

func writeMeta(dir string, record meta) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "meta.json"), raw)
}

func writeAtomic(target string, data []byte) error {
	temp := target + "." + jsonx.Hex(4) + ".tmp"
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

func normalizeContentType(raw []byte, contentType string) string {
	value := strings.ToLower(strings.TrimSpace(contentType))
	if separator := strings.IndexByte(value, ';'); separator >= 0 {
		value = strings.TrimSpace(value[:separator])
	}
	// GOWA sometimes reports the broad media_type ("image") instead of a real
	// MIME type. The bytes are the source of truth: sniff them whenever the
	// declared type is missing or not one of the four supported image types.
	if allowedMIME[value] == "" {
		detected := strings.ToLower(strings.TrimSpace(
			strings.SplitN(http.DetectContentType(raw), ";", 2)[0]))
		if allowedMIME[detected] != "" {
			value = detected
		}
	}
	if allowedMIME[value] == "" && len(raw) >= 12 &&
		string(raw[0:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		value = "image/webp"
	}
	if allowedMIME[value] == "" {
		// http.DetectContentType is deliberately conservative and may return
		// application/octet-stream for a short but valid image header. The
		// registered decoders know the real format.
		if _, format, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
			switch format {
			case "jpeg":
				value = "image/jpeg"
			case "png":
				value = "image/png"
			case "gif":
				value = "image/gif"
			}
		}
	}
	return value
}

// Dimensions returns the stored display image width/height for a media ref, or
// 0,0 when unknown (non-image, passthrough, or missing meta).
func Dimensions(botRoot, reference string) (int, int) {
	path := Resolve(botRoot, reference)
	if path == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "meta.json"))
	if err != nil {
		return 0, 0
	}
	var record meta
	if err := json.Unmarshal(raw, &record); err != nil {
		return 0, 0
	}
	return record.Width, record.Height
}

// Resolve returns the absolute file path for a media reference or "".
func Resolve(botRoot, reference string) string {
	value := strings.TrimLeft(strings.ReplaceAll(reference, "\\", "/"), "/")
	if !strings.HasPrefix(value, "chat_media/") {
		return ""
	}
	root := Root(botRoot)
	target := filepath.Join(botRoot, "data", filepath.FromSlash(value))
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return ""
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	relative, err := filepath.Rel(absRoot, absTarget)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return ""
	}
	info, err := os.Stat(absTarget)
	if err != nil || info.IsDir() {
		return ""
	}
	return absTarget
}

// SendRef maps a display reference to its send derivative when one exists.
func SendRef(reference string) string {
	cleaned := strings.TrimLeft(strings.ReplaceAll(reference, "\\", "/"), "/")
	if !strings.HasPrefix(cleaned, "chat_media/") {
		return reference
	}
	extension := path.Ext(cleaned)
	base := strings.TrimSuffix(path.Base(cleaned), extension)
	dir := path.Dir(cleaned)
	switch base {
	case "display":
		return path.Join(dir, "send"+extension)
	case "original":
		return path.Join(dir, "send"+extension)
	default:
		return path.Join(dir, base+".send"+extension)
	}
}

// EnsureSendFile returns an absolute file for sending. References created by
// Process already have send derivatives; legacy files larger than maxBytes are
// transcoded on demand and cached next to the original.
func EnsureSendFile(botRoot, reference string, maxBytes int64) (string, string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultOptions().SendMaxBytes
	}
	displayPath := Resolve(botRoot, reference)
	if displayPath == "" {
		return "", "", errors.New("Không tìm thấy ảnh đính kèm.")
	}
	sendRef := SendRef(reference)
	if candidate := Resolve(botRoot, sendRef); candidate != "" {
		if info, err := os.Stat(candidate); err == nil && info.Size() <= maxBytes {
			return candidate, contentTypeOf(candidate), nil
		}
	}
	info, err := os.Stat(displayPath)
	if err != nil {
		return "", "", err
	}
	if info.Size() <= maxBytes {
		return displayPath, contentTypeOf(displayPath), nil
	}
	raw, err := os.ReadFile(displayPath)
	if err != nil {
		return "", "", err
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return displayPath, contentTypeOf(displayPath), nil
	}
	upright := applyOrientation(decoded, exifOrientation(raw))
	sendBytes, _, _, err := encodeSend(upright, DefaultOptions())
	if err != nil {
		return displayPath, contentTypeOf(displayPath), nil
	}
	target := Resolve(botRoot, sendRef)
	if target == "" {
		target = displayPath + ".send.jpg"
	}
	if err := writeAtomic(target, sendBytes); err != nil {
		return displayPath, contentTypeOf(displayPath), nil
	}
	return target, "image/jpeg", nil
}

func contentTypeOf(file string) string {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mp3":
		return "audio/mpeg"
	case ".m4a":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	case ".pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

// SaveUpload reads a multipart file and stores it.
func SaveUpload(botRoot string, header *multipart.FileHeader) (Stored, error) {
	file, err := header.Open()
	if err != nil {
		return Stored{}, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, MaxUploadBytes+1))
	if err != nil {
		return Stored{}, err
	}
	return SaveBytes(botRoot, raw, header.Header.Get("Content-Type"))
}

// ErrTooLarge is returned when a passthrough file cannot be compressed under
// the transport limit.
var ErrTooLarge = errors.New("Tệp đính kèm vượt quá giới hạn gửi.")

var rawExtensions = map[string]string{
	"video/mp4":       ".mp4",
	"video/quicktime": ".mov",
	"video/webm":      ".webm",
	"audio/mpeg":      ".mp3",
	"audio/ogg":       ".ogg",
	"audio/mp4":       ".m4a",
	"application/pdf": ".pdf",
}

// StoreRaw stores a non-image attachment (video, audio, document) without
// transcoding. It is content-addressed like images so duplicates are free.
func StoreRaw(botRoot string, raw []byte, contentType string) (Stored, error) {
	contentType = normalizeContentType(raw, contentType)
	extension, allowed := rawExtensions[contentType]
	if !allowed {
		return Stored{}, errors.New("Định dạng tệp đính kèm không được hỗ trợ.")
	}
	if len(raw) == 0 || len(raw) > 64*1024*1024 {
		return Stored{}, errors.New("Tệp đính kèm phải nhỏ hơn hoặc bằng 64 MB.")
	}
	digest := sha256.Sum256(raw)
	sum := hex.EncodeToString(digest[:])
	unlock := lockHash(sum)
	defer unlock()
	dir := filepath.Join(Root(botRoot), sum[:2], sum)
	if cached, ok := readCached(botRoot, dir, sum); ok {
		return cached, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Stored{}, err
	}
	name := "display" + extension
	if err := writeAtomic(filepath.Join(dir, name), raw); err != nil {
		return Stored{}, err
	}
	record := meta{
		ContentType: contentType, SHA256: sum, Passthrough: true,
		DisplayName: name, SendName: name,
	}
	if err := writeMeta(dir, record); err != nil {
		return Stored{}, err
	}
	return storedFromMeta(botRoot, sum[:2], sum, record, raw, nil, raw), nil
}

// ContentTypeForRef returns the MIME type of a stored chat_media reference.
func ContentTypeForRef(botRoot, reference string) string {
	target := Resolve(botRoot, reference)
	if target == "" {
		return ""
	}
	return contentTypeOf(target)
}
