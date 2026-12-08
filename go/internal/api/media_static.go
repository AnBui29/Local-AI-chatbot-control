package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/media"
)

// --- chat media -----------------------------------------------------------

func (a *App) uploadMedia(c *Ctx) *apierr.Error {
	// Images are capped at 12 MiB; video/audio/pdf at MaxVideoUploadBytes. The
	// multipart spool adds 64 MiB of slack for the other form fields, so the
	// hard request-body cap is the larger of the two plus that slack. The
	// parser keeps only MaxUploadBytes in memory; larger file parts spill to
	// temp files instead of multiplying the body cap by the request pool.
	const formSlack = 64 << 20
	bodyLimit := int64(media.MaxVideoUploadBytes + formSlack)
	if c.R.ContentLength > bodyLimit {
		return apierr.Raise("MEDIA_TOO_LARGE", map[string]any{"limit_bytes": media.MaxVideoUploadBytes})
	}
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, bodyLimit)
	if err := c.R.ParseMultipartForm(media.MaxUploadBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apierr.Raise("MEDIA_TOO_LARGE", map[string]any{"limit_bytes": media.MaxVideoUploadBytes})
		}
		return apierr.Raise("MEDIA_INVALID", map[string]any{"field": "file"})
	}
	upload, header, err := c.R.FormFile("file")
	if err != nil {
		return apierr.Raise("MEDIA_INVALID", map[string]any{"field": "file"})
	}
	defer upload.Close()

	declaredType := strings.ToLower(strings.TrimSpace(header.Header.Get("Content-Type")))
	limit := int64(media.MaxUploadBytes)
	if declaredType != "" && !strings.HasPrefix(declaredType, "image/") {
		limit = media.MaxVideoUploadBytes
	}
	if header.Size > limit {
		return apierr.Raise("MEDIA_TOO_LARGE", map[string]any{"limit_bytes": limit})
	}
	var stored media.Stored
	if declaredType != "" && !strings.HasPrefix(declaredType, "image/") {
		raw, readErr := io.ReadAll(io.LimitReader(upload, limit+1))
		if readErr != nil || len(raw) == 0 || int64(len(raw)) > limit {
			return apierr.Raise("MEDIA_INVALID", map[string]any{"field": "file"})
		}
		if strings.HasPrefix(declaredType, "video/") {
			// ffmpeg is optional: when present, shrink the long edge to 1280 and
			// target 8 MB; when absent, keep the original stream untouched.
			if transformed, transcodeErr := media.TranscodeVideo(a.Settings.Root, raw, declaredType); transcodeErr == nil {
				stored = transformed
			} else {
				stored, err = media.StoreRaw(a.Settings.Root, raw, declaredType)
			}
		} else {
			stored, err = media.StoreRaw(a.Settings.Root, raw, declaredType)
		}
		if err != nil {
			return apierr.Raise("MEDIA_INVALID", map[string]any{"reason": err.Error()})
		}
	} else {
		var saveErr error
		stored, saveErr = media.SaveUpload(a.Settings.Root, header)
		if saveErr != nil {
			return apierr.Raise("MEDIA_INVALID", map[string]any{"reason": saveErr.Error()})
		}
	}
	if err := a.DB.RegisterMedia([]string{stored.MediaRef, stored.MediaPreviewRef, stored.MediaSendRef}, asString(c.User["id"])); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, map[string]any{
		"media_ref":         stored.MediaRef,
		"media_preview_ref": stored.MediaPreviewRef,
		"media_send_ref":    stored.MediaSendRef,
		"content_type":      stored.ContentType,
		"size":              stored.Size,
		"preview_size":      stored.PreviewSize,
		"send_size":         stored.SendSize,
		"width":             stored.Width,
		"height":            stored.Height,
		"send_width":        stored.SendWidth,
		"send_height":       stored.SendHeight,
		"sha256":            stored.SHA256,
		"passthrough":       stored.Passthrough,
	})
}

func (a *App) getMedia(c *Ctx) *apierr.Error {
	reference := c.Param("reference")
	if reference == "" {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	if _, apiErr := a.requireMediaAccess(c.User, reference); apiErr != nil {
		return apiErr
	}
	target := media.Resolve(a.Settings.Root, reference)
	if target == "" {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	// Media bypasses the global inflight pool because ranges are long-lived.
	// Cap the file size instead so one ticket cannot stream an unbounded file.
	if info.Size() > media.MaxServeBytes {
		return apierr.Raise("MEDIA_TOO_LARGE", map[string]any{"limit_bytes": media.MaxServeBytes})
	}
	c.W.Header().Set("Cache-Control", "private, max-age=3600")
	c.W.Header().Set("Content-Type", mediaContentType(target))
	file, err := os.Open(target)
	if err != nil {
		return apierr.Raise("MEDIA_NOT_FOUND", nil)
	}
	defer file.Close()
	http.ServeContent(c.W, c.R, filepath.Base(target), info.ModTime(), file)
	return nil
}

func mediaContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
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
	}
	if value := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); value != "" {
		return value
	}
	return "application/octet-stream"
}

// --- frontend -------------------------------------------------------------

var assetStampPaths = []string{
	"styles/fonts.css",
	"styles/tokens.css",
	"styles/app.css",
	"styles/fluent.css",
	"styles/workspace.css",
	"app.js",
	"i18n.js",
	"icons.js",
	"chat/chat-config.js",
	"chat/chat-cache.js",
	"vendor/lucide.js",
}

// serveFrontend serves apps/frontend with per-file cache busters on index.html.
func (a *App) serveFrontend(w http.ResponseWriter, r *http.Request) {
	relative := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if strings.HasPrefix(relative, "api/") || relative == "api" {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"code":    "BOT_NOT_FOUND",
				"message": "Không tìm thấy endpoint.",
			},
		})
		return
	}
	// Backup artifacts and old binaries must never be downloadable from the
	// public frontend directory.
	if strings.HasSuffix(relative, ".bak") || strings.HasSuffix(relative, ".prev") ||
		strings.HasSuffix(relative, ".exe") || strings.HasSuffix(relative, ".exe~") {
		a.serveIndex(w, r)
		return
	}
	if relative != "" {
		candidate := filepath.Join(a.Settings.FrontendDir, filepath.FromSlash(relative))
		if insideDir(a.Settings.FrontendDir, candidate) {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				w.Header().Set("Content-Type", mediaContentType(candidate))
				if isVersionedAsset(relative, r.URL.RawQuery) {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "public, max-age=300")
				}
				http.ServeFile(w, r, candidate)
				return
			}
		}
	}
	a.serveIndex(w, r)
}

// isVersionedAsset reports whether a static asset carries a ?v= cache buster
// (injected by index.html), so it can be cached aggressively.
func isVersionedAsset(relative, rawQuery string) bool {
	if !strings.HasPrefix(relative, "styles/") &&
		!strings.HasPrefix(relative, "vendor/") &&
		!strings.HasPrefix(relative, "chat/") &&
		!strings.HasPrefix(relative, "assets/") &&
		relative != "app.js" &&
		relative != "i18n.js" &&
		relative != "icons.js" {
		return false
	}
	return strings.Contains(rawQuery, "v=")
}

// indexCache holds the stamped index.html and its fingerprint.
type indexCache struct {
	mu   sync.RWMutex
	html []byte
	etag string
	sig  string
}

// indexSignature folds the mtimes of index.html and every stamped asset into
// one string. A change in any asset invalidates the cached HTML and its ETag.
// A temporarily missing asset contributes "0", matching the old stamp fallback.
func (a *App) indexSignature() (string, bool) {
	var b strings.Builder
	indexPath := filepath.Join(a.Settings.FrontendDir, "index.html")
	info, err := os.Stat(indexPath)
	if err != nil {
		return "", false
	}
	b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 36))
	for _, rel := range assetStampPaths {
		b.WriteByte('.')
		if info, err := os.Stat(filepath.Join(a.Settings.FrontendDir, filepath.FromSlash(rel))); err == nil {
			b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 36))
		} else {
			b.WriteByte('0')
		}
	}
	return b.String(), true
}

// stampAssets rewrites the asset references in index.html with per-file cache
// busters. It replaces an existing ?v= query too, so a hardcoded version left
// in index.html can never pin an old app.js or stylesheet in the browser.
func (a *App) stampAssets(html string) string {
	for _, asset := range assetStampPaths {
		stamp := "0"
		if info, err := os.Stat(filepath.Join(a.Settings.FrontendDir, filepath.FromSlash(asset))); err == nil {
			stamp = strconv.FormatInt(info.ModTime().Unix(), 10)
		}
		pattern := regexp.MustCompile(`(?i)(src|href)="` + regexp.QuoteMeta("/"+asset) + `(?:\?v=[^"]*)?"`)
		html = pattern.ReplaceAllString(html, `${1}="/`+asset+`?v=`+stamp+`"`)
	}
	return html
}

func (a *App) serveIndex(w http.ResponseWriter, r *http.Request) {
	sig, ok := a.indexSignature()
	if !ok {
		writeCodeError(w, http.StatusNotFound, "BOT_NOT_FOUND", "Không tìm thấy giao diện.")
		return
	}

	a.index.mu.RLock()
	cached, etag, cachedSig := a.index.html, a.index.etag, a.index.sig
	a.index.mu.RUnlock()

	if cached == nil || cachedSig != sig {
		indexPath := filepath.Join(a.Settings.FrontendDir, "index.html")
		raw, err := os.ReadFile(indexPath)
		if err != nil {
			writeCodeError(w, http.StatusNotFound, "BOT_NOT_FOUND", "Không tìm thấy giao diện.")
			return
		}
		html := a.stampAssets(string(raw))
		etag = `"` + sig + `"`
		a.index.mu.Lock()
		a.index.html, a.index.etag, a.index.sig = []byte(html), etag, sig
		a.index.mu.Unlock()
		cached = []byte(html)
	}

	if r.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("ETag", etag)
	// The shell must always be revalidated: it carries the per-file ?v= stamps,
	// so caching it for minutes makes the browser keep loading old JS/CSS after
	// a deploy (the stale-login-page bug).
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(cached)
}

// apiNotFound answers unknown /api routes with the Flask fallback envelope.
func (a *App) apiNotFound(c *Ctx) *apierr.Error {
	writeJSON(c.W, http.StatusNotFound, map[string]any{
		"error": map[string]any{
			"code":    "BOT_NOT_FOUND",
			"message": "Không tìm thấy endpoint.",
		},
	})
	return nil
}

func insideDir(base, candidate string) bool {
	resolvedBase, err := filepath.Abs(base)
	if err != nil {
		return false
	}
	resolvedCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	if resolvedCandidate == resolvedBase {
		return true
	}
	return strings.HasPrefix(resolvedCandidate, resolvedBase+string(os.PathSeparator))
}
