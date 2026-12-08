package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// httpStatusError mirrors urllib.error.HTTPError: the platform answered with a
// non-2xx status and a body that must be preserved for the send error contract.
type httpStatusError struct {
	code int
	body string
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

// httpJSON is the _http_json helper: JSON in, JSON out, HTTP >= 400 as an error.
func (w *Worker) httpJSON(
	url, method string,
	payload any,
	timeout time.Duration,
	headers map[string]string,
) (map[string]any, error) {
	var body io.Reader
	if payload != nil {
		data, err := jsonx.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 400 {
		return nil, &httpStatusError{code: response.StatusCode, body: string(raw)}
	}
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	return decoded, nil
}

// httpBytes is the _http_bytes helper used for the WPPConnect QR image.
func (w *Worker) httpBytes(url string, headers map[string]string, timeout time.Duration) ([]byte, string, error) {
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return nil, response.Header.Get("Content-Type"), &httpStatusError{
			code: response.StatusCode,
		}
	}
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, "", err
	}
	return raw, response.Header.Get("Content-Type"), nil
}

// handleHTTP serves the worker contract. Unknown method/path combinations answer
// 404 with the same error envelope as the Python BaseHTTPRequestHandler.
// isLocalWorkerRequest blocks browser-originated and DNS-rebinding calls to
// the loopback worker API. The control plane client sends no Origin and uses a
// 127.0.0.1 Host.
func isLocalWorkerRequest(request *http.Request) bool {
	if strings.TrimSpace(request.Header.Get("Origin")) != "" {
		return false
	}
	host := request.Host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	return host == "" || host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (w *Worker) handleHTTP(writer http.ResponseWriter, request *http.Request) {
	if !isLocalWorkerRequest(request) {
		writeJSON(writer, http.StatusForbidden, map[string]any{
			"error": map[string]any{"code": "FORBIDDEN"},
		})
		return
	}
	path := request.URL.Path
	switch {
	case request.Method == http.MethodGet && path == "/heartbeat":
		status := http.StatusOK
		if w.st.isStopRequested() {
			status = http.StatusServiceUnavailable
		}
		writeJSON(writer, status, w.st.heartbeatPayload())

	case request.Method == http.MethodGet && path == "/status":
		writeJSON(writer, http.StatusOK, w.st.heartbeatPayload())

	case request.Method == http.MethodGet && path == "/qr":
		w.serveQR(writer)

	case request.Method == http.MethodPost && path == "/stop":
		w.st.requestStop()
		writeJSON(writer, http.StatusAccepted, map[string]any{"activity_status": "stopping"})

	case request.Method == http.MethodPost && path == "/login":
		w.handleLogin()
		writeJSON(writer, http.StatusAccepted, map[string]any{"login_status": w.st.currentLoginStatus()})

	case request.Method == http.MethodPost && path == "/logout":
		w.handleLogout()
		writeJSON(writer, http.StatusAccepted, map[string]any{"login_status": w.st.currentLoginStatus()})

	case request.Method == http.MethodPost && path == "/qr/refresh":
		w.handleQRRefresh()
		loginStatus := w.st.currentLoginStatus()
		var qrURL any
		if loginStatus == "waiting_qr" {
			qrURL = "/qr"
		}
		writeJSON(writer, http.StatusOK, map[string]any{
			"login_status": loginStatus,
			"qr_url":       qrURL,
		})

	case request.Method == http.MethodPost && path == "/send":
		payload := readJSONBody(request)
		result := w.sendToPlatform(payload)
		if result.ok {
			writeJSON(writer, http.StatusOK, map[string]any{
				"ok":                  true,
				"platform_message_id": result.platformID,
			})
			return
		}
		writeJSON(writer, http.StatusServiceUnavailable, map[string]any{
			"ok":         false,
			"error_code": result.errorCode,
			"message":    result.message,
		})

	case request.Method == http.MethodPost && path == "/revoke":
		writeActionResult(writer, w.revokeMessage(readJSONBody(request)))

	case request.Method == http.MethodPost && path == "/react":
		writeActionResult(writer, w.reactMessage(readJSONBody(request)))

	case request.Method == http.MethodPost && path == "/typing":
		writeActionResult(writer, w.sendTyping(readJSONBody(request)))

	case request.Method == http.MethodPost && path == "/seen":
		writeActionResult(writer, w.sendSeen(readJSONBody(request)))

	case request.Method == http.MethodPost && path == "/inbound":
		w.pushInbound(readJSONBody(request))
		writeJSON(writer, http.StatusAccepted, map[string]any{"status": "accepted"})

	default:
		writeJSON(writer, http.StatusNotFound, map[string]any{
			"error": map[string]any{"code": "NOT_FOUND"},
		})
	}
}

// writeJSON matches BaseHTTPRequestHandler's JSON reply: no charset on the
// content type, an explicit Content-Length and a stable Server header.
func writeJSON(writer http.ResponseWriter, status int, body map[string]any) {
	data, err := jsonx.Marshal(body)
	if err != nil {
		data = []byte(`{"error":{"code":"INTERNAL_ERROR"}}`)
		status = http.StatusInternalServerError
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	writer.Header().Set("Server", "ControlPlaneConnectorWorker/1.0")
	writer.WriteHeader(status)
	_, _ = writer.Write(data)
}

func writeActionResult(writer http.ResponseWriter, result sendResult) {
	if result.ok {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeJSON(writer, http.StatusServiceUnavailable, map[string]any{
		"ok":         false,
		"error_code": result.errorCode,
		"message":    result.message,
	})
}

// readJSONBody mirrors _read_json: a missing or invalid body decodes to {}.
func readJSONBody(request *http.Request) map[string]any {
	if request.Body == nil {
		return map[string]any{}
	}
	raw, err := io.ReadAll(request.Body)
	if err != nil || len(raw) == 0 {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return map[string]any{}
	}
	return decoded
}

// qrExpired answers 410 with the QR error envelope.
func qrExpired(writer http.ResponseWriter, message string) {
	writeJSON(writer, http.StatusGone, map[string]any{
		"error": map[string]any{"code": "QR_EXPIRED", "message": message},
	})
}

// serveQR serves auth/qr.png while the login state allows it.
func (w *Worker) serveQR(writer http.ResponseWriter) {
	current := w.st.snapshot()
	if current.loginStatus != "waiting_qr" {
		qrExpired(writer, "Mã QR chưa sẵn sàng.")
		return
	}
	// WhatsApp rotates its QR on the server side; the current image is always
	// valid, so no TTL check here (Zalo keeps its expiry).
	if w.st.platform != "whatsapp" && current.qrExpiresAt != nil &&
		nowSeconds() > *current.qrExpiresAt {
		qrExpired(writer, "Mã QR đã hết hạn.")
		return
	}
	qrPath := filepath.Join(w.cfg.AuthDir(), "qr.png")
	if !isFile(qrPath) {
		qrExpired(writer, "Mã QR chưa được tạo.")
		return
	}
	data, err := os.ReadFile(qrPath)
	if err != nil {
		qrExpired(writer, "Không đọc được mã QR.")
		return
	}
	// GOWA renders its pairing QR through the gateway image endpoint; trust the
	// bytes instead of assuming PNG.
	contentType := "image/png"
	if w.st.platform == "whatsapp" {
		contentType = http.DetectContentType(data)
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	writer.Header().Set("Server", "ControlPlaneConnectorWorker/1.0")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
}

// pushInbound forwards an inbound payload to the Control Plane webhook.
func (w *Worker) pushInbound(payload map[string]any) {
	body := make(map[string]any, len(payload)+2)
	for key, value := range payload {
		body[key] = value
	}
	if _, present := body["instance_id"]; !present {
		body["instance_id"] = w.st.instanceID
	}
	if _, present := body["platform"]; !present {
		body["platform"] = w.st.platform
	}
	_, err := w.httpJSON(
		w.controlPlaneURL+"/api/webhooks/"+w.st.platform,
		http.MethodPost,
		body,
		5*time.Second,
		nil,
	)
	if err != nil {
		w.logf("[worker:%s] inbound push lỗi: %v", w.st.instanceID, err)
	}
}
