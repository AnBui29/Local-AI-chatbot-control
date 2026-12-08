package store

import (
	"encoding/json"
	"time"
)

// PluginStateGet reads one namespaced plugin value. conversationID may be empty
// for bot-wide state.
func (db *DB) PluginStateGet(botID, conversationID, plugin, key string) (any, bool, error) {
	row, err := db.QueryOne(
		"SELECT value_json FROM plugin_state WHERE bot_id = ? AND conversation_id = ? AND plugin = ? AND key = ?",
		botID, conversationID, plugin, key)
	if err != nil || row == nil {
		return nil, false, err
	}
	var value any
	if err := json.Unmarshal([]byte(asString(row["value_json"])), &value); err != nil {
		return nil, false, err
	}
	return value, true, nil
}

// PluginStatePut upserts one namespaced plugin value.
func (db *DB) PluginStatePut(botID, conversationID, plugin, key string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = db.Exec(
		"INSERT INTO plugin_state (bot_id, conversation_id, plugin, key, value_json, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(bot_id, conversation_id, plugin, key) DO UPDATE SET "+
			"value_json = excluded.value_json, updated_at = excluded.updated_at",
		botID, conversationID, plugin, key, string(encoded), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// PluginStateDelete removes one value (used when a conversation is cleared).
func (db *DB) PluginStateDelete(botID, conversationID, plugin, key string) error {
	_, err := db.Exec(
		"DELETE FROM plugin_state WHERE bot_id = ? AND conversation_id = ? AND plugin = ? AND key = ?",
		botID, conversationID, plugin, key)
	return err
}
