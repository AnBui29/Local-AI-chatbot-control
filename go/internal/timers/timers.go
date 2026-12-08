// Package timers runs the Control Plane's remaining periodic feature timers.
//
// Python used to run three background threads for this (followup_worker.py,
// insight_worker.py and escalation.py). Go keeps the same behaviour with one
// independent goroutine per job:
//
//   - follow-up: re-engage customers who went silent (every 30 s);
//   - insight: refresh stale lead analysis (every 15 s);
//   - escalation: scan recent messages for a human hand-off (every 15 s);
//   - booking: send one scheduled reminder every 10 s, with a 5-per-batch cap.
//
// The timers never block the reply path. Every job runs on its own ticker so a
// slow AI call in one job cannot delay another, and a failure in one bot or one
// conversation is logged and isolated.
package timers

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/hooks"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

const (
	// FollowupInterval is followup_worker._CHECK_INTERVAL_SECONDS.
	FollowupInterval = 30 * time.Second
	// InsightInterval is insight_worker._CHECK_INTERVAL_SECONDS. Escalation runs
	// on the same cadence in Python; it gets its own ticker here.
	InsightInterval = 15 * time.Second
	// EscalationInterval matches insight_worker._CHECK_INTERVAL_SECONDS.
	EscalationInterval = 15 * time.Second
	// BookingInterval is the gap between two scheduled booking messages. The
	// worker deliberately sends at most one message per tick so a batch of
	// customers is spaced by at least ten seconds.
	BookingInterval = 10 * time.Second
	// DefaultAITimeout is the loopback AI deadline from AI_SERVICE_CONTRACT.md.
	DefaultAITimeout = 120 * time.Second
	// minAITimeout and maxAITimeout bound an overridden Timeout. The contract
	// asks for 60–120 s.
	minAITimeout = 60 * time.Second
	maxAITimeout = 120 * time.Second
)

// AI is the subset of internal/ai.Client the timers need. Keeping it an
// interface lets tests prove persistence and queueing without a provider.
type AI interface {
	Followup(ctx context.Context, botID, conversationID string, idleMinutes int) (map[string]any, error)
	Insight(ctx context.Context, conversationID string, force bool) (map[string]any, error)
}

// Timers owns the three timer goroutines.
type Timers struct {
	DB       *store.DB
	Hub      *realtime.Hub
	Queue    *queue.Queue
	AI       AI
	Features *features.Registry
	Hooks    *hooks.Runner
	Logger   *slog.Logger

	// Timeout is the per-call AI deadline. Zero means DefaultAITimeout.
	Timeout time.Duration

	stopOnce sync.Once
	stop     chan struct{}
	wg       sync.WaitGroup

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	started   bool
	stopped   bool
	aiEventAt time.Time
}

// New builds the timer set. AI may be nil, in which case every job logs and
// reports one "AI service unavailable" event instead of calling out.
func New(db *store.DB, hub *realtime.Hub, jobs *queue.Queue, client AI,
	registry *features.Registry, logger *slog.Logger) *Timers {
	ctx, cancel := context.WithCancel(context.Background())
	return &Timers{
		DB:       db,
		Hub:      hub,
		Queue:    jobs,
		AI:       client,
		Features: registry,
		Hooks:    hooks.NewRunner(),
		Logger:   logger,
		stop:     make(chan struct{}),
		ctx:      ctx,
		cancel:   cancel,
	}
}

// Start launches one goroutine per job. It is safe to call more than once.
func (t *Timers) Start() {
	t.mu.Lock()
	if t.started || t.stopped {
		t.mu.Unlock()
		return
	}
	t.started = true
	// Register before unlocking so a concurrent Stop either sees the flag and
	// skips the Add, or waits for these goroutines.
	t.wg.Add(4)
	t.mu.Unlock()

	go t.jobLoop("followup", FollowupInterval, "feature.followup.error", t.RunFollowupOnce)
	go t.jobLoop("insight", InsightInterval, "feature.insight.error", t.RunInsightOnce)
	go t.jobLoop("escalation", EscalationInterval, "feature.escalation.error", t.RunEscalationOnce)
	go t.jobLoop("booking", BookingInterval, "feature.booking.error", t.RunBookingOnce)
}

// Stop wakes every loop, cancels in-flight AI calls and waits for the current
// tick to finish. Python joins its threads with a 3 s timeout; cancelling the
// root context gives Go the same prompt shutdown without leaking goroutines.
func (t *Timers) Stop() {
	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
	}
	t.stopOnce.Do(func() { close(t.stop) })
	t.wg.Wait()
}

// baseContext is the parent of every AI call. Stop cancels it.
func (t *Timers) baseContext() context.Context {
	if t.ctx != nil {
		return t.ctx
	}
	return context.Background()
}

func (t *Timers) runCode(hook, code string, exec hooks.Executor) {
	var manifests []features.Manifest
	if t.Features != nil {
		manifests = t.Features.Load()
	}
	_, _ = t.Hooks.RunCode(t.baseContext(), manifests, hook, code, exec)
}

// aiReady reports whether an AI client is configured. It also catches a typed
// nil concrete pointer, which would otherwise panic inside a job goroutine.
func (t *Timers) aiReady() bool {
	if t.AI == nil {
		return false
	}
	value := reflect.ValueOf(t.AI)
	switch value.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return !value.IsNil()
	}
	return true
}

// jobLoop runs one job immediately (Python runs a full pass before its first
// wait) and then once per interval until Stop.
func (t *Timers) jobLoop(name string, interval time.Duration, errorEvent string, run func()) {
	defer t.wg.Done()
	if interval <= 0 {
		interval = InsightInterval
	}
	t.runSafely(name, errorEvent, run)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-ticker.C:
			t.runSafely(name, errorEvent, run)
		}
	}
}

// runSafely isolates panics so one bad plugin payload can never kill a timer.
func (t *Timers) runSafely(name, errorEvent string, run func()) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.log().Error(errorEvent, "job", name, "error_code", "INTERNAL_ERROR",
				"detail", truncate(asString(recovered), 300))
			t.addEvent("", errorEvent, "error", "Bộ hẹn giờ "+name+" gặp lỗi nội bộ.")
		}
	}()
	run()
}

// aiTimeout returns the clamped per-call deadline.
func (t *Timers) aiTimeout() time.Duration {
	timeout := t.Timeout
	if timeout <= 0 {
		return DefaultAITimeout
	}
	if timeout < minAITimeout {
		return minAITimeout
	}
	if timeout > maxAITimeout {
		return maxAITimeout
	}
	return timeout
}

// reportAIMissing records that the AI client is not configured. The event is
// throttled so a disabled service does not fill the events table every tick.
func (t *Timers) reportAIMissing(job, botID string) {
	t.log().Warn("feature.ai_unavailable", "job", job, "bot_id", botID,
		"detail", "AI client chưa được cấu hình")
	t.recordAIEvent(botID, "Bỏ qua bộ hẹn giờ "+job+" vì dịch vụ AI chưa được cấu hình.")
}

// reportAIFailure logs and events one failed AI call.
func (t *Timers) reportAIFailure(botID, job, detail string) {
	t.log().Warn("feature.ai_unavailable", "job", job, "bot_id", botID,
		"error_code", "AI_UNAVAILABLE", "detail", truncate(detail, 300))
	t.recordAIEvent(botID, "Bộ hẹn giờ "+job+" bỏ qua vì dịch vụ AI không phản hồi: "+
		truncate(detail, 180))
}

// recordAIEvent writes at most one AI-unavailable event per minute: a downed
// service would otherwise add one row per 15 s tick.
func (t *Timers) recordAIEvent(botID, description string) {
	t.mu.Lock()
	now := time.Now()
	if now.Sub(t.aiEventAt) < time.Minute {
		t.mu.Unlock()
		return
	}
	t.aiEventAt = now
	t.mu.Unlock()
	t.addEvent(botID, "feature.ai_unavailable", "warning", description)
}

// addEvent writes one row to the Control Plane event log.
func (t *Timers) addEvent(botID, eventType, severity, description string) {
	if t.DB == nil {
		return
	}
	if err := t.DB.AddEvent(jsonx.NewID("e"), botID, eventType, severity, description); err != nil {
		t.log().Warn("timers.event_failed", "type", eventType, "error", err.Error())
	}
}

// publish fans one event out over SSE; a nil hub is fine (tests, pre-setup).
func (t *Timers) publish(event, botID, severity string, data map[string]any) {
	if t.Hub == nil {
		return
	}
	var owner *string
	if botID != "" {
		owner = &botID
	}
	t.Hub.Publish(event, owner, severity, data)
}

func (t *Timers) log() *slog.Logger {
	if t.Logger != nil {
		return t.Logger
	}
	return slog.Default()
}

// --- small value helpers shared by the jobs --------------------------------

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		number := 0
		for _, char := range typed {
			if char < '0' || char > '9' {
				return 0
			}
			number = number*10 + int(char-'0')
		}
		return number
	}
	return 0
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed != 0
	case int:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch typed {
		case "1", "true", "TRUE", "True", "yes", "on":
			return true
		}
	}
	return false
}

// intValue converts a plugin config value to int. Python's int() accepts ints,
// floats, bools and numeric strings, so mirror that.
func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := trimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		number := 0
		sign := 1
		for index, char := range trimmed {
			if index == 0 && char == '-' {
				sign = -1
				continue
			}
			if char < '0' || char > '9' {
				return 0, false
			}
			number = number*10 + int(char-'0')
		}
		return sign * number, true
	}
	return 0, false
}

// intOption mirrors the Python `int(options.get(key, fallback) or fallback)`
// idiom: a missing, invalid or zero value falls back to the default.
func intOption(config map[string]any, key string, fallback int) int {
	if config == nil {
		return fallback
	}
	number, ok := intValue(config[key])
	if !ok || number == 0 {
		return fallback
	}
	return number
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func trimSpace(value string) string {
	start := 0
	for start < len(value) && isSpaceByte(value[start]) {
		start++
	}
	end := len(value)
	for end > start && isSpaceByte(value[end-1]) {
		end--
	}
	return value[start:end]
}

func isSpaceByte(char byte) bool {
	return char == ' ' || char == '\t' || char == '\n' || char == '\r' || char == '\v' || char == '\f'
}

func truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// nullIfEmpty maps the empty Go string to a JSON null, matching Python's None.
func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// aiResult unwraps the AI service's response envelope. The contract documents
// {"ok":true,"result":{...}}, while some helpers return the result object
// directly; accepting both keeps the timers working either way.
func aiResult(result map[string]any) (map[string]any, bool) {
	if result == nil {
		return nil, false
	}
	if okValue, exists := result["ok"].(bool); exists && !okValue {
		return nil, false
	}
	if inner, ok := result["result"].(map[string]any); ok && inner != nil {
		return inner, true
	}
	return result, true
}
