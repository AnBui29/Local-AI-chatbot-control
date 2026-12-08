// Package canonical defines the platform-neutral event and capability model
// shared by the WhatsApp, Zalo and Messenger adapters.
package canonical

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// EventKind identifies what a webhook delivery means.
type EventKind string

const (
	KindMessage  EventKind = "message"
	KindAck      EventKind = "ack"
	KindPostback EventKind = "postback"
	KindReaction EventKind = "reaction"
	KindRecall   EventKind = "recall"
	KindSession  EventKind = "session"
)

// PartKind identifies one element of a message. A message may contain text and
// one media attachment (the platforms do not allow arbitrary multipart sends).
type PartKind string

const (
	PartText     PartKind = "text"
	PartImage    PartKind = "image"
	PartVideo    PartKind = "video"
	PartAudio    PartKind = "audio"
	PartFile     PartKind = "file"
	PartSticker  PartKind = "sticker"
	PartLocation PartKind = "location"
)

// Contact is the external chat participant or group.
type Contact struct {
	ExternalID string
	Name       string
	Avatar     string
	ThreadType string // user | group
}

// Sender identifies who wrote a message inside a group thread. It stays
// empty for 1:1 chats and for bot/operator messages.
type MessageSender struct {
	ExternalID string
	Name       string
	Avatar     string
}

// Part is one text or media element.
type Part struct {
	Kind     PartKind
	Text     string
	Caption  string
	MediaRef string
	MIME     string
	Width    int
	Height   int
	Duration int
	Filename string
	Size     int64
}

// MediaRef is an opaque reference returned by a platform adapter. It can be a
// downloaded chat_media reference or a short-lived platform URL.
type MediaRef struct {
	ID       string
	URL      string
	MIME     string
	Filename string
	Size     int64
}

// Event is the canonical inbound shape. Raw is retained for auditing and for
// handlers that still need a platform-specific field.
type Event struct {
	Platform   string
	InstanceID string
	Kind       EventKind
	Contact    Contact
	Sender     MessageSender
	PlatformID string
	ReplyTo    string
	At         time.Time
	Parts      []Part
	Raw        []byte
	// AckIDs and AckStatus are set for delivery/read receipts. Messenger sends
	// several mids per delivery; WhatsApp sends one or more ids.
	AckIDs    []string
	AckStatus string
	// Reaction is the platform emoji/icon for KindReaction.
	Reaction string
}

// Text returns the first text part, or a media caption when there is no text.
func (e Event) Text() string {
	for _, part := range e.Parts {
		if part.Kind == PartText && part.Text != "" {
			return part.Text
		}
	}
	for _, part := range e.Parts {
		if part.Caption != "" {
			return part.Caption
		}
	}
	return ""
}

// PrimaryMedia returns the first media part and true when one exists.
func (e Event) PrimaryMedia() (Part, bool) {
	for _, part := range e.Parts {
		if part.Kind != PartText {
			return part, true
		}
	}
	return Part{}, false
}

// ThreadRef identifies a destination for an outbound message.
type ThreadRef struct {
	ExternalID string
	ThreadType string
}

// Outbound is a platform-neutral send request.
type Outbound struct {
	Text       string
	MediaRef   string
	MIME       string
	Filename   string
	ReplyTo    string
	TypingMS   int
	WindowEnds time.Time
}

// SendResult is returned by a transport after a successful send.
type SendResult struct {
	PlatformID string
	Delivered  bool
}

// Capabilities is the single source of truth for limits used by senders, API
// validation, plugins and the UI.
type Capabilities struct {
	MaxTextLen      int
	MaxImageBytes   int64
	MaxVideoBytes   int64
	MaxFileBytes    int64
	SupportsGroups  bool
	SupportsTyping  bool
	SupportsRead    bool
	SupportsReply   bool
	SupportsButtons bool
	RequiresMention bool
	Window          time.Duration
}

// SessionState is the connection state exposed by an adapter.
type SessionState string

const (
	SessionDisconnected SessionState = "disconnected"
	SessionConnecting   SessionState = "connecting"
	SessionConnected    SessionState = "connected"
	SessionLoggedOut    SessionState = "logged_out"
)

// Adapter parses one platform's webhook payloads into canonical events. Send
// and download transports are separate interfaces so an adapter can be tested
// without network access.
type Adapter interface {
	Platform() string
	Capabilities() Capabilities
	ParseEvent(raw []byte, headers http.Header) ([]Event, error)
	Session() SessionState
}

// Sender is implemented by transports that can deliver an Outbound message.
type Sender interface {
	Send(ctx context.Context, thread ThreadRef, out Outbound) (SendResult, error)
}

// Downloader is implemented by transports that can fetch platform media.
type Downloader interface {
	Download(ctx context.Context, instanceID string, ref MediaRef) ([]byte, string, error)
}

var (
	// ErrUnsupported means the adapter has no transport for this operation.
	ErrUnsupported = errors.New("canonical: operation unsupported on this adapter")
	// ErrInvalidPayload means the webhook body is not valid JSON or is missing
	// a required platform envelope.
	ErrInvalidPayload = errors.New("canonical: invalid webhook payload")
)

var adapters = map[string]Adapter{
	"whatsapp":  WhatsApp{},
	"zalo":      Zalo{},
	"messenger": Messenger{},
}

// For returns the adapter for a platform name.
func For(name string) (Adapter, bool) {
	adapter, ok := adapters[name]
	return adapter, ok
}

// Parse dispatches raw webhook bytes to the matching adapter.
func Parse(platform string, raw []byte, headers http.Header) ([]Event, error) {
	adapter, ok := For(platform)
	if !ok {
		return nil, ErrUnsupported
	}
	return adapter.ParseEvent(raw, headers)
}

// CapabilitiesFor returns the limits for a platform, falling back to WhatsApp's
// conservative defaults for an unknown name.
func CapabilitiesFor(platform string) Capabilities {
	if adapter, ok := For(platform); ok {
		return adapter.Capabilities()
	}
	return WhatsApp{}.Capabilities()
}
