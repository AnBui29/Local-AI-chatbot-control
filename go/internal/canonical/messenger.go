package canonical

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Messenger is the Meta Graph webhook adapter:
// {"object":"page","entry":[{"id":"PAGE","messaging":[{...}]}]}
type Messenger struct{}

func (Messenger) Platform() string { return "messenger" }

func (Messenger) Capabilities() Capabilities {
	return Capabilities{
		MaxTextLen: 2000, MaxImageBytes: 25 << 20, MaxVideoBytes: 25 << 20,
		MaxFileBytes: 25 << 20, SupportsGroups: false, SupportsTyping: true,
		SupportsRead: true, SupportsReply: true, SupportsButtons: true,
		Window: 24 * time.Hour,
	}
}

func (Messenger) Session() SessionState { return SessionConnected }

func (Messenger) ParseEvent(raw []byte, _ http.Header) ([]Event, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return nil, ErrInvalidPayload
	}
	entries, _ := payload["entry"].([]any)
	if entries == nil {
		return nil, ErrInvalidPayload
	}
	events := make([]Event, 0, len(entries))
	for _, rawEntry := range entries {
		entry, _ := rawEntry.(map[string]any)
		items, _ := entry["messaging"].([]any)
		pageID := canonicalString(entry["id"])
		for _, rawItem := range items {
			item, _ := rawItem.(map[string]any)
			if item == nil {
				continue
			}
			sender := canonicalNested(item, "sender", "id")
			recipient := canonicalNested(item, "recipient", "id")
			if sender == "" || sender == recipient || sender == pageID {
				continue
			}
			at := canonicalMillis(item["timestamp"])
			if delivery, ok := item["delivery"].(map[string]any); ok {
				events = append(events, Event{
					Platform: "messenger", Kind: KindAck, Contact: Contact{ExternalID: sender, ThreadType: "user"},
					AckIDs: canonicalStringList(delivery["mids"]), AckStatus: "delivered", At: at, Raw: raw,
				})
				continue
			}
			if _, ok := item["read"].(map[string]any); ok {
				events = append(events, Event{
					Platform: "messenger", Kind: KindAck, Contact: Contact{ExternalID: sender, ThreadType: "user"},
					AckStatus: "read", At: at, Raw: raw,
				})
				continue
			}
			if postback, ok := item["postback"].(map[string]any); ok {
				body := canonicalString(postback["title"])
				if body == "" {
					body = canonicalString(postback["payload"])
				}
				if body == "" {
					continue
				}
				events = append(events, Event{
					Platform: "messenger", Kind: KindPostback,
					Contact:    Contact{ExternalID: sender, ThreadType: "user"},
					PlatformID: "pb_" + sender + "_" + canonicalString(item["timestamp"]),
					Parts:      []Part{{Kind: PartText, Text: body}}, At: at, Raw: raw,
				})
				continue
			}
			message, ok := item["message"].(map[string]any)
			if !ok || canonicalBool(message["is_echo"]) || canonicalBool(item["is_echo"]) {
				continue
			}
			event := Event{
				Platform: "messenger", Kind: KindMessage,
				Contact:    Contact{ExternalID: sender, ThreadType: "user"},
				PlatformID: canonicalString(message["mid"]), At: at, Raw: raw,
			}
			if text := canonicalString(message["text"]); text != "" {
				event.Parts = append(event.Parts, Part{Kind: PartText, Text: text})
			}
			if attachments, ok := message["attachments"].([]any); ok && len(attachments) > 0 {
				attachment, _ := attachments[0].(map[string]any)
				kind := strings.ToLower(canonicalString(attachment["type"]))
				payload, _ := attachment["payload"].(map[string]any)
				part := Part{
					Kind: PartFile, MediaRef: canonicalString(payload["url"]),
					MIME: canonicalString(payload["mime_type"]),
				}
				switch kind {
				case "image":
					part.Kind = PartImage
				case "video":
					part.Kind = PartVideo
				case "audio":
					part.Kind = PartAudio
				}
				if part.MediaRef != "" {
					event.Parts = append(event.Parts, part)
				}
			}
			events = append(events, event)
		}
	}
	return events, nil
}
