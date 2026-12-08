// Package scheduler runs the Control Plane's periodic feature timers.
//
// Today that is only the “schedule_power“ plugin (docs/HUONG_DAN_PLUGIN.md):
// bots inside their power window are started, bots outside it are stopped. The
// scheduler never touches the reply path, and one broken plugin config only
// affects that bot.
package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/hooks"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

// CheckInterval is how often the scheduler re-evaluates the windows. Python
// uses 30 seconds (feature_scheduler.py:_CHECK_INTERVAL_SECONDS).
const CheckInterval = 30 * time.Second

// activeStatuses are the activity statuses that count as "powered on".
var activeStatuses = map[string]bool{"running": true, "starting": true}

// Manager is the subset of botmanager the scheduler needs.
type Manager interface {
	StartBot(botID string) (map[string]any, *apierr.Error)
	StopBot(botID string, force bool) (map[string]any, *apierr.Error)
}

// Scheduler owns the timer loop.
type Scheduler struct {
	DB       *store.DB
	Hub      *realtime.Hub
	Manager  Manager
	Registry *features.Registry
	Hooks    *hooks.Runner
	Logger   *slog.Logger

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}

	mu        sync.Mutex
	started   bool
	lastState map[string]bool
}

// New builds a scheduler. Manager may be nil, in which case RunOnce does
// nothing (handy for tests and for the pre-setup phase).
func New(db *store.DB, hub *realtime.Hub, manager Manager, registry *features.Registry, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		DB:        db,
		Hub:       hub,
		Manager:   manager,
		Registry:  registry,
		Hooks:     hooks.NewRunner(),
		Logger:    logger,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		lastState: map[string]bool{},
	}
}

// Start launches the timer goroutine once.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	manager := s.Manager
	s.mu.Unlock()
	if manager == nil {
		close(s.done)
		return
	}
	go s.loop()
}

// Stop wakes the loop and waits for it to finish.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.done
}

func (s *Scheduler) loop() {
	defer close(s.done)
	// Run immediately: after a restart the bot may already be outside its
	// window and should be stopped without waiting for the first tick.
	s.runSafely()
	ticker := time.NewTicker(CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.runSafely()
		}
	}
}

func (s *Scheduler) runSafely() {
	defer func() {
		if recovered := recover(); recovered != nil && s.Logger != nil {
			s.Logger.Error("feature.schedule.error", "error_code", "INTERNAL_ERROR")
		}
	}()
	s.RunOnce()
}

// RunOnce evaluates every bot's power window. Exported so tests and manual
// repair runs can drive it synchronously.
func (s *Scheduler) RunOnce() {
	if s.Manager == nil || s.DB == nil || s.Registry == nil {
		return
	}
	bots, err := s.DB.ListBots(store.BotFilter{})
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error("feature.schedule.error", "error_code", "INTERNAL_ERROR", "detail", err.Error())
		}
		return
	}
	for _, bot := range bots {
		resolved := s.Registry.ResolveForBot(jsonx.AsString(bot["plugins_json"]))
		desired, applies := false, false
		_, _ = s.Hooks.RunCode(context.Background(), s.Registry.Load(),
			"timer.tick", "schedule_power",
			func(context.Context, features.PlanBinding) (any, error) {
				desired, applies = features.PowerSchedule(resolved, time.Now())
				return desired, nil
			})
		if !applies {
			continue
		}
		s.apply(bot, desired)
	}
}

func (s *Scheduler) apply(bot store.Row, desired bool) {
	botID := jsonx.AsString(bot["id"])
	// "disabled" is the terminal off state used by bot expiry and repeated
	// login failures. Only an explicit operator start may revive it, so the
	// power window must not keep restarting a bot the system just turned off.
	if jsonx.AsString(bot["activity_status"]) == "disabled" {
		return
	}
	current := activeStatuses[jsonx.AsString(bot["activity_status"])]

	// Only act on a change, so the loop does not spam start/stop every tick.
	s.mu.Lock()
	previous, seen := s.lastState[botID]
	if desired == current && seen && previous == desired {
		s.mu.Unlock()
		return
	}
	s.lastState[botID] = desired
	s.mu.Unlock()

	switch {
	case desired && !current:
		if _, apiErr := s.Manager.StartBot(botID); apiErr != nil {
			s.skip(botID, true, apiErr.Spec.Code)
			return
		}
		s.notify(botID, "on", "Tới giờ bật theo lịch, bot đã được bật.")
	case !desired && current:
		if _, apiErr := s.Manager.StopBot(botID, true); apiErr != nil {
			s.skip(botID, false, apiErr.Spec.Code)
			return
		}
		s.notify(botID, "off", "Tới giờ tắt theo lịch, bot đã được tắt.")
	}
}

// skip logs start/stop races such as BOT_ALREADY_RUNNING. Python logs these at
// info level because they are expected when a bot is mid-transition.
func (s *Scheduler) skip(botID string, desired bool, detail string) {
	if s.Logger == nil {
		return
	}
	s.Logger.Info("feature.schedule.skip", "bot_id", botID, "desired", onOff(desired), "detail", detail)
}

func (s *Scheduler) notify(botID, state, description string) {
	_ = s.DB.AddEvent(jsonx.NewID("e"), botID, "feature.schedule_power", "info", description)
	if s.Hub != nil {
		s.Hub.Publish("feature.schedule_power", &botID, "info", map[string]any{
			"state":    state,
			"timezone": "GMT+7",
		})
	}
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}
