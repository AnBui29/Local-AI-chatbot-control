package store

import (
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

var ActivityStatuses = map[string]bool{
	"disabled": true, "starting": true, "running": true,
	"stopping": true, "stopped": true, "error": true,
}

var LoginStatuses = map[string]bool{
	"logged_out": true, "login_pending": true, "waiting_qr": true,
	"connected": true, "reconnecting": true, "disconnected": true,
	"auth_error": true, "paused": true,
}

type BotFilter struct {
	Platform       string
	ActivityStatus string
	LoginStatus    string
	Query          string
	OwnerID        string
	AccessUserID   string
	AccessUsername string
}

func (db *DB) ListBots(filter BotFilter) ([]Row, error) {
	clauses := []string{"b.deleted_at IS NULL"}
	params := []any{}
	if filter.Platform != "" {
		clauses = append(clauses, "b.platform = ?")
		params = append(params, filter.Platform)
	}
	if filter.ActivityStatus != "" {
		clauses = append(clauses, "b.activity_status = ?")
		params = append(params, filter.ActivityStatus)
	}
	if filter.LoginStatus != "" {
		clauses = append(clauses, "b.login_status = ?")
		params = append(params, filter.LoginStatus)
	}
	if filter.OwnerID != "" {
		clauses = append(clauses, "b.owner_id = ?")
		params = append(params, filter.OwnerID)
	}
	if filter.AccessUserID != "" {
		clauses = append(clauses, "(b.owner_id = ? OR EXISTS (SELECT 1 FROM access_grants g "+
			"WHERE g.bot_id = b.id AND g.state = 'active' "+
			"AND (g.expires_at IS NULL OR g.expires_at = '' OR g.expires_at > ?) "+
			"AND (g.subject_user_id = ? OR g.subject = ?)))")
		params = append(params, filter.AccessUserID, Now(), filter.AccessUserID, filter.AccessUsername)
	}
	if filter.Query != "" {
		like := "%" + filter.Query + "%"
		clauses = append(clauses, "(b.name LIKE ? OR b.instance_id LIKE ?)")
		params = append(params, like, like)
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := db.Query("SELECT b.*, u.username AS owner_username, u.display_name AS owner_display_name, "+
		"p.label AS proxy_label, p.status AS proxy_status, p.country_code AS proxy_country, "+
		"p.last_error AS proxy_error "+
		"FROM bots b LEFT JOIN users u ON u.id = b.owner_id "+
		"LEFT JOIN proxies p ON p.id = b.proxy_id "+where+
		" ORDER BY b.created_at ASC", params...)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapBot(row))
	}
	return out, nil
}

func (db *DB) GetBot(botID string) (Row, error) {
	row, err := db.QueryOne("SELECT b.*, u.username AS owner_username, u.display_name AS owner_display_name, "+
		"p.label AS proxy_label, p.status AS proxy_status, p.country_code AS proxy_country, "+
		"p.last_error AS proxy_error "+
		"FROM bots b LEFT JOIN users u ON u.id = b.owner_id "+
		"LEFT JOIN proxies p ON p.id = b.proxy_id WHERE b.id = ?", botID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapBot(row), nil
}

func (db *DB) GetBotRaw(botID string) (Row, error) {
	return db.QueryOne("SELECT * FROM bots WHERE id = ?", botID)
}

func (db *DB) GetBotByInstance(instanceID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM bots WHERE instance_id = ?", instanceID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapBot(row), nil
}

func (db *DB) SetActivityStatus(botID, status string) error {
	if !ActivityStatuses[status] {
		return ErrNotFound
	}
	_, err := db.Exec("UPDATE bots SET activity_status = ?, updated_at = ? WHERE id = ?", status, Now(), botID)
	return err
}

func (db *DB) SetStartupProgress(botID string, progress int, stage *string) error {
	if progress < 0 {
		progress = 0
	}
	if progress > 100 {
		progress = 100
	}
	var value any
	if stage != nil {
		value = *stage
	}
	_, err := db.Exec("UPDATE bots SET startup_progress = ?, startup_stage = ?, updated_at = ? WHERE id = ?",
		progress, value, Now(), botID)
	return err
}

func (db *DB) SetLoginStatus(botID, status string) error {
	if !LoginStatuses[status] {
		return ErrNotFound
	}
	_, err := db.Exec("UPDATE bots SET login_status = ?, updated_at = ? WHERE id = ?", status, Now(), botID)
	if err == nil {
		_ = db.SyncPlatformAccount(botID)
	}
	return err
}

// SetBotAISettings updates the reply switch and blocking mode.
func (db *DB) SetBotAISettings(botID string, aiEnabled *bool, blockMode *string, blockLimit *int) (Row, error) {
	sets := []string{}
	params := []any{}
	if aiEnabled != nil {
		value := 0
		if *aiEnabled {
			value = 1
		}
		sets = append(sets, "ai_enabled = ?")
		params = append(params, value)
	}
	if blockMode != nil {
		sets = append(sets, "block_mode = ?")
		params = append(params, *blockMode)
	}
	if blockLimit != nil {
		sets = append(sets, "block_limit = ?")
		params = append(params, *blockLimit)
	}
	if len(sets) == 0 {
		return db.GetBot(botID)
	}
	sets = append(sets, "updated_at = ?")
	params = append(params, Now(), botID)
	if _, err := db.Exec("UPDATE bots SET "+joinSets(sets)+" WHERE id = ?", params...); err != nil {
		return nil, err
	}
	return db.GetBot(botID)
}

// SetBotTraining updates persona/knowledge.
func (db *DB) SetBotTraining(botID string, persona, knowledge *string) (Row, error) {
	sets := []string{}
	params := []any{}
	if persona != nil {
		sets = append(sets, "persona = ?")
		params = append(params, *persona)
	}
	if knowledge != nil {
		sets = append(sets, "knowledge = ?")
		params = append(params, *knowledge)
	}
	if len(sets) > 0 {
		sets = append(sets, "updated_at = ?")
		params = append(params, Now(), botID)
		if _, err := db.Exec("UPDATE bots SET "+joinSets(sets)+" WHERE id = ?", params...); err != nil {
			return nil, err
		}
		if err := db.syncActiveConfigTraining(botID, persona, knowledge); err != nil {
			return nil, err
		}
	}
	return db.GetBotTraining(botID)
}

// GetBotTraining returns the effective training. A cleared persona or
// knowledge field falls back to the built-in AnBQ text so a bot never runs
// without a usable voice; the *_default flags let the UI show that state.
func (db *DB) GetBotTraining(botID string) (Row, error) {
	row, err := db.QueryOne("SELECT persona, knowledge FROM bots WHERE id = ?", botID)
	if err != nil {
		return nil, err
	}
	persona, knowledge := "", ""
	if row != nil {
		persona = strings.TrimSpace(asString(row["persona"]))
		knowledge = strings.TrimSpace(asString(row["knowledge"]))
	}
	personaDefault := persona == ""
	knowledgeDefault := knowledge == ""
	if personaDefault {
		persona = DefaultTrainingPersona
	}
	if knowledgeDefault {
		knowledge = DefaultTrainingKnowledge
	}
	return Row{
		"persona": persona, "knowledge": knowledge,
		"persona_default": personaDefault, "knowledge_default": knowledgeDefault,
	}, nil
}

func (db *DB) CountBotContacts(botID string) (int, error) {
	return db.Count("SELECT COUNT(DISTINCT contact_id) AS c FROM conversations WHERE bot_id = ?", botID)
}

// CancelBotPendingMessages is the emergency stop path: once an operator stops
// a bot, queued outbound rows must never reach the platform afterwards.
func (db *DB) CancelBotPendingMessages(botID, code, detail string) (int64, error) {
	now := time.Now().UTC().Format(jsonx.TimeFormat)
	result, err := db.Exec(
		"UPDATE messages SET send_status = 'failed', send_error_code = ?, send_error_message = ?, updated_at = ? "+
			"WHERE direction = 'outbound' AND send_status = 'pending' AND conversation_id IN "+
			"(SELECT id FROM conversations WHERE bot_id = ?)", code, detail, now, botID)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	_, _ = db.Exec(
		"UPDATE outbound_actions SET status = 'failed', error_code = ?, error_message = ?, finished_at_ms = ?, updated_at = ? "+
			"WHERE status IN ('prepared', 'started') AND message_id IN "+
			"(SELECT m.id FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE c.bot_id = ?)",
		code, detail, time.Now().UnixMilli(), now, botID)
	return affected, nil
}

func (db *DB) ListBotPendingMessageIDs(botID string) ([]string, error) {
	rows, err := db.Query("SELECT m.id FROM messages m JOIN conversations c ON c.id = m.conversation_id "+
		"WHERE c.bot_id = ? AND m.direction = 'outbound' AND m.send_status = 'pending'", botID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, asString(row["id"]))
	}
	return out, nil
}

// BotSummaryRow is one aggregate row for the bot list, computed in a single
// pass instead of four queries per bot (the list used to be N+1 and dominated
// /api/bots latency).
type BotSummaryRow struct {
	BotID         string
	Conversations int
	Unread        int
	LastInboundAt string
	Pending       int
}

// ListBotSummaries aggregates conversation counters for every bot in one query.
func (db *DB) ListBotSummaries() (map[string]BotSummaryRow, error) {
	const query = "SELECT c.bot_id AS bot_id, COUNT(*) AS conversations, " +
		"COALESCE(SUM(c.unread_count), 0) AS unread, " +
		"COALESCE((SELECT MAX(m.created_at) FROM messages m WHERE m.conversation_id IN " +
		"(SELECT id FROM conversations WHERE bot_id = c.bot_id) AND m.direction = 'inbound'), '') AS last_inbound_at, " +
		"COALESCE((SELECT COUNT(*) FROM messages m WHERE m.direction = 'outbound' AND m.send_status = 'pending' " +
		"AND m.conversation_id IN (SELECT id FROM conversations WHERE bot_id = c.bot_id)), 0) AS pending " +
		"FROM conversations c GROUP BY c.bot_id"
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	out := make(map[string]BotSummaryRow, len(rows))
	for _, row := range rows {
		out[asString(row["bot_id"])] = BotSummaryRow{
			BotID:         asString(row["bot_id"]),
			Conversations: asInt(row["conversations"]),
			Unread:        asInt(row["unread"]),
			LastInboundAt: asString(row["last_inbound_at"]),
			Pending:       asInt(row["pending"]),
		}
	}
	return out, nil
}

// DeleteBotChatData removes every conversation-scoped row for a bot. The bot
// row itself stays (soft delete) so audit events and the port allocation stay
// consistent, but no chat content remains.
func (db *DB) DeleteBotChatData(botID string) error {
	const conversationScope = "SELECT id FROM conversations WHERE bot_id = ?"
	statements := [][2]string{
		{"DELETE FROM messages WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM conversation_labels WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM conversation_summary WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM conversation_language WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM client_tokens WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM reply_suggestions WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM outbound_actions WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM plugin_runs WHERE conversation_id IN (" + conversationScope + ")", botID},
		{"DELETE FROM plugin_state WHERE bot_id = ?", botID},
		{"DELETE FROM conversations WHERE bot_id = ?", botID},
		{"DELETE FROM bot_feature_state WHERE bot_id = ?", botID},
		{"DELETE FROM bot_products WHERE bot_id = ?", botID},
		{"DELETE FROM events WHERE bot_id = ?", botID},
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement[0], statement[1]); err != nil {
			return err
		}
	}
	return nil
}
