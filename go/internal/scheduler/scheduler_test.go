package scheduler

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

// testZone is the schedule plugin's GMT+7 wall clock.
var testZone = time.FixedZone("GMT+7", 7*60*60)

// fakeManager records the start/stop calls the scheduler makes. It also writes
// the new activity status back to the store, like the real manager does, so the
// scheduler's change detection is exercised the way it runs in production.
type fakeManager struct {
	db      *store.DB
	started []string
	stopped []string
	failOn  string
}

func (f *fakeManager) StartBot(botID string) (map[string]any, *apierr.Error) {
	if f.failOn == "start" {
		return nil, apierr.Raise("BOT_ALREADY_RUNNING", nil)
	}
	f.started = append(f.started, botID)
	_ = f.db.SetActivityStatus(botID, "running")
	return map[string]any{"activity_status": "starting"}, nil
}

func (f *fakeManager) StopBot(botID string, force bool) (map[string]any, *apierr.Error) {
	if f.failOn == "stop" {
		return nil, apierr.Raise("BOT_BUSY", nil)
	}
	f.stopped = append(f.stopped, botID)
	_ = f.db.SetActivityStatus(botID, "stopped")
	return map[string]any{"activity_status": "stopped"}, nil
}

// testRegistry points at the real manifests so plugin defaults resolve exactly
// as they do at runtime.
func testRegistry(t *testing.T) *features.Registry {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve root: %v", err)
	}
	return features.New(root)
}

// newTestDB opens a throw-away store and inserts one bot.
func newTestDB(t *testing.T, plugins string, activity string) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "schedule.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	if _, err := db.Exec(
		"INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
			"login_status, instance_id, auth_dir, worker_port, provider_priority, plugins_json, "+
			"created_at, updated_at) VALUES (?, ?, 'zalo', 'zca-js', 1, ?, 'logged_out', "+
			"'zalo-01', 'auth', 5010, '[1,2,3,4]', ?, ?, ?)",
		"b_test_01", "Test Bot", activity, plugins, now, now,
	); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	return db
}

// alwaysOn covers the whole day apart from 23:59.
const alwaysOn = `{"schedule_power":{"enabled":true,"config":{"on_time":"00:00","off_time":"23:59"}}}`

// alwaysOff only covers 00:00-00:01.
const alwaysOff = `{"schedule_power":{"enabled":true,"config":{"on_time":"00:00","off_time":"00:01"}}}`

func skipAt(hour, minute int) bool {
	now := time.Now().In(testZone)
	return now.Hour() == hour && now.Minute() == minute
}

func TestRunOnceStartsBotInsideWindow(t *testing.T) {
	if skipAt(23, 59) {
		t.Skip("23:59 GMT+7 is outside the alwaysOn window")
	}
	db := newTestDB(t, alwaysOn, "stopped")
	manager := &fakeManager{db: db}
	sched := New(db, nil, manager, testRegistry(t), nil)

	sched.RunOnce()
	if len(manager.started) != 1 || manager.started[0] != "b_test_01" {
		t.Fatalf("expected one start, got %#v", manager.started)
	}
	// A second pass must not start the bot again.
	sched.RunOnce()
	if len(manager.started) != 1 {
		t.Fatalf("scheduler repeated the start: %#v", manager.started)
	}
}

func TestRunOnceStopsBotOutsideWindow(t *testing.T) {
	if skipAt(0, 0) {
		t.Skip("00:00 GMT+7 is inside the alwaysOff window")
	}
	db := newTestDB(t, alwaysOff, "running")
	manager := &fakeManager{db: db}
	sched := New(db, nil, manager, testRegistry(t), nil)

	sched.RunOnce()
	if len(manager.stopped) != 1 || manager.stopped[0] != "b_test_01" {
		t.Fatalf("expected one stop, got %#v", manager.stopped)
	}
	sched.RunOnce()
	if len(manager.stopped) != 1 {
		t.Fatalf("scheduler repeated the stop: %#v", manager.stopped)
	}
}

func TestRunOnceDoesNotReviveDisabledBot(t *testing.T) {
	if skipAt(23, 59) {
		t.Skip("23:59 GMT+7 is outside the alwaysOn window")
	}
	db := newTestDB(t, alwaysOn, "disabled")
	manager := &fakeManager{db: db}
	sched := New(db, nil, manager, testRegistry(t), nil)

	sched.RunOnce()
	if len(manager.started) != 0 {
		t.Fatalf("scheduler revived a disabled bot: %#v", manager.started)
	}
}

func TestRunOnceIgnoresDisabledPlugin(t *testing.T) {
	db := newTestDB(t, `{"schedule_power":{"enabled":false,"config":{"on_time":"00:00","off_time":"23:59"}}}`, "stopped")
	manager := &fakeManager{db: db}
	sched := New(db, nil, manager, testRegistry(t), nil)

	sched.RunOnce()
	if len(manager.started) != 0 || len(manager.stopped) != 0 {
		t.Fatalf("disabled plugin touched the bot: started=%#v stopped=%#v", manager.started, manager.stopped)
	}
}

func TestRunOnceSurvivesManagerError(t *testing.T) {
	db := newTestDB(t, alwaysOn, "stopped")
	manager := &fakeManager{db: db, failOn: "start"}
	sched := New(db, nil, manager, testRegistry(t), nil)

	sched.RunOnce() // must not panic
	if len(manager.started) != 0 {
		t.Fatalf("failed start was recorded: %#v", manager.started)
	}
}

func TestRunOnceWithoutManagerIsNoop(t *testing.T) {
	db := newTestDB(t, alwaysOn, "stopped")
	sched := New(db, nil, nil, testRegistry(t), nil)
	sched.RunOnce() // must not panic
}
