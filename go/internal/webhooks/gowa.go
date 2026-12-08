package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/gowa"
	"botcontrolplane/internal/media"
	"botcontrolplane/internal/platform"
)

// gowaSignatureHeader is the header GOWA signs webhook bodies with.
const gowaSignatureHeader = "X-Hub-Signature-256"

// whatsappAvatarAttempted remembers which contact avatars we already tried to
// fetch, so a contact without a profile picture is not re-queried on every
// message.
var whatsappAvatarAttempted sync.Map

// gowaEnvelope is the top-level shape of a GOWA webhook delivery:
//
//	{"event": "message", "device_id": "628...@s.whatsapp.net",
//	 "session_id": "shop-whatsapp-01", "payload": {...}}
//
// session_id is the GOWA session (device) id the control plane created; it is
// the bot instance id. GOWA omits it when it cannot map the device JID to a
// session, so the control plane rejects that delivery instead of guessing.
type gowaEnvelope struct {
	Event     string         `json:"event"`
	DeviceID  string         `json:"device_id"`
	SessionID string         `json:"session_id"`
	Payload   map[string]any `json:"payload"`
}

// IntakeGOWA verifies and normalizes one GOWA webhook delivery.
// raw is the exact request body (needed for HMAC), headers the request headers,
// remoteAddr the client address (loopback detection when no secret is set).
func (s *Service) IntakeGOWA(raw []byte, headers http.Header, remoteAddr string) (map[string]any, *apierr.Error) {
	var envelope gowaEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, gowaInvalidPayload("Dữ liệu webhook GOWA không phải JSON hợp lệ.", nil)
	}
	instanceID := strings.TrimSpace(envelope.SessionID)
	if instanceID == "" {
		// store.DB keeps no WhatsApp JID/phone column on bots, so a delivery
		// without session_id cannot be attributed to a bot without guessing.
		return nil, gowaInvalidPayload("Thiếu session_id của thiết bị GOWA.",
			map[string]any{"device_id": strings.TrimSpace(envelope.DeviceID)})
	}
	// Authenticate before touching the database or answering anything: the old
	// order leaked a 400-vs-401 oracle for valid instance ids and acknowledged
	// unauthenticated events.
	if apiErr := s.verifyGOWA(instanceID, raw, headers, remoteAddr); apiErr != nil {
		return nil, apiErr
	}
	switch strings.TrimSpace(envelope.Event) {
	case "message.ack":
		// Delivery/read receipts used to be discarded, so outbound bubbles stayed
		// "sent" forever.
		return s.intakeGOWAAck(envelope), nil
	case "message", "message.reaction":
	default:
		// Everything else is acknowledged so GOWA does not retry events the
		// control plane never handles.
		return gowaIgnored(), nil
	}
	if gowaIsFromMe(envelope.Payload["is_from_me"]) {
		return s.intakeGOWAFromMe(envelope), nil
	}
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, gowaInvalidPayload("Không tìm thấy bot cho session_id của thiết bị GOWA.",
			map[string]any{"session_id": instanceID})
	}

	events, parseErr := canonical.WhatsApp{}.ParseEvent(raw, headers)
	if parseErr != nil || len(events) == 0 {
		return nil, gowaInvalidPayload("Tin nhắn GOWA thiếu chat_id.",
			map[string]any{"message_id": asString(envelope.Payload["id"])})
	}
	result := map[string]any{"ok": true}
	for _, event := range events {
		if event.Kind == canonical.KindAck || event.Kind == canonical.KindSession ||
			event.Kind == canonical.KindReaction {
			_, _, _ = s.ingestCanonical("whatsapp", instanceID, event)
			result["status"] = string(event.Kind)
			continue
		}
		if platform.IsSystemContact("whatsapp", event.Contact.ExternalID) {
			result["status"] = "ignored"
			continue
		}
		status, message, intakeErr := s.ingestCanonical("whatsapp", instanceID, event)
		if intakeErr != nil {
			return nil, apierr.Unexpected(intakeErr)
		}
		if status == "bot_not_found" {
			return nil, apierr.Raise("BOT_NOT_FOUND", map[string]any{"instance_id": instanceID})
		}
		result["status"] = status
		result["message_id"] = asString(message["id"])
		result["conversation_id"] = asString(message["conversation_id"])
		if event.Contact.ExternalID != "" {
			go s.enrichWhatsAppAvatar(instanceID, asString(bot["id"]), asString(bot["owner_id"]), event.Contact.ExternalID)
		}
		if status == "duplicate" {
			result["duplicate"] = true
		}
	}
	return result, nil
}

// intakeGOWAAck records message.ack receipts. GOWA reports one or more message
// ids per event plus a receipt_type (delivered/read).
func (s *Service) intakeGOWAAck(envelope gowaEnvelope) map[string]any {
	ids := stringList(envelope.Payload["ids"])
	if len(ids) == 0 {
		if id := strings.TrimSpace(asString(envelope.Payload["id"])); id != "" {
			ids = []string{id}
		}
	}
	status := "delivered"
	if strings.EqualFold(strings.TrimSpace(asString(envelope.Payload["receipt_type"])), "read") ||
		strings.EqualFold(strings.TrimSpace(asString(envelope.Payload["status"])), "read") {
		status = "read"
	}
	acked := 0
	for _, platformID := range ids {
		platformID = strings.TrimSpace(platformID)
		if platformID == "" || s.DB == nil {
			continue
		}
		row, err := s.DB.MessageByPlatformID(platformID)
		if err != nil || row == nil {
			continue
		}
		won, err := s.DB.MarkMessageDelivered(asString(row["id"]), status)
		if err != nil || !won {
			// A failed/SEND_UNKNOWN row can still be resolved by a late receipt;
			// this never resends, it only closes the ledger.
			resolved, resolveErr := s.DB.ResolveOutboundReceipt(asString(row["id"]), "", platformID,
				map[string]any{"platform_message_id": platformID, "status": status})
			if resolveErr != nil || !resolved {
				continue
			}
			_, _ = s.DB.MarkMessageDelivered(asString(row["id"]), status)
			won = true
		}
		if !won {
			continue
		}
		acked++
		if s.Hub != nil {
			botID := asString(row["bot_id"])
			s.Hub.Publish("message.send_status_changed", &botID, "info", map[string]any{
				"message_id":      asString(row["id"]),
				"conversation_id": asString(row["conversation_id"]),
				"send_status":     status,
				"send_error_code": nil,
			})
		}
	}
	return map[string]any{"ok": true, "acked": acked}
}

func stringList(value any) []string {
	switch typed := value.(type) {
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := strings.TrimSpace(asString(item)); text != "" {
				out = append(out, text)
			}
		}
		return out
	case []string:
		return typed
	case string:
		if typed == "" {
			return nil
		}
		return []string{typed}
	}
	return nil
}

// verifyGOWA checks the GOWA HMAC signature. Without a configured secret the
// delivery is accepted only from the local machine.
func (s *Service) verifyGOWA(instanceID string, raw []byte, headers http.Header, remoteAddr string) *apierr.Error {
	secret := s.secret(instanceID, "whatsapp")
	if secret == "" {
		// Only an opt-in dev mode trusts the peer address: behind a reverse
		// proxy every request looks like loopback, which allowed anonymous
		// message injection.
		if gowaLoopbackAllowed() && gowaIsLoopback(remoteAddr) {
			return nil
		}
		return apierr.Raise("WEBHOOK_SIGNATURE_INVALID", map[string]any{
			"platform":    "whatsapp",
			"instance_id": instanceID,
			"reason":      "missing_secret",
		})
	}
	provided := strings.TrimSpace(headers.Get(gowaSignatureHeader))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(provided), []byte(expected)) {
		return apierr.Raise("WEBHOOK_SIGNATURE_INVALID", map[string]any{
			"platform":    "whatsapp",
			"instance_id": instanceID,
			"reason":      "signature_mismatch",
		})
	}
	return nil
}

// gowaInvalidPayload builds the 400 envelope for a delivery we cannot map.
// The shared apierr registry only carries the Python-era codes, so the GOWA
// route payload error is declared here instead of widening that registry.
func gowaInvalidPayload(message string, detail map[string]any) *apierr.Error {
	return &apierr.Error{
		Spec: apierr.Spec{
			Code:      "INVALID_PAYLOAD",
			HTTP:      http.StatusBadRequest,
			Retryable: false,
			Message:   message,
		},
		Detail: detail,
	}
}

func gowaIgnored() map[string]any {
	return map[string]any{"ok": true, "ignored": true}
}

// gowaIsFromMe reads payload.is_from_me, tolerating string/bool encodings.
func gowaIsFromMe(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		text := strings.ToLower(strings.TrimSpace(typed))
		return text == "true" || text == "1"
	case float64:
		return typed != 0
	}
	return false
}

// gowaLoopbackAllowed is the explicit opt-in for accepting unsigned deliveries
// from the local machine (tests, local tooling).
func gowaLoopbackAllowed() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("WEBHOOK_ALLOW_LOOPBACK")), "true") ||
		os.Getenv("WEBHOOK_ALLOW_LOOPBACK") == "1"
}

// gowaIsLoopback reports whether remoteAddr belongs to this machine.
func gowaIsLoopback(remoteAddr string) bool {
	address := strings.TrimSpace(remoteAddr)
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// downloadWhatsAppMedia fetches attachment bytes through the shared GOWA
// gateway. The webhook only gets an expiring URL/path, so downloading here is
// what makes WhatsApp inbound images and videos durable.
func (s *Service) downloadWhatsAppMedia(instanceID, messageID, phone string) ([]byte, string, error) {
	if strings.TrimSpace(messageID) == "" {
		return nil, "", os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return s.gowaClient(instanceID).DownloadMedia(ctx, messageID, phone)
}

// gowaClient builds the shared GOWA gateway client for one device, reading the
// base URL and basic auth from the environment (or data/.gowa_auth).
func (s *Service) gowaClient(instanceID string) *gowa.Client {
	base := ""
	if s.DB != nil {
		if instance, found, err := s.DB.GOWAInstanceForBot(instanceID); err == nil && found && instance.Port > 0 {
			base = fmt.Sprintf("http://127.0.0.1:%d", instance.Port)
		}
	}
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("GOWA_BASE_URL")), "/")
	}
	if base == "" {
		base = "http://127.0.0.1:3001"
	}
	auth := strings.TrimSpace(os.Getenv("GOWA_BASIC_AUTH"))
	if auth == "" {
		if raw, err := os.ReadFile(filepath.Join(s.BotRoot, "data", ".gowa_auth")); err == nil {
			auth = strings.TrimSpace(string(raw))
		}
	}
	username, password := "", ""
	if before, after, found := strings.Cut(auth, ":"); found {
		username, password = before, after
	}
	return gowa.New(gowa.Config{
		BaseURL: base, Username: username, Password: password, DeviceID: instanceID,
	})
}

// enrichWhatsAppAvatar lazily fills a WhatsApp contact's missing profile picture
// via GOWA /user/avatar, stores the image locally (chat_media + media_assets),
// and pushes a realtime update so the inbox refreshes without a reload. It runs
// once per contact per process; a contact without a picture is never re-queried.
func (s *Service) enrichWhatsAppAvatar(instanceID, botID, ownerID, contactJID string) {
	if s.DB == nil || instanceID == "" || botID == "" || contactJID == "" {
		return
	}
	key := instanceID + "\x00" + contactJID
	if _, loaded := whatsappAvatarAttempted.LoadOrStore(key, true); loaded {
		return
	}
	existing, err := s.DB.GetConversationByContact(botID, contactJID)
	if err != nil || existing == nil || strings.TrimSpace(asString(existing["contact_avatar"])) != "" {
		return
	}
	phone := strings.TrimSuffix(contactJID, "@s.whatsapp.net")
	if phone == contactJID {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	remoteURL, err := s.gowaClient(instanceID).FetchProfilePicture(ctx, phone)
	if err != nil || remoteURL == "" {
		return
	}
	raw, mimeType, err := downloadImage(ctx, remoteURL)
	if err != nil || len(raw) == 0 {
		return
	}
	stored, err := media.SaveBytes(s.BotRoot, raw, mimeType)
	if err != nil {
		return
	}
	reference := stored.MediaPreviewRef
	if reference == "" {
		reference = stored.MediaRef
	}
	if reference == "" {
		return
	}
	if ownerID != "" {
		if err := s.DB.RegisterMedia([]string{reference}, ownerID); err != nil {
			return
		}
	}
	localURL := "/api/media/" + reference
	if _, err := s.DB.SetConversationAvatar(botID, contactJID, localURL); err != nil {
		return
	}
	if s.Hub != nil {
		s.Hub.Publish("conversation.updated", &botID, "info", map[string]any{
			"conversation_id": asString(existing["id"]),
			"contact_avatar":  localURL,
		})
	}
}

// downloadImage fetches a small remote image (the WhatsApp profile picture)
// with a hard size cap. The GOWA-provided avatar URL is a temporary signed link.
func downloadImage(ctx context.Context, target string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("avatar: unexpected status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, "", err
	}
	return raw, resp.Header.Get("Content-Type"), nil
}
