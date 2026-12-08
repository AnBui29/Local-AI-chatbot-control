package store

import (
	"database/sql"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

func (db *DB) GetMessage(messageID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM messages WHERE id = ?", messageID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapMessage(row), nil
}

func (db *DB) GetMessageRaw(messageID string) (Row, error) {
	return db.QueryOne("SELECT * FROM messages WHERE id = ?", messageID)
}

// UpdateMessageMedia applies a media.ingest result. It only moves a pending
// message to ready/failed; a late duplicate job must not overwrite ready media.
func (db *DB) UpdateMessageMedia(messageID, mediaRef, previewRef, contentType, status string, width, height int) (bool, error) {
	result, err := db.Exec("UPDATE messages SET media_ref = ?, media_preview_ref = ?, content_type = ?, "+
		"media_status = ?, media_width = ?, media_height = ?, updated_at = ? WHERE id = ? AND media_status = 'pending'",
		nullableValue(mediaRef), nullableValue(previewRef), contentType, status, width, height, Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

// AppendMessageBody adds a short placeholder when deferred media failed and the
// message has no text, so guard/model still see a meaningful turn.
func (db *DB) AppendMessageBody(messageID, suffix string) error {
	_, err := db.Exec("UPDATE messages SET body = TRIM(COALESCE(body, '') || ?), updated_at = ? WHERE id = ?",
		suffix, Now(), messageID)
	return err
}

// SetMessageQuotedID records which earlier message an outbound reply quotes.
// The sender writes it before the network call so the conversation keeps the
// relationship even if the platform receipt is delayed or the send is retried.
func (db *DB) SetMessageQuotedID(messageID, quotedMessageID string) error {
	_, err := db.Exec("UPDATE messages SET quoted_message_id = ?, updated_at = ? WHERE id = ?",
		nullableValue(quotedMessageID), Now(), messageID)
	return err
}

func (db *DB) FindMessageByPlatformID(conversationID, platformMessageID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM messages WHERE conversation_id = ? AND platform_message_id = ?",
		conversationID, platformMessageID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapMessage(row), nil
}

func (db *DB) FindOutboundReply(replyToMessageID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM messages WHERE reply_to_message_id = ? AND direction = 'outbound'", replyToMessageID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapMessage(row), nil
}

type InsertMessageParams struct {
	MessageID         string
	ConversationID    string
	Direction         string
	Source            string
	ContentType       string
	Body              *string
	MediaRef          *string
	MediaPreviewRef   *string
	SendStatus        *string
	SendErrorCode     *string
	SendErrorMessage  *string
	ProviderUsed      *string
	ProviderAttempts  any
	ReplyToMessageID  *string
	QuotedMessageID   *string
	ClientToken       *string
	LatencyMS         *int
	PlatformMessageID *string
	Now               string
}

type messageExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertMessageRaw(exec messageExecer, params InsertMessageParams) error {
	if params.ContentType == "" {
		params.ContentType = "text"
	}
	if params.Now == "" {
		params.Now = Now()
	}
	var attempts any
	if params.ProviderAttempts != nil {
		encoded, err := marshalJSON(params.ProviderAttempts)
		if err != nil {
			return err
		}
		attempts = encoded
	}
	_, err := exec.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
		"media_ref, media_preview_ref, send_status, send_error_code, send_error_message, provider_used, "+
		"provider_attempts, reply_to_message_id, quoted_message_id, client_token, latency_ms, attempt, platform_message_id, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)",
		params.MessageID, params.ConversationID, params.Direction, params.Source, params.ContentType,
		params.Body, params.MediaRef, params.MediaPreviewRef, params.SendStatus, params.SendErrorCode,
		params.SendErrorMessage, params.ProviderUsed, attempts, params.ReplyToMessageID, params.QuotedMessageID,
		params.ClientToken, params.LatencyMS, params.PlatformMessageID, params.Now, params.Now)
	return err
}

func (db *DB) InsertMessage(params InsertMessageParams) (Row, error) {
	if err := insertMessageRaw(db, params); err != nil {
		return nil, err
	}
	return db.GetMessage(params.MessageID)
}

// SetMessageSendStatusCAS performs the compare-and-set used by the sender.
func (db *DB) SetMessageSendStatusCAS(messageID, expected, newStatus string, errorCode, errorMessage *string) (bool, error) {
	var code any
	if errorCode != nil {
		code = *errorCode
	}
	var message any
	if errorMessage != nil {
		message = *errorMessage
	}
	result, err := db.Exec("UPDATE messages SET send_status = ?, send_error_code = ?, send_error_message = ?, "+
		"send_lease_until = NULL, updated_at = ? WHERE id = ? AND send_status = ?", newStatus, code, message, Now(), messageID, expected)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// HideMessage removes a message from this installation only. The row and its
// body stay for audit, but every message list (and the AI context) skips it.
func (db *DB) HideMessage(messageID string) (bool, error) {
	result, err := db.Exec("UPDATE messages SET hidden_at = ?, updated_at = ? WHERE id = ? AND hidden_at IS NULL",
		Now(), Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// RevokeMessage records a successful delete-for-everyone. The body and media
// references are cleared so the revoked text cannot leak back into the UI or
// the AI history; the row remains as a placeholder.
func (db *DB) RevokeMessage(messageID string) (bool, error) {
	result, err := db.Exec("UPDATE messages SET revoked_at = ?, body = NULL, media_ref = NULL, "+
		"media_preview_ref = NULL, media_status = 'none', translated_text = NULL, translated_lang = NULL, "+
		"translated_at = NULL, translation_visible = 0, updated_at = ? WHERE id = ?",
		Now(), Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// SetMessageReaction stores the reaction the bot last sent on a message. An
// empty emoji removes the reaction.
func (db *DB) SetMessageReaction(messageID, emoji string) (bool, error) {
	result, err := db.Exec("UPDATE messages SET reaction_emoji = ?, updated_at = ? WHERE id = ?",
		emoji, Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// SetMessageTranslation stores one machine translation and shows it.
func (db *DB) SetMessageTranslation(messageID, text, language string) error {
	_, err := db.Exec("UPDATE messages SET translated_text = ?, translated_lang = ?, translated_at = ?, "+
		"translation_visible = 1, updated_at = ? WHERE id = ? AND revoked_at IS NULL",
		text, language, Now(), Now(), messageID)
	return err
}

// SetMessageTranslationVisible toggles the green translated bubble without
// calling the model again. It refuses messages that have no translation.
func (db *DB) SetMessageTranslationVisible(messageID string, visible bool) (bool, error) {
	flag := 0
	if visible {
		flag = 1
	}
	result, err := db.Exec("UPDATE messages SET translation_visible = ?, updated_at = ? "+
		"WHERE id = ? AND translated_text IS NOT NULL AND translated_text <> ''", flag, Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// ListMessages returns newest-first with the composite cursor contract.
func (db *DB) ListMessages(conversationID string, limit int, cursor string) ([]Row, error) {
	params := []any{conversationID}
	clause := ""
	if cursor != "" {
		createdAt, messageID, found := strings.Cut(cursor, "|")
		if found && messageID != "" {
			clause = " AND (created_at < ? OR (created_at = ? AND rowid < " +
				"(SELECT rowid FROM messages WHERE id = ? AND conversation_id = ?)))"
			params = append(params, createdAt, createdAt, messageID, conversationID)
		} else {
			clause = " AND created_at < ?"
			params = append(params, cursor)
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	params = append(params, limit)
	rows, err := db.Query("SELECT * FROM messages WHERE conversation_id = ? AND hidden_at IS NULL"+clause+
		" ORDER BY created_at DESC, rowid DESC LIMIT ?", params...)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapMessage(row))
	}
	return out, nil
}

// ListMessagesAfter returns up to limit messages newer than the given message
// id, oldest first. Realtime catch-up uses it to fetch only the new rows.
func (db *DB) ListMessagesAfterID(conversationID, messageID string, limit int) ([]Row, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	row, err := db.QueryOne("SELECT created_at, rowid FROM messages WHERE id = ? AND conversation_id = ?", messageID, conversationID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		rows, err := db.Query("SELECT * FROM messages WHERE conversation_id = ? AND hidden_at IS NULL "+
			"ORDER BY created_at DESC, rowid DESC LIMIT ?", conversationID, limit)
		if err != nil {
			return nil, err
		}
		out := make([]Row, 0, len(rows))
		for _, item := range rows {
			out = append(out, MapMessage(item))
		}
		return out, nil
	}
	createdAt := asString(row["created_at"])
	rowid := asInt(row["rowid"])
	rows, err := db.Query("SELECT * FROM messages WHERE conversation_id = ? AND hidden_at IS NULL AND "+
		"(created_at > ? OR (created_at = ? AND rowid > ?)) "+
		"ORDER BY created_at ASC, rowid ASC LIMIT ?", conversationID, createdAt, createdAt, rowid, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, item := range rows {
		out = append(out, MapMessage(item))
	}
	return out, nil
}

func (db *DB) HasMessagesBefore(conversationID, createdAt, messageID string) (bool, error) {
	row, err := db.QueryOne("SELECT 1 AS found FROM messages WHERE conversation_id = ? "+
		"AND hidden_at IS NULL AND (created_at < ? OR (created_at = ? AND rowid < "+
		"(SELECT rowid FROM messages WHERE id = ? AND conversation_id = ?))) LIMIT 1",
		conversationID, createdAt, createdAt, messageID, conversationID)
	if err != nil {
		return false, err
	}
	return row != nil, nil
}

// ListUnansweredInbound returns inbound messages without an outbound reply.
func (db *DB) ListUnansweredInbound(conversationID string) ([]Row, error) {
	rows, err := db.Query("SELECT m.* FROM messages m WHERE m.conversation_id = ? AND m.direction = 'inbound' "+
		"AND m.hidden_at IS NULL AND NOT EXISTS (SELECT 1 FROM messages r WHERE r.reply_to_message_id = m.id) "+
		"ORDER BY m.created_at ASC, m.rowid ASC", conversationID)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapMessage(row))
	}
	return out, nil
}

// NewestUnansweredInbound returns the newest inbound message of a conversation
// that has no outbound reply yet. aiworker uses it after the message_coalesce
// window to hand the answer to the newest job.
func (db *DB) NewestUnansweredInbound(conversationID string) (Row, error) {
	row, err := db.QueryOne("SELECT m.* FROM messages m WHERE m.conversation_id = ? "+
		"AND m.direction = 'inbound' AND m.hidden_at IS NULL AND NOT EXISTS "+
		"(SELECT 1 FROM messages r WHERE r.reply_to_message_id = m.id) "+
		"ORDER BY m.created_at DESC, m.rowid DESC LIMIT 1", conversationID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapMessage(row), nil
}

func (db *DB) GetClientToken(clientToken string) (Row, error) {
	return db.QueryOne("SELECT * FROM client_tokens WHERE client_token = ?", clientToken)
}

func (db *DB) SaveClientToken(clientToken, conversationID, messageID string) error {
	_, err := db.Exec("INSERT OR IGNORE INTO client_tokens (client_token, conversation_id, message_id, created_at) "+
		"VALUES (?, ?, ?, ?)", clientToken, conversationID, messageID, Now())
	return err
}

func (db *DB) ListMessagesAfter(conversationID string, afterISO string, limit int) ([]Row, error) {
	if limit < 1 {
		limit = 1
	}
	var rows []Row
	var err error
	if afterISO != "" {
		rows, err = db.Query("SELECT * FROM messages WHERE conversation_id = ? AND created_at > ? "+
			"ORDER BY created_at ASC, rowid ASC LIMIT ?", conversationID, afterISO, limit)
	} else {
		rows, err = db.Query("SELECT * FROM messages WHERE conversation_id = ? "+
			"ORDER BY created_at ASC, rowid ASC LIMIT ?", conversationID, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapMessage(row))
	}
	return out, nil
}

func (db *DB) CountMessagesAfter(conversationID, afterISO string) (int, error) {
	if afterISO != "" {
		return db.Count("SELECT COUNT(*) AS c FROM messages WHERE conversation_id = ? AND created_at > ?", conversationID, afterISO)
	}
	return db.Count("SELECT COUNT(*) AS c FROM messages WHERE conversation_id = ?", conversationID)
}

func (db *DB) NewMessageID() string { return jsonx.NewID("m") }

func (db *DB) SetConversationSummary(conversationID, summary, summarizedUpto string) error {
	_, err := db.Exec("INSERT INTO conversation_summary (conversation_id, summary, summarized_upto, updated_at) "+
		"VALUES (?, ?, ?, ?) ON CONFLICT(conversation_id) DO UPDATE SET summary = excluded.summary, "+
		"summarized_upto = excluded.summarized_upto, updated_at = excluded.updated_at",
		conversationID, summary, summarizedUpto, Now())
	return err
}

func (db *DB) GetConversationSummary(conversationID string) (Row, error) {
	return db.QueryOne("SELECT * FROM conversation_summary WHERE conversation_id = ?", conversationID)
}

func (db *DB) GetConversationLanguage(conversationID string) (string, error) {
	row, err := db.QueryOne("SELECT language FROM conversation_language WHERE conversation_id = ?", conversationID)
	if err != nil || row == nil {
		return "", err
	}
	return asString(row["language"]), nil
}

func (db *DB) SetConversationLanguage(conversationID, language string) error {
	_, err := db.Exec("INSERT INTO conversation_language (conversation_id, language, updated_at) VALUES (?, ?, ?) "+
		"ON CONFLICT(conversation_id) DO UPDATE SET language = excluded.language, updated_at = excluded.updated_at",
		conversationID, language, Now())
	return err
}

// MessageByPlatformID resolves an outbound message from the platform id GOWA
// reports in message.ack events.
func (db *DB) MessageByPlatformID(platformMessageID string) (Row, error) {
	row, err := db.QueryOne("SELECT m.id, m.conversation_id, c.bot_id "+
		"FROM messages m JOIN conversations c ON c.id = m.conversation_id "+
		"WHERE m.platform_message_id = ? AND m.direction = 'outbound' "+
		"ORDER BY m.created_at DESC LIMIT 1", platformMessageID)
	if err != nil || row == nil {
		return nil, err
	}
	return row, nil
}

// MarkMessageDelivered records a delivery/read receipt without ever moving a
// failed or already-read message backwards.
func (db *DB) MarkMessageDelivered(messageID, status string) (bool, error) {
	if status != "delivered" && status != "read" {
		status = "delivered"
	}
	// A delivery receipt may only advance sent/pending; a read receipt may also
	// advance delivered. Neither ever downgrades read back to delivered.
	allowed := "('sent', 'pending')"
	if status == "read" {
		allowed = "('sent', 'pending', 'delivered')"
	}
	result, err := db.Exec(
		"UPDATE messages SET send_status = ?, updated_at = ? "+
			"WHERE id = ? AND send_status IN "+allowed, status, Now(), messageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	if affected > 0 {
		_, _ = db.ResolveOutboundReceipt(messageID, "", "", map[string]any{
			"status": status, "at": Now(),
		})
	}
	return affected > 0, nil
}

// ClaimOutboundMessage leases one pending message to a single sender worker.
// pending->pending CAS used to always "win", so two duplicated jobs both sent.
func (db *DB) ClaimOutboundMessage(messageID string, leaseSeconds int) (bool, error) {
	now := time.Now().UTC()
	if leaseSeconds <= 0 {
		leaseSeconds = 60
	}
	lease := now.Add(time.Duration(leaseSeconds) * time.Second).Format(jsonx.TimeFormat)
	result, err := db.Exec("UPDATE messages SET send_lease_until = ?, updated_at = ? "+
		"WHERE id = ? AND send_status = 'pending' AND (send_lease_until IS NULL OR send_lease_until < ?)",
		lease, jsonx.Now(), messageID, jsonx.Now())
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}
