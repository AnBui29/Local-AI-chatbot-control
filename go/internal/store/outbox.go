package store

import (
	"database/sql"
	"encoding/json"
	"time"

	"botcontrolplane/internal/jsonx"
)

// OutboxEnqueue records a durable job hint. The in-process queue remains the
// fast path; the outbox is replayed when a process dies between persisting a
// message and consuming its queue job.
func (db *DB) OutboxEnqueue(topic, dedupeKey string, payload any, visibleAt time.Time) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if visibleAt.IsZero() {
		visibleAt = time.Now().UTC()
	}
	return outboxEnqueueRaw(db, topic, dedupeKey, string(encoded), visibleAt)
}

func outboxEnqueueTx(tx *sql.Tx, topic, dedupeKey, payload string, visibleAt time.Time) error {
	if visibleAt.IsZero() {
		visibleAt = time.Now().UTC()
	}
	return outboxEnqueueRaw(tx, topic, dedupeKey, payload, visibleAt)
}

type outboxExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func outboxEnqueueRaw(execer outboxExecer, topic, dedupeKey, payload string, visibleAt time.Time) error {
	now := Now()
	_, err := execer.Exec(
		"INSERT INTO outbox (id, topic, dedupe_key, payload_json, state, visible_at, attempts, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 'pending', ?, 0, ?, ?) "+
			"ON CONFLICT(dedupe_key) DO UPDATE SET payload_json = excluded.payload_json, "+
			"state = CASE WHEN outbox.state = 'done' THEN 'done' ELSE 'pending' END, "+
			"visible_at = CASE WHEN outbox.state = 'done' THEN outbox.visible_at ELSE excluded.visible_at END, "+
			"lease_until = CASE WHEN outbox.state = 'done' THEN outbox.lease_until ELSE NULL END, "+
			"updated_at = excluded.updated_at",
		jsonx.NewID("ob"), topic, dedupeKey, payload,
		visibleAt.UTC().Format(time.RFC3339Nano), now, now)
	return err
}

// OutboxClaim leases up to limit ready rows. A crashed dispatcher releases its
// lease through OutboxReleaseExpired on the next poll.
func (db *DB) OutboxClaim(limit int, lease time.Duration) ([]Row, error) {
	if limit <= 0 {
		limit = 50
	}
	now := time.Now().UTC()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(
		"SELECT id, topic, dedupe_key, payload_json, attempts FROM outbox "+
			"WHERE state = 'pending' AND visible_at <= ? ORDER BY visible_at LIMIT ?",
		now.Format(time.RFC3339Nano), limit)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	claimedRows := make([]Row, 0, limit)
	for rows.Next() {
		var id, topic, dedupeKey, payload string
		var attempts int
		if err := rows.Scan(&id, &topic, &dedupeKey, &payload, &attempts); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return nil, err
		}
		claimedRows = append(claimedRows, Row{"id": id, "topic": topic, "dedupe_key": dedupeKey,
			"payload_json": payload, "attempts": attempts})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		_ = tx.Rollback()
		return nil, err
	}
	rows.Close()
	leaseUntil := now.Add(lease).Format(time.RFC3339Nano)
	claimed := make([]Row, 0, len(claimedRows))
	for _, row := range claimedRows {
		result, err := tx.Exec(
			"UPDATE outbox SET state = 'processing', lease_until = ?, attempts = attempts + 1, updated_at = ? "+
				"WHERE id = ? AND state = 'pending'", leaseUntil, Now(), row["id"])
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			continue
		}
		row["lease_until"] = leaseUntil
		claimed = append(claimed, row)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// OutboxReleaseExpired makes processing rows visible again after a crash.
func (db *DB) OutboxReleaseExpired() error {
	_, err := db.Exec(
		"UPDATE outbox SET state = 'pending', lease_until = NULL, visible_at = ?, updated_at = ? "+
			"WHERE state = 'processing' AND lease_until IS NOT NULL AND lease_until < ?",
		Now(), Now(), Now())
	return err
}

// OutboxDone marks a job complete by lease id.
func (db *DB) OutboxDone(id string) error {
	_, err := db.Exec("UPDATE outbox SET state = 'done', lease_until = NULL, updated_at = ? WHERE id = ?", Now(), id)
	return err
}

// OutboxDoneByDedupe marks a job complete after the real work finished.
func (db *DB) OutboxDoneByDedupe(dedupeKey string) error {
	_, err := db.Exec("UPDATE outbox SET state = 'done', lease_until = NULL, updated_at = ? WHERE dedupe_key = ?", Now(), dedupeKey)
	return err
}

// OutboxReset re-opens a dedupe key for an explicit manual/recovery retry. The
// normal OutboxEnqueue path intentionally preserves done rows to prevent replay
// after a completed send; this is the deliberate admin escape hatch.
func (db *DB) OutboxReset(topic, dedupeKey string, payload any, visibleAt time.Time) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if visibleAt.IsZero() {
		visibleAt = time.Now().UTC()
	}
	now := Now()
	_, err = db.Exec(
		"INSERT INTO outbox (id, topic, dedupe_key, payload_json, state, visible_at, attempts, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 'pending', ?, 0, ?, ?) "+
			"ON CONFLICT(dedupe_key) DO UPDATE SET topic = excluded.topic, "+
			"payload_json = excluded.payload_json, state = 'pending', visible_at = excluded.visible_at, "+
			"lease_until = NULL, attempts = 0, updated_at = excluded.updated_at",
		jsonx.NewID("ob"), topic, dedupeKey, string(encoded),
		visibleAt.UTC().Format(time.RFC3339Nano), now, now)
	return err
}

// OutboxByDedupe reads the durable job hint for one dedupe key. AI workers use
// it to reject a stale queue delivery when a newer retry was already scheduled.
func (db *DB) OutboxByDedupe(dedupeKey string) (Row, error) {
	return db.QueryOne(
		"SELECT id, topic, dedupe_key, payload_json, state, attempts, visible_at, lease_until "+
			"FROM outbox WHERE dedupe_key = ?", dedupeKey)
}

// OutboxExtendLeaseByDedupe keeps a delivered-but-still-running AI turn from
// being replayed by the dispatcher while the worker owns the turn lock.
func (db *DB) OutboxExtendLeaseByDedupe(dedupeKey string, leaseUntil time.Time) error {
	_, err := db.Exec(
		"UPDATE outbox SET state = 'processing', lease_until = ?, updated_at = ? "+
			"WHERE dedupe_key = ? AND state <> 'done'",
		leaseUntil.UTC().Format(time.RFC3339Nano), Now(), dedupeKey)
	return err
}

// OutboxRetry returns a claimed job to the queue after a transient failure.
func (db *DB) OutboxRetry(id string, visibleAt time.Time) error {
	if visibleAt.IsZero() {
		visibleAt = time.Now().UTC()
	}
	_, err := db.Exec(
		"UPDATE outbox SET state = 'pending', lease_until = NULL, visible_at = ?, updated_at = ? WHERE id = ?",
		visibleAt.UTC().Format(time.RFC3339Nano), Now(), id)
	return err
}

// OutboxDepth reports pending/processing/done counts for observability.
func (db *DB) OutboxDepth() (map[string]int, error) {
	rows, err := db.Query("SELECT state, COUNT(*) AS count FROM outbox GROUP BY state")
	if err != nil {
		return nil, err
	}
	depth := map[string]int{"pending": 0, "processing": 0, "done": 0}
	for _, row := range rows {
		depth[asString(row["state"])] = asInt(row["count"])
	}
	return depth, nil
}
