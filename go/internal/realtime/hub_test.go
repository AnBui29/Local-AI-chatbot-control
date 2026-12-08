package realtime

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"botcontrolplane/internal/store"
)

// TestPublishConcurrentOwners exercises the owner cache from many goroutines.
// Before the cache mutex this panicked with "concurrent map writes" (a fatal
// error that cannot be recovered), killing the control plane.
func TestPublishConcurrentOwners(t *testing.T) {
	hub := NewHub(func(botID string) string { return "owner-" + botID })
	var wg sync.WaitGroup
	for index := 0; index < 64; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			for round := 0; round < 50; round++ {
				botID := fmt.Sprintf("bot-%d", index%8)
				hub.Publish("bot.activity_changed", &botID, "info", map[string]any{"round": round})
			}
		}(index)
	}
	wg.Wait()
	if hub.LastEventID() != 64*50 {
		t.Fatalf("events = %d, want %d", hub.LastEventID(), 64*50)
	}
}

func TestShutdownClosesSubscribers(t *testing.T) {
	hub := NewHub(nil)
	subscriber := hub.Subscribe("user-1", false)
	hub.Shutdown()
	select {
	case <-subscriber.Done():
	case <-time.After(time.Second):
		t.Fatal("subscriber not closed by Shutdown: SSE handler would block forever")
	}
}

func TestShutdownPublishIsNoop(t *testing.T) {
	hub := NewHub(nil)
	subscriber := hub.Subscribe("user-1", false)
	hub.Shutdown()
	botID := "bot-1"
	hub.Publish("bot.activity_changed", &botID, "info", nil)
	select {
	case message := <-subscriber.Events():
		t.Fatalf("publish after shutdown delivered %q", message.Data)
	default:
	}
}

func TestSubscribeLimitedCapsStreamsPerUser(t *testing.T) {
	hub := NewHub(nil)
	for index := 0; index < maxStreamsPerUser; index++ {
		if _, err := hub.SubscribeLimited("user-1", false); err != nil {
			t.Fatalf("stream %d: %v", index, err)
		}
	}
	if _, err := hub.SubscribeLimited("user-1", false); err != ErrTooManyStreams {
		t.Fatalf("sixth stream error = %v", err)
	}
	if _, err := hub.SubscribeLimited("user-2", false); err != nil {
		t.Fatalf("other user stream = %v", err)
	}
}

func TestSlowSubscriberIsDroppedAndCounted(t *testing.T) {
	hub := NewHub(nil)
	subscriber, err := hub.SubscribeLimited("user-1", true)
	if err != nil {
		t.Fatal(err)
	}
	bot := "bot-a"
	for index := 0; index < subscriberBuffer+2; index++ {
		hub.Publish("message.received", &bot, "info", map[string]any{"n": index})
	}
	select {
	case <-subscriber.Done():
	case <-time.After(time.Second):
		t.Fatal("slow subscriber was not dropped")
	}
	if hub.SlowDrops() == 0 {
		t.Fatal("slow drop was not counted")
	}
}

func TestJournalPersistsAcrossRestartAndDetectsPrunedGap(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := NewHub(nil)
	if err := hub.EnableJournal(db); err != nil {
		t.Fatal(err)
	}
	bot := "b1"
	hub.Publish("message.received", &bot, "info", map[string]any{"n": 1})
	hub.Publish("message.received", &bot, "info", map[string]any{"n": 2})

	restarted := NewHub(nil)
	if err := restarted.EnableJournal(db); err != nil {
		t.Fatal(err)
	}
	if got := restarted.LastEventID(); got != 2 {
		t.Fatalf("counter after restart = %d", got)
	}
	restarted.Publish("message.received", &bot, "info", map[string]any{"n": 3})
	messages, gap := restarted.ReplayWithGap(1, "", true)
	if gap || len(messages) != 2 || messages[0].ID != 2 || messages[1].ID != 3 {
		t.Fatalf("durable replay = %#v gap=%v", messages, gap)
	}
	if _, err := db.PruneRealtimeEvents(time.Now().Add(time.Hour).UnixMilli(), 0); err != nil {
		t.Fatal(err)
	}
	if _, gap := restarted.ReplayWithGap(1, "", true); !gap {
		t.Fatal("pruned cursor did not report a gap")
	}
}

func TestReplayWithGapReportsExpiredCursor(t *testing.T) {
	hub := NewHub(nil)
	bot := "bot-a"
	for index := 0; index < 205; index++ {
		hub.Publish("message.received", &bot, "info", map[string]any{"n": index})
	}
	// The buffer keeps 200 events, so id 1 has been evicted.
	messages, gap := hub.ReplayWithGap(1, "", true)
	if !gap {
		t.Fatal("expired cursor did not report a gap")
	}
	if len(messages) != 0 {
		t.Fatalf("replay after evicted cursor = %d messages", len(messages))
	}
	oldest := hub.OldestEventID()
	if messages, gap := hub.ReplayWithGap(oldest, "", true); gap || len(messages) != 199 {
		t.Fatalf("oldest cursor = %d messages gap=%v", len(messages), gap)
	}
}

func TestReplayOnlyReturnsNewerEventsForOwner(t *testing.T) {
	hub := NewHub(func(botID string) string { return "owner-" + botID })
	first := "bot-a"
	second := "bot-b"
	hub.Publish("bot.activity_changed", &first, "info", map[string]any{"n": 1})
	hub.Publish("bot.activity_changed", &second, "info", map[string]any{"n": 2})
	hub.Publish("bot.activity_changed", &first, "info", map[string]any{"n": 3})

	all := hub.Replay(0, "owner-bot-a", false)
	if len(all) != 2 {
		t.Fatalf("replay = %d messages, want 2 for owner-bot-a", len(all))
	}
	if all[0].ID >= all[1].ID {
		t.Fatalf("replay ids not increasing: %d then %d", all[0].ID, all[1].ID)
	}
	if after := hub.Replay(all[1].ID, "owner-bot-a", false); len(after) != 0 {
		t.Fatalf("replay after last id = %d messages, want 0", len(after))
	}
	if admin := hub.Replay(0, "", true); len(admin) != 3 {
		t.Fatalf("admin replay = %d, want 3", len(admin))
	}
}

// TestSystemEventsReachAuthenticatedOperators covers TS-N6: system-wide events
// have no bot_id, and allowed() used to drop them for every non-admin, so
// operators never saw system.recovered or queue pressure. Global events must
// reach authenticated users; admin-only events (provider.*) must not.
func TestSystemEventsReachAuthenticatedOperators(t *testing.T) {
	hub := NewHub(nil)
	operator := hub.Subscribe("operator-1", false)
	anonymous := hub.Subscribe("", false)

	hub.Publish("system.recovered", nil, "info", map[string]any{"n": 1})
	hub.Publish("provider.health_changed", nil, "info", map[string]any{"n": 2})
	hub.Publish("queue.depth_changed", nil, "warning", map[string]any{"n": 3})

	got := drain(operator)
	if len(got) != 2 {
		t.Fatalf("operator received %d events, want 2 (system + queue): %v", len(got), got)
	}
	if got[0].Event != "system.recovered" || got[1].Event != "queue.depth_changed" {
		t.Fatalf("operator events = %q, %q; want system.recovered, queue.depth_changed", got[0].Event, got[1].Event)
	}
	if events := drain(anonymous); len(events) != 0 {
		t.Fatalf("anonymous subscriber received %d events, want 0", len(events))
	}
}

// TestReplayReEvaluatesOwnerAfterTransfer covers TS-N5: Message.Owner is baked
// in at publish time, so replaying after a bot changes hands leaked events to
// the previous owner and hid them from the new one.
func TestReplayReEvaluatesOwnerAfterTransfer(t *testing.T) {
	previousTTL := ownerCacheTTL
	ownerCacheTTL = 0
	defer func() { ownerCacheTTL = previousTTL }()

	owners := map[string]string{"bot-a": "user-a"}
	hub := NewHub(func(botID string) string { return owners[botID] })
	bot := "bot-a"
	hub.Publish("message.received", &bot, "info", map[string]any{"n": 1})
	hub.Publish("message.received", &bot, "info", map[string]any{"n": 2})

	owners[bot] = "user-b"

	if got := hub.Replay(0, "user-b", false); len(got) != 2 {
		t.Fatalf("new owner replay = %d, want 2 after transfer", len(got))
	}
	if got := hub.Replay(0, "user-a", false); len(got) != 0 {
		t.Fatalf("previous owner replay = %d, want 0 after transfer", len(got))
	}
	if got := hub.Replay(0, "", true); len(got) != 2 {
		t.Fatalf("admin replay = %d, want 2", len(got))
	}
}

// TestReplayIncludesGlobalEventsForNonAdmin keeps replay consistent with live
// delivery: a reconnecting operator must still catch system/queue events.
func TestReplayIncludesGlobalEventsForNonAdmin(t *testing.T) {
	owners := map[string]string{"bot-a": "user-a"}
	hub := NewHub(func(botID string) string { return owners[botID] })
	bot := "bot-a"
	hub.Publish("system.recovered", nil, "info", map[string]any{"n": 1})
	hub.Publish("provider.health_changed", nil, "info", map[string]any{"n": 2})
	hub.Publish("message.received", &bot, "info", map[string]any{"n": 3})

	got := hub.Replay(0, "user-b", false)
	if len(got) != 1 || got[0].Event != "system.recovered" {
		t.Fatalf("non-admin replay = %+v, want only system.recovered", got)
	}
	if got := hub.Replay(0, "", false); len(got) != 0 {
		t.Fatalf("anonymous replay = %d, want 0", len(got))
	}
}

func TestSubscriberAllowedBotsFiltersEvents(t *testing.T) {
	hub := NewHub(func(string) string { return "owner" })
	subscriber, err := hub.SubscribeLimitedFor("child", false, map[string]bool{"b1": true})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Unsubscribe(subscriber)

	allowedBot := "b1"
	otherBot := "b2"
	hub.Publish("message.received", &allowedBot, "info", map[string]any{"n": 1})
	hub.Publish("message.received", &otherBot, "info", map[string]any{"n": 2})

	got := drain(subscriber)
	if len(got) != 1 || got[0].BotID == nil || *got[0].BotID != "b1" {
		t.Fatalf("child received %+v, want only b1", got)
	}

	replayed, gap := hub.ReplayWithGapFor(0, "child", false, map[string]bool{"b1": true})
	if gap || len(replayed) != 1 || replayed[0].BotID == nil || *replayed[0].BotID != "b1" {
		t.Fatalf("child replay = %+v gap=%v, want only b1", replayed, gap)
	}
}

func drain(subscriber *Subscriber) []Message {
	out := []Message{}
	for {
		select {
		case message := <-subscriber.Events():
			out = append(out, message)
		default:
			return out
		}
	}
}
