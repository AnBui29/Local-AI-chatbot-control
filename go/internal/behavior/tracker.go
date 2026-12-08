// Package behavior implements the global anti-spam behavior tracker.
//
// Every mutating API request is one action. The tracker keeps a sliding window
// per user, scores the burst from several independent signals (frequency,
// density, distinct actions, repeats, alternation, concurrency, create/delete
// churn) and returns a Trip when the score crosses the warning threshold.
//
// The API layer owns the durable 3-strike escalation and the admin block; this
// package only decides whether the current request is a new violation.
package behavior

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config holds every tunable threshold. Change these in one place instead of
// editing per-button or per-route logic.
type Config struct {
	ShortWindow     time.Duration
	MediumWindow    time.Duration
	LongWindow      time.Duration
	DistinctWindow  time.Duration
	DuplicateWindow time.Duration
	ToggleWindow    time.Duration

	MediumLimit     int
	LongLimit       int
	DistinctLimit   int
	DuplicateLimit  int
	ConcurrentLimit int
	ToggleLimit     int
	UILimit         int

	WarnScore    float64
	TripCooldown time.Duration
	ToggleBonus  float64
	UIBonus      float64
}

// DefaultConfig is deliberately forgiving for normal fast users but still
// catches a burst spread across different buttons.
func DefaultConfig() Config {
	return Config{
		ShortWindow:     5 * time.Second,
		MediumWindow:    15 * time.Second,
		LongWindow:      time.Minute,
		DistinctWindow:  10 * time.Second,
		DuplicateWindow: 1500 * time.Millisecond,
		ToggleWindow:    90 * time.Second,

		MediumLimit:   18,
		LongLimit:     50,
		DistinctLimit: 5,

		DuplicateLimit:  2,
		ConcurrentLimit: 4,
		ToggleLimit:     6,
		UILimit:         8,

		WarnScore:    11,
		TripCooldown: 12 * time.Second,
		ToggleBonus:  12,
		UIBonus:      11,
	}
}

// ActionInfo describes how one request contributes to the behavior score.
type ActionInfo struct {
	Key    string
	Weight float64
	Noise  bool
	Track  bool
}

// Stats is the evidence behind a Trip, also used for admin audit messages.
type Stats struct {
	Short       int
	Medium      int
	Long        int
	Distinct    int
	Duplicates  int
	Concurrent  int
	Toggles     int
	UIClicks    int
	Alternating bool
	Churn       bool
	Score       float64
	Action      string
}

func (s Stats) Reason() string {
	return fmt.Sprintf(
		"Chuỗi thao tác bất thường: %d/5s, %d/15s, %d/60s; %d chức năng khác nhau; %d lặp lại; %d lần bật/tắt cùng bot; %d click giao diện; %d đồng thời; luân phiên=%t; tạo/xóa liên tục=%t; điểm rủi ro %.1f.",
		s.Short, s.Medium, s.Long, s.Distinct, s.Duplicates, s.Toggles, s.UIClicks, s.Concurrent, s.Alternating, s.Churn, s.Score,
	)
}

// Decision is the tracker's answer for one request.
type Decision struct {
	Trip  bool
	Stats Stats
}

type event struct {
	at     time.Time
	key    string
	weight float64
	noise  bool
}

type state struct {
	events   []event
	inflight int
	lastTrip time.Time
	lastSeen time.Time
}

// Tracker is safe for concurrent use.
type Tracker struct {
	cfg    Config
	now    func() time.Time
	mu     sync.Mutex
	states map[string]*state
}

func New(cfg Config) *Tracker {
	return &Tracker{cfg: cfg, now: time.Now, states: map[string]*state{}}
}

func NewDefault() *Tracker {
	return New(FromEnv(DefaultConfig()))
}

// FromEnv applies the supported BEHAVIOR_* overrides without touching any
// per-button or per-route logic.
//
//	BEHAVIOR_WARN_SCORE        float  (default 11)
//	BEHAVIOR_TRIP_COOLDOWN     duration (default 12s)
//	BEHAVIOR_MEDIUM_LIMIT      int    (default 18)
//	BEHAVIOR_LONG_LIMIT        int    (default 50)
//	BEHAVIOR_DISTINCT_LIMIT    int    (default 5)
//	BEHAVIOR_CONCURRENT_LIMIT  int    (default 4)
//	BEHAVIOR_TOGGLE_LIMIT      int    (default 6)
//	BEHAVIOR_TOGGLE_WINDOW     duration (default 90s)
//	BEHAVIOR_TOGGLE_BONUS      float  (default 12)
//	BEHAVIOR_UI_LIMIT          int    (default 8)
//	BEHAVIOR_UI_BONUS          float  (default 11)
func FromEnv(cfg Config) Config {
	if value, ok := envFloat("BEHAVIOR_WARN_SCORE"); ok && value > 0 {
		cfg.WarnScore = value
	}
	if value, ok := envDuration("BEHAVIOR_TRIP_COOLDOWN"); ok && value > 0 {
		cfg.TripCooldown = value
	}
	if value, ok := envInt("BEHAVIOR_MEDIUM_LIMIT"); ok && value > 0 {
		cfg.MediumLimit = value
	}
	if value, ok := envInt("BEHAVIOR_LONG_LIMIT"); ok && value > 0 {
		cfg.LongLimit = value
	}
	if value, ok := envInt("BEHAVIOR_DISTINCT_LIMIT"); ok && value > 0 {
		cfg.DistinctLimit = value
	}
	if value, ok := envInt("BEHAVIOR_CONCURRENT_LIMIT"); ok && value > 0 {
		cfg.ConcurrentLimit = value
	}
	if value, ok := envInt("BEHAVIOR_TOGGLE_LIMIT"); ok && value > 0 {
		cfg.ToggleLimit = value
	}
	if value, ok := envDuration("BEHAVIOR_TOGGLE_WINDOW"); ok && value > 0 {
		cfg.ToggleWindow = value
	}
	if value, ok := envFloat("BEHAVIOR_TOGGLE_BONUS"); ok && value > 0 {
		cfg.ToggleBonus = value
	}
	if value, ok := envInt("BEHAVIOR_UI_LIMIT"); ok && value > 0 {
		cfg.UILimit = value
	}
	if value, ok := envFloat("BEHAVIOR_UI_BONUS"); ok && value > 0 {
		cfg.UIBonus = value
	}
	return cfg
}

func envFloat(name string) (float64, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(raw, 64)
	return value, err == nil
}

func envInt(name string) (int, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	value, err := strconv.Atoi(raw)
	return value, err == nil
}

func envDuration(name string) (time.Duration, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	value, err := time.ParseDuration(raw)
	return value, err == nil
}

// Begin marks one in-flight request for the user and returns the release
// callback. Call it before Observe so the current request is included.
func (t *Tracker) Begin(userID string) func() {
	t.mu.Lock()
	s := t.stateLocked(userID)
	s.inflight++
	s.lastSeen = t.now()
	t.mu.Unlock()
	released := false
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if released {
			return
		}
		released = true
		if cur := t.states[userID]; cur != nil && cur.inflight > 0 {
			cur.inflight--
			cur.lastSeen = t.now()
		}
	}
}

// Observe records one action and returns whether it is a new violation.
func (t *Tracker) Observe(userID, key string, weight float64, noise bool) Decision {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	s := t.stateLocked(userID)
	s.lastSeen = now

	retention := t.cfg.LongWindow
	if t.cfg.ToggleWindow > retention {
		retention = t.cfg.ToggleWindow
	}
	keep := s.events[:0]
	for _, e := range s.events {
		if now.Sub(e.at) <= retention {
			keep = append(keep, e)
		}
	}
	s.events = append(keep, event{at: now, key: key, weight: weight, noise: noise})

	stats := t.scoreLocked(s, now, key)
	trip := stats.Score >= t.cfg.WarnScore &&
		(s.lastTrip.IsZero() || now.Sub(s.lastTrip) >= t.cfg.TripCooldown)
	if trip {
		s.lastTrip = now
		// A violation consumes the burst. Without this, a stale 90-second
		// toggle count would re-trip on every unrelated action after cooldown.
		s.events = nil
	}
	t.cleanupLocked(now)
	return Decision{Trip: trip, Stats: stats}
}

func (t *Tracker) stateLocked(userID string) *state {
	s := t.states[userID]
	if s == nil {
		s = &state{}
		t.states[userID] = s
	}
	return s
}

func (t *Tracker) scoreLocked(s *state, now time.Time, action string) Stats {
	stats := Stats{Concurrent: s.inflight, Action: action}
	distinct := map[string]bool{}
	var weightedShort float64

	for _, e := range s.events {
		age := now.Sub(e.at)
		if age <= t.cfg.ShortWindow {
			stats.Short++
			weightedShort += e.weight
			if strings.HasPrefix(e.key, UIPrefix) {
				stats.UIClicks++
			}
		}
		if age <= t.cfg.MediumWindow {
			stats.Medium++
		}
		if age <= t.cfg.LongWindow {
			stats.Long++
		}
		if !e.noise && age <= t.cfg.DistinctWindow {
			distinct[e.key] = true
		}
	}
	stats.Distinct = len(distinct)
	stats.Duplicates = countDuplicates(s.events, now, t.cfg.LongWindow, t.cfg.DuplicateWindow)
	stats.Alternating = alternating(s.events, now, t.cfg.DistinctWindow)
	stats.Churn = churn(s.events, now, t.cfg.MediumWindow)
	stats.Toggles = countToggles(s.events, now, t.cfg.ToggleWindow)

	score := weightedShort
	if stats.Medium >= t.cfg.MediumLimit {
		score += 3
	}
	if stats.Long >= t.cfg.LongLimit {
		score += 3
	}
	if stats.Distinct >= t.cfg.DistinctLimit {
		score += 2
	}
	if stats.Duplicates >= t.cfg.DuplicateLimit {
		score += 2
	}
	if stats.Alternating {
		score += 3
	}
	if stats.Churn {
		score += 3
	}
	if stats.Concurrent > t.cfg.ConcurrentLimit {
		score += 3
	}
	if stats.Toggles >= t.cfg.ToggleLimit {
		score += t.cfg.ToggleBonus
	}
	if stats.UIClicks >= t.cfg.UILimit {
		score += t.cfg.UIBonus
	}
	stats.Score = score
	return stats
}

// cleanupLocked keeps the in-memory map bounded without touching active users.
func (t *Tracker) cleanupLocked(now time.Time) {
	if len(t.states) <= 4096 {
		return
	}
	for id, s := range t.states {
		if s.inflight == 0 && now.Sub(s.lastSeen) > 10*time.Minute {
			delete(t.states, id)
		}
	}
}

func countDuplicates(events []event, now time.Time, long, duplicate time.Duration) int {
	count := 0
	for i := 1; i < len(events); i++ {
		prev, cur := events[i-1], events[i]
		if prev.noise || cur.noise {
			continue
		}
		if now.Sub(cur.at) > long {
			continue
		}
		if prev.key == cur.key && cur.at.Sub(prev.at) <= duplicate {
			count++
		}
	}
	return count
}

func alternating(events []event, now time.Time, window time.Duration) bool {
	recent := make([]event, 0, len(events))
	for _, e := range events {
		if e.noise || now.Sub(e.at) > window {
			continue
		}
		recent = append(recent, e)
	}
	if len(recent) < 4 {
		return false
	}
	if len(recent) > 6 {
		recent = recent[len(recent)-6:]
	}
	keys := map[string]bool{}
	for _, e := range recent {
		keys[e.key] = true
	}
	if len(keys) != 2 || recent[0].key == recent[1].key {
		return false
	}
	for i := 2; i < len(recent); i++ {
		if recent[i].key != recent[i-2].key {
			return false
		}
	}
	return true
}

func churn(events []event, now time.Time, window time.Duration) bool {
	writes := map[string]bool{}
	deletes := map[string]bool{}
	for _, e := range events {
		if e.noise || now.Sub(e.at) > window {
			continue
		}
		method, path := splitKey(e.key)
		switch method {
		case "DELETE":
			deletes[path] = true
		case "POST", "PUT", "PATCH":
			writes[path] = true
		}
	}
	for path := range deletes {
		if writes[path] {
			return true
		}
	}
	return false
}

// countToggles reports the largest number of power commands (start/stop/
// restart/login/logout) aimed at the same bot inside the toggle window. This
// catches slow on/off spam that never builds a short burst.
func countToggles(events []event, now time.Time, window time.Duration) int {
	counts := map[string]int{}
	max := 0
	for _, e := range events {
		if e.noise || now.Sub(e.at) > window {
			continue
		}
		resource, ok := powerResource(e.key)
		if !ok {
			continue
		}
		counts[resource]++
		if counts[resource] > max {
			max = counts[resource]
		}
	}
	return max
}

func powerResource(key string) (string, bool) {
	method, path := splitKey(key)
	if method != "POST" && method != "PUT" && method != "PATCH" {
		return "", false
	}
	for _, suffix := range []string{"/start", "/stop", "/restart", "/login", "/logout"} {
		if strings.HasSuffix(path, suffix) {
			return strings.TrimSuffix(path, suffix), true
		}
	}
	return "", false
}

func splitKey(key string) (string, string) {
	if index := strings.IndexByte(key, ' '); index > 0 {
		return key[:index], key[index+1:]
	}
	return key, ""
}

var (
	segmentDigits = regexp.MustCompile(`^[0-9]+$`)
	segmentHex    = regexp.MustCompile(`^[0-9a-fA-F]{8,}$`)
	segmentUUID   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F-]{8,}$`)
)

// UIPrefix marks a browser interaction that does not change server data, such
// as sidebar navigation. UI clicks share the same tracker and escalation.
const UIPrefix = "ui:"

func UIKey(label string) string {
	return UIPrefix + label
}

// Classify turns an authenticated request into one action. The normalized key
// makes "start bot A" and "start bot B" count as the same action.
func Classify(method, path string) ActionInfo {
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case "GET", "HEAD", "OPTIONS":
		return ActionInfo{Track: false}
	}
	if !strings.HasPrefix(path, "/api/") {
		return ActionInfo{Track: false}
	}
	normalized := normalizePath(path)
	if isInfrastructurePath(normalized) {
		return ActionInfo{Track: false}
	}
	info := ActionInfo{
		Key:    method + " " + normalized,
		Weight: actionWeight(method, normalized),
		Track:  true,
	}
	info.Noise = isNoisePath(normalized)
	if info.Noise {
		info.Weight = 0.25
	}
	return info
}

func isInfrastructurePath(path string) bool {
	return strings.HasPrefix(path, "/api/webhooks/") ||
		path == "/api/auth/realtime-ticket" ||
		path == "/api/security/click-abuse" ||
		path == "/api/security/behavior"
}

func isNoisePath(path string) bool {
	return strings.HasSuffix(path, "/read") ||
		strings.HasSuffix(path, "/unread") ||
		strings.HasSuffix(path, "/typing") ||
		path == "/api/facebook/pages" ||
		strings.HasSuffix(path, "/messenger/pages")
}

func actionWeight(method, path string) float64 {
	switch {
	case strings.HasSuffix(path, "/start"),
		strings.HasSuffix(path, "/stop"),
		strings.HasSuffix(path, "/restart"),
		strings.HasSuffix(path, "/login"),
		strings.HasSuffix(path, "/logout"):
		return 2
	case method == "DELETE":
		return 2
	case strings.HasSuffix(path, "/scenarios"),
		strings.HasSuffix(path, "/bookings"),
		strings.HasPrefix(path, "/api/bots"), // create/patch/clone/training
		strings.HasPrefix(path, "/api/sub-accounts"):
		return 1.5
	case method == "PATCH" || method == "PUT":
		return 1.25
	default:
		return 1
	}
}

func normalizePath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if i <= 2 || part == "" {
			continue
		}
		if isIDSegment(part) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func isIDSegment(part string) bool {
	if segmentDigits.MatchString(part) || segmentHex.MatchString(part) || segmentUUID.MatchString(part) {
		return true
	}
	// Platform ids look like b_xxx, c_xxx, msg_xxx, cfg_xxx, prd_xxx.
	if strings.Contains(part, "_") && len(part) >= 6 {
		return true
	}
	if len(part) >= 16 {
		if _, err := strconv.ParseUint(part, 16, 64); err == nil {
			return true
		}
	}
	return false
}
