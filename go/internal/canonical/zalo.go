package canonical

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Zalo is the zca-js connector adapter. The connector posts a flat JSON body
// (instance_id/contact_id/body/...) after downloading media to chat_media.
type Zalo struct{}

func (Zalo) Platform() string { return "zalo" }

func (Zalo) Capabilities() Capabilities {
	return Capabilities{
		MaxTextLen: 4000, MaxImageBytes: 10 << 20, MaxVideoBytes: 10 << 20,
		MaxFileBytes: 10 << 20, SupportsGroups: true, SupportsTyping: true,
		SupportsRead: false, SupportsReply: true, SupportsButtons: false,
		RequiresMention: true,
	}
}

func (Zalo) Session() SessionState { return SessionConnected }

// IsZaloStickerPayload reports whether body is Zalo's sticker descriptor, for
// example {"id":42833,"catId":11752,"type":3}. Zalo ships the artwork itself,
// so the descriptor must never be stored or shown as message text.
func IsZaloStickerPayload(body string) bool {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "{") || !strings.Contains(trimmed, `"catId"`) {
		return false
	}
	var value map[string]any
	if json.Unmarshal([]byte(trimmed), &value) != nil || len(value) != 3 {
		return false
	}
	_, hasID := value["id"]
	_, hasCat := value["catId"]
	_, hasType := value["type"]
	return hasID && hasCat && hasType
}

func (Zalo) ParseEvent(raw []byte, _ http.Header) ([]Event, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return nil, ErrInvalidPayload
	}
	contactID := canonicalFirst(payload, "contact_id", "sender_id", "from")
	if contactID == "" {
		return nil, ErrInvalidPayload
	}
	threadType := canonicalString(payload["thread_type"])
	if threadType == "" {
		if strings.HasPrefix(contactID, "group:") {
			threadType = "group"
		} else {
			threadType = "user"
		}
	}
	// AnBQ only serves 1:1 Zalo chats. Group events are dropped here as well as
	// in the connector so an older queued group payload cannot create a chat.
	if threadType == "group" || strings.HasPrefix(contactID, "group:") {
		return nil, nil
	}
	kind := canonicalString(payload["kind"])
	if kind == "ack" {
		ids := canonicalStringList(payload["platform_message_ids"])
		if len(ids) == 0 {
			if id := canonicalFirst(payload, "platform_message_id", "message_id"); id != "" {
				ids = []string{id}
			}
		}
		status := canonicalString(payload["ack_status"])
		if status == "" {
			status = "delivered"
		}
		return []Event{{
			Platform: "zalo", InstanceID: canonicalString(payload["instance_id"]), Kind: KindAck,
			Contact: Contact{ExternalID: contactID, ThreadType: "user"},
			AckIDs:  ids, AckStatus: status, At: time.Now().UTC(), Raw: raw,
		}}, nil
	}
	if kind == "reaction" {
		return []Event{{
			Platform: "zalo", InstanceID: canonicalString(payload["instance_id"]), Kind: KindReaction,
			Contact:    Contact{ExternalID: contactID, ThreadType: "user"},
			PlatformID: canonicalFirst(payload, "platform_message_id", "message_id"),
			Reaction:   canonicalString(payload["emoji"]),
			At:         time.Now().UTC(), Raw: raw,
		}}, nil
	}
	event := Event{
		Platform: "zalo", InstanceID: canonicalString(payload["instance_id"]), Kind: KindMessage,
		Contact: Contact{
			ExternalID: contactID, Name: canonicalString(payload["contact_name"]),
			Avatar: canonicalString(payload["contact_avatar"]), ThreadType: threadType,
		},
		PlatformID: canonicalFirst(payload, "platform_message_id", "message_id"),
		ReplyTo:    canonicalFirst(payload, "quote_platform_message_id", "reply_to_platform_message_id"),
		Raw:        raw, At: time.Now().UTC(),
	}
	body := canonicalFirst(payload, "body", "text", "message")
	// Sticker art has no text or media the control plane can render.
	if IsZaloStickerPayload(body) {
		return nil, nil
	}
	if body != "" {
		event.Parts = append(event.Parts, Part{Kind: PartText, Text: body})
	}
	mediaRef := canonicalString(payload["media_ref"])
	mimeType := canonicalString(payload["content_type"])
	if path := canonicalString(payload["media_path"]); path != "" {
		mediaRef = path
	}
	if data := canonicalString(payload["media_data"]); data != "" && mediaRef == "" {
		header, encoded, found := strings.Cut(data, ",")
		if found {
			mediaRef = data
			mimeType = strings.TrimPrefix(strings.SplitN(header, ";", 2)[0], "data:")
			_ = encoded
		}
	}
	if mediaRef != "" {
		kind := PartFile
		switch {
		case strings.HasPrefix(mimeType, "image/"):
			kind = PartImage
		case strings.HasPrefix(mimeType, "video/"):
			kind = PartVideo
		case strings.HasPrefix(mimeType, "audio/"):
			kind = PartAudio
		}
		event.Parts = append(event.Parts, Part{
			Kind: kind, MediaRef: mediaRef, MIME: mimeType,
			Filename: canonicalString(payload["filename"]),
		})
	}
	return []Event{event}, nil
}
