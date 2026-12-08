package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/gowa"
)

// WhatsApp runs on GOWA (aldinokemal/go-whatsapp-web-multidevice): one shared Go
// gateway with a device slot per bot. The worker is the only component that
// drives its REST API; inbound messages reach the Control Plane through the
// per-device webhook GOWA is configured with here.

const gowaDefaultQRTTL = 45.0

func (w *Worker) gowaClient() *gowa.Client {
	user, password, _ := strings.Cut(envOr("GOWA_BASIC_AUTH", ""), ":")
	return gowa.New(gowa.Config{
		BaseURL:  envOr("GOWA_BASE_URL", "http://127.0.0.1:3001"),
		Username: user,
		Password: password,
		DeviceID: envOr("GOWA_DEVICE_ID", w.st.instanceID),
	})
}

func (w *Worker) gowaWebhook() (string, string) {
	return strings.TrimSpace(os.Getenv("GOWA_WEBHOOK_URL")),
		strings.TrimSpace(os.Getenv("GOWA_WEBHOOK_SECRET"))
}

func gowaContext(seconds float64) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Duration(seconds*float64(time.Second)))
}

// normalizeWhatsAppIdentity turns GOWA's phone/JID into one stable key so the
// same number cannot be paired to a second bot under a different format.
func normalizeWhatsAppIdentity(phone, jid string) string {
	// The JID is canonical (country code) while Phone may be formatted for the
	// local region, so prefer the JID and fall back to Phone.
	value := strings.TrimSpace(jid)
	if value == "" {
		value = strings.TrimSpace(phone)
	}
	if at := strings.Index(value, "@"); at > 0 {
		value = value[:at]
	}
	if colon := strings.Index(value, ":"); colon > 0 {
		value = value[:colon]
	}
	digits := strings.Map(func(char rune) rune {
		if char >= '0' && char <= '9' {
			return char
		}
		return -1
	}, value)
	return digits
}

// ensureGOWADevice creates the device slot on first use and always re-points its
// webhook at this Control Plane, so a rotated secret or a different port is
// picked up on the next bot start.
// gowaDeviceMissing reports whether the gateway answered "device not found".
// GOWA v9 returns 500 INTERNAL_SERVER_ERROR ("Panic recovered in middleware:
// device ... not found") for an unknown device instead of a clean 404, so the
// message is matched too; the client's ErrDeviceNotFound still covers 404.
func gowaDeviceMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gowa.ErrDeviceNotFound) {
		return true
	}
	var apiErr *gowa.Error
	if errors.As(err, &apiErr) && strings.Contains(strings.ToLower(apiErr.Message), "not found") {
		return strings.Contains(strings.ToLower(apiErr.Message), "device")
	}
	return false
}

func (w *Worker) ensureGOWADevice(ctx context.Context) error {
	client := w.gowaClient()
	webhookURL, secret := w.gowaWebhook()
	device, err := client.Device(ctx)
	if gowaDeviceMissing(err) {
		name := w.cfg.Name
		if name == "" {
			name = w.st.instanceID
		}
		device, err = client.EnsureDevice(ctx, name, webhookURL, secret)
	}
	if err != nil {
		return err
	}
	_ = device
	if webhookURL != "" {
		if err := client.SetWebhook(ctx, webhookURL, secret); err != nil {
			return err
		}
	}
	return nil
}

// gowaLogin asks GOWA for a fresh QR, downloads the image and records it as
// auth/qr.png, which the /qr contract serves to the frontend.
func (w *Worker) gowaLogin(generation int64) {
	ctx, cancel := gowaContext(30)
	defer cancel()
	client := w.gowaClient()
	// A newer kick (or a successful scan) invalidates this attempt: without the
	// generation check an older goroutine could overwrite "connected" with
	// waiting_qr/auth_error and even re-create qr.png after the scan.
	stale := func() bool {
		return w.loginGen.Load() != generation || w.st.currentLoginStatus() == "connected"
	}

	qr, err := client.Login(ctx)
	if stale() {
		return
	}
	if gowaDeviceMissing(err) {
		if ensureErr := w.ensureGOWADevice(ctx); ensureErr != nil {
			if stale() {
				return
			}
			w.st.setLogin("auth_error", strPtr("Không tạo được thiết bị WhatsApp trên GOWA."))
			w.logf("gowa ensure device: %v", ensureErr)
			return
		}
		qr, err = client.Login(ctx)
	}
	if err != nil {
		if stale() {
			return
		}
		w.st.setLogin("auth_error", strPtr("Không lấy được mã QR từ GOWA."))
		w.logf("gowa login: %v", err)
		return
	}

	if stale() {
		return
	}
	data, contentType, err := client.FetchQR(ctx, qr.Link)
	if stale() {
		return
	}
	if err != nil || len(data) == 0 {
		w.st.setLogin("login_pending", nil)
		w.logf("gowa qr fetch: %v", err)
		return
	}
	qrPath := filepath.Join(w.cfg.AuthDir(), "qr.png")
	if err := os.MkdirAll(filepath.Dir(qrPath), 0o755); err != nil {
		w.st.setLogin("login_pending", nil)
		return
	}
	// Write through a temp file: /qr may read this path concurrently and a
	// truncated PNG was served with a matching (partial) Content-Length.
	tempPath := qrPath + ".tmp"
	if err := os.WriteFile(tempPath, data, 0o644); err != nil {
		w.st.setLogin("login_pending", nil)
		return
	}
	if err := os.Rename(tempPath, qrPath); err != nil {
		_ = os.Remove(tempPath)
		w.st.setLogin("login_pending", nil)
		return
	}
	w.logf("đã nhận mã QR WhatsApp (%s, %d bytes)", contentType, len(data))

	ttl := gowaDefaultQRTTL
	if qr.DurationSeconds > 0 {
		ttl = float64(qr.DurationSeconds)
	}
	now := nowSeconds()
	w.st.mutate(func(current *state) {
		current.qrReadyAt = &now
		expiresAt := now + ttl
		current.qrExpiresAt = &expiresAt
		current.qrMtime = &now
	})
	w.st.setLogin("waiting_qr", nil)
}

// kickGOWALogin starts a login attempt without blocking the observer. It is
// rate limited to one attempt every 10 seconds unless forced by the operator.
func (w *Worker) kickGOWALogin(force bool) {
	now := nowSeconds()
	allowed := false
	w.st.mutate(func(current *state) {
		if force || now-current.lastSessionKick >= 10 {
			current.lastSessionKick = now
			allowed = true
		}
	})
	if !allowed {
		return
	}
	go w.gowaLogin(w.loginGen.Add(1))
}

// gowaStatus fetches the device status, creating the slot when it is missing.
func (w *Worker) gowaStatus() (gowa.Status, error) {
	ctx, cancel := gowaContext(5)
	defer cancel()
	client := w.gowaClient()
	status, err := client.Status(ctx)
	if gowaDeviceMissing(err) {
		if ensureErr := w.ensureGOWADevice(ctx); ensureErr != nil {
			return gowa.Status{}, ensureErr
		}
		return client.Status(ctx)
	}
	return status, err
}

// gowaStarted reports whether the shared gateway is reachable at all.
func (w *Worker) gowaStarted() bool {
	ctx, cancel := gowaContext(3)
	defer cancel()
	return w.gowaClient().Health(ctx) == nil
}
