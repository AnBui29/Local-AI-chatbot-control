// Package realtime fans out Control Plane events to SSE clients.
package realtime

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

const (
	// subscriberBuffer is the per-stream slow-client budget (about 10 s at
	// 20 events/s). A stream that falls behind is dropped and must reconnect.
	subscriberBuffer = 200
	// maxStreamsPerUser caps concurrent EventSource connections per operator.
	maxStreamsPerUser = 5
	// MaxStreamsTotal caps every stream in the process, so an operator cannot
	// pin thousands of sockets and exhaust file descriptors or memory.
	MaxStreamsTotal = 200
)

var (
	ErrTooManyStreams = errors.New("too many SSE streams for this user")
	ErrHubClosed      = errors.New("realtime hub is closed")
)

// Message is one SSE frame together with the sequence id used for replay.
type Message struct {
	ID    int
	Event string
	Data  []byte
	BotID *string
	Owner string
}

// ownerCacheTTL bounds how long a bot->owner answer is reused. It is a variable
// so tests can disable the cache: otherwise an owner transfer stays invisible
// for up to five seconds and a replay test would pass for the wrong reason.
var ownerCacheTTL = 5 * time.Second

type Subscriber struct {
	UserID      string
	IsAdmin     bool
	AllowedBots map[string]bool
	ch          chan Message
	done        chan struct{}
}

// Events returns the receive channel.
func (s *Subscriber) Events() <-chan Message { return s.ch }

// Done is closed when the hub drops the subscriber or shuts down.
func (s *Subscriber) Done() <-chan struct{} { return s.done }

// Close unsubscribes and releases the channel.
func (s *Subscriber) Close() {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}

type ownerEntry struct {
	owner  string
	expiry time.Time
}

// Hub is the in-process event bus.
type Hub struct {
	mu          sync.Mutex
	counter     int
	subscribers map[*Subscriber]bool
	ownerOf     func(botID string) string
	ownerCache  map[string]ownerEntry
	cacheMu     sync.Mutex
	closed      bool
	history     []Message
	slowDrops   atomic.Int64

	journal       *store.DB
	publishMu     sync.Mutex
	journalErrors atomic.Int64
}

func NewHub(ownerOf func(botID string) string) *Hub {
	return &Hub{
		subscribers: map[*Subscriber]bool{},
		ownerOf:     ownerOf,
		ownerCache:  map[string]ownerEntry{},
	}
}

// EnableJournal makes every event durable before it is fanned out and seeds the
// SSE sequence from the last persisted event, so ids survive a restart.
func (h *Hub) EnableJournal(db *store.DB) error {
	maxSeq, err := db.MaxRealtimeEventSeq()
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.journal = db
	if int(maxSeq) > h.counter {
		h.counter = int(maxSeq)
	}
	h.mu.Unlock()
	return nil
}

// JournalErrors counts events that could not be persisted; the in-memory stream
// still delivers them, but a restart may lose those frames.
func (h *Hub) JournalErrors() int64 { return h.journalErrors.Load() }

type Event struct {
	Event      string         `json:"event"`
	EventID    string         `json:"event_id"`
	OccurredAt string         `json:"occurred_at"`
	BotID      *string        `json:"bot_id"`
	Severity   string         `json:"severity"`
	Data       map[string]any `json:"data"`
}

// owner resolves the owner of a bot and caches it. The cache has its own mutex
// so Publish can call this concurrently: two goroutines publishing for two
// different bots used to race on the map and kill the process with
// "concurrent map writes".
func (h *Hub) owner(botID string) string {
	if h.ownerOf == nil || botID == "" {
		return ""
	}
	now := time.Now()
	h.cacheMu.Lock()
	entry, ok := h.ownerCache[botID]
	h.cacheMu.Unlock()
	if ok && entry.expiry.After(now) {
		return entry.owner
	}
	owner := h.ownerOf(botID)
	h.cacheMu.Lock()
	h.ownerCache[botID] = ownerEntry{owner: owner, expiry: time.Now().Add(ownerCacheTTL)}
	h.cacheMu.Unlock()
	return owner
}

// Publish serialises one event and fans it out without blocking writers.
func (h *Hub) Publish(event string, botID *string, severity string, data map[string]any) Event {
	if severity == "" {
		severity = "info"
	}
	if data == nil {
		data = map[string]any{}
	}
	owner := ""
	if botID != nil {
		owner = h.owner(*botID)
	}
	if h.journal != nil {
		// Keep durable order and fanout order identical: two concurrent
		// publishers used to be able to commit seq 2 before seq 1.
		h.publishMu.Lock()
		defer h.publishMu.Unlock()
	}
	h.mu.Lock()
	h.counter++
	seq := h.counter
	journal := h.journal
	h.mu.Unlock()

	item := Event{
		Event:      event,
		EventID:    itoa(seq),
		OccurredAt: jsonx.Now(),
		BotID:      botID,
		Severity:   severity,
		Data:       data,
	}
	payload, _ := jsonx.Marshal(item)
	if journal != nil {
		botIDText := ""
		if botID != nil {
			botIDText = *botID
		}
		if err := journal.AppendRealtimeEvent(int64(seq), itoa(seq), botIDText, event,
			severity, string(payload), time.Now().UnixMilli()); err != nil {
			h.journalErrors.Add(1)
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return item
	}
	message := Message{ID: seq, Event: event, Data: payload, BotID: botID, Owner: owner}
	// Keep a short replay buffer so a reconnecting EventSource can catch up
	// instead of silently missing every event published while it was away.
	h.history = append(h.history, message)
	if len(h.history) > 200 {
		h.history = h.history[len(h.history)-200:]
	}
	dead := []*Subscriber{}
	for subscriber := range h.subscribers {
		if !allowed(subscriber, event, botID, owner) {
			continue
		}
		select {
		case subscriber.ch <- message:
		default:
			h.slowDrops.Add(1)
			dead = append(dead, subscriber)
		}
	}
	for _, subscriber := range dead {
		delete(h.subscribers, subscriber)
		subscriber.Close()
	}
	return item
}

// globalEvents are events without a bot_id that every authenticated operator
// may see: they describe the control plane, not one customer. Events outside
// this list (for example provider.health_changed, which carries provider
// configuration) stay admin-only.
func globalEvent(event string) bool {
	return strings.HasPrefix(event, "system.") || strings.HasPrefix(event, "queue.")
}

func allowed(subscriber *Subscriber, event string, botID *string, owner string) bool {
	if subscriber.IsAdmin {
		return true
	}
	if subscriber.UserID == "" {
		return false
	}
	if botID == nil {
		// System-wide events used to be dropped for non-admins, so operators
		// never saw "system.recovered" or queue pressure. They contain no
		// customer data; see globalEvent.
		return globalEvent(event)
	}
	if subscriber.AllowedBots != nil {
		return subscriber.AllowedBots[*botID]
	}
	return owner == subscriber.UserID
}

func (h *Hub) Subscribe(userID string, isAdmin bool) *Subscriber {
	sub := &Subscriber{
		UserID:  userID,
		IsAdmin: isAdmin,
		ch:      make(chan Message, subscriberBuffer),
		done:    make(chan struct{}),
	}
	h.mu.Lock()
	h.subscribers[sub] = true
	h.mu.Unlock()
	return sub
}

// SubscribeLimited enforces the per-user stream cap and refuses new streams
// after Shutdown. The handler must return 429/503 instead of opening a stream
// that can never receive events.
func (h *Hub) SubscribeLimited(userID string, isAdmin bool) (*Subscriber, error) {
	return h.SubscribeLimitedFor(userID, isAdmin, nil)
}

// SubscribeLimitedFor caps streams per user and records the bots this
// subscriber may observe. A nil map keeps the legacy owner-only rule; a
// non-nil map lets child accounts receive events for the bots they may open.
func (h *Hub) SubscribeLimitedFor(userID string, isAdmin bool, allowedBots map[string]bool) (*Subscriber, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHubClosed
	}
	if len(h.subscribers) >= MaxStreamsTotal {
		return nil, ErrTooManyStreams
	}
	if userID != "" {
		count := 0
		for subscriber := range h.subscribers {
			if subscriber.UserID == userID {
				count++
				if count >= maxStreamsPerUser {
					return nil, ErrTooManyStreams
				}
			}
		}
	}
	sub := &Subscriber{
		UserID:      userID,
		IsAdmin:     isAdmin,
		AllowedBots: allowedBots,
		ch:          make(chan Message, subscriberBuffer),
		done:        make(chan struct{}),
	}
	h.subscribers[sub] = true
	return sub, nil
}

// SlowDrops counts streams dropped because their 200-event buffer overflowed.
func (h *Hub) SlowDrops() int64 { return h.slowDrops.Load() }

// Count returns the number of live subscribers.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers)
}

func (h *Hub) Unsubscribe(sub *Subscriber) {
	h.mu.Lock()
	delete(h.subscribers, sub)
	h.mu.Unlock()
	sub.Close()
}

// Shutdown closes every stream so http.Server.Shutdown does not wait for SSE
// handlers that would otherwise never return, and stops accepting new ones.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	h.closed = true
	subscribers := make([]*Subscriber, 0, len(h.subscribers))
	for subscriber := range h.subscribers {
		subscribers = append(subscribers, subscriber)
	}
	h.subscribers = map[*Subscriber]bool{}
	h.mu.Unlock()
	for _, subscriber := range subscribers {
		subscriber.Close()
	}
}

// OldestEventID is the first id still retained, from durable storage when it is
// enabled, otherwise from the in-memory buffer.
func (h *Hub) OldestEventID() int {
	h.mu.Lock()
	journal := h.journal
	history := h.history
	h.mu.Unlock()
	if journal != nil {
		if seq, err := journal.OldestRealtimeEventSeq(); err == nil && seq > 0 {
			return int(seq)
		}
	}
	if len(history) == 0 {
		return 0
	}
	return history[0].ID
}

// ReplayWithGap replays after lastID and reports whether the cursor fell out of
// the retained buffer. A gap must trigger a snapshot instead of pretending the
// replay is complete.
func (h *Hub) ReplayWithGap(lastID int, userID string, isAdmin bool) ([]Message, bool) {
	return h.ReplayWithGapFor(lastID, userID, isAdmin, nil)
}

// ReplayWithGapFor is ReplayWithGap with an explicit allowed-bot set so child
// accounts can replay the events they are entitled to after a reconnect.
func (h *Hub) ReplayWithGapFor(lastID int, userID string, isAdmin bool, allowedBots map[string]bool) ([]Message, bool) {
	h.mu.Lock()
	journal := h.journal
	history := make([]Message, len(h.history))
	copy(history, h.history)
	h.mu.Unlock()

	if journal != nil {
		oldest, err := journal.OldestRealtimeEventSeq()
		if err == nil && oldest > 0 {
			gap := lastID > 0 && int64(lastID) < oldest-1
			if gap {
				return nil, true
			}
			rows, loadErr := journal.RealtimeEventsAfter(int64(lastID), 5000)
			if lastID == 0 {
				// A fresh EventSource needs the tail, not 24 h of history.
				rows, loadErr = journal.LatestRealtimeEvents(200)
			}
			if loadErr == nil {
				out := make([]Message, 0, len(rows))
				for _, row := range rows {
					var botID *string
					if row.BotID != "" {
						value := row.BotID
						botID = &value
					}
					owner := ""
					if botID != nil {
						owner = h.owner(*botID)
					}
					if !allowed(&Subscriber{UserID: userID, IsAdmin: isAdmin, AllowedBots: allowedBots}, row.Event, botID, owner) {
						continue
					}
					out = append(out, Message{
						ID: int(row.Seq), Event: row.Event, Data: []byte(row.DataJSON),
						BotID: botID, Owner: owner,
					})
				}
				return out, false
			}
		}
	}

	gap := lastID > 0 && len(history) > 0 && lastID < history[0].ID-1
	if gap {
		return nil, true
	}
	out := make([]Message, 0, len(history))
	for _, message := range history {
		if message.ID <= lastID {
			continue
		}
		owner := ""
		if message.BotID != nil {
			owner = h.owner(*message.BotID)
		}
		if !allowed(&Subscriber{UserID: userID, IsAdmin: isAdmin, AllowedBots: allowedBots}, message.Event, message.BotID, owner) {
			continue
		}
		out = append(out, message)
	}
	return out, gap
}

// Replay returns buffered messages after lastID that the subscriber may see.
// Access is re-evaluated here instead of trusting Message.Owner: the owner is
// baked in at publish time, so after a bot changes hands the old owner would
// keep replaying events and the new owner would never see them.
func (h *Hub) Replay(lastID int, userID string, isAdmin bool) []Message {
	messages, _ := h.ReplayWithGap(lastID, userID, isAdmin)
	return messages
}

func (h *Hub) LastEventID() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counter
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := [20]byte{}
	index := len(digits)
	for value > 0 {
		index--
		digits[index] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[index:])
}
