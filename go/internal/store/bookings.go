package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

const (
	BookingCap       = 5
	BookingActive    = "active"
	BookingPaused    = "paused"
	BookingCompleted = "completed"
	BookingCancelled = "cancelled"
)

type BookingConversation struct {
	BotID          string
	ConversationID string
	Platform       string
	ContactID      string
	ContactName    string
}

type CreateBookingBatchParams struct {
	ScheduledDate   string
	ScheduledAt     string
	MessageMode     string
	MessageTemplate string
	ScenarioID      string
	AIInstruction   string
	Conversations   []BookingConversation
}

// RenderBookingMessage replaces the small placeholder set operators can use in
// a manual message or a scenario. Unknown text is left untouched.
func RenderBookingMessage(template, name, date, timeText, botName string) string {
	if strings.TrimSpace(name) == "" {
		name = "anh/chị"
	}
	replacements := []string{
		"{ten}", name, "{{ten}}", name, "{name}", name, "{ten_khach}", name,
		"{ngay}", date, "{{ngay}}", date, "{date}", date,
		"{gio}", timeText, "{{gio}}", timeText, "{time}", timeText,
		"{bot}", botName,
	}
	out := template
	for i := 0; i < len(replacements); i += 2 {
		out = strings.ReplaceAll(out, replacements[i], replacements[i+1])
	}
	return strings.TrimSpace(out)
}

func bookingLocalParts(scheduledAt string) (date, clock string) {
	parsed, ok := jsonx.ParseTime(scheduledAt)
	if !ok {
		return "", ""
	}
	local := parsed.In(time.FixedZone("ICT", 7*3600))
	return local.Format("02/01/2006"), local.Format("15:04")
}

func validBookingMode(mode string) bool {
	return mode == "manual" || mode == "ai" || mode == "scenario"
}

// CreateBookingBatch inserts the batch and all selected customers atomically.
// Message text is rendered here, once, so the timer only has to persist and
// enqueue an already-approved message.
func (db *DB) CreateBookingBatch(ownerID string, params CreateBookingBatchParams) (Row, []Row, error) {
	if !validBookingMode(params.MessageMode) {
		return nil, nil, fmt.Errorf("invalid message mode")
	}
	if strings.TrimSpace(params.MessageTemplate) == "" {
		return nil, nil, fmt.Errorf("empty booking message")
	}
	if len(params.Conversations) == 0 {
		return nil, nil, fmt.Errorf("empty booking selection")
	}
	if len(params.Conversations) > 100 {
		return nil, nil, fmt.Errorf("too many booking customers")
	}
	if _, ok := jsonx.ParseTime(params.ScheduledAt); !ok {
		return nil, nil, fmt.Errorf("invalid scheduled time")
	}
	if _, err := time.Parse("2006-01-02", params.ScheduledDate); err != nil {
		return nil, nil, fmt.Errorf("invalid scheduled date")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	now := jsonx.Now()
	batchID := jsonx.NewID("bk")
	if _, err := tx.Exec(
		"INSERT INTO booking_batches (id, owner_id, message_mode, message_template, scenario_id, "+
			"ai_instruction, status, sent_count, cap, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, 'active', 0, ?, ?, ?)",
		batchID, ownerID, params.MessageMode, params.MessageTemplate,
		bookingNull(params.ScenarioID), bookingNull(params.AIInstruction), BookingCap, now, now,
	); err != nil {
		return nil, nil, err
	}
	dateText, clockText := bookingLocalParts(params.ScheduledAt)
	bookingIDs := make([]string, 0, len(params.Conversations))
	for _, conversation := range params.Conversations {
		bookingID := jsonx.NewID("cb")
		text := RenderBookingMessage(params.MessageTemplate, conversation.ContactName,
			dateText, clockText, "")
		if strings.TrimSpace(text) == "" {
			return nil, nil, fmt.Errorf("empty booking message for %s", conversation.ContactID)
		}
		if _, err := tx.Exec(
			"INSERT INTO customer_bookings (id, batch_id, owner_id, bot_id, conversation_id, "+
				"platform, contact_id, contact_name, scheduled_date, scheduled_at, message_text, "+
				"status, attempts, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, ?)",
			bookingID, batchID, ownerID, conversation.BotID, conversation.ConversationID,
			conversation.Platform, conversation.ContactID, conversation.ContactName,
			params.ScheduledDate, params.ScheduledAt, text, now, now,
		); err != nil {
			return nil, nil, err
		}
		bookingIDs = append(bookingIDs, bookingID)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	batch, err := db.GetBookingBatch(ownerID, batchID)
	if err != nil {
		return nil, nil, err
	}
	bookings, err := db.ListBookingsByBatch(ownerID, batchID)
	return batch, bookings, err
}

func (db *DB) GetBookingBatch(ownerID, batchID string) (Row, error) {
	return db.QueryOne("SELECT * FROM booking_batches WHERE owner_id = ? AND id = ?", ownerID, batchID)
}

func (db *DB) ListBookingsByBatch(ownerID, batchID string) ([]Row, error) {
	return db.Query(
		"SELECT * FROM customer_bookings WHERE owner_id = ? AND batch_id = ? "+
			"ORDER BY scheduled_at ASC, created_at ASC", ownerID, batchID,
	)
}

// ListBookings is the calendar/list query. Date bounds are local ICT dates
// (YYYY-MM-DD); q searches the snapshot fields without joining conversations.
func (db *DB) ListBookings(ownerID, fromDate, toDate, status, query string, limit int) ([]Row, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 500 {
		limit = 500
	}
	sqlText := "SELECT b.*, bb.message_mode, bb.message_template, bb.status AS batch_status, " +
		"bb.sent_count, bb.cap, bb.pause_reason, bb.ai_instruction, bb.scenario_id " +
		"FROM customer_bookings b JOIN booking_batches bb ON bb.id = b.batch_id WHERE b.owner_id = ?"
	args := []any{ownerID}
	if fromDate != "" {
		sqlText += " AND b.scheduled_date >= ?"
		args = append(args, fromDate)
	}
	if toDate != "" {
		sqlText += " AND b.scheduled_date <= ?"
		args = append(args, toDate)
	}
	if status != "" {
		if status == "paused" || status == "active" || status == "completed" || status == "cancelled" {
			sqlText += " AND bb.status = ?"
		} else {
			sqlText += " AND b.status = ?"
		}
		args = append(args, status)
	}
	if q := strings.TrimSpace(query); q != "" {
		like := likePattern(q)
		sqlText += " AND (b.contact_name LIKE ? ESCAPE '\\' OR b.contact_id LIKE ? ESCAPE '\\' " +
			"OR b.message_text LIKE ? ESCAPE '\\')"
		args = append(args, like, like, like)
	}
	sqlText += " ORDER BY b.scheduled_at ASC, b.created_at ASC LIMIT ?"
	args = append(args, limit)
	return db.Query(sqlText, args...)
}

// ClaimDueBooking marks exactly one due row as sending. The caller commits the
// outbound message and then calls CompleteBooking; a crash leaves "sending"
// which RecoverStuckBookings turns back into "pending".
func (db *DB) ClaimDueBooking(now string) (Row, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row, err := queryOneTx(tx,
		"SELECT b.id, b.batch_id, b.owner_id, b.bot_id, b.conversation_id, b.platform, "+
			"b.contact_id, b.contact_name, b.scheduled_date, b.scheduled_at, b.message_text, b.attempts "+
			"FROM customer_bookings b JOIN booking_batches bb ON bb.id = b.batch_id "+
			"WHERE b.status = 'pending' AND bb.status = 'active' AND b.scheduled_at <= ? "+
			"ORDER BY b.scheduled_at ASC, b.created_at ASC LIMIT 1", now)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	if _, err := tx.Exec(
		"UPDATE customer_bookings SET status = 'sending', attempts = attempts + 1, updated_at = ? "+
			"WHERE id = ? AND status = 'pending'", jsonx.Now(), asString(row["id"]),
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return row, nil
}

func (db *DB) RecoverStuckBookings(before string) error {
	_, err := db.Exec(
		"UPDATE customer_bookings SET status = 'pending', error = 'recovered', updated_at = ? "+
			"WHERE status = 'sending' AND updated_at < ?", jsonx.Now(), before,
	)
	return err
}

// CompleteBooking records a successful send and applies the per-batch cap. The
// returned batch status is "paused" when the fifth message just went out.
func (db *DB) CompleteBooking(bookingID string) (batchID, status, reason string, err error) {
	tx, err := db.Begin()
	if err != nil {
		return "", "", "", err
	}
	defer tx.Rollback()
	var batch string
	if err := tx.QueryRow("SELECT batch_id FROM customer_bookings WHERE id = ?", bookingID).Scan(&batch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", fmt.Errorf("booking not found")
		}
		return "", "", "", err
	}
	now := jsonx.Now()
	if _, err := tx.Exec(
		"UPDATE customer_bookings SET status = 'sent', sent_at = ?, error = NULL, updated_at = ? "+
			"WHERE id = ? AND status = 'sending'", now, now, bookingID,
	); err != nil {
		return "", "", "", err
	}
	if _, err := tx.Exec(
		"UPDATE booking_batches SET sent_count = sent_count + 1, updated_at = ? WHERE id = ?",
		now, batch,
	); err != nil {
		return "", "", "", err
	}
	pending, err := countTx(tx,
		"SELECT COUNT(*) AS c FROM customer_bookings WHERE batch_id = ? AND status IN ('pending','sending')", batch)
	if err != nil {
		return "", "", "", err
	}
	var sentCount, cap int
	var currentStatus string
	if err := tx.QueryRow(
		"SELECT sent_count, cap, status FROM booking_batches WHERE id = ?", batch,
	).Scan(&sentCount, &cap, &currentStatus); err != nil {
		return "", "", "", err
	}
	status = currentStatus
	reason = ""
	if pending == 0 {
		status = BookingCompleted
	} else if sentCount >= cap {
		status = BookingPaused
		reason = "limit_5"
	}
	if status != currentStatus {
		if _, err := tx.Exec(
			"UPDATE booking_batches SET status = ?, pause_reason = ?, updated_at = ? WHERE id = ?",
			status, bookingNull(reason), now, batch,
		); err != nil {
			return "", "", "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", "", "", err
	}
	return batch, status, reason, nil
}

func (db *DB) FailBooking(bookingID, detail string) (batchID, status string, err error) {
	tx, err := db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	var batch string
	if err := tx.QueryRow("SELECT batch_id FROM customer_bookings WHERE id = ?", bookingID).Scan(&batch); err != nil {
		return "", "", err
	}
	now := jsonx.Now()
	if _, err := tx.Exec(
		"UPDATE customer_bookings SET status = 'failed', error = ?, updated_at = ? WHERE id = ?",
		strings.TrimSpace(detail), now, bookingID,
	); err != nil {
		return "", "", err
	}
	if _, err := tx.Exec(
		"UPDATE booking_batches SET status = 'paused', pause_reason = 'send_failed', updated_at = ? WHERE id = ?",
		now, batch,
	); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return batch, BookingPaused, nil
}

// ResumeBookingBatch lets the operator change the wording after the 5-message
// pause and continue the remaining rows. sent_count resets because this is a
// new approved batch of five.
func (db *DB) ResumeBookingBatch(ownerID, batchID, messageMode, template, scenarioID, instruction string) (Row, error) {
	if !validBookingMode(messageMode) || strings.TrimSpace(template) == "" {
		return nil, fmt.Errorf("invalid booking message")
	}
	batch, err := db.GetBookingBatch(ownerID, batchID)
	if err != nil {
		return nil, err
	}
	if batch == nil {
		return nil, fmt.Errorf("batch not found")
	}
	if asString(batch["status"]) == BookingCancelled || asString(batch["status"]) == BookingCompleted {
		return nil, fmt.Errorf("batch is not resumable")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := jsonx.Now()
	if _, err := tx.Exec(
		"UPDATE booking_batches SET message_mode = ?, message_template = ?, scenario_id = ?, "+
			"ai_instruction = ?, status = 'active', sent_count = 0, pause_reason = NULL, updated_at = ? "+
			"WHERE owner_id = ? AND id = ?",
		messageMode, template, bookingNull(scenarioID), bookingNull(instruction), now, ownerID, batchID,
	); err != nil {
		return nil, err
	}
	rows, err := queryRowsTx(tx,
		"SELECT id, contact_name, scheduled_at FROM customer_bookings "+
			"WHERE owner_id = ? AND batch_id = ? AND status = 'pending'", ownerID, batchID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		dateText, clockText := bookingLocalParts(asString(row["scheduled_at"]))
		text := RenderBookingMessage(template, asString(row["contact_name"]), dateText, clockText, "")
		if text == "" {
			return nil, fmt.Errorf("empty booking message")
		}
		if _, err := tx.Exec(
			"UPDATE customer_bookings SET message_text = ?, updated_at = ? WHERE id = ?",
			text, now, asString(row["id"]),
		); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.GetBookingBatch(ownerID, batchID)
}

func (db *DB) CancelBooking(ownerID, bookingID string) error {
	booking, err := db.QueryOne(
		"SELECT * FROM customer_bookings WHERE owner_id = ? AND id = ?", ownerID, bookingID)
	if err != nil {
		return err
	}
	if booking == nil {
		return fmt.Errorf("booking not found")
	}
	now := jsonx.Now()
	batchID := asString(booking["batch_id"])
	if _, err := db.Exec(
		"UPDATE customer_bookings SET status = 'cancelled', updated_at = ? WHERE id = ? AND owner_id = ?",
		now, bookingID, ownerID,
	); err != nil {
		return err
	}
	// If no active rows remain, the batch is complete; otherwise leave it as is.
	remaining, err := db.Count(
		"SELECT COUNT(*) AS c FROM customer_bookings WHERE batch_id = ? AND status IN ('pending','sending')",
		batchID,
	)
	if err != nil {
		return err
	}
	if remaining == 0 {
		_, err = db.Exec(
			"UPDATE booking_batches SET status = 'completed', updated_at = ? WHERE id = ? AND status <> 'cancelled'",
			now, batchID,
		)
	}
	return err
}

func (db *DB) CancelBookingBatch(ownerID, batchID string) error {
	batch, err := db.GetBookingBatch(ownerID, batchID)
	if err != nil {
		return err
	}
	if batch == nil {
		return fmt.Errorf("batch not found")
	}
	now := jsonx.Now()
	if _, err := db.Exec(
		"UPDATE booking_batches SET status = 'cancelled', updated_at = ? WHERE owner_id = ? AND id = ?",
		now, ownerID, batchID,
	); err != nil {
		return err
	}
	_, err = db.Exec(
		"UPDATE customer_bookings SET status = 'cancelled', updated_at = ? "+
			"WHERE owner_id = ? AND batch_id = ? AND status IN ('pending','sending')",
		now, ownerID, batchID,
	)
	return err
}

func bookingNull(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func queryOneTx(tx *sql.Tx, query string, args ...any) (Row, error) {
	rows, err := queryRowsTx(tx, query, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func queryRowsTx(tx *sql.Tx, query string, args ...any) ([]Row, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		row := Row{}
		for index, column := range columns {
			row[column] = values[index]
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func countTx(tx *sql.Tx, query string, args ...any) (int, error) {
	var count int
	if err := tx.QueryRow(query, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}
