package behavior

import (
	"strings"
	"testing"
	"time"
)

type clock struct{ at time.Time }

func (c *clock) now() time.Time      { return c.at }
func (c *clock) add(d time.Duration) { c.at = c.at.Add(d) }

func newTestTracker() (*Tracker, *clock) {
	c := &clock{at: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	t := New(DefaultConfig())
	t.now = c.now
	return t, c
}

func observe(t *Tracker, c *clock, user, key string, weight float64) Decision {
	d := t.Observe(user, key, weight, false)
	c.add(100 * time.Millisecond)
	return d
}

// 1. The same button repeatedly.
func TestSameActionBurstTrips(t *testing.T) {
	tr, c := newTestTracker()
	tripped := false
	for i := 0; i < 10; i++ {
		if observe(tr, c, "u1", "PATCH /api/bots/:id", 1.5).Trip {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("repeating one action never tripped")
	}
}

// 2. Different buttons in a row must be counted together.
func TestDifferentActionsBurstTrips(t *testing.T) {
	tr, c := newTestTracker()
	tripped := false
	for i, key := range []string{
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/login",
		"POST /api/bots/:id/stop",
		"POST /api/scenarios",
		"POST /api/bookings",
		"POST /api/bots/:id/start",
	} {
		d := observe(tr, c, "u1", key, 1.5)
		if d.Trip {
			tripped = true
			if i < 4 {
				t.Fatalf("tripped too early at action %d: %+v", i+1, d.Stats)
			}
		}
	}
	if !tripped {
		t.Fatal("switching between different actions bypassed the tracker")
	}
}

// 3. Alternating bot power/login actions.
func TestAlternatingBotActionsTrip(t *testing.T) {
	tr, c := newTestTracker()
	keys := []string{
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/login",
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/login",
		"POST /api/bots/:id/start",
	}
	tripped := false
	for _, key := range keys {
		if observe(tr, c, "u1", key, 2).Trip {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("alternating start/login did not trip")
	}
}

// 4. Scenario and booking actions are ordinary weighted actions.
func TestScenarioAndBookingBurstTrips(t *testing.T) {
	tr, c := newTestTracker()
	keys := []string{
		"POST /api/scenarios",
		"POST /api/bookings",
		"POST /api/scenarios/generate",
		"POST /api/bookings/draft",
		"POST /api/bookings/:id/cancel",
		"POST /api/scenarios/:id",
	}
	tripped := false
	for _, key := range keys {
		if observe(tr, c, "u1", key, 1.5).Trip {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("scenario/booking burst did not trip")
	}
}

// 5. Several requests in flight at once.
func TestConcurrentRequestsTrip(t *testing.T) {
	tr, c := newTestTracker()
	tripped := false
	releases := make([]func(), 0, 6)
	for i := 0; i < 6; i++ {
		releases = append(releases, tr.Begin("u1"))
	}
	for _, release := range releases {
		d := observe(tr, c, "u1", "DELETE /api/bots/:id", 2)
		if d.Trip {
			tripped = true
		}
		release()
	}
	if !tripped {
		t.Fatal("concurrent requests did not trip")
	}
}

// 6. Duplicate requests are recognised even when the burst is short.
func TestDuplicateRequestsTrip(t *testing.T) {
	tr, c := newTestTracker()
	tripped := false
	for i := 0; i < 8; i++ {
		if observe(tr, c, "u1", "PATCH /api/bots/:id/training", 1.25).Trip {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("duplicate requests did not trip")
	}
}

// 7. A normal fast user doing a few different things must not be flagged.
func TestNormalFastUserIsNotFlagged(t *testing.T) {
	tr, c := newTestTracker()
	keys := []string{
		"PATCH /api/bots/:id/ai",
		"PATCH /api/conversations/:id/labels",
		"PATCH /api/conversations/:id/profile",
		"PATCH /api/bots/:id/training",
		"PATCH /api/customer-labels",
	}
	for _, key := range keys {
		if d := observe(tr, c, "u1", key, 1.25); d.Trip {
			t.Fatalf("normal fast usage tripped: %+v", d.Stats)
		}
	}
	c.add(30 * time.Second)
	if d := observe(tr, c, "u1", "POST /api/scenarios", 1.5); d.Trip {
		t.Fatalf("normal action after a pause tripped: %+v", d.Stats)
	}
}

// 8. After a quiet period the sliding windows forget the burst.
func TestRiskDecaysAfterQuietPeriod(t *testing.T) {
	tr, c := newTestTracker()
	for i := 0; i < 10; i++ {
		observe(tr, c, "u1", "PATCH /api/bots/:id", 1.5)
	}
	c.add(2 * time.Minute)
	if d := observe(tr, c, "u1", "PATCH /api/bots/:id", 1.5); d.Trip {
		t.Fatalf("stale burst still tripped after quiet period: %+v", d.Stats)
	}
}

func TestTripCooldownPreventsDoubleCounting(t *testing.T) {
	tr, c := newTestTracker()
	trippedAt := -1
	for i := 0; i < 20; i++ {
		if observe(tr, c, "u1", "POST /api/bots/:id/start", 2).Trip {
			trippedAt = i
			break
		}
	}
	if trippedAt < 0 {
		t.Fatal("expected a trip")
	}
	// The very next high-score action must not produce another violation until
	// the cooldown elapses.
	if d := observe(tr, c, "u1", "POST /api/bots/:id/start", 2); d.Trip {
		t.Fatal("second trip inside the cooldown")
	}
	c.add(DefaultConfig().TripCooldown)
	repeated := false
	for i := 0; i < 8; i++ {
		if observe(tr, c, "u1", "POST /api/bots/:id/start", 2).Trip {
			repeated = true
			break
		}
	}
	if !repeated {
		t.Fatal("expected a new trip after the cooldown with a fresh burst")
	}
}

// Fast toggling is spam: six power commands on the same bot inside 90 seconds
// must trip even when no short burst exists.
func TestSlowRepeatedBotTogglesTrip(t *testing.T) {
	tr, c := newTestTracker()
	keys := []string{
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/stop",
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/stop",
		"POST /api/bots/:id/start",
		"POST /api/bots/:id/stop",
	}
	tripped := false
	for i, key := range keys {
		c.add(10 * time.Second)
		if d := tr.Observe("u1", key, 2, false); d.Trip {
			tripped = true
			if i < 5 {
				t.Fatalf("tripped too early at toggle %d: %+v", i+1, d.Stats)
			}
		}
	}
	if !tripped {
		t.Fatal("fast repeated start/stop toggles bypassed the tracker")
	}
}

// One action every 20-30 seconds is normal operator behavior, even when it is
// the same bot being started and stopped.
func TestTogglesEvery30SecondsAreNotFlagged(t *testing.T) {
	tr, c := newTestTracker()
	for i := 0; i < 10; i++ {
		key := "POST /api/bots/:id/start"
		if i%2 == 1 {
			key = "POST /api/bots/:id/stop"
		}
		c.add(30 * time.Second)
		if d := tr.Observe("u1", key, 2, false); d.Trip {
			t.Fatalf("30-second toggle interval tripped at %d: %+v", i+1, d.Stats)
		}
	}
}

func TestRapidUINavigationTrips(t *testing.T) {
	tr, c := newTestTracker()
	labels := []string{"Tổng quan", "Hộp thư", "Quản lý khách hàng", "Lịch hẹn", "Kịch bản", "Danh sách bot", "Xuất API", "Nhập API"}
	tripped := false
	for _, label := range labels {
		if d := observe(tr, c, "u1", UIKey(label), 0.1); d.Trip {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("rapid sidebar navigation bypassed the behavior tracker")
	}
}

func TestNormalUINavigationIsNotFlagged(t *testing.T) {
	tr, c := newTestTracker()
	for _, label := range []string{"Tổng quan", "Hộp thư", "Lịch hẹn", "Kịch bản", "Cài đặt"} {
		if d := observe(tr, c, "u1", UIKey(label), 0.1); d.Trip {
			t.Fatalf("normal navigation tripped: %+v", d.Stats)
		}
	}
}

func TestTripConsumesBurst(t *testing.T) {
	tr, c := newTestTracker()
	tripped := false
	for i := 0; i < 8; i++ {
		c.add(10 * time.Second)
		key := "POST /api/bots/:id/start"
		if i%2 == 1 {
			key = "POST /api/bots/:id/stop"
		}
		if tr.Observe("u1", key, 2, false).Trip {
			tripped = true
			break
		}
	}
	if !tripped {
		t.Fatal("expected the toggle burst to trip")
	}
	c.add(DefaultConfig().TripCooldown)
	if d := tr.Observe("u1", "PATCH /api/bots/:id/ai", 1.5, false); d.Trip {
		t.Fatalf("a stale burst re-tripped on an unrelated action: %+v", d.Stats)
	}
}

func TestClassifyNormalizesEntityIDsAndWeights(t *testing.T) {
	info := Classify("POST", "/api/bots/b_test_messenger_02/start")
	if !info.Track || info.Key != "POST /api/bots/:id/start" || info.Weight != 2 {
		t.Fatalf("lifecycle classification = %+v", info)
	}
	info = Classify("PATCH", "/api/bots/b_abc123")
	if info.Key != "PATCH /api/bots/:id" || info.Weight != 1.5 {
		t.Fatalf("bot patch classification = %+v", info)
	}
	info = Classify("DELETE", "/api/scenarios/scn_123")
	if info.Key != "DELETE /api/scenarios/:id" || info.Weight != 2 {
		t.Fatalf("delete classification = %+v", info)
	}
	info = Classify("GET", "/api/bots")
	if info.Track {
		t.Fatal("GET must not be tracked")
	}
	info = Classify("POST", "/api/auth/realtime-ticket")
	if info.Track {
		t.Fatal("infrastructure endpoint must not be tracked")
	}
	info = Classify("POST", "/api/security/behavior")
	if info.Track {
		t.Fatal("UI behavior report must not be double-counted")
	}
	info = Classify("POST", "/api/conversations/c_abc/read")
	if !info.Track || !info.Noise {
		t.Fatalf("read receipt should be noise: %+v", info)
	}
}

func TestReasonMentionsAllSignals(t *testing.T) {
	stats := Stats{Short: 10, Medium: 12, Long: 14, Distinct: 6, Duplicates: 2, Concurrent: 3, Alternating: true, Churn: true, Score: 15}
	reason := stats.Reason()
	for _, want := range []string{"10/5s", "12/15s", "14/60s", "6 chức năng", "2 lặp lại", "luân phiên=true", "15.0"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason missing %q: %s", want, reason)
		}
	}
}
