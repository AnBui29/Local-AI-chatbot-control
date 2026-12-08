package store

import (
	"path/filepath"
	"testing"
	"time"
)

func newMailSettingsTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestMailSettingsRoundTrip(t *testing.T) {
	db := newMailSettingsTestDB(t)
	if _, found, err := db.GetMailSettings(); err != nil || found {
		t.Fatalf("empty settings = %v, %v", found, err)
	}
	want := MailSettings{
		SMTPHost: "smtp.gmail.com", SMTPPort: 587, SMTPUser: "app@gmail.com",
		FromName: "My App", MailFrom: "app@gmail.com", DailyLimit: 42,
	}
	if err := db.SaveMailSettings(want); err != nil {
		t.Fatalf("SaveMailSettings: %v", err)
	}
	got, found, err := db.GetMailSettings()
	if err != nil || !found || got != want {
		t.Fatalf("got = %+v, %v, %v; want %+v", got, found, err, want)
	}
	want.DailyLimit = 7
	if err := db.SaveMailSettings(want); err != nil {
		t.Fatalf("SaveMailSettings update: %v", err)
	}
	got, _, _ = db.GetMailSettings()
	if got.DailyLimit != 7 {
		t.Fatalf("update lost: %+v", got)
	}
}

func TestReserveMailSlotQuota(t *testing.T) {
	db := newMailSettingsTestDB(t)
	day := MailDay(time.Now())
	for i := 0; i < 2; i++ {
		ok, err := db.ReserveMailSlot(day, 2)
		if err != nil || !ok {
			t.Fatalf("slot %d = %v, %v; want true", i+1, ok, err)
		}
	}
	if ok, err := db.ReserveMailSlot(day, 2); err != nil || ok {
		t.Fatalf("over quota = %v, %v; want false", ok, err)
	}
	sent, err := db.MailSentToday(day)
	if err != nil || sent != 2 {
		t.Fatalf("sent = %d, %v; want 2", sent, err)
	}
	tomorrow := MailDay(time.Now().Add(24 * time.Hour))
	if ok, err := db.ReserveMailSlot(tomorrow, 2); err != nil || !ok {
		t.Fatalf("next day = %v, %v; want true", ok, err)
	}
	if err := db.PurgeMailUsage(tomorrow); err != nil {
		t.Fatalf("PurgeMailUsage: %v", err)
	}
	if sent, _ := db.MailSentToday(day); sent != 0 {
		t.Fatalf("purged day still counts %d", sent)
	}
}
