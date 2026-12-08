package store

import (
	"database/sql"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

func (db *DB) GetConversation(conversationID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM conversations WHERE id = ?", conversationID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapConversation(row), nil
}

func (db *DB) GetConversationByContact(botID, contactID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM conversations WHERE bot_id = ? AND contact_id = ?", botID, contactID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapConversation(row), nil
}

// GetOrCreateConversation returns (conversation, created).
func (db *DB) GetOrCreateConversation(conversationID, botID, contactID, contactName, platform, contactAvatar string, now string) (Row, bool, error) {
	existing, err := db.GetConversationByContact(botID, contactID)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		name := strings.TrimSpace(contactName)
		if name != "" && name != asString(existing["contact_name"]) {
			if _, err := db.Exec("UPDATE conversations SET contact_name = ? WHERE id = ?", name, existing["id"]); err != nil {
				return nil, false, err
			}
			existing["contact_name"] = name
		}
		avatar := strings.TrimSpace(contactAvatar)
		if avatar != "" && avatar != asString(existing["contact_avatar"]) {
			if _, err := db.Exec("UPDATE conversations SET contact_avatar = ? WHERE id = ?", avatar, existing["id"]); err != nil {
				return nil, false, err
			}
			existing["contact_avatar"] = avatar
		}
		return existing, false, nil
	}
	if now == "" {
		now = Now()
	}
	var name any
	if contactName != "" {
		name = contactName
	}
	var avatar any
	if contactAvatar != "" {
		avatar = contactAvatar
	}
	if _, err := db.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, contact_avatar, platform, "+
		"last_message_at, unread_count, state) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 'open')",
		conversationID, botID, contactID, name, avatar, platform, now); err != nil {
		return nil, false, err
	}
	created, err := db.GetConversation(conversationID)
	return created, true, err
}

func (db *DB) SetConversationAvatar(botID, contactID, avatar string) (Row, error) {
	existing, err := db.GetConversationByContact(botID, contactID)
	if err != nil || existing == nil {
		return nil, err
	}
	value := strings.TrimSpace(avatar)
	if value != "" && value != asString(existing["contact_avatar"]) {
		if _, err := db.Exec("UPDATE conversations SET contact_avatar = ? WHERE id = ?", value, existing["id"]); err != nil {
			return nil, err
		}
		existing["contact_avatar"] = value
	}
	return existing, nil
}

func (db *DB) SetConversationState(conversationID, state string) error {
	if !ConversationStates[state] {
		return ErrNotFound
	}
	_, err := db.Exec("UPDATE conversations SET state = ? WHERE id = ?", state, conversationID)
	return err
}

func (db *DB) SetConversationAIBlocked(conversationID string, blocked bool) error {
	value := 0
	if blocked {
		value = 1
	}
	_, err := db.Exec("UPDATE conversations SET ai_blocked = ? WHERE id = ?", value, conversationID)
	return err
}

func (db *DB) SetConversationChatBlocked(conversationID string, blocked bool) error {
	value := 0
	if blocked {
		value = 1
	}
	_, err := db.Exec("UPDATE conversations SET chat_blocked = ? WHERE id = ?", value, conversationID)
	return err
}

func (db *DB) SetConversationInsightFlags(conversationID string, insightEnabled, labelEnabled *bool) error {
	sets := []string{}
	params := []any{}
	if insightEnabled != nil {
		value := 0
		if *insightEnabled {
			value = 1
		}
		sets = append(sets, "insight_enabled = ?")
		params = append(params, value)
	}
	if labelEnabled != nil {
		value := 0
		if *labelEnabled {
			value = 1
		}
		sets = append(sets, "label_enabled = ?")
		params = append(params, value)
	}
	if len(sets) == 0 {
		return nil
	}
	params = append(params, conversationID)
	_, err := db.Exec("UPDATE conversations SET "+joinSets(sets)+" WHERE id = ?", params...)
	return err
}

func (db *DB) GetConversationInsight(conversationID string) (map[string]any, error) {
	row, err := db.QueryOne("SELECT insight_json FROM conversations WHERE id = ?", conversationID)
	if err != nil || row == nil {
		return nil, err
	}
	value := jsonOrNil(row["insight_json"])
	if data, ok := value.(map[string]any); ok {
		return data, nil
	}
	return nil, nil
}

func (db *DB) SetConversationInsightData(conversationID string, data map[string]any) error {
	encoded, err := marshalJSON(data)
	if err != nil {
		return err
	}
	_, err = db.Exec("UPDATE conversations SET insight_json = ? WHERE id = ?", encoded, conversationID)
	return err
}

// MergeConversationInsightData atomically patches insight_json.
// Three writers (timer, manual refresh, label job) used to read-modify-write the
// same JSON blob and silently drop each other's keys. json_patch merges inside
// one UPDATE, and the generated_at guard stops an older result from overwriting
// a newer one.
func (db *DB) MergeConversationInsightData(conversationID string, patch map[string]any) (map[string]any, error) {
	encoded, err := jsonx.Marshal(patch)
	if err != nil {
		return nil, err
	}
	query := "UPDATE conversations SET insight_json = json_patch(COALESCE(NULLIF(insight_json, ''), '{}'), ?) " +
		"WHERE id = ?"
	params := []any{encoded, conversationID}
	if generatedAt := asString(patch["generated_at"]); generatedAt != "" {
		query += " AND (json_extract(COALESCE(NULLIF(insight_json, ''), '{}'), '$.generated_at') IS NULL " +
			"OR json_extract(COALESCE(NULLIF(insight_json, ''), '{}'), '$.generated_at') <= ?)"
		params = append(params, generatedAt)
	}
	if _, err := db.Exec(query, params...); err != nil {
		return nil, err
	}
	return db.GetConversationInsight(conversationID)
}

func (db *DB) AddConversationLabel(conversationID, label, source string) (bool, error) {
	text := strings.TrimSpace(label)
	if len(text) > 60 {
		text = text[:60]
	}
	if text == "" {
		return false, nil
	}
	if source == "" {
		source = "ai"
	}
	now := Now()
	result, err := db.Exec("INSERT OR IGNORE INTO conversation_labels "+
		"(id, conversation_id, label, source, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		jsonx.NewID("lb"), conversationID, text, source, now, now)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

func (db *DB) ListConversationLabels(conversationID string) ([]Row, error) {
	return db.Query("SELECT id, label, source, created_at FROM conversation_labels "+
		"WHERE conversation_id = ? ORDER BY created_at ASC, rowid ASC", conversationID)
}

func (db *DB) ReplaceConversationLabels(conversationID string, labels []string, source string) error {
	if source == "" {
		source = "ai"
	}
	return db.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM conversation_labels WHERE conversation_id = ? AND source = ?", conversationID, source); err != nil {
			return err
		}
		now := Now()
		for _, raw := range labels {
			text := strings.TrimSpace(raw)
			if len(text) > 60 {
				text = text[:60]
			}
			if text == "" {
				continue
			}
			if _, err := tx.Exec("INSERT OR IGNORE INTO conversation_labels "+
				"(id, conversation_id, label, source, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
				jsonx.NewID("lb"), conversationID, text, source, now, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *DB) GetConversationLabel(labelID string) (Row, error) {
	return db.QueryOne("SELECT * FROM conversation_labels WHERE id = ?", labelID)
}

func (db *DB) DeleteConversationLabel(labelID string) (bool, error) {
	result, err := db.Exec("DELETE FROM conversation_labels WHERE id = ?", labelID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

func (db *DB) MarkConversationRead(conversationID string) error {
	_, err := db.Exec("UPDATE conversations SET unread_count = 0 WHERE id = ?", conversationID)
	return err
}

func (db *DB) MarkConversationUnread(conversationID string) (int, error) {
	if _, err := db.Exec("UPDATE conversations SET unread_count = CASE WHEN unread_count > 0 THEN unread_count ELSE 1 END "+
		"WHERE id = ?", conversationID); err != nil {
		return 0, err
	}
	row, err := db.QueryOne("SELECT unread_count FROM conversations WHERE id = ?", conversationID)
	if err != nil || row == nil {
		return 0, err
	}
	return asInt(row["unread_count"]), nil
}

func (db *DB) TouchConversation(conversationID string, incrementUnread bool) error {
	if incrementUnread {
		_, err := db.Exec("UPDATE conversations SET last_message_at = ?, unread_count = unread_count + 1 WHERE id = ?",
			Now(), conversationID)
		return err
	}
	_, err := db.Exec("UPDATE conversations SET last_message_at = ? WHERE id = ?", Now(), conversationID)
	return err
}

type ConversationContact struct {
	BotID     string
	ContactID string
}

type ConversationFilter struct {
	BotID           string
	Platform        string
	State           string
	Unread          *bool
	Query           string
	Limit           int
	AllowedBotIDs   []string
	AllowedContacts []ConversationContact
	AllowAll        bool
}

func (db *DB) ListConversations(filter ConversationFilter) ([]Row, error) {
	clauses := []string{}
	params := []any{}
	if filter.BotID != "" {
		clauses = append(clauses, "c.bot_id = ?")
		params = append(params, filter.BotID)
	}
	if filter.Platform != "" {
		clauses = append(clauses, "c.platform = ?")
		params = append(params, filter.Platform)
	}
	if filter.State != "" {
		clauses = append(clauses, "c.state = ?")
		params = append(params, filter.State)
	}
	if filter.Unread != nil && *filter.Unread {
		clauses = append(clauses, "c.unread_count > 0")
	}
	if filter.Query != "" {
		like := "%" + filter.Query + "%"
		clauses = append(clauses, "(c.contact_name LIKE ? OR c.contact_id LIKE ?)")
		params = append(params, like, like)
	}
	if !filter.AllowAll && filter.AllowedBotIDs != nil {
		if len(filter.AllowedBotIDs) == 0 {
			return []Row{}, nil
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.AllowedBotIDs)), ",")
		clauses = append(clauses, "c.bot_id IN ("+placeholders+")")
		for _, id := range filter.AllowedBotIDs {
			params = append(params, id)
		}
	}
	if filter.AllowedContacts != nil {
		if len(filter.AllowedContacts) == 0 {
			return []Row{}, nil
		}
		pairs := make([]string, 0, len(filter.AllowedContacts))
		for _, contact := range filter.AllowedContacts {
			pairs = append(pairs, "(c.bot_id = ? AND c.contact_id = ?)")
			params = append(params, contact.BotID, contact.ContactID)
		}
		clauses = append(clauses, "("+strings.Join(pairs, " OR ")+")")
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}
	limit := filter.Limit
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	params = append(params, limit)
	rows, err := db.Query("WITH latest AS ("+
		"  SELECT conversation_id, body, direction, send_status FROM ("+
		"    SELECT conversation_id, body, direction, send_status, "+
		"      ROW_NUMBER() OVER (PARTITION BY conversation_id ORDER BY created_at DESC, rowid DESC) AS rn "+
		"    FROM messages WHERE hidden_at IS NULL"+
		"  ) WHERE rn = 1"+
		") "+
		"SELECT c.*, b.name AS bot_name, "+
		"  latest.body         AS last_body, "+
		"  latest.direction    AS last_direction, "+
		"  latest.send_status  AS last_send_status, "+
		"  (SELECT bc.slot_state FROM billing_customers bc JOIN bots ob ON ob.owner_id = bc.owner_id "+
		"    WHERE ob.id = c.bot_id AND bc.platform = c.platform AND bc.contact_id = c.contact_id LIMIT 1) AS slot_state "+
		"FROM conversations c "+
		"LEFT JOIN bots b ON b.id = c.bot_id "+
		"LEFT JOIN latest ON latest.conversation_id = c.id "+where+
		" ORDER BY c.last_message_at DESC, c.rowid DESC LIMIT ?", params...)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		item := MapConversation(row)
		item["bot_name"] = nullString(row, "bot_name")
		item["last_body"] = nullString(row, "last_body")
		item["last_direction"] = nullString(row, "last_direction")
		item["last_send_status"] = nullString(row, "last_send_status")
		slotState := defaultString(row, "slot_state", "active")
		item["slot_state"] = slotState
		item["slot_locked"] = slotState == "locked"
		out = append(out, item)
	}
	return out, nil
}

// ListIdleConversations mirrors store.list_idle_conversations: conversations
// whose latest message is older than idleBeforeISO, newest activity last. Each
// row carries the last message body/direction/source so the follow-up timer can
// tell whether the bot is waiting on the customer (last message outbound).
func (db *DB) ListIdleConversations(botID, idleBeforeISO string, limit int) ([]Row, error) {
	if limit < 1 {
		limit = 1
	}
	rows, err := db.Query("SELECT c.*, m.body AS last_body, m.direction AS last_direction, "+
		"m.source AS last_source, "+
		"(SELECT MAX(created_at) FROM messages i WHERE i.conversation_id = c.id "+
		"  AND i.direction = 'inbound') AS latest_inbound_at, "+
		"(SELECT MAX(created_at) FROM messages o WHERE o.conversation_id = c.id "+
		"  AND o.direction = 'outbound' AND o.source = 'operator') AS latest_operator_at "+
		"FROM conversations c JOIN messages m ON m.id = ("+
		"  SELECT id FROM messages WHERE conversation_id = c.id AND hidden_at IS NULL "+
		"  ORDER BY created_at DESC, rowid DESC LIMIT 1"+
		") "+
		"WHERE c.bot_id = ? AND c.last_message_at IS NOT NULL AND c.last_message_at <= ? "+
		"ORDER BY c.last_message_at ASC LIMIT ?", botID, idleBeforeISO, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		item := MapConversation(row)
		item["last_body"] = nullString(row, "last_body")
		item["last_direction"] = nullString(row, "last_direction")
		item["last_source"] = nullString(row, "last_source")
		item["latest_inbound_at"] = nullString(row, "latest_inbound_at")
		item["latest_operator_at"] = nullString(row, "latest_operator_at")
		out = append(out, item)
	}
	return out, nil
}

// ListConversationsNeedingInsight mirrors store.list_conversations_needing_insight:
// conversations with per-customer insight or AI labelling enabled, newest
// activity first. The bot-level plugin switches are checked by the caller.
func (db *DB) ListConversationsNeedingInsight(limit int) ([]Row, error) {
	if limit < 1 {
		limit = 1
	}
	rows, err := db.Query("SELECT * FROM conversations "+
		"WHERE (insight_enabled = 1 OR label_enabled = 1) "+
		"AND last_message_at IS NOT NULL "+
		"ORDER BY last_message_at DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapConversation(row))
	}
	return out, nil
}

// MarkConversationInbound records the latest customer message and, for
// Messenger, the 24-hour reply window that starts with it.
func (db *DB) MarkConversationInbound(conversationID, platform, threadType, at string) error {
	window := any(nil)
	if platform == "messenger" {
		if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
			window = parsed.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
		} else {
			window = time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339Nano)
		}
	}
	_, err := db.Exec(
		"UPDATE conversations SET last_inbound_at = ?, window_expires_at = ?, ai_generation = ai_generation + 1, "+
			"thread_type = CASE WHEN ? <> '' THEN ? ELSE thread_type END WHERE id = ?",
		at, window, threadType, threadType, conversationID)
	return err
}

// ConversationAIGeneration reads the counter bumped by every inbound message.
// The AI worker compares it before persisting so a slow answer cannot overwrite
// the context of a newer message.
func (db *DB) ConversationAIGeneration(conversationID string) (int, error) {
	row, err := db.QueryOne("SELECT ai_generation FROM conversations WHERE id = ?", conversationID)
	if err != nil || row == nil {
		return 0, err
	}
	return asInt(row["ai_generation"]), nil
}

// SetCoalesceDeadlineIfEmpty installs the single coalescing deadline for a
// conversation. It reports false when another job already owns it.
func (db *DB) SetCoalesceDeadlineIfEmpty(conversationID, deadline string) (bool, error) {
	result, err := db.Exec(
		"UPDATE conversations SET coalesce_deadline = ? WHERE id = ? AND COALESCE(coalesce_deadline, '') = ''",
		deadline, conversationID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected > 0, nil
}

// ClearCoalesceDeadline releases the coalescing window after it matured.
func (db *DB) ClearCoalesceDeadline(conversationID string) error {
	_, err := db.Exec("UPDATE conversations SET coalesce_deadline = NULL WHERE id = ?", conversationID)
	return err
}
