package gowa

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testUser   = "bot"
	testPass   = "s3cret"
	testDevice = "bot-1"
)

func newClient(t *testing.T, serverURL string) *Client {
	t.Helper()
	return New(Config{
		BaseURL:  serverURL + "/",
		Username: testUser,
		Password: testPass,
		DeviceID: testDevice,
	})
}

func requireBasicAuth(t *testing.T, r *http.Request) {
	t.Helper()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testUser+":"+testPass))
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("%s %s: Authorization = %q, want %q", r.Method, r.URL.Path, got, want)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, status int, payload any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

// envelope mirrors GOWA's response envelope.
func gatewayEnvelope(code string, status int, message string, results any) map[string]any {
	body := map[string]any{"code": code, "message": message, "status": status}
	if results != nil {
		body["results"] = results
	}
	return body
}

func TestSendTextRequestHeadersAndMessageID(t *testing.T) {
	var (
		gotMethod      string
		gotPath        string
		gotDevice      string
		gotContentType string
		gotBody        map[string]string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotDevice = r.Header.Get("X-Device-Id")
		gotContentType = r.Header.Get("Content-Type")
		gotBody = map[string]string{}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Success", map[string]any{
			"message_id": "3EB0B430B6F8F1D0E053AC120E0A9E5C",
			"status":     "send success",
		}))
	}))
	defer server.Close()

	id, err := newClient(t, server.URL).SendText(context.Background(), "6289685028129@s.whatsapp.net", "hello")
	if err != nil {
		t.Fatalf("SendText: %v", err)
	}
	if want := "3EB0B430B6F8F1D0E053AC120E0A9E5C"; id != want {
		t.Fatalf("message id = %q, want %q", id, want)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/send/message" {
		t.Errorf("path = %q, want /send/message", gotPath)
	}
	if gotDevice != testDevice {
		t.Errorf("X-Device-Id = %q, want %q", gotDevice, testDevice)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotBody["phone"] != "6289685028129@s.whatsapp.net" || gotBody["message"] != "hello" {
		t.Errorf("request body = %#v", gotBody)
	}
}

func TestStatusDecodesConnectionFlags(t *testing.T) {
	cases := []struct {
		name      string
		connected bool
		loggedIn  bool
	}{
		{name: "connected and logged in", connected: true, loggedIn: true},
		{name: "connected but logged out", connected: true, loggedIn: false},
		{name: "logged in but disconnected", connected: false, loggedIn: true},
		{name: "disconnected and logged out", connected: false, loggedIn: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				if r.URL.Path != "/devices/"+testDevice+"/status" {
					t.Errorf("path = %q, want /devices/%s/status", r.URL.Path, testDevice)
				}
				if got := r.Header.Get("X-Device-Id"); got != "" {
					t.Errorf("X-Device-Id = %q, want header omitted on /devices/{id} paths", got)
				}
				writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Device status", map[string]any{
					"device_id":    testDevice,
					"is_connected": testCase.connected,
					"is_logged_in": testCase.loggedIn,
				}))
			}))
			defer server.Close()

			status, err := newClient(t, server.URL).Status(context.Background())
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if status.DeviceID != testDevice {
				t.Errorf("DeviceID = %q, want %q", status.DeviceID, testDevice)
			}
			if status.Connected != testCase.connected {
				t.Errorf("Connected = %v, want %v", status.Connected, testCase.connected)
			}
			if status.LoggedIn != testCase.loggedIn {
				t.Errorf("LoggedIn = %v, want %v", status.LoggedIn, testCase.loggedIn)
			}
		})
	}
}

func TestLoginPreservesQRLink(t *testing.T) {
	cases := []struct {
		name     string
		link     string
		duration int
	}{
		{name: "relative statics link", link: "/statics/images/qrcode/scan-qr-b0b7bb43.png", duration: 30},
		{name: "absolute link", link: "http://127.0.0.1:3001/statics/images/qrcode/qr.png", duration: 60},
		{name: "empty link", link: "", duration: 0},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				if r.Method != http.MethodGet || r.URL.Path != "/devices/"+testDevice+"/login" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Login success", map[string]any{
					"device_id":   testDevice,
					"qr_link":     testCase.link,
					"qr_duration": testCase.duration,
				}))
			}))
			defer server.Close()

			qr, err := newClient(t, server.URL).Login(context.Background())
			if err != nil {
				t.Fatalf("Login: %v", err)
			}
			if qr.Link != testCase.link {
				t.Errorf("Link = %q, want %q (must be preserved verbatim)", qr.Link, testCase.link)
			}
			if qr.DurationSeconds != testCase.duration {
				t.Errorf("DurationSeconds = %d, want %d", qr.DurationSeconds, testCase.duration)
			}
		})
	}
}

func TestDevicePath404IsDeviceNotFound(t *testing.T) {
	calls := []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{name: "Device", call: func(ctx context.Context, c *Client) error {
			_, err := c.Device(ctx)
			return err
		}},
		{name: "Status", call: func(ctx context.Context, c *Client) error {
			_, err := c.Status(ctx)
			return err
		}},
		{name: "Login", call: func(ctx context.Context, c *Client) error {
			_, err := c.Login(ctx)
			return err
		}},
		{name: "Logout", call: func(ctx context.Context, c *Client) error {
			return c.Logout(ctx)
		}},
		{name: "Reconnect", call: func(ctx context.Context, c *Client) error {
			return c.Reconnect(ctx)
		}},
		{name: "SetWebhook", call: func(ctx context.Context, c *Client) error {
			return c.SetWebhook(ctx, "https://cp.example/hooks/gowa", "hook-secret")
		}},
	}
	for _, testCase := range calls {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				writeJSON(t, w, http.StatusNotFound, gatewayEnvelope("404", http.StatusNotFound, "Device not found", nil))
			}))
			defer server.Close()

			err := testCase.call(context.Background(), newClient(t, server.URL))
			if err == nil {
				t.Fatal("expected an error")
			}
			if !errors.Is(err, ErrDeviceNotFound) {
				t.Fatalf("errors.Is(err, ErrDeviceNotFound) = false; err = %v", err)
			}
			var apiErr *Error
			if errors.As(err, &apiErr) {
				t.Fatalf("device-not-found should not surface as *Error, got %#v", apiErr)
			}
		})
	}

	t.Run("send 404 stays a typed error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(t, w, http.StatusNotFound, gatewayEnvelope("404", http.StatusNotFound, "Not found", nil))
		}))
		defer server.Close()

		_, err := newClient(t, server.URL).SendText(context.Background(), "628@s.whatsapp.net", "hi")
		if err == nil {
			t.Fatal("expected an error")
		}
		if errors.Is(err, ErrDeviceNotFound) {
			t.Fatal("a 404 outside /devices/{id} must not be ErrDeviceNotFound")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("errors.As(*Error) = false; err = %v", err)
		}
		if apiErr.Status != http.StatusNotFound {
			t.Fatalf("Status = %d, want 404", apiErr.Status)
		}
	})
}

func TestEnvelopeErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		httpStatus int
		code       string
		message    string
		status     int
		rawBody    string
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{
			name:       "bad request envelope",
			httpStatus: http.StatusBadRequest,
			code:       "BAD_REQUEST",
			message:    "field cannot be blank",
			status:     http.StatusBadRequest,
			wantStatus: http.StatusBadRequest,
			wantCode:   "BAD_REQUEST",
			wantMsg:    "field cannot be blank",
		},
		{
			name:       "conflict envelope",
			httpStatus: http.StatusConflict,
			code:       "DEVICE_ALREADY_EXISTS",
			message:    "device already exists",
			status:     http.StatusConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "DEVICE_ALREADY_EXISTS",
			wantMsg:    "device already exists",
		},
		{
			name:       "failure envelope on http 200",
			httpStatus: http.StatusOK,
			code:       "DEVICE_NOT_CONNECTED",
			message:    "you are not loggin",
			status:     http.StatusInternalServerError,
			wantStatus: http.StatusInternalServerError,
			wantCode:   "DEVICE_NOT_CONNECTED",
			wantMsg:    "you are not loggin",
		},
		{
			name:       "non json error body",
			httpStatus: http.StatusInternalServerError,
			rawBody:    "boom",
			wantStatus: http.StatusInternalServerError,
			wantMsg:    "Internal Server Error",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				if testCase.rawBody != "" {
					w.WriteHeader(testCase.httpStatus)
					_, _ = io.WriteString(w, testCase.rawBody)
					return
				}
				writeJSON(t, w, testCase.httpStatus, gatewayEnvelope(testCase.code, testCase.status, testCase.message, nil))
			}))
			defer server.Close()

			_, err := newClient(t, server.URL).SendText(context.Background(), "628@s.whatsapp.net", "hi")
			if err == nil {
				t.Fatal("expected an error")
			}
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As(*Error) = false; err = %v", err)
			}
			if apiErr.Status != testCase.wantStatus {
				t.Errorf("Status = %d, want %d", apiErr.Status, testCase.wantStatus)
			}
			if apiErr.Code != testCase.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, testCase.wantCode)
			}
			if apiErr.Message != testCase.wantMsg {
				t.Errorf("Message = %q, want %q", apiErr.Message, testCase.wantMsg)
			}
			if testCase.wantCode != "" && !strings.Contains(err.Error(), testCase.wantCode) {
				t.Errorf("Error() = %q, want it to mention %q", err.Error(), testCase.wantCode)
			}
			if errors.Is(err, ErrDeviceNotFound) {
				t.Error("plain API errors must not match ErrDeviceNotFound")
			}
		})
	}
}

func TestSetWebhookSubscribesToReactions(t *testing.T) {
	var gotBody map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		if r.Method != http.MethodPatch || r.URL.Path != "/devices/"+testDevice+"/webhook" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotBody = map[string]string{}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Webhook updated", nil))
	}))
	defer server.Close()

	err := newClient(t, server.URL).SetWebhook(context.Background(),
		"https://cp.example/hooks/gowa", "hook-secret")
	if err != nil {
		t.Fatalf("SetWebhook: %v", err)
	}
	if got := gotBody["webhook_events"]; got != "message,message.ack,message.reaction" {
		t.Fatalf("webhook_events = %q", got)
	}
	if gotBody["webhook_url"] != "https://cp.example/hooks/gowa" || gotBody["webhook_secret"] != "hook-secret" {
		t.Fatalf("webhook payload = %#v", gotBody)
	}
}

func TestEnsureDeviceCreatesOrFallsBack(t *testing.T) {
	t.Run("creates the device slot", func(t *testing.T) {
		var gotBody map[string]string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requireBasicAuth(t, r)
			if r.Method != http.MethodPost || r.URL.Path != "/devices" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			gotBody = map[string]string{}
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Errorf("decode body: %v", err)
			}
			if got := r.Header.Get("X-Device-Id"); got != "" {
				t.Errorf("X-Device-Id = %q, want header omitted on POST /devices", got)
			}
			writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Device added", map[string]any{
				"id":           "gw-42",
				"display_name": "GOWA device",
				"state":        "disconnected",
				"jid":          "",
			}))
		}))
		defer server.Close()

		device, err := newClient(t, server.URL).EnsureDevice(context.Background(), "Bot One", "https://cp.example/hooks/gowa", "hook-secret")
		if err != nil {
			t.Fatalf("EnsureDevice: %v", err)
		}
		if device.ID != "gw-42" {
			t.Errorf("Device.ID = %q, want the results.id from POST /devices", device.ID)
		}
		if device.State != "disconnected" {
			t.Errorf("Device.State = %q", device.State)
		}
		wantBody := map[string]string{
			"device_id":      testDevice,
			"webhook_url":    "https://cp.example/hooks/gowa",
			"webhook_secret": "hook-secret",
		}
		for key, want := range wantBody {
			if gotBody[key] != want {
				t.Errorf("POST /devices body[%q] = %q, want %q", key, gotBody[key], want)
			}
		}
	})

	alreadyExistsCases := []struct {
		name       string
		httpStatus int
		code       string
		message    string
	}{
		{name: "400 code says exists", httpStatus: http.StatusBadRequest, code: "DEVICE_ALREADY_EXISTS", message: "device already exists"},
		{name: "400 message says exists", httpStatus: http.StatusBadRequest, code: "BAD_REQUEST", message: "Device with id bot-1 already Exists"},
		{name: "409 conflict", httpStatus: http.StatusConflict, code: "CONFLICT", message: "device already exists"},
	}
	for _, testCase := range alreadyExistsCases {
		t.Run(testCase.name, func(t *testing.T) {
			var getCalls int32
			mux := http.NewServeMux()
			mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				if r.Method != http.MethodPost {
					t.Errorf("method = %q, want POST", r.Method)
				}
				writeJSON(t, w, testCase.httpStatus, gatewayEnvelope(testCase.code, testCase.httpStatus, testCase.message, nil))
			})
			mux.HandleFunc("/devices/"+testDevice, func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				atomic.AddInt32(&getCalls, 1)
				if r.Method != http.MethodGet {
					t.Errorf("method = %q, want GET", r.Method)
				}
				writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Device info", map[string]any{
					"id":           testDevice,
					"phone_number": "628123456789",
					"display_name": "Bot One",
					"state":        "logged_in",
					"jid":          "628123456789@s.whatsapp.net",
				}))
			})
			server := httptest.NewServer(mux)
			defer server.Close()

			device, err := newClient(t, server.URL).EnsureDevice(context.Background(), "Bot One", "https://cp.example/hooks/gowa", "hook-secret")
			if err != nil {
				t.Fatalf("EnsureDevice: %v", err)
			}
			if got := atomic.LoadInt32(&getCalls); got != 1 {
				t.Fatalf("GET /devices/{id} calls = %d, want 1", got)
			}
			if device.ID != testDevice || device.Phone != "628123456789" || device.State != "logged_in" {
				t.Fatalf("device = %#v", device)
			}
		})
	}

	t.Run("other errors are returned", func(t *testing.T) {
		var getCalls int32
		mux := http.NewServeMux()
		mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(t, w, http.StatusInternalServerError, gatewayEnvelope("INTERNAL_SERVER_ERROR", http.StatusInternalServerError, "database is locked", nil))
		})
		mux.HandleFunc("/devices/"+testDevice, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&getCalls, 1)
			writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Device info", map[string]any{"id": testDevice}))
		})
		server := httptest.NewServer(mux)
		defer server.Close()

		_, err := newClient(t, server.URL).EnsureDevice(context.Background(), "Bot One", "https://cp.example/hooks/gowa", "hook-secret")
		if err == nil {
			t.Fatal("expected an error")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Code != "INTERNAL_SERVER_ERROR" {
			t.Fatalf("err = %v, want *Error with code INTERNAL_SERVER_ERROR", err)
		}
		if got := atomic.LoadInt32(&getCalls); got != 0 {
			t.Fatalf("GET /devices/{id} calls = %d, want 0", got)
		}
	})

	t.Run("create response without id falls back to the configured id", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Device added", map[string]any{}))
		}))
		defer server.Close()

		device, err := newClient(t, server.URL).EnsureDevice(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("EnsureDevice: %v", err)
		}
		if device.ID != testDevice {
			t.Fatalf("Device.ID = %q, want %q", device.ID, testDevice)
		}
	})
}

func TestSendImageMultipart(t *testing.T) {
	image := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01, 0x02}
	cases := []struct {
		name           string
		caption        string
		wantCaptionKey bool
	}{
		{name: "with caption", caption: "look at this", wantCaptionKey: true},
		{name: "without caption"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var (
				gotPhone       string
				gotCaption     string
				captionPresent bool
				gotFilename    string
				gotBytes       []byte
				gotDevice      string
				gotContentType string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requireBasicAuth(t, r)
				if r.Method != http.MethodPost || r.URL.Path != "/send/image" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				gotDevice = r.Header.Get("X-Device-Id")
				gotContentType = r.Header.Get("Content-Type")
				if err := r.ParseMultipartForm(4 << 20); err != nil {
					t.Errorf("ParseMultipartForm: %v", err)
					return
				}
				gotPhone = r.FormValue("phone")
				gotCaption = r.FormValue("caption")
				_, captionPresent = r.MultipartForm.Value["caption"]
				file, header, err := r.FormFile("image")
				if err != nil {
					t.Errorf("FormFile(image): %v", err)
					return
				}
				defer file.Close()
				gotFilename = header.Filename
				gotBytes, _ = io.ReadAll(file)
				writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Success", map[string]any{
					"message_id": "IMG-1",
				}))
			}))
			defer server.Close()

			id, err := newClient(t, server.URL).SendImage(context.Background(), "628123@s.whatsapp.net", testCase.caption, image, "photo.png")
			if err != nil {
				t.Fatalf("SendImage: %v", err)
			}
			if id != "IMG-1" {
				t.Errorf("message id = %q, want IMG-1", id)
			}
			if gotDevice != testDevice {
				t.Errorf("X-Device-Id = %q, want %q", gotDevice, testDevice)
			}
			if !strings.HasPrefix(gotContentType, "multipart/form-data; boundary=") {
				t.Errorf("Content-Type = %q, want multipart/form-data", gotContentType)
			}
			if gotPhone != "628123@s.whatsapp.net" {
				t.Errorf("phone part = %q", gotPhone)
			}
			if gotCaption != testCase.caption {
				t.Errorf("caption part = %q, want %q", gotCaption, testCase.caption)
			}
			if captionPresent != testCase.wantCaptionKey {
				t.Errorf("caption field present = %v, want %v", captionPresent, testCase.wantCaptionKey)
			}
			if gotFilename != "photo.png" {
				t.Errorf("filename = %q, want photo.png", gotFilename)
			}
			if !bytes.Equal(gotBytes, image) {
				t.Errorf("image bytes = %v, want %v", gotBytes, image)
			}
		})
	}
}

func TestSendFileMultipart(t *testing.T) {
	document := []byte("%PDF-1.7 fake document")
	var gotFilename, gotField string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		if r.Method != http.MethodPost || r.URL.Path != "/send/file" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			return
		}
		if len(r.MultipartForm.File) != 1 {
			t.Errorf("file parts = %d, want 1", len(r.MultipartForm.File))
		}
		for field, headers := range r.MultipartForm.File {
			gotField = field
			gotFilename = headers[0].Filename
		}
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Success", map[string]any{"message_id": "FILE-1"}))
	}))
	defer server.Close()

	id, err := newClient(t, server.URL).SendFile(context.Background(), "628123@s.whatsapp.net", "monthly report", document, "report.pdf")
	if err != nil {
		t.Fatalf("SendFile: %v", err)
	}
	if id != "FILE-1" {
		t.Errorf("message id = %q, want FILE-1", id)
	}
	if gotField != "file" {
		t.Errorf("file part field = %q, want file", gotField)
	}
	if gotFilename != "report.pdf" {
		t.Errorf("filename = %q, want report.pdf", gotFilename)
	}
}

func TestDownloadMediaTwoStep(t *testing.T) {
	const media = "PDF-BYTES"
	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/message/msg-1/download", func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if got := r.Header.Get("X-Device-Id"); got != testDevice {
			t.Errorf("X-Device-Id = %q, want %q", got, testDevice)
		}
		if got := r.URL.Query().Get("phone"); got != "628123@s.whatsapp.net" {
			t.Errorf("phone query = %q, want the url-escaped phone", got)
		}
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Media downloaded successfully", map[string]any{
			"status":     "Media downloaded successfully",
			"message_id": "msg-1",
			"media_type": "document",
			"filename":   "report.pdf",
			"file_path":  "/app/statics/media/628123/2026-06-09/report.pdf",
			"file_url":   server.URL + "/statics/media/628123/2026-06-09/report.pdf",
		}))
	})
	mux.HandleFunc("/statics/media/628123/2026-06-09/report.pdf", func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(w, media)
	})
	server = httptest.NewServer(mux)
	defer server.Close()

	data, filename, err := newClient(t, server.URL).DownloadMedia(context.Background(), "msg-1", "628123@s.whatsapp.net")
	if err != nil {
		t.Fatalf("DownloadMedia: %v", err)
	}
	if string(data) != media {
		t.Errorf("bytes = %q, want %q", data, media)
	}
	if filename != "report.pdf" {
		t.Errorf("filename = %q, want report.pdf", filename)
	}
}

func TestDownloadMediaFromStaticsPath(t *testing.T) {
	const media = "JPEG-BYTES"
	var requestedPath string
	mux := http.NewServeMux()
	mux.HandleFunc("/message/msg-2/download", func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Media downloaded successfully", map[string]any{
			"media_type": "image",
			"file_path":  "statics/media/2026-06-09/photo.jpg",
		}))
	})
	mux.HandleFunc("/statics/media/2026-06-09/photo.jpg", func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		requestedPath = r.URL.Path
		_, _ = io.WriteString(w, media)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	data, filename, err := newClient(t, server.URL).DownloadMedia(context.Background(), "msg-2", "628123@s.whatsapp.net")
	if err != nil {
		t.Fatalf("DownloadMedia: %v", err)
	}
	if string(data) != media {
		t.Errorf("bytes = %q, want %q", data, media)
	}
	if filename != "media" {
		t.Errorf("filename = %q, want the media fallback", filename)
	}
	if requestedPath != "/statics/media/2026-06-09/photo.jpg" {
		t.Errorf("requested path = %q", requestedPath)
	}
}

func TestDownloadMediaRejectsNonStaticsPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Media downloaded successfully", map[string]any{
			"filename":  "x.bin",
			"file_path": `C:\GOWA\data\media\x.bin`,
		}))
	}))
	defer server.Close()

	_, _, err := newClient(t, server.URL).DownloadMedia(context.Background(), "msg-3", "628123@s.whatsapp.net")
	if err == nil {
		t.Fatal("expected an error for a file_path outside statics")
	}
	if !strings.Contains(err.Error(), "file_url") {
		t.Errorf("error = %v, want it to explain the missing file_url", err)
	}
}

func TestDownloadMediaPropagatesDownloadErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/message/msg-4/download", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusNotFound, gatewayEnvelope("404", http.StatusNotFound, "Message not found", nil))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	_, _, err := newClient(t, server.URL).DownloadMedia(context.Background(), "msg-4", "628123@s.whatsapp.net")
	if err == nil {
		t.Fatal("expected an error")
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("err = %v, want *Error with status 404", err)
	}
	if errors.Is(err, ErrDeviceNotFound) {
		t.Fatal("message downloads are not device-scoped for 404 mapping")
	}
}

func TestFetchQRResolvesLink(t *testing.T) {
	const image = "JPEG-QR-BYTES"
	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/statics/images/qrcode/scan-qr.png", func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		if got := r.Header.Get("X-Device-Id"); got != "" {
			t.Errorf("X-Device-Id = %q, want header omitted for QR downloads", got)
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.WriteString(w, image)
	})
	mux.HandleFunc("/statics/missing.png", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	server = httptest.NewServer(mux)
	defer server.Close()

	cases := []struct {
		name string
		link string
	}{
		{name: "relative link", link: "/statics/images/qrcode/scan-qr.png"},
		{name: "absolute link", link: server.URL + "/statics/images/qrcode/scan-qr.png"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			data, contentType, err := newClient(t, server.URL).FetchQR(context.Background(), testCase.link)
			if err != nil {
				t.Fatalf("FetchQR: %v", err)
			}
			if string(data) != image {
				t.Errorf("bytes = %q, want %q", data, image)
			}
			if contentType != "image/jpeg" {
				t.Errorf("Content-Type = %q, want image/jpeg (must not be forced to png)", contentType)
			}
		})
	}

	if _, _, err := newClient(t, server.URL).FetchQR(context.Background(), "   "); err == nil {
		t.Fatal("expected an error for an empty QR link")
	}

	if _, _, err := newClient(t, server.URL).FetchQR(context.Background(), "/statics/missing.png"); err == nil {
		t.Fatal("expected an error for a missing QR image")
	}
}

func TestHealth(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requireBasicAuth(t, r)
			if r.Method != http.MethodGet || r.URL.Path != "/health" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			_, _ = io.WriteString(w, "OK")
		}))
		defer server.Close()

		if err := newClient(t, server.URL).Health(context.Background()); err != nil {
			t.Fatalf("Health: %v", err)
		}
	})

	t.Run("unhealthy", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()

		err := newClient(t, server.URL).Health(context.Background())
		if err == nil {
			t.Fatal("expected an error")
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) {
			t.Fatalf("errors.As(*Error) = false; err = %v", err)
		}
		if apiErr.Status != http.StatusServiceUnavailable {
			t.Errorf("Status = %d, want 503", apiErr.Status)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := server.URL
		server.Close()

		if err := newClient(t, url).Health(context.Background()); err == nil {
			t.Fatal("expected a transport error for a closed server")
		}
	})
}

func TestNewConfig(t *testing.T) {
	t.Run("trims base url and device id", func(t *testing.T) {
		custom := &http.Client{Timeout: time.Second}
		client := New(Config{BaseURL: "http://127.0.0.1:3001///", DeviceID: " dev ", HTTP: custom})
		if client.baseURL != "http://127.0.0.1:3001" {
			t.Errorf("baseURL = %q, want trailing slashes trimmed", client.baseURL)
		}
		if client.deviceID != "dev" {
			t.Errorf("deviceID = %q, want it trimmed", client.deviceID)
		}
		if client.http != custom {
			t.Error("provided http.Client was not kept")
		}
	})

	t.Run("default timeout", func(t *testing.T) {
		client := New(Config{BaseURL: "http://127.0.0.1:3001"})
		if client.http == nil || client.http.Timeout != 15*time.Second {
			t.Fatalf("default timeout = %v, want 15s", client.http.Timeout)
		}
	})

	t.Run("missing configuration", func(t *testing.T) {
		var hits int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&hits, 1)
			writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "ok", nil))
		}))
		defer server.Close()

		cases := []struct {
			name   string
			client *Client
			call   func(context.Context, *Client) error
		}{
			{name: "health without base url", client: New(Config{}), call: func(ctx context.Context, c *Client) error {
				return c.Health(ctx)
			}},
			{name: "device without base url", client: New(Config{DeviceID: testDevice}), call: func(ctx context.Context, c *Client) error {
				_, err := c.Device(ctx)
				return err
			}},
			{name: "status without device id", client: New(Config{BaseURL: server.URL}), call: func(ctx context.Context, c *Client) error {
				_, err := c.Status(ctx)
				return err
			}},
			{name: "send without device id", client: New(Config{BaseURL: server.URL}), call: func(ctx context.Context, c *Client) error {
				_, err := c.SendText(ctx, "628@s.whatsapp.net", "hi")
				return err
			}},
			{name: "fetch qr without device id", client: New(Config{BaseURL: server.URL}), call: func(ctx context.Context, c *Client) error {
				_, _, err := c.FetchQR(ctx, "/statics/qr.png")
				return err
			}},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				if err := testCase.call(context.Background(), testCase.client); err == nil {
					t.Fatal("expected a configuration error")
				}
			})
		}
		if got := atomic.LoadInt32(&hits); got != 0 {
			t.Fatalf("incomplete clients sent %d requests, want 0", got)
		}
	})
}

func TestContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "ok", nil))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := newClient(t, server.URL).Status(ctx)
	if err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is(err, context.Canceled) = false; err = %v", err)
	}
}

func TestErrorMessage(t *testing.T) {
	cases := []struct {
		name  string
		err   *Error
		parts []string
	}{
		{
			name:  "status and code",
			err:   &Error{Status: http.StatusBadRequest, Code: "BAD_REQUEST", Message: "field cannot be blank"},
			parts: []string{"field cannot be blank", "BAD_REQUEST", "400"},
		},
		{
			name:  "status only falls back to status text",
			err:   &Error{Status: http.StatusInternalServerError},
			parts: []string{"Internal Server Error", "500"},
		},
		{
			name:  "code only",
			err:   &Error{Code: "DEVICE_NOT_CONNECTED", Message: "you are not loggin"},
			parts: []string{"you are not loggin", "DEVICE_NOT_CONNECTED"},
		},
		{
			name:  "empty",
			err:   &Error{},
			parts: []string{"request failed"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			message := testCase.err.Error()
			if !strings.HasPrefix(message, "gowa: ") {
				t.Errorf("Error() = %q, want a gowa: prefix", message)
			}
			for _, part := range testCase.parts {
				if !strings.Contains(message, part) {
					t.Errorf("Error() = %q, want it to contain %q", message, part)
				}
			}
		})
	}
}
func TestRevokeAndReactRequests(t *testing.T) {
	var (
		paths  []string
		bodies []map[string]string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requireBasicAuth(t, r)
		paths = append(paths, r.URL.Path)
		body := map[string]string{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		bodies = append(bodies, body)
		writeJSON(t, w, http.StatusOK, gatewayEnvelope("SUCCESS", http.StatusOK, "Success", map[string]any{}))
	}))
	defer server.Close()

	client := newClient(t, server.URL)
	ctx := context.Background()
	if err := client.RevokeMessage(ctx, "m1", "6281@s.whatsapp.net"); err != nil {
		t.Fatalf("RevokeMessage: %v", err)
	}
	if err := client.ReactMessage(ctx, "m1", "6281@s.whatsapp.net", "❤️"); err != nil {
		t.Fatalf("ReactMessage: %v", err)
	}
	if len(paths) != 2 || paths[0] != "/message/m1/revoke" || paths[1] != "/message/m1/reaction" {
		t.Fatalf("paths = %#v", paths)
	}
	if bodies[0]["phone"] != "6281@s.whatsapp.net" {
		t.Fatalf("revoke body = %#v", bodies[0])
	}
	if bodies[1]["phone"] != "6281@s.whatsapp.net" || bodies[1]["emoji"] != "❤️" {
		t.Fatalf("reaction body = %#v", bodies[1])
	}
}
