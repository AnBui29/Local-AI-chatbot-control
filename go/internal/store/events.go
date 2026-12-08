package store

import (
	"strings"

	"botcontrolplane/internal/jsonx"
)

var Severities = map[string]bool{"info": true, "warning": true, "error": true, "critical": true}

func (db *DB) AddEvent(eventID, botID, eventType, severity, description string) error {
	if !Severities[severity] {
		return ErrNotFound
	}
	var bot any
	if botID != "" {
		bot = botID
	}
	_, err := db.Exec("INSERT INTO events (id, bot_id, type, severity, description, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		eventID, bot, eventType, severity, description, Now())
	return err
}

func (db *DB) NewEventID() string { return jsonx.NewID("e") }

type EventFilter struct {
	BotID         string
	Severity      string
	Type          string
	Query         string
	Limit         int
	AllowedBotIDs []string
	AllowAll      bool
}

// likePattern turns a free-text search into a LIKE pattern. SQLite's LIKE
// treats % and _ as wildcards, so a search for "100%" must not match
// everything; the caller pairs this with an ESCAPE '\' clause.
func likePattern(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
	return "%" + escaped + "%"
}

func (db *DB) ListEvents(filter EventFilter) ([]Row, error) {
	clauses := []string{}
	params := []any{}
	if filter.BotID != "" {
		clauses = append(clauses, "bot_id = ?")
		params = append(params, filter.BotID)
	}
	if filter.Severity != "" {
		clauses = append(clauses, "severity = ?")
		params = append(params, filter.Severity)
	}
	if filter.Type != "" {
		clauses = append(clauses, "type = ?")
		params = append(params, filter.Type)
	}
	if filter.Query != "" {
		// The logs search box matches the description (the readable message),
		// the event type and the bot that produced the row — the schema has no
		// separate actor column, bot_id is the actor identifier.
		like := likePattern(filter.Query)
		clauses = append(clauses, `(description LIKE ? ESCAPE '\' OR type LIKE ? ESCAPE '\' OR bot_id LIKE ? ESCAPE '\')`)
		params = append(params, like, like, like)
	}
	if !filter.AllowAll && filter.AllowedBotIDs != nil {
		if len(filter.AllowedBotIDs) == 0 {
			return []Row{}, nil
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.AllowedBotIDs)), ",")
		clauses = append(clauses, "bot_id IN ("+placeholders+")")
		for _, id := range filter.AllowedBotIDs {
			params = append(params, id)
		}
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
	return db.Query("SELECT * FROM events "+where+" ORDER BY created_at DESC, rowid DESC LIMIT ?", params...)
}

func (db *DB) ListEventTypes(allowedBotIDs []string, allowAll bool) ([]string, error) {
	var rows []Row
	var err error
	if allowAll || allowedBotIDs == nil {
		rows, err = db.Query("SELECT DISTINCT type FROM events ORDER BY type ASC")
	} else {
		if len(allowedBotIDs) == 0 {
			return []string{}, nil
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(allowedBotIDs)), ",")
		params := make([]any, 0, len(allowedBotIDs))
		for _, id := range allowedBotIDs {
			params = append(params, id)
		}
		rows, err = db.Query("SELECT DISTINCT type FROM events WHERE bot_id IN ("+placeholders+") ORDER BY type ASC", params...)
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, asString(row["type"]))
	}
	return out, nil
}

// BotMetrics returns the dashboard counters.
func (db *DB) BotMetrics(botID string) (Row, error) {
	lastInbound, err := db.QueryOne("SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id "+
		"WHERE c.bot_id = ? AND m.direction = 'inbound' ORDER BY m.created_at DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	lastOutbound, err := db.QueryOne("SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id "+
		"WHERE c.bot_id = ? AND m.direction = 'outbound' ORDER BY m.created_at DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	pending, err := db.Count("SELECT COUNT(*) AS c FROM messages m JOIN conversations c2 ON c2.id = m.conversation_id "+
		"WHERE c2.bot_id = ? AND m.send_status = 'pending'", botID)
	if err != nil {
		return nil, err
	}
	replied, err := db.Count("SELECT COUNT(*) AS c FROM messages m JOIN conversations c2 ON c2.id = m.conversation_id "+
		"WHERE c2.bot_id = ? AND m.direction = 'outbound' AND m.source = 'bot'", botID)
	if err != nil {
		return nil, err
	}
	failed, err := db.Count("SELECT COUNT(*) AS c FROM messages m JOIN conversations c2 ON c2.id = m.conversation_id "+
		"WHERE c2.bot_id = ? AND m.send_status = 'failed'", botID)
	if err != nil {
		return nil, err
	}
	today, err := db.Count("SELECT COUNT(DISTINCT m.conversation_id) AS c FROM messages m "+
		"JOIN conversations c2 ON c2.id = m.conversation_id "+
		"WHERE c2.bot_id = ? AND substr(m.created_at, 1, 10) = substr(?, 1, 10)", botID, Now())
	if err != nil {
		return nil, err
	}
	provider, err := db.QueryOne("SELECT provider_used FROM messages m JOIN conversations c2 ON c2.id = m.conversation_id "+
		"WHERE c2.bot_id = ? AND m.direction = 'outbound' AND m.provider_used IS NOT NULL "+
		"ORDER BY m.created_at DESC LIMIT 1", botID)
	if err != nil {
		return nil, err
	}
	var providerInUse any
	if provider != nil && asString(provider["provider_used"]) != "" {
		name := asString(provider["provider_used"])
		providerInUse = Row{"id": name, "name": name, "model": nil}
		if found, _ := db.GetProvider(name); found != nil {
			providerInUse = Row{"id": found["id"], "name": found["name"], "model": found["model"]}
		}
	}
	lastInboundAt := any(nil)
	if lastInbound != nil {
		lastInboundAt = lastInbound["created_at"]
	}
	lastOutboundAt := any(nil)
	if lastOutbound != nil {
		lastOutboundAt = lastOutbound["created_at"]
	}
	return Row{
		"last_inbound_at":     lastInboundAt,
		"last_outbound_at":    lastOutboundAt,
		"conversations_today": today,
		"messages": Row{
			"pending": pending,
			"replied": replied,
			"failed":  failed,
		},
		"provider_in_use": providerInUse,
	}, nil
}
