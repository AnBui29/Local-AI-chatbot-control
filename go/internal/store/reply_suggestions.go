package store

import "botcontrolplane/internal/jsonx"

// SetReplySuggestions stores the five operator suggestions for one coalesced
// customer turn. The composite key makes a retry idempotent: the same source
// message can never create two rows or be charged twice.
func (db *DB) SetReplySuggestions(conversationID, sourceMessageID string, suggestions []string, provider string) error {
	encoded, err := marshalJSON(suggestions)
	if err != nil {
		return err
	}
	now := jsonx.Now()
	_, err = db.Exec(
		"INSERT INTO reply_suggestions (conversation_id, source_message_id, suggestions_json, provider, created_at) "+
			"VALUES (?, ?, ?, ?, ?) "+
			"ON CONFLICT(conversation_id, source_message_id) DO UPDATE SET "+
			"suggestions_json = excluded.suggestions_json, provider = excluded.provider, created_at = excluded.created_at",
		conversationID, sourceMessageID, encoded, provider, now,
	)
	return err
}

// GetReplySuggestions returns the newest suggestion row for a conversation.
func (db *DB) GetReplySuggestions(conversationID string) (Row, error) {
	return db.QueryOne(
		"SELECT * FROM reply_suggestions WHERE conversation_id = ? "+
			"ORDER BY created_at DESC, rowid DESC LIMIT 1",
		conversationID,
	)
}

// GetReplySuggestionBySource is the idempotency probe used before another AI
// call: a retry of the same coalesced turn reuses the stored suggestions.
func (db *DB) GetReplySuggestionBySource(conversationID, sourceMessageID string) (Row, error) {
	return db.QueryOne(
		"SELECT * FROM reply_suggestions WHERE conversation_id = ? AND source_message_id = ?",
		conversationID, sourceMessageID,
	)
}

// LatestInboundMessageID returns the newest customer message, used by the
// manual suggestions endpoint (the automatic worker already has job.MessageID).
func (db *DB) LatestInboundMessageID(conversationID string) (string, error) {
	row, err := db.QueryOne(
		"SELECT id FROM messages WHERE conversation_id = ? AND direction = 'inbound' "+
			"ORDER BY created_at DESC, rowid DESC LIMIT 1",
		conversationID,
	)
	if err != nil || row == nil {
		return "", err
	}
	return asString(row["id"]), nil
}
