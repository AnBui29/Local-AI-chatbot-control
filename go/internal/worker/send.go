package worker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/gowa"
	"botcontrolplane/internal/media"
)

// sendResult is the (ok, error_code, message, platform_message_id) tuple that
// _send_to_platform returns.
type sendResult struct {
	ok         bool
	errorCode  string
	message    string
	platformID string
}

func sendFailure(code, message string) sendResult {
	return sendResult{errorCode: code, message: message}
}

// sendToPlatform forwards one outbound message to the platform connector.
//
// GOWA has no idempotency key, so a Control Plane retry after its own timeout
// would deliver the same text twice. Deliveries are de-duplicated per
// message_id here: concurrent calls with the same id serialise, and a repeated
// call that already succeeded returns the cached result instead of re-sending.
func (w *Worker) sendToPlatform(payload map[string]any) sendResult {
	messageID := strings.TrimSpace(pyStrOr(payload["message_id"]))
	if messageID == "" {
		return w.sendToPlatformInner(payload)
	}
	unlock := w.lockSend(messageID)
	defer unlock()
	if cached, ok := w.cachedSend(messageID); ok {
		return cached
	}
	result := w.sendToPlatformInner(payload)
	if result.ok {
		w.rememberSend(messageID, result)
	}
	return result
}

type sendLock struct {
	mu   sync.Mutex
	refs int
}

type sentEntry struct {
	result sendResult
	at     time.Time
}

func (w *Worker) lockSend(key string) func() {
	w.sendMu.Lock()
	if w.sendLocks == nil {
		w.sendLocks = map[string]*sendLock{}
	}
	lock := w.sendLocks[key]
	if lock == nil {
		lock = &sendLock{}
		w.sendLocks[key] = lock
	}
	lock.refs++
	w.sendMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		w.sendMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(w.sendLocks, key)
		}
		w.sendMu.Unlock()
	}
}

func (w *Worker) cachedSend(messageID string) (sendResult, bool) {
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	entry, ok := w.sent[messageID]
	if !ok {
		return sendResult{}, false
	}
	if time.Since(entry.at) > 30*time.Minute {
		delete(w.sent, messageID)
		return sendResult{}, false
	}
	return entry.result, true
}

func (w *Worker) rememberSend(messageID string, result sendResult) {
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	if w.sent == nil {
		w.sent = map[string]sentEntry{}
	}
	if len(w.sent) > 512 {
		for key, entry := range w.sent {
			if time.Since(entry.at) > 30*time.Minute {
				delete(w.sent, key)
			}
		}
		if len(w.sent) > 512 {
			w.sent = map[string]sentEntry{}
		}
	}
	w.sent[messageID] = sentEntry{result: result, at: time.Now()}
}

func (w *Worker) sendToPlatformInner(payload map[string]any) sendResult {
	body := pyStrOr(payload["body"])
	contactID := pyStrOr(payload["contact_id"])
	contentType := pyStrOrFallback(payload["content_type"], "text")
	mediaRef := strings.TrimSpace(pyStrOr(payload["media_ref"]))

	if w.st.currentLoginStatus() != "connected" {
		return sendFailure("BOT_NOT_READY", "Bot chưa ở trạng thái Đã kết nối.")
	}

	if w.st.platform == "messenger" {
		if expiredWindow(pyStrOr(payload["window_expires_at"])) {
			return sendFailure("WINDOW_EXPIRED", "Đã quá 24 giờ kể từ tin cuối của khách; Messenger không cho gửi.")
		}
		return w.sendMessenger(contactID, body, mediaRef, contentType)
	}

	switch w.st.platform {
	case "zalo":
		if w.zaloTokenMode() {
			return w.sendZaloBot(contactID, body, contentType, mediaRef)
		}
		base := w.st.connectorBaseURL()
		if base == "" {
			return sendFailure("WORKER_UNAVAILABLE", "Connector chưa sẵn sàng.")
		}
		targetType := "user"
		if strings.HasPrefix(contactID, "group:") {
			targetType = "group"
		}
		threadID := contactID
		if _, after, found := strings.Cut(contactID, ":"); found {
			threadID = after
		}
		quoteMsgID := strings.TrimSpace(pyStrOr(payload["reply_to_platform_message_id"]))
		tagName := strings.TrimSpace(pyStrOr(payload["tag_name"]))
		if typingMS, ok := pyInt(payload["typing_ms"]); ok && typingMS > 0 {
			if typingMS > 5000 {
				typingMS = 5000
			}
			_, _ = w.httpJSON(base+"/api/typing", http.MethodPost, map[string]any{
				"threadId": threadID,
				"type":     targetType,
			}, 8*time.Second, nil)
			time.Sleep(time.Duration(typingMS) * time.Millisecond)
		}
		chunks := splitMessageText(body, canonical.CapabilitiesFor("zalo").MaxTextLen-100)
		if len(chunks) == 0 {
			chunks = []string{""}
		}
		platformID, sent := "", 0
		for index, chunk := range chunks {
			outbound := map[string]any{
				"threadId": threadID,
				"type":     targetType,
				"message":  chunk,
			}
			if index == 0 && quoteMsgID != "" {
				outbound["quoteMsgId"] = quoteMsgID
			}
			if index == 0 && tagName != "" {
				outbound["tagName"] = tagName
			}
			if index == 0 && mediaRef != "" {
				filePath, pathErr := w.mediaLocalPath(mediaRef, strings.HasPrefix(contentType, "image/"))
				if pathErr != nil {
					return sendFailure("MEDIA_NOT_FOUND", "Không tìm thấy tệp đính kèm.")
				}
				// The Zalo connector reads the file directly; base64 bodies were
				// capped at 12 MB and forced every image to image/webp.
				outbound["filePath"] = filePath
			}
			result, err := w.httpJSON(base+"/api/send", http.MethodPost, outbound, 15*time.Second, nil)
			if err != nil {
				if sent > 0 {
					return sendFailure("PARTIAL_SEND", "Đã gửi "+strconv.Itoa(sent)+" phần trước khi lỗi.")
				}
				return mapSendError(w.st.platform, err)
			}
			sent++
			if id := pyStrID(result["id"]); id != "" {
				platformID = id
			} else if id := pyStrID(result["messageId"]); id != "" {
				platformID = id
			} else if id := zaloSentMessageID(result); id != "" {
				platformID = id
			}
		}
		return sendResult{ok: true, platformID: platformID}

	case "whatsapp":
		// GOWA takes the full JID (user@s.whatsapp.net or a @g.us group) in
		// `phone`; our contact ids already are JIDs.
		threadID := contactID
		ctx, cancel := gowaContext(20)
		defer cancel()
		client := w.gowaClient()
		var (
			platformID string
			err        error
		)
		if strings.HasPrefix(contentType, "image/") && mediaRef != "" {
			data, filename, _, readErr := w.mediaSendFile(mediaRef)
			if readErr != nil {
				if errors.Is(readErr, media.ErrTooLarge) {
					return sendFailure("MEDIA_TOO_LARGE", readErr.Error())
				}
				return sendFailure("MEDIA_NOT_FOUND", "Không tìm thấy ảnh đính kèm.")
			}
			platformID, err = client.SendImage(ctx, threadID, body, data, filename)
		} else if strings.HasPrefix(contentType, "video/") && mediaRef != "" {
			data, filename, _, readErr := w.mediaFile(mediaRef)
			if readErr != nil {
				return sendFailure("MEDIA_NOT_FOUND", "Không tìm thấy video đính kèm.")
			}
			platformID, err = client.SendVideo(ctx, threadID, body, data, filename)
		} else if mediaRef != "" {
			data, filename, _, readErr := w.mediaFile(mediaRef)
			if readErr != nil {
				return sendFailure("MEDIA_NOT_FOUND", "Không tìm thấy tệp đính kèm.")
			}
			platformID, err = client.SendFile(ctx, threadID, body, data, filename)
		} else {
			// typing_delay is calculated by the Control Plane from the plugin
			// config. GOWA ignored the old `typingMs` JSON field entirely, so
			// show the real chat-presence indicator and hold the send for the
			// requested duration here. Without this, replies are delivered
			// instantly even though the plugin reports "Đang bật".
			typingMS := 0
			if value, ok := pyInt(payload["typing_ms"]); ok && value > 0 {
				typingMS = value
			}
			if typingMS > 0 && (contentType == "" || strings.HasPrefix(strings.ToLower(contentType), "text")) {
				started := false
				if presenceErr := client.SendChatPresence(ctx, threadID, "start"); presenceErr != nil {
					// A failed presence call must not lose the message: still
					// apply the delay, then send normally.
					w.logf("gowa typing start: %v", presenceErr)
				} else {
					started = true
				}
				if started {
					defer func() {
						stopCtx, stopCancel := gowaContext(5)
						defer stopCancel()
						if stopErr := client.SendChatPresence(stopCtx, threadID, "stop"); stopErr != nil {
							w.logf("gowa typing stop: %v", stopErr)
						}
					}()
				}
				timer := time.NewTimer(time.Duration(typingMS) * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return sendFailure("SEND_INTERRUPTED", "Đã hủy thời gian chờ giả lập gõ.")
				case <-timer.C:
				}
			}
			platformID, err = client.SendText(ctx, threadID, body)
		}
		if err != nil {
			return mapGOWASendError(err)
		}
		return sendResult{ok: true, platformID: platformID}
	}

	return sendFailure("SEND_FAILED", "Nền tảng không hỗ trợ gửi.")
}

// mapSendError converts a transport failure into the worker's error contract.
func mapSendError(platform string, err error) sendResult {
	var status *httpStatusError
	if errors.As(err, &status) {
		return classifySendError(platform, status.code, status.body)
	}
	return sendFailure("SEND_INTERRUPTED", truncate(err.Error(), 200))
}

// pyStrID formats a platform identifier. JSON numbers decode as float64, and
// Python-style str(12345.0) would produce "12345.0", which Zalo never returns
// as a message id. Integral ids must keep their plain decimal form.
func pyStrID(value any) string {
	switch typed := value.(type) {
	case float64:
		if typed == math.Trunc(typed) && math.Abs(typed) < 1e16 {
			return strconv.FormatFloat(typed, 'f', -1, 64)
		}
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case json.Number:
		return typed.String()
	default:
		return strings.TrimSpace(pyStrOr(value))
	}
}

// zaloSentMessageID reads the zca-js send result. The connector returns the
// library response as {"ok":true,"result":{"message":{"msgId":...}}}, while
// older builds returned a flat {"id":...}; both shapes must yield the platform
// id so later quote-replies can reference the bot's own message.
func zaloSentMessageID(result map[string]any) string {
	if id := pyStrID(result["id"]); id != "" {
		return id
	}
	if id := pyStrID(result["messageId"]); id != "" {
		return id
	}
	nested, _ := result["result"].(map[string]any)
	if nested == nil {
		nested, _ = result["data"].(map[string]any)
	}
	for _, candidate := range []map[string]any{result, nested} {
		if candidate == nil {
			continue
		}
		if message, ok := candidate["message"].(map[string]any); ok {
			if id := pyStrID(message["msgId"]); id != "" {
				return id
			}
			if id := pyStrID(message["messageId"]); id != "" {
				return id
			}
		}
		if id := pyStrID(candidate["msgId"]); id != "" {
			return id
		}
	}
	return ""
}

// classifySendError maps an HTTP status/body to the send error contract.
// Messenger carries a Graph error envelope (code/subcode) that distinguishes a
// dead token from a permission or rate-limit failure; Zalo answers only with an
// HTTP status, so it stays SEND_FAILED with the body as detail.
func classifySendError(platform string, status int, body string) sendResult {
	if platform == "messenger" {
		return classifyMessengerGraphError(status, body)
	}
	detail := truncate(body, 200)
	if detail == "" {
		detail = fmt.Sprintf("HTTP %d", status)
	}
	return sendFailure("SEND_FAILED", detail)
}

// graphErrorPayload is the subset of the Meta Graph error envelope the send
// path needs to classify a failure.
type graphErrorPayload struct {
	Error struct {
		Message      string `json:"message"`
		Type         string `json:"type"`
		Code         int    `json:"code"`
		ErrorSubcode int    `json:"error_subcode"`
	} `json:"error"`
}

func classifyMessengerGraphError(status int, body string) sendResult {
	var decoded graphErrorPayload
	_ = json.Unmarshal([]byte(body), &decoded)
	code := decoded.Error.Code
	subcode := decoded.Error.ErrorSubcode
	message := strings.TrimSpace(decoded.Error.Message)
	lower := strings.ToLower(message)
	detail := message
	if detail == "" {
		detail = fmt.Sprintf("Graph HTTP %d", status)
	}
	detail = truncate(detail, 180)

	switch {
	case status == 401 || code == 190 || code == 102 || subcode == 463:
		return sendFailure("INVALID_TOKEN",
			"Meta từ chối token: "+detail+
				" — App có thể đã bị xóa/khóa hoặc Page token hết hạn. Tạo lại App/Page token rồi Lưu cấu hình Messenger.")
	case code == 100 || subcode == 2018108:
		return sendFailure("INVALID_RECIPIENT",
			"PSID không thuộc Page đang dùng token: "+detail+
				" — Kiểm tra Page ID và Page Access Token có đúng Page nhận webhook không.")
	case strings.Contains(lower, "outside of allowed window") ||
		(strings.Contains(lower, "24") && strings.Contains(lower, "window")):
		return sendFailure("OUTSIDE_24H_WINDOW",
			"Đã quá 24 giờ kể từ tin cuối của khách: "+detail)
	case code == 10 || code == 200 || strings.Contains(lower, "permission") ||
		strings.Contains(lower, "pages_messaging"):
		return sendFailure("MISSING_PERMISSION",
			"Thiếu quyền gửi tin: "+detail+
				" — App cần pages_messaging (Advanced Access khi chạy Live).")
	case code == 613 || strings.Contains(lower, "rate limit"):
		return sendFailure("RATE_LIMITED", "Meta giới hạn tần suất: "+detail)
	case status >= 500:
		return sendFailure("SEND_INTERRUPTED", detail)
	}
	return sendFailure("SEND_FAILED", detail)
}

// mapGOWASendError converts a GOWA client failure into the worker contract.
func mapGOWASendError(err error) sendResult {
	var gowaErr *gowa.Error
	if errors.As(err, &gowaErr) {
		if gowaErr.Status == http.StatusNotFound ||
			strings.Contains(strings.ToLower(gowaErr.Message), "not logged") {
			return sendFailure("BOT_NOT_READY", "Thiết bị WhatsApp chưa đăng nhập.")
		}
		detail := strings.TrimSpace(gowaErr.Message)
		if detail == "" {
			detail = gowaErr.Error()
		}
		return sendFailure("SEND_FAILED", truncate(detail, 200))
	}
	if errors.Is(err, gowa.ErrDeviceNotFound) || gowaDeviceMissing(err) {
		return sendFailure("BOT_NOT_READY", "Thiết bị WhatsApp chưa sẵn sàng.")
	}
	return sendFailure("SEND_INTERRUPTED", truncate(err.Error(), 200))
}

// mediaFile reads one chat_media reference, enforcing that it stays inside
// <bot_root>/data/chat_media.
func (w *Worker) mediaFile(mediaRef string) ([]byte, string, string, error) {
	value := strings.TrimLeft(strings.ReplaceAll(mediaRef, "\\", "/"), "/")
	if !strings.HasPrefix(value, "chat_media/") {
		return nil, "", "", os.ErrNotExist
	}
	target := filepath.Join(w.cfg.BotRoot, "data", filepath.FromSlash(value))
	root := w.cfg.MediaDir()
	targetPath, err := filepath.Abs(target)
	if err != nil {
		return nil, "", "", err
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return nil, "", "", err
	}
	relative, err := filepath.Rel(rootPath, targetPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return nil, "", "", os.ErrNotExist
	}
	if !isFile(targetPath) {
		return nil, "", "", os.ErrNotExist
	}
	contentType := mime.TypeByExtension(filepath.Ext(targetPath))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	data, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, "", "", err
	}
	return data, filepath.Base(targetPath), contentType, nil
}

// mediaDataURL mirrors _media_data_url: only chat_media/... references inside
// <bot_root>/data are readable, and the file is inlined as a data: URL.
// mediaSendFile returns the optimised derivative for outbound media, falling
// back to the original only when the bytes cannot be decoded.
func (w *Worker) mediaSendFile(mediaRef string) ([]byte, string, string, error) {
	target, contentType, err := media.EnsureSendFile(w.cfg.BotRoot, mediaRef, 1536*1024)
	if err != nil {
		return nil, "", "", err
	}
	data, readErr := os.ReadFile(target)
	if readErr != nil {
		return nil, "", "", readErr
	}
	if len(data) > 8*1024*1024 {
		return nil, "", "", media.ErrTooLarge
	}
	return data, filepath.Base(target), contentType, nil
}

func (w *Worker) mediaDataURL(mediaRef string) (string, string) {
	data, filename, contentType, err := w.mediaSendFile(mediaRef)
	if err != nil {
		return "", ""
	}
	_ = contentType
	encoded := base64.StdEncoding.EncodeToString(data)
	return "data:" + contentType + ";base64," + encoded, filename
}

// sendMessenger sends one message through the Facebook Graph Send API.
func (w *Worker) sendMessenger(contactID, body, mediaRef, contentType string) sendResult {
	token := w.messengerPageToken()
	if token == "" {
		return sendFailure("BOT_NOT_READY", "Messenger chưa có Page Access Token.")
	}
	// Never fall back to "me": a token that belongs to another Page would then
	// address a different thread namespace and Meta answers "(#100) No matching
	// user found" for every PSID. The old bot refused to send without Page ID.
	graphTarget := strings.TrimSpace(w.messengerPageID())
	if graphTarget == "" {
		return sendFailure("MISSING_PAGE_ID", "Messenger chưa cấu hình Page ID. Mở Cấu hình Messenger, nhập Page ID và Page Access Token rồi Lưu.")
	}
	graphURL := "https://graph.facebook.com/v23.0/" + graphTarget + "/messages?access_token=" + token

	lastID := ""
	if mediaRef != "" {
		var (
			data     []byte
			filename string
			mimeType string
			err      error
		)
		if strings.HasPrefix(contentType, "image/") || contentType == "image" || contentType == "" {
			data, filename, mimeType, err = w.mediaSendFile(mediaRef)
		} else {
			data, filename, mimeType, err = w.mediaFile(mediaRef)
		}
		if err != nil {
			return sendFailure("MEDIA_NOT_FOUND", "Không tìm thấy tệp đính kèm.")
		}
		attachmentType := messengerAttachmentType(mimeType)
		platformID, sendErr := w.sendMessengerFile(graphURL, contactID, data, filename, mimeType, attachmentType)
		if sendErr != nil {
			var status *httpStatusError
			if errors.As(sendErr, &status) {
				return mapSendError(w.st.platform, sendErr)
			}
			return sendFailure("MEDIA_UPLOAD_FAILED", truncate(sendErr.Error(), 200))
		}
		lastID = platformID
	}
	// Messenger caps text at 2000 characters; split on whitespace so long
	// replies are not rejected by the Graph API.
	chunks := splitMessageText(body, canonical.CapabilitiesFor("messenger").MaxTextLen-100)
	if len(chunks) == 0 && mediaRef == "" {
		return sendFailure("SEND_FAILED", "Tin nhắn trống.")
	}
	for _, chunk := range chunks {
		result, err := w.httpJSON(graphURL, http.MethodPost, map[string]any{
			"recipient":      map[string]any{"id": contactID},
			"messaging_type": "RESPONSE",
			"message":        map[string]any{"text": chunk},
		}, 15*time.Second, nil)
		if err != nil {
			return mapSendError(w.st.platform, err)
		}
		if id := pyStrOr(result["message_id"]); id != "" {
			lastID = id
		}
	}
	return sendResult{ok: true, platformID: lastID}
}

func messengerAttachmentType(contentType string) string {
	switch {
	case strings.HasPrefix(contentType, "image/"):
		return "image"
	case strings.HasPrefix(contentType, "video/"):
		return "video"
	case strings.HasPrefix(contentType, "audio/"):
		return "audio"
	default:
		return "file"
	}
}

// sendMessengerFile sends an attachment and its message in one multipart
// request. Meta's separate /message_attachments upload endpoint now rejects
// requests with "(#100) The parameter message is required", while the Send API
// accepts filedata together with the message JSON.
func (w *Worker) sendMessengerFile(graphURL, contactID string, data []byte, filename, contentType, attachmentType string) (string, error) {
	if len(data) == 0 {
		return "", errors.New("tệp rỗng")
	}
	if filename == "" {
		filename = "attachment"
	}
	recipient, err := json.Marshal(map[string]any{"id": contactID})
	if err != nil {
		return "", err
	}
	message, err := json.Marshal(map[string]any{
		"attachment": map[string]any{
			"type":    attachmentType,
			"payload": map[string]any{"is_reusable": true},
		},
	})
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("recipient", string(recipient)); err != nil {
		return "", err
	}
	if err := writer.WriteField("messaging_type", "RESPONSE"); err != nil {
		return "", err
	}
	if err := writer.WriteField("message", string(message)); err != nil {
		return "", err
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="filedata"; filename="%s"`, filename))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	request, err := http.NewRequest(http.MethodPost, graphURL, &body)
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if response.StatusCode >= 400 {
		return "", &httpStatusError{code: response.StatusCode, body: string(raw)}
	}
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return pyStrOr(decoded["message_id"]), nil
}

func splitMessageText(text string, limit int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len([]rune(text)) <= limit {
		return []string{text}
	}
	runes := []rune(text)
	chunks := make([]string, 0, len(runes)/limit+1)
	for len(runes) > limit {
		cut := limit
		for index := limit; index > limit/2; index-- {
			if runes[index] == ' ' || runes[index] == '\n' {
				cut = index
				break
			}
		}
		chunks = append(chunks, strings.TrimSpace(string(runes[:cut])))
		runes = runes[cut:]
	}
	if len(runes) > 0 {
		chunks = append(chunks, strings.TrimSpace(string(runes)))
	}
	return chunks
}

// expiredWindow reports whether a Messenger 24-hour window has elapsed.
func expiredWindow(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	deadline, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return false
	}
	return time.Now().After(deadline)
}

// mediaLocalPath resolves a chat_media reference to a local file. Images use
// the compressed send derivative; other attachments keep their stored file.
func (w *Worker) mediaLocalPath(mediaRef string, image bool) (string, error) {
	if image {
		target, _, err := media.EnsureSendFile(w.cfg.BotRoot, mediaRef, 1536*1024)
		if err != nil {
			return "", err
		}
		return target, nil
	}
	target := media.Resolve(w.cfg.BotRoot, mediaRef)
	if target == "" {
		return "", os.ErrNotExist
	}
	return target, nil
}
