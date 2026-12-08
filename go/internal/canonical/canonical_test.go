package canonical

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func parse(t *testing.T, platform string, payload any) []Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	events, err := Parse(platform, raw, http.Header{})
	if err != nil {
		t.Fatalf("Parse(%s): %v", platform, err)
	}
	return events
}

func TestWhatsAppMessageAndAck(t *testing.T) {
	events := parse(t, "whatsapp", map[string]any{
		"event": "message", "session_id": "shop-01",
		"payload": map[string]any{
			"id": "wamid-1", "chat_id": "6281@s.whatsapp.net", "from": "6281@s.whatsapp.net",
			"sender_display_name": "Khách", "body": "Xin chào",
		},
	})
	if len(events) != 1 || events[0].Kind != KindMessage {
		t.Fatalf("events = %#v", events)
	}
	if got := events[0].Text(); got != "Xin chào" {
		t.Fatalf("text = %q", got)
	}
	if events[0].Contact.ThreadType != "user" || events[0].PlatformID != "wamid-1" {
		t.Fatalf("contact/id = %#v", events[0])
	}

	events = parse(t, "whatsapp", map[string]any{
		"event": "message.ack", "session_id": "shop-01",
		"payload": map[string]any{"ids": []any{"wamid-1"}, "receipt_type": "read"},
	})
	if len(events) != 1 || events[0].Kind != KindAck || events[0].AckStatus != "read" {
		t.Fatalf("ack events = %#v", events)
	}
}

func TestWhatsAppReactionCarriesEmoji(t *testing.T) {
	events := parse(t, "whatsapp", map[string]any{
		"event": "message.reaction", "session_id": "shop-01",
		"payload": map[string]any{
			"id": "wamid-3", "chat_id": "6281@s.whatsapp.net", "from": "6281@s.whatsapp.net",
			"reaction": "❤️",
		},
	})
	if len(events) != 1 || events[0].Kind != KindReaction {
		t.Fatalf("events = %#v", events)
	}
	if events[0].PlatformID != "wamid-3" || events[0].Reaction != "❤️" {
		t.Fatalf("reaction = %#v", events[0])
	}
}

func TestWhatsAppGroupMedia(t *testing.T) {
	events := parse(t, "whatsapp", map[string]any{
		"event": "message", "session_id": "shop-01",
		"payload": map[string]any{
			"id": "wamid-2", "chat_id": "1203@g.us",
			"image": map[string]any{"path": "/statics/x.jpg", "mime_type": "image/jpeg", "caption": "ảnh"},
		},
	})
	if len(events) != 1 || events[0].Contact.ThreadType != "group" {
		t.Fatalf("group event = %#v", events)
	}
	part, ok := events[0].PrimaryMedia()
	if !ok || part.Kind != PartImage || part.MIME != "image/jpeg" {
		t.Fatalf("media part = %#v", part)
	}
}

func TestWhatsAppAutoDownloadedMediaIsStringPath(t *testing.T) {
	events := parse(t, "whatsapp", map[string]any{
		"event": "message", "session_id": "shop-01",
		"payload": map[string]any{
			"id": "wamid-image", "chat_id": "6281@s.whatsapp.net",
			"image": "statics/media/1752404751-image.jpeg",
		},
	})
	if len(events) != 1 {
		t.Fatalf("events = %#v", events)
	}
	part, ok := events[0].PrimaryMedia()
	if !ok || part.Kind != PartImage {
		t.Fatalf("media part = %#v", part)
	}
	if part.MediaRef != "statics/media/1752404751-image.jpeg" {
		t.Fatalf("media ref = %q", part.MediaRef)
	}
	if part.MIME != "image/jpeg" {
		t.Fatalf("mime = %q", part.MIME)
	}
}

func TestZaloAckAndReactionEvents(t *testing.T) {
	acks := parse(t, "zalo", map[string]any{
		"kind": "ack", "instance_id": "zalo-01", "contact_id": "user:123",
		"thread_type": "user", "platform_message_ids": []any{"zmid-1", "zmid-2"},
		"ack_status": "read",
	})
	if len(acks) != 1 || acks[0].Kind != KindAck || len(acks[0].AckIDs) != 2 || acks[0].AckStatus != "read" {
		t.Fatalf("ack events = %#v", acks)
	}

	reactions := parse(t, "zalo", map[string]any{
		"kind": "reaction", "instance_id": "zalo-01", "contact_id": "user:123",
		"thread_type": "user", "platform_message_id": "zmid-9", "emoji": "❤️",
	})
	if len(reactions) != 1 || reactions[0].Kind != KindReaction ||
		reactions[0].PlatformID != "zmid-9" || reactions[0].Reaction != "❤️" {
		t.Fatalf("reaction events = %#v", reactions)
	}
}

func TestZaloMediaPath(t *testing.T) {
	events := parse(t, "zalo", map[string]any{
		"instance_id": "zalo-01", "contact_id": "user:123", "contact_name": "Khách",
		"body": "ảnh", "platform_message_id": "zmid-1",
		"content_type": "image/jpeg", "media_path": "chat_media/ab/hash/display.jpg",
	})
	if len(events) != 1 || events[0].Contact.ThreadType != "user" {
		t.Fatalf("events = %#v", events)
	}
	part, ok := events[0].PrimaryMedia()
	if !ok || part.Kind != PartImage || part.MediaRef != "chat_media/ab/hash/display.jpg" {
		t.Fatalf("media = %#v", part)
	}
}

func TestZaloGroupIsIgnored(t *testing.T) {
	events := parse(t, "zalo", map[string]any{
		"instance_id": "zalo-01", "contact_id": "group:123", "contact_name": "Nhóm",
		"body": "giá bao nhiêu", "platform_message_id": "zmid-2",
		"sender_id": "user:999", "sender_name": "Mai Tuyên",
		"sender_avatar": "https://s120-ava-talk.zadn.vn/abc.jpg",
	})
	if len(events) != 0 {
		t.Fatalf("group events = %#v, want ignored", events)
	}

	// 1:1 chats never carry a per-message sender.
	direct := parse(t, "zalo", map[string]any{
		"instance_id": "zalo-01", "contact_id": "user:999", "contact_name": "Mai Tuyên",
		"body": "chào", "platform_message_id": "zmid-3",
		"sender_id": "user:999", "sender_name": "Mai Tuyên",
	})
	if len(direct) != 1 || direct[0].Sender.Name != "" {
		t.Fatalf("direct sender = %#v", direct)
	}
}

func TestMessengerEntries(t *testing.T) {
	events := parse(t, "messenger", map[string]any{
		"object": "page",
		"entry": []any{map[string]any{
			"id": "page-1", "messaging": []any{
				map[string]any{
					"sender": map[string]any{"id": "psid-1"}, "recipient": map[string]any{"id": "page-1"},
					"timestamp": 1700000000000,
					"message":   map[string]any{"mid": "mid-1", "text": "hello"},
				},
				map[string]any{
					"sender": map[string]any{"id": "psid-1"}, "recipient": map[string]any{"id": "page-1"},
					"timestamp": 1700000001000,
					"message":   map[string]any{"mid": "mid-echo", "text": "bot", "is_echo": true},
				},
				map[string]any{
					"sender": map[string]any{"id": "psid-1"}, "recipient": map[string]any{"id": "page-1"},
					"timestamp": 1700000002000,
					"delivery":  map[string]any{"mids": []any{"mid-1"}},
				},
			},
		}},
	})
	if len(events) != 2 {
		t.Fatalf("events = %#v", events)
	}
	if events[0].Kind != KindMessage || events[0].Text() != "hello" {
		t.Fatalf("message = %#v", events[0])
	}
	if events[1].Kind != KindAck || len(events[1].AckIDs) != 1 || events[1].AckStatus != "delivered" {
		t.Fatalf("ack = %#v", events[1])
	}
}

func TestCapabilitiesWindowAndLimits(t *testing.T) {
	messenger := CapabilitiesFor("messenger")
	if messenger.Window != 24*time.Hour || messenger.MaxTextLen != 2000 {
		t.Fatalf("messenger caps = %#v", messenger)
	}
	zalo := CapabilitiesFor("zalo")
	if zalo.MaxTextLen != 4000 || !zalo.RequiresMention {
		t.Fatalf("zalo caps = %#v", zalo)
	}
	whatsapp := CapabilitiesFor("whatsapp")
	if whatsapp.MaxImageBytes != 16<<20 || !whatsapp.SupportsGroups {
		t.Fatalf("whatsapp caps = %#v", whatsapp)
	}
}

func TestZaloQuoteReplyCarriesTarget(t *testing.T) {
	events := parse(t, "zalo", map[string]any{
		"instance_id": "zalo-01", "contact_id": "user:7", "contact_name": "Khánh",
		"body": "giá bao nhiêu", "platform_message_id": "zmid-reply",
		"quote_platform_message_id": "zmid-target", "thread_type": "user",
	})
	if len(events) != 1 || events[0].ReplyTo != "zmid-target" {
		t.Fatalf("quote reply target = %#v", events)
	}
}

func TestZaloStickerPayloadIsIgnored(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"id":42833,"catId":11752,"type":3}`, true},
		{` { "id": 1, "catId": 2, "type": 3 } `, true},
		{`{"id":1,"catId":2}`, false},
		{`{"id":1,"catId":2,"type":3,"href":"https://x"}`, false},
		{`{"title":"giá","catId":2,"type":3}`, false},
		{`giá bao nhiêu`, false},
		{``, false},
	}
	for _, test := range cases {
		if got := IsZaloStickerPayload(test.body); got != test.want {
			t.Errorf("IsZaloStickerPayload(%q) = %v, want %v", test.body, got, test.want)
		}
	}

	events := parse(t, "zalo", map[string]any{
		"instance_id": "zalo-01", "contact_id": "user:7", "contact_name": "Khánh",
		"body": `{"id":42833,"catId":11752,"type":3}`, "platform_message_id": "zmid-sticker",
		"thread_type": "user",
	})
	if len(events) != 0 {
		t.Fatalf("sticker events = %#v, want none", events)
	}
}
