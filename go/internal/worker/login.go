package worker

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// handleLogin mirrors _handle_login: ask the connector to start a login / QR
// flow.
func (w *Worker) handleLogin() {
	// Clear the operator-logout latch: an explicit login is the only thing that
	// may re-pair after "Đăng xuất".
	_ = os.Remove(w.loggedOutLatch())
	wasConnected := w.st.currentLoginStatus() == "connected"
	// Do not set login_pending before knowing the platform branch: an operator
	// clicking Login on a connected bot used to flip the status to
	// login_pending for a moment, and a concurrent send could read it and fail
	// with BOT_NOT_READY (TS-N2).
	now := nowSeconds()
	w.st.mutate(func(current *state) {
		current.loginRequestedAt = &now
		current.qrReadyAt = nil
		current.qrExpiresAt = nil
		current.qrMtime = nil
	})

	switch w.st.platform {
	case "zalo":
		if w.zaloTokenMode() {
			// The poller owns the session; it re-verifies the token and reports
			// the real state on the next loop.
			if strings.TrimSpace(w.zaloBotToken()) == "" {
				w.st.setLogin("auth_error", strPtr("Chưa cấu hình token Zalo Bot API."))
			} else {
				w.st.setLogin("login_pending", nil)
			}
			return
		}
		// The Zalo connector starts the QR flow on boot when no session file is
		// present. If it already has a session it is already connected.
		if !wasConnected {
			w.st.setLogin("login_pending", nil)
			w.st.mutate(func(current *state) {
				readyAt := nowSeconds()
				current.qrReadyAt = &readyAt
				expiresAt := readyAt + qrTTLSeconds
				current.qrExpiresAt = &expiresAt
			})
		} else {
			w.st.setLogin("connected", nil)
		}
	case "whatsapp":
		// Ask GOWA for a fresh pairing QR in the background; the observer
		// downloads the image and reports waiting_qr. A connected device has no
		// QR to show, so clicking login while connected is a no-op.
		if wasConnected {
			// Already paired: a GOWA login on a live device can answer 500 and
			// makes the UI flap connected -> login_pending -> auth_error.
			w.st.setLogin("connected", nil)
		} else {
			w.st.setLogin("login_pending", nil)
			go w.kickGOWALogin(true)
		}
	default:
		// Messenger uses a page token managed by the Control Plane secret store;
		// there is no QR flow. A stored token is the whole login, so confirm the
		// session right away instead of flashing "Đã đăng xuất" until the next
		// observer tick.
		if strings.TrimSpace(w.messengerPageToken()) != "" {
			w.st.setLogin("connected", nil)
		} else {
			w.st.setLogin("logged_out", nil)
		}
	}
}

// handleLogout mirrors _handle_logout.
func (w *Worker) handleLogout() {
	if w.st.platform == "whatsapp" {
		ctx, cancel := gowaContext(20)
		if err := w.gowaClient().Logout(ctx); err != nil {
			w.logf("gowa logout: %v", err)
		}
		cancel()
	}
	w.st.setLogin("logged_out", nil)
	_ = os.MkdirAll(w.cfg.AuthDir(), 0o755)
	_ = os.WriteFile(w.loggedOutLatch(), []byte("1"), 0o644)
	w.st.mutate(func(current *state) {
		current.qrReadyAt = nil
		current.qrExpiresAt = nil
		current.qrMtime = nil
		current.loginRequestedAt = nil
	})
	// Remove local session material; the Control Plane also clears the auth dir.
	for _, name := range []string{"zalo_session.json", "qr.png"} {
		_ = os.Remove(filepath.Join(w.cfg.AuthDir(), name))
	}
}

// loggedOutLatch is a marker on disk so the observer does not immediately
// re-pair a device the operator just logged out (it also survives a worker
// restart).
func (w *Worker) loggedOutLatch() string {
	return filepath.Join(w.cfg.AuthDir(), ".logged_out")
}

func (w *Worker) isLoggedOutByOperator() bool { return isFile(w.loggedOutLatch()) }

// handleQRRefresh mirrors _handle_qr_refresh.
func (w *Worker) handleQRRefresh() {
	if w.zaloTokenMode() {
		return
	}
	if w.st.platform == "whatsapp" {
		if w.st.currentLoginStatus() == "connected" {
			return
		}
		w.kickGOWALogin(true)
	}
	if w.st.platform == "zalo" {
		// The connector owns the zca-js loginQR callback. Ask it to call
		// actions.retry() so the QR is actually replaced, not just re-served.
		if base := w.st.connectorBaseURL(); base != "" {
			_, _ = w.httpJSON(base+"/api/qr/refresh", http.MethodPost, map[string]any{}, 15*time.Second, nil)
		}
	}
	w.st.setLogin("waiting_qr", nil)
	w.st.mutate(func(current *state) {
		readyAt := nowSeconds()
		current.qrReadyAt = &readyAt
		expiresAt := readyAt + qrTTLSeconds
		current.qrExpiresAt = &expiresAt
	})
}
