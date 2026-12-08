// Package gowa is a small, stdlib-only HTTP client for GOWA
// (aldinokemal/go-whatsapp-web-multidevice v8), the Go WhatsApp multi-device
// REST gateway.
//
// The client speaks the v8 JSON envelope ({"code":"SUCCESS","message":"...",
// "status":200,"results":{...}}), scopes every device-scoped call to one GOWA
// device (the bot instance id), and maps gateway failures onto *Error, with 404
// on /devices/{id} reported as ErrDeviceNotFound.
//
// The integration contract this package implements is written down in
// docs/GOWA_CONTRACT.md. That file is the source of truth for the endpoints,
// request/response shapes and webhook fields the control plane relies on; keep
// it in sync with any change here.
package gowa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	// defaultTimeout bounds every request when Config.HTTP is nil.
	defaultTimeout = 15 * time.Second
	// webhookEvents is the GOWA event whitelist this control plane needs:
	// inbound messages, delivery/read receipts (message.ack) and customer
	// reactions to our messages (message.reaction).
	webhookEvents = "message,message.ack,message.reaction"
	userAgent     = "botcontrolplane-gowa/1.0"
)

// Config configures a Client. BaseURL is the GOWA REST root, for example
// http://127.0.0.1:3001. Username and Password are the HTTP Basic credentials
// configured on the gateway (APP_BASIC_AUTH); both may be empty when the
// gateway runs without auth, but the Authorization header is still sent.
type Config struct {
	BaseURL  string
	Username string
	Password string
	// DeviceID is the GOWA device id, which is also our bot instance id.
	DeviceID string
	// HTTP is optional; when nil a client with a 15s timeout is used.
	HTTP *http.Client
}

// Client is an HTTP client for one GOWA device. It is safe for concurrent use
// as long as the underlying http.Client is.
type Client struct {
	baseURL  string
	username string
	password string
	deviceID string
	http     *http.Client
}

// New returns a Client for cfg. The base URL is trimmed of trailing slashes;
// no network I/O happens here.
func New(cfg Config) *Client {
	httpClient := cfg.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	return &Client{
		baseURL:  strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		username: cfg.Username,
		password: cfg.Password,
		deviceID: strings.TrimSpace(cfg.DeviceID),
		http:     httpClient,
	}
}

// Device is the GOWA device slot backing one bot instance.
type Device struct {
	ID          string
	Phone       string
	DisplayName string
	State       string // disconnected|connecting|connected|logged_in
	JID         string
}

// Status is the live connection state of the configured device.
type Status struct {
	DeviceID  string
	Connected bool
	LoggedIn  bool
}

// QR is the pairing link GOWA returned for Login. Link is exactly what the
// gateway sent and may be relative to the gateway base URL; use FetchQR to
// download the image.
type QR struct {
	Link            string
	DurationSeconds int
}

// Health probes GET /health. Any 2xx answer is healthy.
func (c *Client) Health(ctx context.Context) error {
	if err := c.requireBaseURL(); err != nil {
		return err
	}
	resp, err := c.send(ctx, http.MethodGet, c.baseURL+"/health", "", nil, false)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(body))
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return &Error{Status: resp.StatusCode, Message: message}
	}
	return nil
}

// Device returns the device slot via GET /devices/{id}.
func (c *Client) Device(ctx context.Context) (Device, error) {
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodGet,
		path:         c.devicePath(""),
		deviceScoped: true,
	})
	if err != nil {
		return Device{}, err
	}
	var payload devicePayload
	if err := decodeResults(raw, &payload); err != nil {
		return Device{}, err
	}
	return payload.device(c.deviceID), nil
}

// Status returns the connection state via GET /devices/{id}/status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodGet,
		path:         c.devicePath("/status"),
		deviceScoped: true,
	})
	if err != nil {
		return Status{}, err
	}
	var payload struct {
		DeviceID  string `json:"device_id"`
		Connected bool   `json:"is_connected"`
		LoggedIn  bool   `json:"is_logged_in"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return Status{}, err
	}
	status := Status{
		DeviceID:  payload.DeviceID,
		Connected: payload.Connected,
		LoggedIn:  payload.LoggedIn,
	}
	if status.DeviceID == "" {
		status.DeviceID = c.deviceID
	}
	return status, nil
}

// EnsureDevice creates the device slot with POST /devices and returns it. When
// the gateway answers 400/409 saying the device already exists, the existing
// slot is fetched with Device instead.
//
// displayName is accepted for callers that label bot instances, but GOWA v8's
// create-device schema (POST /devices) has no display_name field: it only takes
// device_id, webhook_url, webhook_secret, webhook_events and
// webhook_insecure_skip_verify. The label therefore stays on our side and is
// not transmitted; GOWA reports its own display_name in Device responses.
func (c *Client) EnsureDevice(ctx context.Context, displayName, webhookURL, webhookSecret string) (Device, error) {
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method: http.MethodPost,
		path:   "/devices",
		payload: map[string]string{
			"device_id":      c.deviceID,
			"webhook_url":    webhookURL,
			"webhook_secret": webhookSecret,
		},
	})
	if err != nil {
		var apiErr *Error
		if errors.As(err, &apiErr) && deviceAlreadyExists(apiErr) {
			return c.Device(ctx)
		}
		return Device{}, err
	}
	var payload devicePayload
	if err := decodeResults(raw, &payload); err != nil {
		return Device{}, err
	}
	return payload.device(c.deviceID), nil
}

// SetWebhook points the device at our webhook receiver via
// PATCH /devices/{id}/webhook. It always subscribes to
// "message,message.ack,message.reaction".
func (c *Client) SetWebhook(ctx context.Context, url, secret string) error {
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method: http.MethodPatch,
		path:   c.devicePath("/webhook"),
		payload: map[string]string{
			"webhook_url":    url,
			"webhook_secret": secret,
			"webhook_events": webhookEvents,
		},
		deviceScoped: true,
	})
	return err
}

// Login starts QR pairing via GET /devices/{id}/login. The returned link is
// kept verbatim (it may be relative) and can be fetched with FetchQR.
func (c *Client) Login(ctx context.Context) (QR, error) {
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodGet,
		path:         c.devicePath("/login"),
		deviceScoped: true,
	})
	if err != nil {
		return QR{}, err
	}
	var payload struct {
		DeviceID   string `json:"device_id"`
		QRLink     string `json:"qr_link"`
		QRDuration int    `json:"qr_duration"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return QR{}, err
	}
	return QR{Link: payload.QRLink, DurationSeconds: payload.QRDuration}, nil
}

// Logout logs the device out of WhatsApp but keeps the slot
// (POST /devices/{id}/logout).
func (c *Client) Logout(ctx context.Context) error {
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodPost,
		path:         c.devicePath("/logout"),
		deviceScoped: true,
	})
	return err
}

// Reconnect reconnects the device to WhatsApp
// (POST /devices/{id}/reconnect).
func (c *Client) Reconnect(ctx context.Context) error {
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodPost,
		path:         c.devicePath("/reconnect"),
		deviceScoped: true,
	})
	return err
}

// SendChatPresence starts or stops the WhatsApp typing indicator
// (POST /send/chat-presence). GOWA only exposes start/stop, so callers own the
// delay between the two calls.
func (c *Client) SendChatPresence(ctx context.Context, phone, action string) error {
	action = strings.ToLower(strings.TrimSpace(action))
	if action != "start" && action != "stop" {
		return fmt.Errorf("gowa: invalid chat presence action %q", action)
	}
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodPost,
		path:         "/send/chat-presence",
		payload:      map[string]string{"phone": phone, "action": action},
		deviceHeader: true,
	})
	return err
}

// RevokeMessage deletes a message for everyone via
// POST /message/{message_id}/revoke. WhatsApp only accepts the account's own
// messages, and only within its recall window.
func (c *Client) RevokeMessage(ctx context.Context, messageID, phone string) error {
	messageID = strings.TrimSpace(messageID)
	phone = strings.TrimSpace(phone)
	if messageID == "" || phone == "" {
		return errors.New("gowa: message_id and phone are required")
	}
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method: http.MethodPost,
		path:   "/message/" + url.PathEscape(messageID) + "/revoke",
		payload: map[string]string{
			"phone": phone,
		},
		deviceHeader: true,
	})
	return err
}

// ReactMessage sends an emoji reaction to a message via
// POST /message/{message_id}/reaction. An empty emoji removes the reaction.
func (c *Client) ReactMessage(ctx context.Context, messageID, phone, emoji string) error {
	messageID = strings.TrimSpace(messageID)
	phone = strings.TrimSpace(phone)
	if messageID == "" || phone == "" {
		return errors.New("gowa: message_id and phone are required")
	}
	_, err := c.doEnvelope(ctx, gatewayRequest{
		method: http.MethodPost,
		path:   "/message/" + url.PathEscape(messageID) + "/reaction",
		payload: map[string]string{
			"phone": phone,
			"emoji": emoji,
		},
		deviceHeader: true,
	})
	return err
}

// SendText sends a text message via POST /send/message and returns the GOWA
// message id from results.message_id.
func (c *Client) SendText(ctx context.Context, phone, message string) (string, error) {
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodPost,
		path:         "/send/message",
		payload:      map[string]string{"phone": phone, "message": message},
		deviceHeader: true,
	})
	if err != nil {
		return "", err
	}
	var payload struct {
		MessageID string `json:"message_id"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return "", err
	}
	return payload.MessageID, nil
}

// SendImage sends an image via POST /send/image (multipart field "image") and
// returns the GOWA message id.
func (c *Client) SendImage(ctx context.Context, phone, caption string, image []byte, filename string) (string, error) {
	return c.upload(ctx, "/send/image", "image", phone, caption, filename, image)
}

// SendFile sends a document via POST /send/file (multipart field "file") and
// returns the GOWA message id.
func (c *Client) SendFile(ctx context.Context, phone, caption string, file []byte, filename string) (string, error) {
	return c.upload(ctx, "/send/file", "file", phone, caption, filename, file)
}

// SendVideo sends a video via POST /send/video (multipart field "video") and
// returns the GOWA message id.
func (c *Client) SendVideo(ctx context.Context, phone, caption string, video []byte, filename string) (string, error) {
	return c.upload(ctx, "/send/video", "video", phone, caption, filename, video)
}

// FetchProfilePicture returns the WhatsApp profile-picture URL for a contact
// phone via GET /user/avatar. It returns "" when the contact has no picture.
func (c *Client) FetchProfilePicture(ctx context.Context, phone string) (string, error) {
	if err := c.requireDevice(); err != nil {
		return "", err
	}
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return "", errors.New("gowa: phone is required")
	}
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodGet,
		path:         "/user/avatar",
		query:        url.Values{"phone": {phone}},
		deviceHeader: true,
	})
	if err != nil {
		return "", err
	}
	var payload struct {
		URL string `json:"url"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return "", err
	}
	return strings.TrimSpace(payload.URL), nil
}

// DownloadMedia resolves media for an already-received message in two steps:
// GET /message/{id}/download?phone=... returns a JSON envelope with file_url /
// file_path / filename, then the bytes are fetched from that location (basic
// auth is sent on both requests). The returned filename falls back to "media".
func (c *Client) DownloadMedia(ctx context.Context, messageID, phone string) ([]byte, string, error) {
	if err := c.requireDevice(); err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(messageID) == "" {
		return nil, "", errors.New("gowa: message id is required")
	}
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodGet,
		path:         "/message/" + url.PathEscape(messageID) + "/download",
		query:        url.Values{"phone": {phone}},
		deviceHeader: true,
	})
	if err != nil {
		return nil, "", err
	}
	var payload struct {
		FileURL   string `json:"file_url"`
		FilePath  string `json:"file_path"`
		Filename  string `json:"filename"`
		MediaType string `json:"media_type"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return nil, "", err
	}
	var target string
	switch {
	case strings.TrimSpace(payload.FileURL) != "":
		target, err = c.resolveURL(payload.FileURL)
		if err != nil {
			return nil, "", err
		}
	default:
		staticPath, ok := staticsPath(payload.FilePath)
		if !ok {
			return nil, "", fmt.Errorf("gowa: download %s: gateway returned no file_url and file_path %q is not under statics", messageID, payload.FilePath)
		}
		target = c.baseURL + "/" + staticPath
	}
	data, _, err := c.getBinary(ctx, target)
	if err != nil {
		return nil, "", err
	}
	filename := payload.Filename
	if filename == "" {
		filename = "media"
	}
	return data, filename, nil
}

// FetchQR downloads the QR image for a link returned by Login. Empty links are
// rejected; relative links are resolved against the gateway base URL. Whatever
// Content-Type the gateway sent is returned unchanged.
func (c *Client) FetchQR(ctx context.Context, link string) ([]byte, string, error) {
	if err := c.requireDevice(); err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(link) == "" {
		return nil, "", errors.New("gowa: qr link is empty")
	}
	target, err := c.resolveURL(link)
	if err != nil {
		return nil, "", err
	}
	return c.getBinary(ctx, target)
}

// gatewayRequest describes one call against the GOWA REST API.
type gatewayRequest struct {
	method string
	path   string
	query  url.Values
	// payload is marshalled as JSON when non-nil.
	payload any
	// rawBody is used as-is for multipart uploads when payload is nil.
	rawBody     []byte
	contentType string
	// deviceHeader adds X-Device-Id. The OpenAPI marks that parameter on
	// /send/* and /message/*; /devices/{id}/* take the id in the path.
	deviceHeader bool
	// deviceScoped marks calls under /devices/{id}: a 404 there means the
	// device slot is gone and is reported as ErrDeviceNotFound.
	deviceScoped bool
}

type envelope struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Status  int             `json:"status"`
	Results json.RawMessage `json:"results"`
}

type devicePayload struct {
	ID          string `json:"id"`
	PhoneNumber string `json:"phone_number"`
	Phone       string `json:"phone"`
	DisplayName string `json:"display_name"`
	State       string `json:"state"`
	JID         string `json:"jid"`
}

func (p devicePayload) device(fallbackID string) Device {
	device := Device{
		ID:          p.ID,
		Phone:       p.PhoneNumber,
		DisplayName: p.DisplayName,
		State:       p.State,
		JID:         p.JID,
	}
	if device.Phone == "" {
		device.Phone = p.Phone
	}
	if device.ID == "" {
		device.ID = fallbackID
	}
	return device
}

func (c *Client) requireBaseURL() error {
	if c.baseURL == "" {
		return errors.New("gowa: base url is not configured")
	}
	return nil
}

func (c *Client) requireDevice() error {
	if err := c.requireBaseURL(); err != nil {
		return err
	}
	if c.deviceID == "" {
		return errors.New("gowa: device id is not configured")
	}
	return nil
}

// devicePath builds /devices/{id}{suffix} with the id path-escaped.
func (c *Client) devicePath(suffix string) string {
	return "/devices/" + url.PathEscape(c.deviceID) + suffix
}

func (c *Client) upload(ctx context.Context, endpoint, field, phone, caption, filename string, data []byte) (string, error) {
	if err := c.requireDevice(); err != nil {
		return "", err
	}
	if strings.TrimSpace(phone) == "" {
		return "", errors.New("gowa: phone is required")
	}
	if len(data) == 0 {
		return "", errors.New("gowa: upload payload is empty")
	}
	if strings.TrimSpace(filename) == "" {
		filename = field
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("phone", phone); err != nil {
		return "", fmt.Errorf("gowa: encode multipart phone: %w", err)
	}
	if caption != "" {
		if err := writer.WriteField("caption", caption); err != nil {
			return "", fmt.Errorf("gowa: encode multipart caption: %w", err)
		}
	}
	if err := writeFilePart(writer, field, filename, data); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("gowa: finish multipart body: %w", err)
	}
	raw, err := c.doEnvelope(ctx, gatewayRequest{
		method:       http.MethodPost,
		path:         endpoint,
		rawBody:      buf.Bytes(),
		contentType:  writer.FormDataContentType(),
		deviceHeader: true,
	})
	if err != nil {
		return "", err
	}
	var payload struct {
		MessageID string `json:"message_id"`
	}
	if err := decodeResults(raw, &payload); err != nil {
		return "", err
	}
	return payload.MessageID, nil
}

func writeFilePart(writer *multipart.Writer, field, filename string, data []byte) error {
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteMultipart(field), quoteMultipart(filename)))
	contentType := mime.TypeByExtension(path.Ext(filename))
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("gowa: create multipart part %q: %w", field, err)
	}
	if _, err := part.Write(data); err != nil {
		return fmt.Errorf("gowa: write multipart part %q: %w", field, err)
	}
	return nil
}

func quoteMultipart(value string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, `\"`).Replace(value)
}

// doEnvelope performs a JSON/multipart request and returns the validated
// results payload.
func (c *Client) doEnvelope(ctx context.Context, request gatewayRequest) (json.RawMessage, error) {
	if err := c.requireDevice(); err != nil {
		return nil, err
	}
	var body io.Reader
	contentType := request.contentType
	switch {
	case request.payload != nil:
		encoded, err := json.Marshal(request.payload)
		if err != nil {
			return nil, fmt.Errorf("gowa: encode %s request: %w", request.path, err)
		}
		body = bytes.NewReader(encoded)
		contentType = "application/json"
	case request.rawBody != nil:
		body = bytes.NewReader(request.rawBody)
	}
	target := c.baseURL + request.path
	if len(request.query) > 0 {
		target += "?" + request.query.Encode()
	}
	resp, err := c.send(ctx, request.method, target, contentType, body, request.deviceHeader)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gowa: read %s %s: %w", request.method, request.path, err)
	}
	return c.interpret(resp.StatusCode, raw, request.deviceScoped)
}

// send builds a context-aware request, always adds basic auth, and executes it.
func (c *Client) send(ctx context.Context, method, target, contentType string, body io.Reader, deviceHeader bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("gowa: build %s request: %w", method, err)
	}
	req.SetBasicAuth(c.username, c.password)
	req.Header.Set("User-Agent", userAgent)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if deviceHeader {
		req.Header.Set("X-Device-Id", c.deviceID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gowa: %s %s: %w", method, target, err)
	}
	return resp, nil
}

// getBinary downloads a non-envelope resource (QR image, media file) with basic
// auth and returns the body plus its Content-Type.
func (c *Client) getBinary(ctx context.Context, target string) ([]byte, string, error) {
	resp, err := c.send(ctx, http.MethodGet, target, "", nil, false)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		message := strings.TrimSpace(string(snippet))
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return nil, "", &Error{Status: resp.StatusCode, Message: message}
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("gowa: read %s: %w", target, err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// interpret validates the GOWA envelope of a finished response.
func (c *Client) interpret(status int, raw []byte, deviceScoped bool) (json.RawMessage, error) {
	var env envelope
	trimmed := bytes.TrimSpace(raw)
	hasEnvelope := false
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &env); err == nil {
			hasEnvelope = true
		}
	}
	if status == http.StatusNotFound && deviceScoped {
		return nil, fmt.Errorf("gowa: device %q: %w", c.deviceID, ErrDeviceNotFound)
	}
	if status >= 400 {
		apiErr := &Error{Status: status}
		if hasEnvelope {
			apiErr.Code = env.Code
			apiErr.Message = env.Message
		}
		if apiErr.Message == "" {
			apiErr.Message = http.StatusText(status)
		}
		return nil, apiErr
	}
	if hasEnvelope && env.Code != "" && !strings.EqualFold(env.Code, "SUCCESS") {
		apiErr := &Error{Status: env.Status, Code: env.Code, Message: env.Message}
		if apiErr.Status == 0 {
			apiErr.Status = status
		}
		return nil, apiErr
	}
	if !hasEnvelope && len(trimmed) > 0 {
		return nil, &Error{Status: status, Message: "gowa: unexpected non-JSON response: " + snippet(trimmed)}
	}
	return env.Results, nil
}

// resolveURL turns a gateway-provided link into an absolute http(s) URL.
func (c *Client) resolveURL(link string) (string, error) {
	link = strings.TrimSpace(link)
	if link == "" {
		return "", errors.New("gowa: link is empty")
	}
	parsed, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("gowa: parse link %q: %w", link, err)
	}
	if parsed.IsAbs() {
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return "", fmt.Errorf("gowa: unsupported link scheme %q", parsed.Scheme)
		}
		return parsed.String(), nil
	}
	if err := c.requireBaseURL(); err != nil {
		return "", err
	}
	return c.baseURL + "/" + strings.TrimPrefix(link, "/"), nil
}

// staticsPath reports whether filePath points inside GOWA's served statics
// directory and returns the URL-relative "statics/..." part.
func staticsPath(filePath string) (string, bool) {
	normalized := strings.ReplaceAll(strings.TrimSpace(filePath), "\\", "/")
	normalized = strings.TrimPrefix(normalized, "/")
	if strings.HasPrefix(normalized, "statics/") {
		return normalized, true
	}
	if index := strings.Index(normalized, "/statics/"); index >= 0 {
		return normalized[index+1:], true
	}
	return "", false
}

func decodeResults(raw json.RawMessage, target any) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("gowa: decode results: %w", err)
	}
	return nil
}

func snippet(raw []byte) string {
	const limit = 200
	text := strings.Join(strings.Fields(string(raw)), " ")
	if len(text) > limit {
		return text[:limit] + "..."
	}
	return text
}
