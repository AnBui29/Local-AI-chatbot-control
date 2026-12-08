package store

import (
	"path/filepath"
	"testing"
	"time"

	"botcontrolplane/internal/jsonx"
)

func newAnnouncementTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "announcements.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestAnnouncementLifecycle(t *testing.T) {
	db := newAnnouncementTestDB(t)

	created, err := db.CreateAnnouncement("u_admin", AnnouncementParams{
		Title:   "Bảo trì",
		Body:    "Hệ thống bảo trì từ 22:00.",
		Enabled: false,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Active {
		t.Fatal("disabled announcement must not be active")
	}
	active, err := db.ListAnnouncements(true)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("expected no active announcements, got %d", len(active))
	}

	enabled, err := db.UpdateAnnouncement(created.ID, AnnouncementParams{
		Title:     created.Title,
		Body:      created.Body,
		Enabled:   true,
		ExpiresAt: created.ExpiresAt,
	}, true)
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !enabled.Active {
		t.Fatal("enabled announcement should be active")
	}
	remaining := time.Until(mustTime(t, enabled.ExpiresAt))
	if remaining <= 23*time.Hour || remaining > 24*time.Hour+time.Minute {
		t.Fatalf("expected a 24 hour window, got %s", remaining)
	}

	active, err = db.ListAnnouncements(true)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	if len(active) != 1 || active[0].ID != created.ID {
		t.Fatalf("expected the announcement in the active list, got %#v", active)
	}

	if _, err := db.Exec("UPDATE announcements SET expires_at = ? WHERE id = ?",
		"2000-01-01T00:00:00+00:00", created.ID); err != nil {
		t.Fatalf("expire row: %v", err)
	}
	active, err = db.ListAnnouncements(true)
	if err != nil {
		t.Fatalf("list active after expiry: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("expired announcement must not be active, got %d", len(active))
	}
	all, err := db.ListAnnouncements(false)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 1 || !all[0].Expired {
		t.Fatalf("expired row should remain visible to admins, got %#v", all)
	}

	deleted, err := db.DeleteAnnouncement(created.ID)
	if err != nil || !deleted {
		t.Fatalf("delete: deleted=%v err=%v", deleted, err)
	}
	if item, err := db.GetAnnouncement(created.ID); err != nil || item != nil {
		t.Fatalf("expected announcement to be gone, got %#v err=%v", item, err)
	}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, ok := jsonx.ParseTime(value)
	if !ok {
		t.Fatalf("invalid timestamp %q", value)
	}
	return parsed
}

func TestAnnouncementRepeatDailyStaysActive(t *testing.T) {
	db := newAnnouncementTestDB(t)
	created, err := db.CreateAnnouncement("u_admin", AnnouncementParams{
		Title:       "Lịch nghỉ",
		Body:        "Nghỉ lễ 2/9.",
		Enabled:     true,
		RepeatDaily: true,
	})
	if err != nil {
		t.Fatalf("create repeating: %v", err)
	}
	if !created.Active || !created.RepeatDaily {
		t.Fatalf("repeat announcement must be active: %#v", created)
	}
	if created.ExpiresInSeconds != 0 {
		t.Fatalf("repeat announcement countdown = %d, want 0", created.ExpiresInSeconds)
	}
	if _, err := db.Exec("UPDATE announcements SET expires_at = ? WHERE id = ?",
		"2000-01-01T00:00:00+00:00", created.ID); err != nil {
		t.Fatalf("expire row: %v", err)
	}
	active, err := db.ListAnnouncements(true)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	if len(active) != 1 || active[0].ID != created.ID {
		t.Fatalf("expired repeating announcement must stay active, got %#v", active)
	}
	if active[0].Expired || !active[0].Active {
		t.Fatalf("repeat flags = expired:%v active:%v", active[0].Expired, active[0].Active)
	}

	// Turning repeat off gives the notice one final live window.
	updated, err := db.UpdateAnnouncement(created.ID, AnnouncementParams{
		Title:     created.Title,
		Body:      created.Body,
		Enabled:   true,
		ExpiresAt: created.ExpiresAt,
	}, false)
	if err != nil {
		t.Fatalf("disable repeat: %v", err)
	}
	if updated.RepeatDaily || !updated.Active {
		t.Fatalf("after disabling repeat: %#v", updated)
	}
	remaining := time.Until(mustTime(t, updated.ExpiresAt))
	if remaining <= 23*time.Hour {
		t.Fatalf("expected a fresh 24h window, got %s", remaining)
	}
}

func TestOpenAddsRepeatDailyToOldAnnouncementsTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := db.Exec("DROP TABLE announcements"); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE announcements (
		id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT NOT NULL,
		image_ref TEXT NOT NULL DEFAULT '', image_preview_ref TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 0, expires_at TEXT NOT NULL DEFAULT '',
		created_by TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create old table: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	rows, err := reopened.Query("PRAGMA table_info(announcements)")
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	found := false
	for _, row := range rows {
		if asString(row["name"]) == "repeat_daily" {
			found = true
		}
	}
	if !found {
		t.Fatalf("repeat_daily column missing after reopen: %#v", rows)
	}
	if _, err := reopened.CreateAnnouncement("u_admin", AnnouncementParams{
		Title: "Old DB", Body: "Body", Enabled: true, RepeatDaily: true,
	}); err != nil {
		t.Fatalf("insert after migration: %v", err)
	}
}
