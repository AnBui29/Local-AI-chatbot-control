package worker

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/graphclient"
)

const (
	observeInterval      = 2 * time.Second
	connectorBootTimeout = 45 * time.Second
	qrTTLSeconds         = 60.0
	// A transient status-poll failure must not demote a live session to
	// "not connected": keep the connected state for this grace window so sends
	// do not fail with BOT_NOT_READY while the bridge is briefly busy.
	connectGraceSeconds = 25.0
	connectGraceMisses  = 3
)

// observe mirrors _observe: refresh login state, then record that the session is
// connected in the startup progress.
func (w *Worker) observe() {
	switch w.st.platform {
	case "zalo":
		w.observeZalo()
	case "whatsapp":
		w.observeWhatsApp()
	default:
		w.observeMessenger()
	}
	if w.st.currentLoginStatus() == "connected" {
		w.st.setStartup(90, "Đã kết nối phiên, đang hoàn tất khởi động")
	}
}

// observeZalo mirrors _observe_zalo.
func (w *Worker) observeZalo() {
	base := w.st.connectorBaseURL()
	if base == "" {
		return
	}
	data, err := w.httpJSON(base+"/api/status", http.MethodGet, nil, 3*time.Second, nil)
	if err != nil {
		if w.st.isConnectorReady() {
			w.st.setLogin("reconnecting", strPtr("Connector Zalo không phản hồi."))
		}
		return
	}
	w.st.setConnectorReady(true)
	connectorState := pyStrOr(data["state"])
	if truthy(data["connected"]) && connectorState == "connected" {
		w.captureZaloIdentity(data)
		w.st.setLogin("connected", nil)
		w.st.mutate(func(current *state) {
			current.qrReadyAt = nil
		})
		return
	}
	switch connectorState {
	case "waiting_qr", "authenticating":
		if truthy(data["qrAvailable"]) {
			w.st.mutate(func(current *state) {
				if current.qrReadyAt == nil {
					readyAt := nowSeconds()
					current.qrReadyAt = &readyAt
					expiresAt := readyAt + qrTTLSeconds
					current.qrExpiresAt = &expiresAt
				}
			})
			w.st.setLogin("waiting_qr", nil)
		} else {
			w.st.setLogin("login_pending", nil)
		}
		return
	case "error":
		w.st.setLogin("auth_error", strPtr(pyStrOr(data["error"])))
		return
	case "reconnecting":
		w.st.setLogin("reconnecting", nil)
		return
	}
	w.st.setLogin("login_pending", nil)
}

// captureZaloIdentity reads the connected account from the connector status.
// zca-js exposes userId/globalId plus the profile name and phone; userId is the
// stable key, phone may be hidden by the account's privacy settings.
func (w *Worker) captureZaloIdentity(data map[string]any) {
	profile, ok := data["profile"].(map[string]any)
	if !ok {
		return
	}
	key := pyStrOr(profile["userId"])
	if key == "" {
		key = pyStrOr(profile["globalId"])
	}
	name := pyStrOr(profile["displayName"])
	if name == "" {
		name = pyStrOr(profile["zaloName"])
	}
	if key != "" {
		w.st.setIdentity(key, name, pyStrOr(profile["phoneNumber"]))
	}
}

// observeWhatsApp tracks the GOWA device state. "logged_in" is authoritative:
// GOWA can report is_connected while the phone is still waiting for the QR scan.
func (w *Worker) observeWhatsApp() {
	if !w.gowaStarted() {
		if w.st.isConnectorReady() {
			w.st.setLogin("reconnecting", strPtr("GOWA không phản hồi."))
		}
		return
	}
	w.st.setConnectorReady(true)

	status, err := w.gowaStatus()
	if err != nil {
		// Tolerate a couple of failed polls before telling the operator the bot
		// is disconnected: a single 3s+5s timeout used to flip a healthy bot to
		// reconnecting and made every in-flight send fail with BOT_NOT_READY.
		misses := 0
		w.st.mutate(func(current *state) {
			current.observeMiss++
			misses = current.observeMiss
		})
		if w.st.currentLoginStatus() == "connected" && misses <= connectGraceMisses {
			w.logf("gowa status: %v (giữ connected, lần %d)", err, misses)
			return
		}
		w.st.setLogin("reconnecting", strPtr("Không đọc được trạng thái thiết bị WhatsApp."))
		w.logf("gowa status: %v", err)
		return
	}
	w.st.mutate(func(current *state) { current.observeMiss = 0 })
	if status.LoggedIn {
		wasConnected := w.st.currentLoginStatus() == "connected"
		if !wasConnected || !w.st.hasIdentity() {
			w.captureWhatsAppIdentity()
		}
		w.st.setLogin("connected", nil)
		// The connector eventually succeeded even if the boot deadline already
		// reported 95 ("timed out"); let the UI reach 100.
		w.st.setStartup(100, "Đã khởi động")
		_ = os.Remove(w.loggedOutLatch())
		w.st.mutate(func(current *state) {
			current.qrReadyAt = nil
			current.qrExpiresAt = nil
			current.disconnectedSince = 0
		})
		_ = os.Remove(filepath.Join(w.cfg.AuthDir(), "qr.png"))
		return
	}

	// An operator logout is a terminal state until someone presses Login again;
	// without this latch the next tick re-paired the device ~2s later.
	if w.isLoggedOutByOperator() {
		w.st.setLogin("logged_out", nil)
		return
	}

	now := nowSeconds()
	current := w.st.snapshot()
	qrPath := filepath.Join(w.cfg.AuthDir(), "qr.png")
	qrOnDisk := isFile(qrPath)
	qrFresh := current.qrReadyAt != nil && current.qrExpiresAt != nil &&
		now < *current.qrExpiresAt && qrOnDisk
	if qrFresh {
		w.st.setLogin("waiting_qr", nil)
		return
	}
	w.kickGOWALogin(false)
	// Keep the previous image on screen while the replacement is being
	// downloaded. /qr already treats the current WhatsApp image as valid, so
	// flipping to login_pending here only hides a usable QR for a few seconds.
	if qrOnDisk {
		w.st.setLogin("waiting_qr", nil)
		return
	}
	w.st.setLogin("login_pending", nil)
}

// observeMessenger mirrors _observe_messenger: Messenger runs through the Graph
// API with a page token held in the Control Plane secret store, so there is no
// QR or local session and the worker is connected only when the operator has
// configured the token.
func (w *Worker) observeMessenger() {
	w.st.setConnectorReady(true)
	token := strings.TrimSpace(w.messengerPageToken())
	if token == "" {
		// The Page config was removed: stop reporting the old Page so the
		// control plane does not re-claim the binding it just released.
		w.st.clearIdentity()
		w.messengerMu.Lock()
		w.messengerTokenValue = ""
		w.messengerCheckedAt = time.Time{}
		w.messengerKnown = false
		w.messengerAlive = false
		w.messengerVerifiedPageID = ""
		w.messengerVerifiedPageName = ""
		w.messengerMu.Unlock()
		if w.st.currentLoginStatus() == "login_pending" {
			w.st.setLogin("logged_out", nil)
		}
		return
	}
	// A stored token is not a working session: short-lived Page tokens expire
	// while the worker keeps claiming "connected". Verify at most every five
	// minutes and report auth_error when Meta rejects the token. The Page behind
	// the token is also the identity key, so a configured page id cannot be used
	// to squat another owner's Page.
	w.messengerMu.Lock()
	if w.messengerTokenValue != token {
		w.messengerTokenValue = token
		w.messengerCheckedAt = time.Time{}
		w.messengerKnown = false
		w.messengerAlive = false
		w.messengerVerifiedPageID = ""
		w.messengerVerifiedPageName = ""
	}
	due := w.messengerCheckedAt.IsZero() || time.Since(w.messengerCheckedAt) > 5*time.Minute
	w.messengerMu.Unlock()
	if due {
		known, alive, detail, pageID, pageName := probeMessengerToken(token)
		w.messengerMu.Lock()
		w.messengerCheckedAt = time.Now()
		if known {
			w.messengerKnown = true
			w.messengerAlive = alive
			if alive && pageID != "" {
				w.messengerVerifiedPageID = pageID
				w.messengerVerifiedPageName = pageName
			} else if !alive {
				w.messengerVerifiedPageID = ""
				w.messengerVerifiedPageName = ""
			}
		}
		knownNow, aliveNow := w.messengerKnown, w.messengerAlive
		w.messengerMu.Unlock()
		if knownNow && !aliveNow {
			w.logf("messenger token rejected: %s", detail)
			w.st.setLogin("auth_error", nil)
			return
		}
	}
	w.messengerMu.Lock()
	alive := !w.messengerKnown || w.messengerAlive
	verifiedPageID, verifiedPageName := w.messengerVerifiedPageID, w.messengerVerifiedPageName
	w.messengerMu.Unlock()
	if alive {
		identityID, identityName := verifiedPageID, verifiedPageName
		if identityID == "" {
			// A Page token from /me/accounts can be valid while Graph refuses
			// the metadata read (missing pages_read_engagement). The configured
			// Page ID is still the account this bot serves, so report it as the
			// identity instead of leaving the bot bound to nothing.
			identityID = strings.TrimSpace(w.messengerPageID())
		}
		if identityID != "" {
			w.st.setIdentity(identityID, identityName, "")
		}
		w.st.setLogin("connected", nil)
	}
}

// captureWhatsAppIdentity reads the paired phone from GOWA. The number is only
// known after the QR scan, so the control plane enforces the binding on the
// first heartbeat after pairing.
func (w *Worker) captureWhatsAppIdentity() {
	ctx, cancel := gowaContext(5)
	defer cancel()
	device, err := w.gowaClient().Device(ctx)
	if err != nil {
		return
	}
	key := normalizeWhatsAppIdentity(device.Phone, device.JID)
	if key == "" {
		return
	}
	phone := strings.TrimSpace(device.Phone)
	if phone == "" {
		phone = key
	}
	w.st.setIdentity(key, strings.TrimSpace(device.DisplayName), phone)
}

// probeMessengerToken asks Graph who the token belongs to. known=false means the
// check could not run (network), so the caller keeps the previous state instead
// of flapping to auth_error.
func probeMessengerToken(token string) (known, alive bool, detail, pageID, pageName string) {
	data, err := graphclient.Get(context.Background(), token, "", "me", url.Values{"fields": {"id,name,category"}})
	if err != nil {
		var graphErr *graphclient.Error
		if errors.As(err, &graphErr) {
			if graphErr.Code == 100 && strings.Contains(strings.ToLower(graphErr.Message), "category") {
				// A User/Admin token is alive but is not a Page token: Messenger
				// cannot receive or send with it, so report it as not connected
				// instead of claiming a working session with no identity.
				return true, false, "Token này là token quản trị (User token), không phải Page Access Token của Trang.", "", ""
			}
			authFailed := graphErr.Code == 190 || graphErr.Code == 102 || graphErr.Subcode == 463
			if !authFailed {
				// Permissions or transient Graph errors are not proof the token is dead.
				return false, false, graphErr.Message, "", ""
			}
			return true, false, graphErr.Message, "", ""
		}
		return false, false, err.Error(), "", ""
	}
	pageID = ""
	if pyStrOr(data["category"]) != "" {
		pageID = pyStrOr(data["id"])
	}
	return true, true, "", pageID, pyStrOr(data["name"])
}
