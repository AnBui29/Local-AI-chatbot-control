package store

import (
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// AnnouncementTTLHours is the fixed lifetime of an enabled announcement.
// Re-enabling an announcement starts a fresh window; editing a live one does
// not stretch it.
const AnnouncementTTLHours = 24

// Announcement is the admin notice board item. The text and image are both
// optional individually, but a row must carry at least one of them.
type Announcement struct {
	ID               string                 `json:"id"`
	Title            string                 `json:"title"`
	Body             string                 `json:"body"`
	ImageRef         string                 `json:"image_ref"`
	ImagePreviewRef  string                 `json:"image_preview_ref"`
	Kind             string                 `json:"kind"`
	Enabled          bool                   `json:"enabled"`
	RepeatDaily      bool                   `json:"repeat_daily"`
	ExpiresAt        string                 `json:"expires_at"`
	CreatedBy        string                 `json:"created_by"`
	CreatedAt        string                 `json:"created_at"`
	UpdatedAt        string                 `json:"updated_at"`
	Active           bool                   `json:"active"`
	Expired          bool                   `json:"expired"`
	ExpiresInSeconds int64                  `json:"expires_in_seconds"`
	TokenPool        *AnnouncementTokenPool `json:"token_pool,omitempty"`
}

// AnnouncementParams is the complete writable shape of one announcement.
type AnnouncementParams struct {
	Title           string
	Body            string
	ImageRef        string
	ImagePreviewRef string
	Kind            string
	Enabled         bool
	RepeatDaily     bool
	ExpiresAt       string
}

// Announcement kinds: a top banner ("banner") or a centered dialog ("modal").
const (
	AnnouncementKindBanner = "banner"
	AnnouncementKindModal  = "modal"
)

// NormalizeAnnouncementKind keeps stored values inside the two supported
// presentation kinds, defaulting to the banner used before kinds existed.
func NormalizeAnnouncementKind(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), AnnouncementKindModal) {
		return AnnouncementKindModal
	}
	return AnnouncementKindBanner
}

func announcementExpiry(now string) string {
	moment, ok := jsonx.ParseTime(now)
	if !ok {
		moment = time.Now().UTC()
	}
	return moment.Add(time.Duration(AnnouncementTTLHours) * time.Hour).Format(jsonx.TimeFormat)
}

func announcementFromRow(row Row) Announcement {
	now := time.Now().UTC()
	expiresAt := asString(row["expires_at"])
	expiresTime, hasExpiry := jsonx.ParseTime(expiresAt)
	expired := hasExpiry && !expiresTime.After(now)
	remaining := int64(0)
	if hasExpiry && !expired {
		remaining = int64(expiresTime.Sub(now) / time.Second)
	}
	enabled := asBool(row["enabled"])
	repeatDaily := asBool(row["repeat_daily"])
	// A repeating announcement stays live until an admin turns it off, even if
	// the stored expiry already passed.
	active := enabled && (repeatDaily || !hasExpiry || !expired)
	if repeatDaily {
		expired = false
		remaining = 0
	}
	return Announcement{
		ID:               asString(row["id"]),
		Title:            asString(row["title"]),
		Body:             asString(row["body"]),
		ImageRef:         asString(row["image_ref"]),
		ImagePreviewRef:  asString(row["image_preview_ref"]),
		Kind:             NormalizeAnnouncementKind(asString(row["kind"])),
		Enabled:          enabled,
		RepeatDaily:      repeatDaily,
		ExpiresAt:        expiresAt,
		CreatedBy:        asString(row["created_by"]),
		CreatedAt:        asString(row["created_at"]),
		UpdatedAt:        asString(row["updated_at"]),
		Active:           active,
		Expired:          expired,
		ExpiresInSeconds: remaining,
	}
}

// ListAnnouncements returns every row for admins, or only live rows when
// activeOnly is set for the user-facing banner.
func (db *DB) ListAnnouncements(activeOnly bool) ([]Announcement, error) {
	query := "SELECT id, title, body, image_ref, image_preview_ref, kind, enabled, repeat_daily, " +
		"expires_at, created_by, created_at, updated_at FROM announcements"
	args := []any{}
	if activeOnly {
		query += " WHERE enabled = 1 AND (repeat_daily = 1 OR expires_at = '' OR julianday(expires_at) > julianday(?))"
		args = append(args, Now())
	}
	query += " ORDER BY updated_at DESC, created_at DESC, id ASC"
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]Announcement, 0, len(rows))
	for _, row := range rows {
		item := announcementFromRow(row)
		if activeOnly && !item.Active {
			continue
		}
		pool, err := db.GetAnnouncementTokenPool(item.ID)
		if err != nil {
			return nil, err
		}
		item.TokenPool = pool
		out = append(out, item)
	}
	return out, nil
}

func (db *DB) GetAnnouncement(announcementID string) (*Announcement, error) {
	row, err := db.QueryOne("SELECT id, title, body, image_ref, image_preview_ref, kind, enabled, repeat_daily, "+
		"expires_at, created_by, created_at, updated_at FROM announcements WHERE id = ?",
		announcementID)
	if err != nil || row == nil {
		return nil, err
	}
	item := announcementFromRow(row)
	pool, err := db.GetAnnouncementTokenPool(item.ID)
	if err != nil {
		return nil, err
	}
	item.TokenPool = pool
	return &item, nil
}

func (db *DB) CreateAnnouncement(createdBy string, params AnnouncementParams) (*Announcement, error) {
	now := Now()
	expiresAt := strings.TrimSpace(params.ExpiresAt)
	if params.Enabled && (params.RepeatDaily || expiresAt == "") {
		expiresAt = announcementExpiry(now)
	}
	announcementID := jsonx.NewID("ann")
	if _, err := db.Exec("INSERT INTO announcements "+
		"(id, title, body, image_ref, image_preview_ref, kind, enabled, repeat_daily, expires_at, created_by, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		announcementID, strings.TrimSpace(params.Title), strings.TrimSpace(params.Body),
		strings.TrimSpace(params.ImageRef), strings.TrimSpace(params.ImagePreviewRef),
		NormalizeAnnouncementKind(params.Kind),
		boolToInt(params.Enabled), boolToInt(params.RepeatDaily), expiresAt, createdBy, now, now); err != nil {
		return nil, err
	}
	return db.GetAnnouncement(announcementID)
}

// UpdateAnnouncement writes the full row. resetExpiry starts a new 24-hour
// window when an operator explicitly turns an announcement back on. Turning
// repeat-daily on also starts a fresh window; turning it off on a live notice
// keeps one final window. Editing content never stretches a repeat cycle.
func (db *DB) UpdateAnnouncement(announcementID string, params AnnouncementParams, resetExpiry bool) (*Announcement, error) {
	previous, err := db.GetAnnouncement(announcementID)
	if err != nil {
		return nil, err
	}
	if previous == nil {
		return nil, nil
	}
	now := Now()
	expiresAt := strings.TrimSpace(params.ExpiresAt)
	if expiresAt == "" {
		expiresAt = previous.ExpiresAt
	}
	// A repeating row hides its expired flag, so compare the stored timestamp
	// to decide whether turning repeat off needs one final window.
	previousExpired := false
	if expiresTime, ok := jsonx.ParseTime(previous.ExpiresAt); ok {
		previousExpired = !expiresTime.After(time.Now().UTC())
	}
	resetWindow := resetExpiry ||
		(params.RepeatDaily && !previous.RepeatDaily) ||
		(!params.RepeatDaily && previous.RepeatDaily && previousExpired)
	if params.Enabled && (resetWindow || expiresAt == "") {
		expiresAt = announcementExpiry(now)
	}
	result, err := db.Exec("UPDATE announcements SET title = ?, body = ?, image_ref = ?, "+
		"image_preview_ref = ?, kind = ?, enabled = ?, repeat_daily = ?, expires_at = ?, updated_at = ? WHERE id = ?",
		strings.TrimSpace(params.Title), strings.TrimSpace(params.Body),
		strings.TrimSpace(params.ImageRef), strings.TrimSpace(params.ImagePreviewRef),
		NormalizeAnnouncementKind(params.Kind),
		boolToInt(params.Enabled), boolToInt(params.RepeatDaily), expiresAt, now, announcementID)
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, nil
	}
	return db.GetAnnouncement(announcementID)
}

func (db *DB) DeleteAnnouncement(announcementID string) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.Exec("DELETE FROM announcements WHERE id = ?", announcementID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if _, err := tx.Exec("DELETE FROM announcement_token_claims WHERE announcement_id = ?", announcementID); err != nil {
		return false, err
	}
	if _, err := tx.Exec("DELETE FROM announcement_token_pools WHERE announcement_id = ?", announcementID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
