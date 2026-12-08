package store

// RealtimeEventRow is one durable SSE event. The in-memory Hub remains the fast
// path; this table is the catch-up source after a restart or a slow client.
type RealtimeEventRow struct {
	Seq         int64
	EventID     string
	BotID       string
	Event       string
	Severity    string
	DataJSON    string
	CreatedAtMS int64
}

// AppendRealtimeEvent writes one event with an explicit sequence. The caller is
// the single publisher, so explicit seq keeps SSE ids and DB order identical.
func (db *DB) AppendRealtimeEvent(seq int64, eventID, botID, eventType, severity, dataJSON string, createdAtMS int64) error {
	_, err := db.Exec(`INSERT INTO realtime_events
		(seq, event_id, bot_id, type, severity, data_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		seq, eventID, botID, eventType, severity, dataJSON, createdAtMS)
	return err
}

// RealtimeEventsAfter returns events with seq > after in ascending order.
func (db *DB) RealtimeEventsAfter(after int64, limit int) ([]RealtimeEventRow, error) {
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	rows, err := db.Query(`SELECT seq, event_id, COALESCE(bot_id, ''), type, severity,
		data_json, created_at_ms FROM realtime_events WHERE seq > ? ORDER BY seq ASC LIMIT ?`,
		after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]RealtimeEventRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, RealtimeEventRow{
			Seq:         realtimeInt64(row["seq"]),
			EventID:     asStringValue(row["event_id"]),
			BotID:       asStringValue(row["bot_id"]),
			Event:       asStringValue(row["type"]),
			Severity:    asStringValue(row["severity"]),
			DataJSON:    asStringValue(row["data_json"]),
			CreatedAtMS: realtimeInt64(row["created_at_ms"]),
		})
	}
	return out, nil
}

func asStringValue(value any) string {
	text, _ := value.(string)
	return text
}

func realtimeInt64(value any) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	default:
		return 0
	}
}

// LatestRealtimeEvents returns the most recent limit events in ascending order,
// used for the first connect so a long retention window is not replayed in full.
func (db *DB) LatestRealtimeEvents(limit int) ([]RealtimeEventRow, error) {
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	rows, err := db.Query(`SELECT seq, event_id, COALESCE(bot_id, ''), type, severity,
		data_json, created_at_ms FROM realtime_events ORDER BY seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	out := make([]RealtimeEventRow, 0, len(rows))
	for index := len(rows) - 1; index >= 0; index-- {
		row := rows[index]
		out = append(out, RealtimeEventRow{
			Seq:         realtimeInt64(row["seq"]),
			EventID:     asStringValue(row["event_id"]),
			BotID:       asStringValue(row["bot_id"]),
			Event:       asStringValue(row["type"]),
			Severity:    asStringValue(row["severity"]),
			DataJSON:    asStringValue(row["data_json"]),
			CreatedAtMS: realtimeInt64(row["created_at_ms"]),
		})
	}
	return out, nil
}

// OldestRealtimeEventSeq returns the first retained seq, or 0 when empty.
func (db *DB) OldestRealtimeEventSeq() (int64, error) {
	var seq int64
	err := db.QueryRow("SELECT COALESCE(MIN(seq), 0) FROM realtime_events").Scan(&seq)
	return seq, err
}

// MaxRealtimeEventSeq returns the last written seq, or 0 when empty.
func (db *DB) MaxRealtimeEventSeq() (int64, error) {
	var seq int64
	err := db.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM realtime_events").Scan(&seq)
	return seq, err
}

// PruneRealtimeEvents deletes rows older than cutoffMS, then trims the oldest
// rows above maxRows. It never touches the live DB beyond bounded DELETEs.
func (db *DB) PruneRealtimeEvents(cutoffMS int64, maxRows int) (int64, error) {
	removed := int64(0)
	if cutoffMS > 0 {
		result, err := db.Exec("DELETE FROM realtime_events WHERE created_at_ms < ?", cutoffMS)
		if err != nil {
			return removed, err
		}
		affected, _ := result.RowsAffected()
		removed += affected
	}
	if maxRows > 0 {
		var maxSeq int64
		if err := db.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM realtime_events").Scan(&maxSeq); err != nil {
			return removed, err
		}
		if maxSeq > int64(maxRows) {
			result, err := db.Exec("DELETE FROM realtime_events WHERE seq <= ?", maxSeq-int64(maxRows))
			if err != nil {
				return removed, err
			}
			affected, _ := result.RowsAffected()
			removed += affected
		}
	}
	return removed, nil
}
