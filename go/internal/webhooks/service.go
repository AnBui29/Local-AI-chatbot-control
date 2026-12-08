// Package webhooks verifies and dispatches platform webhooks.
package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/platform"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

type Service struct {
	DB       *store.DB
	Hub      *realtime.Hub
	Messages *messaging.Service
	BotRoot  string
	Secrets  *secrets.Store

	secretMu    sync.Mutex
	secretCache map[string]secretEntry
}

type secretEntry struct {
	value  string
	expiry time.Time
}

func New(db *store.DB, hub *realtime.Hub, messages *messaging.Service, botRoot string, secretStore *secrets.Store) *Service {
	return &Service{DB: db, Hub: hub, Messages: messages, BotRoot: botRoot, Secrets: secretStore}
}

// secret caches webhook secrets briefly. Every delivery used to read the
// encrypted secrets file and run DPAPI under a global mutex on the hot path.
func (s *Service) secret(instanceID, platformName string) string {
	if s.Secrets == nil {
		return ""
	}
	key := platformName + ":" + instanceID
	s.secretMu.Lock()
	if entry, ok := s.secretCache[key]; ok && entry.expiry.After(time.Now()) {
		s.secretMu.Unlock()
		return entry.value
	}
	s.secretMu.Unlock()
	value := s.Secrets.GetWebhookSecret(instanceID, platformName)
	if value == "" {
		// Do not cache "not configured": the bot manager may create the secret
		// immediately after the first failed delivery, and a 30s negative cache
		// would reject the connector's first real webhook.
		return ""
	}
	s.secretMu.Lock()
	if s.secretCache == nil {
		s.secretCache = map[string]secretEntry{}
	}
	s.secretCache[key] = secretEntry{value: value, expiry: time.Now().Add(30 * time.Second)}
	s.secretMu.Unlock()
	return value
}

// Handle processes one webhook and returns the response body. The peer address
// is intentionally ignored for authentication: behind a reverse proxy every
// request looks like loopback, so only the webhook secret decides.
func (s *Service) Handle(platformName, instanceID string, payload map[string]any, headers map[string]string, _ string, rawBody []byte) (map[string]any, *apierr.Error) {
	verified := s.verify(platformName, instanceID, payload, headers, rawBody)
	if verified && strings.TrimSpace(asString(payload["kind"])) == "contact_avatar" {
		contactID := strings.TrimSpace(asString(payload["contact_id"]))
		avatar := strings.TrimSpace(asString(payload["contact_avatar"]))
		if avatar == "" {
			avatar = strings.TrimSpace(asString(payload["avatar"]))
		}
		bot, err := s.DB.GetBotByInstance(instanceID)
		if err != nil {
			return nil, apierr.Unexpected(err)
		}
		if contactID == "" || bot == nil {
			return map[string]any{"status": "ignored", "reason": "missing_contact_or_bot"}, nil
		}
		updated, err := s.DB.SetConversationAvatar(asString(bot["id"]), contactID, avatar)
		if err != nil {
			return nil, apierr.Unexpected(err)
		}
		if updated == nil {
			return map[string]any{"status": "ignored", "reason": "conversation_not_found"}, nil
		}
		s.Hub.Publish("conversation.updated", strPtr(asString(bot["id"])), "info", map[string]any{
			"conversation_id": updated["id"],
			"contact_avatar":  updated["contact_avatar"],
		})
		return map[string]any{"status": "updated"}, nil
	}

	severity := "info"
	if !verified {
		severity = "warning"
	}
	_ = s.DB.AddEvent("e_wh_"+jsonx.Hex(6), "", "webhook.received", severity,
		"Webhook "+platformName+" cho instance "+instanceID+": "+
			map[bool]string{true: "hợp lệ", false: "chữ ký không hợp lệ"}[verified])
	if !verified {
		return nil, apierr.Raise("WEBHOOK_SIGNATURE_INVALID", map[string]any{"platform": platformName})
	}

	// Zalo self messages are messages the human sent from the Zalo app or
	// another device. They are recorded as operator outbound, never as inbound
	// (so they do not trigger AI), mirroring the GOWA is_from_me path.
	if platformName == "zalo" && strings.TrimSpace(asString(payload["kind"])) == "self_message" {
		return s.intakeZaloSelfMessage(instanceID, payload), nil
	}

	if platformName == "messenger" {
		if _, hasEntries := payload["entry"]; hasEntries {
			return s.handleMessenger(instanceID, rawBody)
		}
	}

	contactID := strings.TrimSpace(firstString(payload, "contact_id", "sender_id", "from"))
	if contactID == "" {
		return map[string]any{"status": "ignored", "reason": "missing_contact"}, nil
	}
	if platform.IsSystemContact(platformName, contactID) {
		return map[string]any{"status": "ignored", "reason": "system_contact"}, nil
	}
	if platformName == "zalo" {
		threadType := strings.ToLower(strings.TrimSpace(firstString(payload, "thread_type")))
		if threadType == "group" || strings.HasPrefix(contactID, "group:") {
			return map[string]any{"status": "ignored", "reason": "group_chat"}, nil
		}
	}
	if truthy(payload["from_me"]) || truthy(payload["is_from_me"]) {
		return map[string]any{"status": "ignored", "reason": "from_me"}, nil
	}
	// Zalo stickers carry only a descriptor ({"id":..,"catId":..,"type":..}).
	// Storing it would surface raw JSON in the inbox and in AI history.
	if platformName == "zalo" && canonical.IsZaloStickerPayload(firstString(payload, "body", "text", "message")) {
		return map[string]any{"status": "ignored", "reason": "sticker"}, nil
	}
	if platformName == "zalo" && len(rawBody) > 0 {
		if events, parseErr := (canonical.Zalo{}).ParseEvent(rawBody, nil); parseErr == nil && len(events) > 0 {
			result := map[string]any{"status": "ignored"}
			for _, event := range events {
				status, message, intakeErr := s.ingestCanonical("zalo", instanceID, event)
				if intakeErr != nil {
					return nil, apierr.Unexpected(intakeErr)
				}
				result["status"] = status
				if message != nil {
					result["message_id"] = asString(message["id"])
					result["conversation_id"] = asString(message["conversation_id"])
				}
				if status == "duplicate" {
					result["duplicate"] = true
				}
			}
			return result, nil
		}
	}
	// First gate before any spam/media/intake work for the generic payload path:
	// a disabled bot must not process inbound traffic.
	if !s.Messages.BotEnabled(instanceID) {
		return map[string]any{"status": "bot_disabled"}, nil
	}
	body := firstString(payload, "body", "text", "message")
	mediaRef := asString(payload["media_ref"])
	mediaPreviewRef := asString(payload["media_preview_ref"])
	contentType := asString(payload["content_type"])
	if contentType == "" {
		contentType = "text"
	}
	decision, spamErr := s.Messages.CheckInboundSpam(instanceID, contactID, body, contentType)
	if spamErr != nil {
		return nil, apierr.Unexpected(spamErr)
	}
	if shouldDropInboundSpam(decision) {
		s.publishSpamDecision(instanceID, contactID, decision)
		result := map[string]any{"status": decision.Status}
		if decision.Blocked {
			result["blocked_until"] = decision.BlockedUntil
			result["reason"] = decision.Reason
			result["permanent"] = decision.Permanent
		}
		if decision.Duplicate {
			result["duplicate"] = true
		}
		return result, nil
	}
	var mediaPart *store.InboundMedia
	if mediaData := strings.TrimSpace(asString(payload["media_data"])); mediaData != "" && mediaRef == "" {
		header, encoded, found := strings.Cut(mediaData, ",")
		if !found {
			return nil, apierr.Raise("MEDIA_INVALID", nil)
		}
		mediaType := strings.ToLower(strings.TrimPrefix(strings.SplitN(header, ";", 2)[0], "data:"))
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, apierr.Raise("MEDIA_INVALID", nil)
		}
		spoolPath, err := s.spoolMediaBytes(raw)
		if err != nil {
			return nil, apierr.Raise("MEDIA_INVALID", nil)
		}
		kind := "document"
		switch {
		case strings.HasPrefix(mediaType, "image/"):
			kind = "image"
		case strings.HasPrefix(mediaType, "video/"):
			kind = "video"
		case strings.HasPrefix(mediaType, "audio/"):
			kind = "audio"
		}
		mediaPart = &store.InboundMedia{Source: "spool:" + spoolPath, Kind: kind, MIME: mediaType}
		contentType = kind
	}
	if mediaPath := strings.TrimSpace(asString(payload["media_path"])); mediaPath != "" && mediaRef == "" && mediaPart == nil {
		if source, mimeType, kind, spoolErr := s.spoolGenericMediaPath(mediaPath, instanceID); spoolErr == nil {
			mediaPart = &store.InboundMedia{Source: source, Kind: kind, MIME: mimeType}
			contentType = kind
			body = stripGenericMediaPlaceholders(body)
		} else {
			_ = s.DB.AddEvent(jsonx.NewID("e"), "", "webhook.media_failed", "warning",
				"Không nhận được tệp đính kèm của "+platformName+": "+spoolErr.Error())
			body = strings.TrimSpace(stripGenericMediaPlaceholders(body) + " [tệp đính kèm]")
			contentType = "text"
		}
	}
	platformMessageID := firstString(payload, "platform_message_id", "message_id")
	contactName := firstString(payload, "contact_name", "sender_name")
	contactAvatar := firstString(payload, "contact_avatar", "avatar")

	var status string
	var err error
	if mediaPart != nil {
		status, _, err = s.Messages.IntakeInboundWithMedia(platformName, instanceID, contactID, contactName,
			contactAvatar, body, contentType, platformMessageID, mediaPart)
	} else {
		status, _, err = s.Messages.IntakeInbound(platformName, instanceID, contactID, contactName,
			contactAvatar, body, contentType, mediaRef, mediaPreviewRef, platformMessageID)
	}
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if status == "bot_not_found" {
		return nil, apierr.Raise("BOT_NOT_FOUND", map[string]any{"instance_id": instanceID})
	}
	return map[string]any{"status": status}, nil
}

func (s *Service) ingestMediaPath(mediaPath, contentType, instanceID string) (string, string, string, error) {
	target, raw, err := s.readMediaFile(mediaPath, instanceID)
	if err != nil {
		return "", "", "", err
	}
	_ = os.Remove(target)
	if contentType == "" || contentType == "application/octet-stream" || !strings.Contains(contentType, "/") {
		contentType = http.DetectContentType(raw)
	}
	kind := canonical.PartFile
	switch {
	case strings.HasPrefix(contentType, "image/"):
		kind = canonical.PartImage
	case strings.HasPrefix(contentType, "video/"):
		kind = canonical.PartVideo
	case strings.HasPrefix(contentType, "audio/"):
		kind = canonical.PartAudio
	}
	return s.storeCanonicalBytes(kind, raw, contentType)
}

var errMediaPath = errors.New("đường dẫn tệp đính kèm không hợp lệ")

func (s *Service) verify(platformName, instanceID string, payload map[string]any, headers map[string]string, rawBody []byte) bool {
	secret := s.secret(instanceID, platformName)
	if platformName == "messenger" {
		// The Messenger app secret may live only in the instance's
		// messenger-graph secret file (written by the old bot manager or by
		// the Go UI). Prefer it when present so an existing config keeps
		// verifying without re-saving.
		if value := s.messengerAppSecret(instanceID); value != "" {
			secret = value
		}
	}
	if secret == "" {
		// A bot that was never started has no secret yet. Reject instead of
		// trusting the peer address: behind a reverse proxy every request looks
		// like loopback, which let anyone inject webhook payloads.
		return false
	}
	raw := rawBody
	if len(raw) == 0 {
		// Fallback for callers without the original bytes: re-serialising is not
		// byte-identical to a real platform signature, so this is only a safety
		// net for tests/legacy paths.
		compacted, err := jsonx.CompactNoEscape(payload)
		if err != nil {
			return false
		}
		raw = compacted
	}
	switch platformName {
	case "zalo":
		// The zca-js connector authenticates with a shared header token. Keep
		// accepting the HMAC form for callers that sign the raw body.
		if token := headerValue(headers, "X-Zalo-JS-Secret"); token != "" {
			return auth.SecureEqual(token, secret)
		}
		provided := headerValue(headers, "X-Zalo-Signature")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		return auth.SecureEqual(provided, hex.EncodeToString(mac.Sum(nil)))
	case "messenger":
		provided := headerValue(headers, "X-Hub-Signature-256")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		return auth.SecureEqual(provided, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	case "whatsapp":
		return auth.SecureEqual(headerValue(headers, "X-Bridge-Token"), secret)
	}
	return false
}

// VerifyMessenger implements the GET subscription challenge. An instance with
// no verify token must fail closed; echoing the challenge would let anyone
// register their own callback for that instance.
func (s *Service) VerifyMessenger(params map[string]string) (string, bool) {
	if params["hub.mode"] != "subscribe" {
		return "", false
	}
	challenge := params["hub.challenge"]
	expected := s.messengerVerifyToken(params["instance_id"])
	if expected == "" {
		return "", false
	}
	if auth.SecureEqual(params["hub.verify_token"], expected) {
		return challenge, true
	}
	return "", false
}

func headerValue(headers map[string]string, name string) string {
	if value, ok := headers[name]; ok {
		return value
	}
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func firstString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := payload[key]; ok {
			if text := asString(value); text != "" {
				return text
			}
		}
	}
	return ""
}

func asString(value any) string { return jsonx.AsString(value) }

func strPtr(value string) *string { return &value }
