package canonical

import (
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"time"
)

// WhatsApp is the GOWA adapter. GOWA wraps every delivery in
// {event, session_id, device_id, payload}.
type WhatsApp struct{}

func (WhatsApp) Platform() string { return "whatsapp" }

func (WhatsApp) Capabilities() Capabilities {
	return Capabilities{
		MaxTextLen: 65536, MaxImageBytes: 16 << 20, MaxVideoBytes: 16 << 20,
		MaxFileBytes: 100 << 20, SupportsGroups: true, SupportsTyping: true,
		SupportsRead: true, SupportsReply: true, SupportsButtons: false,
	}
}

func (WhatsApp) Session() SessionState { return SessionConnected }

type gowaEnvelope struct {
	Event     string         `json:"event"`
	SessionID string         `json:"session_id"`
	DeviceID  string         `json:"device_id"`
	Payload   map[string]any `json:"payload"`
}

func (WhatsApp) ParseEvent(raw []byte, _ http.Header) ([]Event, error) {
	var envelope gowaEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Payload == nil {
		return nil, ErrInvalidPayload
	}
	platformID := canonicalString(envelope.Payload["id"])
	switch strings.ToLower(strings.TrimSpace(envelope.Event)) {
	case "message.ack":
		payload := envelope.Payload
		ids := canonicalStringList(payload["ids"])
		if len(ids) == 0 && platformID != "" {
			ids = []string{platformID}
		}
		status := "delivered"
		if strings.EqualFold(canonicalString(payload["receipt_type"]), "read") ||
			strings.EqualFold(canonicalString(payload["status"]), "read") {
			status = "read"
		}
		return []Event{{
			Platform: "whatsapp", InstanceID: envelope.SessionID, Kind: KindAck,
			PlatformID: platformID, AckIDs: ids, AckStatus: status, Raw: raw,
			At: canonicalTime(payload["timestamp"]),
		}}, nil
	case "message.reaction":
		return []Event{{
			Platform: "whatsapp", InstanceID: envelope.SessionID, Kind: KindReaction,
			PlatformID: platformID,
			Contact:    Contact{ExternalID: canonicalFirst(envelope.Payload, "chat_id", "from")},
			Reaction:   canonicalFirst(envelope.Payload, "reaction", "emoji"),
			Raw:        raw, At: canonicalTime(envelope.Payload["timestamp"]),
		}}, nil
	case "session", "connection":
		return []Event{{
			Platform: "whatsapp", InstanceID: envelope.SessionID, Kind: KindSession,
			Raw: raw, At: time.Now().UTC(),
		}}, nil
	}

	contactID := canonicalFirst(envelope.Payload, "chat_id", "from")
	if contactID == "" {
		return nil, ErrInvalidPayload
	}
	threadType := "user"
	if strings.HasSuffix(contactID, "@g.us") {
		threadType = "group"
	}
	event := Event{
		Platform: "whatsapp", InstanceID: envelope.SessionID, Kind: KindMessage,
		Contact: Contact{
			ExternalID: contactID, Name: canonicalFirst(envelope.Payload, "sender_display_name", "from_name"),
			Avatar:     canonicalFirst(envelope.Payload, "contact_avatar", "sender_avatar", "avatar"),
			ThreadType: threadType,
		},
		PlatformID: platformID, Raw: raw,
		At: canonicalTime(envelope.Payload["timestamp"]),
	}
	if body := canonicalString(envelope.Payload["body"]); body != "" {
		event.Parts = append(event.Parts, Part{Kind: PartText, Text: body})
	}
	for _, kind := range []string{"image", "video", "audio", "document", "sticker"} {
		rawMedia, exists := envelope.Payload[kind]
		if !exists {
			continue
		}
		media := map[string]any{}
		switch typed := rawMedia.(type) {
		case string:
			// GOWA auto-downloads inbound media by default and sends a plain
			// path string when there is no caption:
			// "image": "statics/media/....jpeg". The old parser only accepted
			// the object form, so every caption-less WhatsApp image was
			// silently dropped.
			if path := strings.TrimSpace(typed); path != "" {
				media["path"] = path
			}
		case map[string]any:
			media = typed
		default:
			continue
		}
		if len(media) == 0 {
			continue
		}
		part := Part{
			Kind: PartImage, MIME: canonicalString(media["mime_type"]),
			Caption:  canonicalString(media["caption"]),
			MediaRef: canonicalFirst(media, "path", "file", "url"),
			Filename: canonicalString(media["filename"]), Size: int64(canonicalInt(media["size"])),
			Width: canonicalInt(media["width"]), Height: canonicalInt(media["height"]),
		}
		switch kind {
		case "video":
			part.Kind = PartVideo
		case "audio":
			part.Kind = PartAudio
		case "document":
			part.Kind = PartFile
		case "sticker":
			part.Kind = PartSticker
		}
		if part.MIME == "" {
			part.MIME = whatsappMediaMIME(kind, part.MediaRef)
		}
		if part.Filename == "" && part.MediaRef != "" {
			part.Filename = path.Base(part.MediaRef)
		}
		event.Parts = append(event.Parts, part)
		break
	}
	return []Event{event}, nil
}

func whatsappMediaMIME(kind, reference string) string {
	ext := strings.ToLower(path.Ext(strings.SplitN(reference, "?", 2)[0]))
	switch ext {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".mp4":
		return "video/mp4"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".mp3":
		return "audio/mpeg"
	case ".pdf":
		return "application/pdf"
	}
	switch kind {
	case "image":
		return "image/jpeg"
	case "video":
		return "video/mp4"
	case "audio":
		return "audio/ogg"
	case "sticker":
		return "image/webp"
	}
	return ""
}
