package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/zalobot"
)

// zaloTokenMode is the HTTPS Bot API mode selected in the Control Plane. It
// replaces the zca-js QR connector: the worker long-polls getUpdates and sends
// through sendMessage instead of opening a browser session.
func (w *Worker) zaloTokenMode() bool {
	return w.st.platform == "zalo" &&
		strings.EqualFold(strings.TrimSpace(os.Getenv("ZALO_LOGIN_MODE")), "token")
}

func (w *Worker) zaloBotToken() string {
	return strings.TrimSpace(os.Getenv("ZALO_BOT_TOKEN"))
}

func (w *Worker) zaloBotClient() *zalobot.Client {
	return zalobot.New(w.zaloBotToken())
}

// runZaloBotConnector verifies the token, then keeps a long-poll loop alive
// until the worker stops. The Bot API sends one update per response and answers
// 408 when the timeout window had no new message.
func (w *Worker) runZaloBotConnector() {
	token := w.zaloBotToken()
	w.st.setConnectorReady(true)
	if token == "" {
		w.st.setStartup(95, "Chưa cấu hình token Zalo Bot API")
		w.st.setLogin("auth_error", strPtr("Chưa cấu hình token Zalo Bot API. Mở Bật bot để nhập token."))
		return
	}
	client := w.zaloBotClient()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-w.st.stopped():
			cancel()
		case <-ctx.Done():
		}
	}()

	connected := false
	seen := map[string]time.Time{}
	backoff := 2 * time.Second
	for !w.st.isStopRequested() {
		if w.isLoggedOutByOperator() {
			w.st.setLogin("logged_out", nil)
			connected = false
			if !sleepContext(ctx, 2*time.Second) {
				return
			}
			continue
		}
		if !connected {
			w.st.setStartup(70, "Đang xác minh token Zalo Bot API")
			info, err := client.GetMe(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				w.st.setLogin("auth_error", strPtr(truncate(err.Error(), 300)))
				w.st.setStartup(95, "Không xác minh được token Zalo Bot API")
				w.logf("zalo bot getMe: %v", err)
				if !sleepContext(ctx, backoff) {
					return
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			backoff = 2 * time.Second
			w.st.setIdentity(info.ID, info.AccountName, "")
			w.st.mutate(func(current *state) { current.lastError = nil })
			w.st.setLogin("connected", nil)
			w.st.setStartup(100, "Đã kết nối Zalo Bot API")
			w.logf("zalo bot kết nối: %s (%s)", info.AccountName, info.AccountType)
			connected = true
		}

		update, err := client.GetUpdates(ctx, 25)
		if err != nil {
			if ctx.Err() != nil || w.st.isStopRequested() {
				return
			}
			if zalobot.IsTimeout(err) {
				continue
			}
			w.st.setLogin("reconnecting", strPtr("Zalo Bot API: "+truncate(err.Error(), 220)))
			w.logf("zalo bot getUpdates: %v", err)
			connected = false
			if !sleepContext(ctx, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 2 * time.Second
		if w.st.currentLoginStatus() != "connected" {
			w.st.setLogin("connected", nil)
		}
		if err := w.forwardZaloBotUpdate(ctx, update, seen); err != nil {
			w.logf("zalo bot forward inbound: %v", err)
		}
	}
}

// forwardZaloBotUpdate converts one Bot API event into the flat Zalo inbound
// payload the Control Plane already ingests. Group chats are deliberately
// ignored: the HTTPS mode supports direct user messages only. The message id is
// recorded as seen only after the Control Plane accepted the payload, so a
// failed delivery does not block the API's redelivery.
func (w *Worker) forwardZaloBotUpdate(ctx context.Context, update map[string]any, seen map[string]time.Time) error {
	event := strings.TrimSpace(pyStrOr(update["event_name"]))
	if event != "" && !strings.HasPrefix(event, "message.") {
		return nil
	}
	message := anyMap(update["message"])
	if message == nil {
		return nil
	}
	chat := anyMap(message["chat"])
	from := anyMap(message["from"])
	chatType := strings.ToUpper(strings.TrimSpace(pyStrOr(chat["chat_type"])))
	if chatType != "PRIVATE" {
		return nil
	}
	chatID := strings.TrimSpace(pyStrOr(chat["id"]))
	if chatID == "" {
		chatID = strings.TrimSpace(pyStrOr(from["id"]))
	}
	if chatID == "" {
		return nil
	}
	messageID := strings.TrimSpace(pyStrOr(message["message_id"]))
	if messageID != "" {
		if _, ok := seen[messageID]; ok {
			return nil
		}
	}
	remember := func() {
		if messageID == "" {
			return
		}
		seen[messageID] = time.Now()
		if len(seen) > 512 {
			for key, at := range seen {
				if time.Since(at) > 30*time.Minute {
					delete(seen, key)
				}
			}
		}
	}
	body := strings.TrimSpace(pyStrOr(message["text"]))
	contentType := "text"
	mediaPath := ""
	if photoURL := strings.TrimSpace(pyStrOr(message["photo_url"])); photoURL != "" {
		contentType = "image"
		body = strings.TrimSpace(pyStrOr(message["caption"]))
		raw, mimeType, err := w.downloadZaloBotPhoto(photoURL)
		if err != nil {
			w.logf("zalo bot tải ảnh: %v", err)
			body = strings.TrimSpace(body + " [không tải được ảnh]")
			contentType = "text"
		} else if filename, saveErr := w.saveZaloBotPhoto(messageID, raw, mimeType); saveErr != nil {
			w.logf("zalo bot lưu ảnh: %v", saveErr)
			body = strings.TrimSpace(body + " [không lưu được ảnh]")
			contentType = "text"
		} else {
			mediaPath = "chat_media/" + filename
			contentType = mimeType
		}
	}
	if body == "" && mediaPath == "" {
		remember()
		return nil
	}
	name := strings.TrimSpace(pyStrOr(from["display_name"]))
	if name == "" {
		name = strings.TrimSpace(pyStrOr(chat["name"]))
	}
	if name == "" {
		name = chatID
	}
	avatar := strings.TrimSpace(pyStrOr(from["avatar"]))
	if avatar == "" {
		avatar = strings.TrimSpace(pyStrOr(from["avatar_url"]))
	}
	if avatar == "" {
		avatar = strings.TrimSpace(pyStrOr(chat["avatar"]))
	}
	payload := map[string]any{
		"instance_id":         w.st.instanceID,
		"contact_id":          "user:" + chatID,
		"contact_name":        name,
		"contact_avatar":      avatar,
		"thread_type":         "user",
		"sender_id":           "",
		"sender_name":         "",
		"body":                body,
		"content_type":        contentType,
		"platform_message_id": messageID,
	}
	if mediaPath != "" {
		payload["media_path"] = mediaPath
		payload["filename"] = filepath.Base(mediaPath)
	}
	if err := w.deliverZaloBotUpdate(ctx, payload); err != nil {
		return err
	}
	remember()
	return nil
}

// deliverZaloBotUpdate retries the control-plane webhook on transport and 5xx
// failures. A 4xx answer is permanent for this payload, so it is returned
// immediately and the caller leaves the message id unseen for redelivery.
func (w *Worker) deliverZaloBotUpdate(ctx context.Context, payload map[string]any) error {
	url := strings.TrimRight(w.controlPlaneURL, "/") + "/api/webhooks/zalo"
	headers := map[string]string{
		"X-Zalo-JS-Secret": strings.TrimSpace(os.Getenv("ZALO_JS_SECRET")),
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := w.httpJSON(url, http.MethodPost, payload, 15*time.Second, headers); err == nil {
			return nil
		} else {
			lastErr = err
			var statusErr *httpStatusError
			if errors.As(err, &statusErr) && statusErr.code >= 400 && statusErr.code < 500 {
				return err
			}
		}
		if attempt == 2 {
			break
		}
		if !sleepContext(ctx, time.Duration(1<<attempt)*time.Second) {
			return lastErr
		}
	}
	return lastErr
}

// sendZaloBot sends text through sendMessage. Media is not supported yet, so it
// fails loudly instead of silently dropping the attachment.
func (w *Worker) sendZaloBot(contactID, body, contentType, mediaRef string) sendResult {
	if mediaRef != "" {
		return sendFailure("MEDIA_UNSUPPORTED", "Chế độ HTTPS token chỉ gửi được tin nhắn văn bản.")
	}
	if strings.HasPrefix(contactID, "group:") {
		return sendFailure("GROUP_NOT_SUPPORTED", "Chế độ HTTPS token chưa hỗ trợ nhóm.")
	}
	threadID := strings.TrimPrefix(contactID, "user:")
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return sendFailure("SEND_FAILED", "Thiếu mã người nhận.")
	}
	chunks := splitMessageText(body, 1900)
	if len(chunks) == 0 {
		return sendFailure("SEND_FAILED", "Tin nhắn trống.")
	}
	client := w.zaloBotClient()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	lastID := ""
	for _, chunk := range chunks {
		id, err := client.SendMessage(ctx, threadID, chunk)
		if err != nil {
			var apiErr *zalobot.APIError
			if errors.As(err, &apiErr) {
				switch apiErr.Code {
				case 401, 403:
					return sendFailure("AUTH_EXPIRED", "Token Zalo Bot API không còn hiệu lực. Nhập lại token.")
				case 429:
					return sendFailure("RATE_LIMITED", "Zalo Bot API đang giới hạn tần suất. Thử lại sau.")
				}
			}
			return sendFailure("SEND_FAILED", truncate(err.Error(), 300))
		}
		if id != "" {
			lastID = id
		}
	}
	return sendResult{ok: true, platformID: lastID}
}

// downloadZaloBotPhoto fetches the temporary photo_url from a Zalo Bot API
// update. The Bot API serves images without credentials; the caller stores the
// bytes locally and forwards a chat_media path to the control plane because the
// webhook body cap (8 MiB) is smaller than Zalo's 10 MiB image limit.
func (w *Worker) downloadZaloBotPhoto(photoURL string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, photoURL, nil)
	if err != nil {
		return nil, "", err
	}
	response, err := (&http.Client{Timeout: 45 * time.Second}).Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "", errors.New("Zalo Bot API trả về HTTP " + strconv.Itoa(response.StatusCode))
	}
	const maxPhotoBytes = 10 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxPhotoBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) == 0 {
		return nil, "", errors.New("ảnh rỗng")
	}
	if len(raw) > maxPhotoBytes {
		return nil, "", errors.New("ảnh vượt quá 10MB")
	}
	mimeType := strings.ToLower(strings.TrimSpace(strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0]))
	if !strings.HasPrefix(mimeType, "image/") {
		mimeType = strings.ToLower(strings.SplitN(http.DetectContentType(raw), ";", 2)[0])
	}
	if !strings.HasPrefix(mimeType, "image/") {
		return nil, "", errors.New("tệp tải về không phải ảnh")
	}
	return raw, mimeType, nil
}

func (w *Worker) saveZaloBotPhoto(messageID string, raw []byte, mimeType string) (string, error) {
	dir := w.cfg.MediaDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safe := strings.Map(func(value rune) rune {
		switch {
		case value >= 'a' && value <= 'z', value >= 'A' && value <= 'Z',
			value >= '0' && value <= '9', value == '-', value == '_':
			return value
		}
		return -1
	}, messageID)
	if safe == "" {
		safe = strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	extension := ".jpg"
	switch mimeType {
	case "image/png":
		extension = ".png"
	case "image/webp":
		extension = ".webp"
	case "image/gif":
		extension = ".gif"
	}
	filename := "zalo-bot-" + safe + extension
	if err := os.WriteFile(filepath.Join(dir, filename), raw, 0o644); err != nil {
		return "", err
	}
	return filename, nil
}

func anyMap(value any) map[string]any {
	typed, _ := value.(map[string]any)
	return typed
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
