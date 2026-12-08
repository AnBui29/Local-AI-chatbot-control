package store

import "time"

// MailSettings is the admin-managed SMTP configuration (single row, id = 1).
// The app password itself never lives here; it is DPAPI-encrypted in the
// secrets store.
type MailSettings struct {
	SMTPHost   string
	SMTPPort   int
	SMTPUser   string
	FromName   string
	MailFrom   string
	DailyLimit int
}

func (db *DB) GetMailSettings() (MailSettings, bool, error) {
	row, err := db.QueryOne("SELECT * FROM mail_settings WHERE id = 1")
	if err != nil || row == nil {
		return MailSettings{}, false, err
	}
	return MailSettings{
		SMTPHost:   asString(row["smtp_host"]),
		SMTPPort:   asInt(row["smtp_port"]),
		SMTPUser:   asString(row["smtp_user"]),
		FromName:   asString(row["from_name"]),
		MailFrom:   asString(row["mail_from"]),
		DailyLimit: asInt(row["daily_limit"]),
	}, true, nil
}

func (db *DB) SaveMailSettings(settings MailSettings) error {
	_, err := db.Exec("INSERT INTO mail_settings (id, smtp_host, smtp_port, smtp_user, from_name, mail_from, daily_limit, updated_at) "+
		"VALUES (1, ?, ?, ?, ?, ?, ?, ?) "+
		"ON CONFLICT(id) DO UPDATE SET smtp_host = excluded.smtp_host, smtp_port = excluded.smtp_port, "+
		"smtp_user = excluded.smtp_user, from_name = excluded.from_name, mail_from = excluded.mail_from, "+
		"daily_limit = excluded.daily_limit, updated_at = excluded.updated_at",
		settings.SMTPHost, settings.SMTPPort, settings.SMTPUser, settings.FromName, settings.MailFrom,
		settings.DailyLimit, Now())
	return err
}

// ReserveMailSlot atomically claims one send against the daily quota. It
// returns false when the day already reached the limit; the check-and-bump
// lives in one statement so parallel sends cannot overshoot.
func (db *DB) ReserveMailSlot(day string, limit int) (bool, error) {
	if limit < 1 {
		limit = 1
	}
	result, err := db.Exec("INSERT INTO mail_usage (day, sent) VALUES (?, 1) "+
		"ON CONFLICT(day) DO UPDATE SET sent = sent + 1 WHERE sent < ?", day, limit)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

func (db *DB) MailSentToday(day string) (int, error) {
	return db.Count("SELECT sent AS c FROM mail_usage WHERE day = ?", day)
}

// PurgeMailUsage drops counters older than the newest kept day.
func (db *DB) PurgeMailUsage(beforeDay string) error {
	_, err := db.Exec("DELETE FROM mail_usage WHERE day < ?", beforeDay)
	return err
}

// MailDay is the UTC quota bucket key.
func MailDay(now time.Time) string { return now.UTC().Format("2006-01-02") }
