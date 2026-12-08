package store

import (
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// GetBotPlugins returns the stored code -> {enabled, config} map.
func (db *DB) GetBotPlugins(botID string) (map[string]any, error) {
	row, err := db.QueryOne("SELECT plugins_json FROM bots WHERE id = ?", botID)
	if err != nil || row == nil {
		return map[string]any{}, err
	}
	return loadJSONObject(row["plugins_json"]), nil
}

// SetBotPlugin merges one plugin's state and persists it without a revision
// check. Handlers that accept operator PATCHes should use SetBotPluginCAS.
func (db *DB) SetBotPlugin(botID, code string, enabled *bool, config map[string]any) (map[string]any, error) {
	state, _, _, err := db.SetBotPluginCAS(botID, code, enabled, config, nil, -1)
	return state, err
}

// SetBotPluginCAS persists one plugin change if bots.plugins_revision still
// equals expected. expected < 0 disables the check (legacy callers/tests).
// removeKeys deletes plaintext keys (for example a legacy secret) before the
// merge. It returns the merged state, the new revision and whether the CAS lost.
func (db *DB) SetBotPluginCAS(botID, code string, enabled *bool, config map[string]any,
	removeKeys []string, expected int) (map[string]any, int, bool, error) {
	return db.SetBotPluginVersionedCAS(botID, code, enabled, config, removeKeys, expected, 0)
}

// SetBotPluginVersionedCAS also stamps the manifest config_version on the entry
// so a later resolver can migrate old config deliberately.
func (db *DB) SetBotPluginVersionedCAS(botID, code string, enabled *bool, config map[string]any,
	removeKeys []string, expected, configVersion int) (map[string]any, int, bool, error) {
	if err := db.EnsureBotConfigs(botID); err != nil {
		return nil, 0, false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var encodedState string
	var revision int
	var activeConfigID string
	if err := tx.QueryRow("SELECT plugins_json, plugins_revision, COALESCE(active_config_id, '') FROM bots WHERE id = ?", botID).
		Scan(&encodedState, &revision, &activeConfigID); err != nil {
		return nil, 0, false, err
	}
	if expected >= 0 && revision != expected {
		return nil, revision, true, nil
	}
	state := loadJSONObject(encodedState)
	entry, _ := state[code].(map[string]any)
	if entry == nil {
		entry = map[string]any{}
	}
	if enabled != nil {
		entry["enabled"] = *enabled
	}
	if len(config) > 0 || len(removeKeys) > 0 {
		merged, _ := entry["config"].(map[string]any)
		if merged == nil {
			merged = map[string]any{}
		}
		for _, key := range removeKeys {
			delete(merged, key)
		}
		for key, value := range config {
			merged[key] = value
		}
		entry["config"] = merged
	}
	if configVersion > 0 {
		entry["config_version"] = configVersion
	}
	state[code] = entry
	encoded, err := marshalJSON(state)
	if err != nil {
		return nil, 0, false, err
	}
	result, err := tx.Exec("UPDATE bots SET plugins_json = ?, plugins_revision = plugins_revision + 1, "+
		"updated_at = ? WHERE id = ? AND plugins_revision = ?", encoded, Now(), botID, revision)
	if err != nil {
		return nil, 0, false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, 0, false, err
	}
	if affected != 1 {
		return nil, revision, true, nil
	}
	if activeConfigID != "" {
		if _, err := tx.Exec("UPDATE bot_configs SET plugins_json = ?, updated_at = ? WHERE id = ? AND bot_id = ?",
			encoded, Now(), activeConfigID, botID); err != nil {
			return nil, 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, false, err
	}
	return state, revision + 1, false, nil
}

// ListBlockedContacts returns contacts currently blocked by feature plugins.
func (db *DB) ListBlockedContacts(botID, featureCode string) ([]Row, error) {
	clauses := []string{"s.bot_id = ?", "s.blocked_until IS NOT NULL"}
	params := []any{botID}
	if featureCode != "" {
		clauses = append(clauses, "s.feature_code = ?")
		params = append(params, featureCode)
	}
	clauses = append(clauses, "(s.blocked_until = '9999-12-31T23:59:59+00:00' OR s.blocked_until > ?)")
	params = append(params, Now())
	return db.Query("SELECT s.contact_id, s.feature_code, s.counter, s.blocked_until, "+
		"s.last_event_at, s.note, c.contact_name, c.contact_id AS conv_contact "+
		"FROM bot_feature_state s "+
		"LEFT JOIN conversations c ON c.bot_id = s.bot_id AND c.contact_id = s.contact_id "+
		"WHERE "+strings.Join(clauses, " AND ")+" ORDER BY s.last_event_at DESC", params...)
}

func (db *DB) CountBlockedContacts(botID, featureCode string) (int, error) {
	rows, err := db.ListBlockedContacts(botID, featureCode)
	if err != nil {
		return 0, err
	}
	return len(rows), nil
}

// ListFeatureContacts returns every contact a feature is holding: blocked
// contacts (an active blocked_until) and warned contacts (counter > 0 without a
// block). Warned rows are included so the UI can show which customers received
// a warning, not only which ones were blocked. Counter/window expiry is
// evaluated by the caller, which knows each feature's configured window.
func (db *DB) ListFeatureContacts(botID, featureCode string) ([]Row, error) {
	clauses := []string{"s.bot_id = ?", "(s.counter > 0 OR s.blocked_until IS NOT NULL)"}
	params := []any{botID}
	if featureCode != "" {
		clauses = append(clauses, "s.feature_code = ?")
		params = append(params, featureCode)
	}
	return db.Query("SELECT s.contact_id, s.feature_code, s.counter, s.window_start, s.blocked_until, "+
		"s.last_event_at, s.note, c.contact_name, c.contact_id AS conv_contact "+
		"FROM bot_feature_state s "+
		"LEFT JOIN conversations c ON c.bot_id = s.bot_id AND c.contact_id = s.contact_id "+
		"WHERE "+strings.Join(clauses, " AND ")+" ORDER BY s.last_event_at DESC", params...)
}

func (db *DB) UnblockFeatureContact(botID, featureCode, contactID string) error {
	_, err := db.Exec("DELETE FROM bot_feature_state WHERE bot_id = ? AND contact_id = ? AND feature_code = ?",
		botID, contactID, featureCode)
	return err
}

// UnblockFeatureContacts deletes one feature row for many contacts in one
// statement. It is used by the bulk action in the plugin drawer.
func (db *DB) UnblockFeatureContacts(botID, featureCode string, contactIDs []string) (int64, error) {
	if len(contactIDs) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(contactIDs)), ",")
	args := make([]any, 0, len(contactIDs)+2)
	args = append(args, botID, featureCode)
	for _, id := range contactIDs {
		args = append(args, id)
	}
	result, err := db.Exec("DELETE FROM bot_feature_state WHERE bot_id = ? AND feature_code = ? "+
		"AND contact_id IN ("+placeholders+")", args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ListActiveFeatureBlocks returns the feature codes currently blocking one
// contact. A block is active when blocked_until is FOREVER or in the future.
func (db *DB) ListActiveFeatureBlocks(botID, contactID string) ([]string, error) {
	const forever = "9999-12-31T23:59:59+00:00"
	rows, err := db.Query("SELECT feature_code FROM bot_feature_state "+
		"WHERE bot_id = ? AND contact_id = ? AND blocked_until IS NOT NULL "+
		"AND (blocked_until = ? OR blocked_until > ?) ORDER BY feature_code",
		botID, contactID, forever, Now())
	if err != nil {
		return nil, err
	}
	codes := make([]string, 0, len(rows))
	for _, row := range rows {
		codes = append(codes, asString(row["feature_code"]))
	}
	return codes, nil
}

// PersistentGuardBlock returns the persistent guard plugin code blocking one
// contact, if any. These blocks must also stop inbound intake, not only AI
// replies, so a blocked contact cannot keep flooding the conversation.
func (db *DB) PersistentGuardBlock(botID, contactID string) (string, bool, error) {
	const forever = "9999-12-31T23:59:59+00:00"
	row, err := db.QueryOne("SELECT feature_code FROM bot_feature_state "+
		"WHERE bot_id = ? AND contact_id = ? AND feature_code IN ('profanity_filter', 'ai_auto_off') "+
		"AND blocked_until IS NOT NULL AND (blocked_until = ? OR blocked_until > ?) "+
		"ORDER BY feature_code LIMIT 1",
		botID, contactID, forever, Now())
	if err != nil {
		return "", false, err
	}
	if row == nil {
		return "", false, nil
	}
	return asString(row["feature_code"]), true, nil
}

// PermanentGuardBlock reports whether a persistent guard plugin holds a
// forever block on one contact. Forever blocks may only be cleared by an
// administrator from customer management.
func (db *DB) PermanentGuardBlock(botID, contactID string) (bool, error) {
	const forever = "9999-12-31T23:59:59+00:00"
	row, err := db.QueryOne("SELECT 1 AS hit FROM bot_feature_state "+
		"WHERE bot_id = ? AND contact_id = ? AND feature_code IN ('profanity_filter', 'ai_auto_off') "+
		"AND blocked_until = ? LIMIT 1", botID, contactID, forever)
	if err != nil {
		return false, err
	}
	return row != nil, nil
}

// ClearFeatureStateForContact deletes every feature row of one contact and
// returns the feature codes that were removed. The delete is intentionally a
// full reset: it also clears warning counters so the customer disappears from
// the plugin's "khách bị tạm dừng / cảnh cáo" list.
func (db *DB) ClearFeatureStateForContact(botID, contactID string) ([]string, error) {
	rows, err := db.Query("SELECT feature_code FROM bot_feature_state "+
		"WHERE bot_id = ? AND contact_id = ?", botID, contactID)
	if err != nil {
		return nil, err
	}
	codes := make([]string, 0, len(rows))
	for _, row := range rows {
		codes = append(codes, asString(row["feature_code"]))
	}
	if _, err := db.Exec("DELETE FROM bot_feature_state WHERE bot_id = ? AND contact_id = ?",
		botID, contactID); err != nil {
		return nil, err
	}
	return codes, nil
}

// ResetFeatureState forgets a contact's counter for one feature (Python
// state.reset deletes the row). Keeping a zero row here was wrong: its
// last_event_at was then treated as the time of the last reminder, so
// min_gap_minutes delayed the *first* follow-up after every inbound message.
func (db *DB) ResetFeatureState(botID, contactID, featureCode string) error {
	_, err := db.Exec("DELETE FROM bot_feature_state WHERE bot_id = ? AND contact_id = ? AND feature_code = ?",
		botID, contactID, featureCode)
	return err
}

func (db *DB) NewLabelID() string { return jsonx.NewID("lb") }

// GetFeatureState mirrors shared/features/state.py::read.
func (db *DB) GetFeatureState(botID, contactID, featureCode string) (Row, error) {
	return db.QueryOne("SELECT counter, window_start, last_event_at, blocked_until, note "+
		"FROM bot_feature_state WHERE bot_id = ? AND contact_id = ? AND feature_code = ?",
		botID, contactID, featureCode)
}

// BumpFeatureState mirrors shared/features/state.py::bump: increment the counter
// inside the window and reset it once the window elapsed. It returns the new
// counter value.
func (db *DB) BumpFeatureState(botID, contactID, featureCode string, windowMinutes int, note string) (int, error) {
	if windowMinutes < 1 {
		windowMinutes = 1
	}
	now := time.Now().UTC()
	stamp := now.Format(jsonx.TimeFormat)
	row, err := db.GetFeatureState(botID, contactID, featureCode)
	if err != nil {
		return 0, err
	}
	if row == nil {
		_, err = db.Exec("INSERT INTO bot_feature_state "+
			"(bot_id, contact_id, feature_code, counter, window_start, last_event_at, note) "+
			"VALUES (?, ?, ?, 1, ?, ?, ?)", botID, contactID, featureCode, stamp, stamp, note)
		return 1, err
	}
	counter := asInt(row["counter"])
	start, ok := jsonx.ParseTime(asString(row["window_start"]))
	if !ok {
		start = now
	}
	if now.Sub(start) > time.Duration(windowMinutes)*time.Minute {
		counter = 0
		start = now
	}
	counter++
	_, err = db.Exec("UPDATE bot_feature_state SET counter = ?, window_start = ?, last_event_at = ?, note = ? "+
		"WHERE bot_id = ? AND contact_id = ? AND feature_code = ?",
		counter, start.Format(jsonx.TimeFormat), stamp, note, botID, contactID, featureCode)
	return counter, err
}

// FeatureStateBlocked mirrors shared/features/state.py::is_blocked for one
// (bot, contact, feature). A deadline of FOREVER blocks permanently.
func (db *DB) FeatureStateBlocked(botID, contactID, featureCode string) (bool, error) {
	const forever = "9999-12-31T23:59:59+00:00"
	row, err := db.QueryOne("SELECT blocked_until FROM bot_feature_state "+
		"WHERE bot_id = ? AND contact_id = ? AND feature_code = ?", botID, contactID, featureCode)
	if err != nil || row == nil {
		return false, err
	}
	until := asString(row["blocked_until"])
	if until == "" {
		return false, nil
	}
	if until == forever {
		return true, nil
	}
	parsed, ok := jsonx.ParseTime(until)
	if !ok {
		return false, nil
	}
	return parsed.After(time.Now().UTC()), nil
}
