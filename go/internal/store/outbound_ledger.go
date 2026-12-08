package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"botcontrolplane/internal/jsonx"
)

// OutboundAction is the per-message sender ledger row. It is intentionally
// separate from outbox (job lifecycle) and messages (UI/send status).
type OutboundAction struct {
	MessageID         string
	Status            string
	Attempt           int
	StartToken        string
	PlatformMessageID string
	ErrorCode         string
	ErrorMessage      string
	ReceiptJSON       string
	AttemptsJSON      string
}

const outboundActionType = "send"

func (db *DB) OutboundAction(messageID string) (OutboundAction, error) {
	row, err := db.QueryOne("SELECT message_id, status, attempt, start_token, platform_message_id, "+
		"COALESCE(error_code, '') AS error_code, COALESCE(error_message, '') AS error_message, "+
		"COALESCE(receipt_json, '') AS receipt_json, COALESCE(attempts_json, '[]') AS attempts_json "+
		"FROM outbound_actions WHERE message_id = ? AND part_index = 0 AND action_type = ?",
		messageID, outboundActionType)
	if err != nil || row == nil {
		return OutboundAction{}, err
	}
	return OutboundAction{
		MessageID:         asString(row["message_id"]),
		Status:            asString(row["status"]),
		Attempt:           asInt(row["attempt"]),
		StartToken:        asString(row["start_token"]),
		PlatformMessageID: asString(row["platform_message_id"]),
		ErrorCode:         asString(row["error_code"]),
		ErrorMessage:      asString(row["error_message"]),
		ReceiptJSON:       asString(row["receipt_json"]),
		AttemptsJSON:      asString(row["attempts_json"]),
	}, nil
}

// BeginOutboundAction creates or claims the single send action for a message.
// `started` (with a fresh start_token) is committed before any network I/O. A
// second worker never gets a second attempt while that lease is live.
func (db *DB) BeginOutboundAction(messageID string) (OutboundAction, bool, error) {
	now := time.Now().UTC()
	nowText := now.Format(jsonx.TimeFormat)
	message, err := db.GetMessageRaw(messageID)
	if err != nil {
		return OutboundAction{}, false, err
	}
	if message == nil {
		return OutboundAction{}, false, nil
	}
	conversationID := asString(message["conversation_id"])
	botID := ""
	if conversation, convErr := db.GetConversation(conversationID); convErr == nil && conversation != nil {
		botID = asString(conversation["bot_id"])
	}
	// Hash only the send-relevant fields; never put the body in the ledger.
	hashInput, _ := json.Marshal(map[string]any{
		"content_type": message["content_type"],
		"body":         message["body"],
		"media_ref":    message["media_ref"],
	})
	sum := sha256.Sum256(hashInput)
	requestHash := hex.EncodeToString(sum[:])[:32]
	if _, err := db.Exec("INSERT INTO outbound_actions (action_key, message_id, bot_id, conversation_id, "+
		"part_index, action_type, status, request_hash, attempt, created_at, updated_at) "+
		"VALUES (?, ?, ?, ?, 0, ?, 'prepared', ?, 0, ?, ?) "+
		"ON CONFLICT(message_id, part_index, action_type) DO NOTHING",
		"send:"+messageID, messageID, botID, conversationID, outboundActionType, requestHash, nowText, nowText); err != nil {
		return OutboundAction{}, false, err
	}
	token := jsonx.NewID("st")
	result, err := db.Exec("UPDATE outbound_actions SET status = 'started', start_token = ?, "+
		"request_hash = ?, attempt = attempt + 1, started_at_ms = ?, updated_at = ? "+
		"WHERE message_id = ? AND part_index = 0 "+
		"AND action_type = ? AND status = 'prepared'",
		token, requestHash, now.UnixMilli(), nowText, messageID, outboundActionType)
	if err != nil {
		return OutboundAction{}, false, err
	}
	affected, _ := result.RowsAffected()
	action, readErr := db.OutboundAction(messageID)
	if readErr != nil {
		return OutboundAction{}, false, readErr
	}
	action.StartToken = token
	return action, affected == 1, nil
}

// FinishOutboundAction writes a terminal or unknown outcome. CAS on started
// prevents a stale worker from overwriting an outcome another worker recorded.
func (db *DB) FinishOutboundAction(messageID, status, platformMessageID, errorCode, errorMessage string) (bool, error) {
	now := time.Now().UTC()
	action, _ := db.OutboundAction(messageID)
	attempts := appendAttempt(action.AttemptsJSON, map[string]any{
		"attempt": action.Attempt, "start_token": action.StartToken, "status": status,
		"platform_message_id": platformMessageID, "error_code": errorCode,
		"at": now.Format(jsonx.TimeFormat),
	})
	var receiptJSON any
	if platformMessageID != "" {
		encoded, _ := json.Marshal(map[string]any{
			"platform_message_id": platformMessageID, "at": now.Format(jsonx.TimeFormat),
		})
		receiptJSON = string(encoded)
	}
	var provider, code, message any
	if platformMessageID != "" {
		provider = platformMessageID
	}
	if errorCode != "" {
		code = errorCode
	}
	if errorMessage != "" {
		message = errorMessage
	}
	result, err := db.Exec(
		"UPDATE outbound_actions SET status = ?, platform_message_id = ?, error_code = ?, "+
			"error_message = ?, attempts_json = ?, receipt_json = COALESCE(?, receipt_json), "+
			"finished_at_ms = ?, updated_at = ? "+
			"WHERE message_id = ? AND part_index = 0 AND action_type = ? AND status = 'started'",
		status, provider, code, message, attempts, receiptJSON, now.UnixMilli(),
		now.Format(jsonx.TimeFormat), messageID, outboundActionType)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

func appendAttempt(raw string, attempt map[string]any) string {
	var attempts []any
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &attempts)
	}
	attempts = append(attempts, attempt)
	encoded, _ := json.Marshal(attempts)
	return string(encoded)
}

// ResolveOutboundReceipt closes an unknown/started action when a late platform
// receipt arrives. The start token (when supplied) prevents a receipt for an
// older attempt from resolving a newer one.
func (db *DB) ResolveOutboundReceipt(messageID, startToken, platformMessageID string, receipt any) (bool, error) {
	now := time.Now().UTC()
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	result, err := db.Exec("UPDATE outbound_actions SET status = 'succeeded', "+
		"platform_message_id = COALESCE(NULLIF(?, ''), platform_message_id), receipt_json = ?, "+
		"error_code = NULL, error_message = NULL, finished_at_ms = ?, updated_at = ? "+
		"WHERE message_id = ? AND part_index = 0 AND action_type = ? "+
		"AND status IN ('started', 'unknown') "+
		"AND (? = '' OR start_token = ?) AND (? = '' OR platform_message_id IS NULL OR platform_message_id = ?)",
		platformMessageID, string(encoded), now.UnixMilli(), now.Format(jsonx.TimeFormat),
		messageID, outboundActionType, startToken, startToken, platformMessageID, platformMessageID)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	if affected > 0 {
		// A late receipt proves the send succeeded; move the UI from
		// failed/SEND_UNKNOWN to sent without ever resending.
		_, _ = db.Exec("UPDATE messages SET send_status = 'sent', send_error_code = NULL, "+
			"send_error_message = NULL, updated_at = ? WHERE id = ? AND send_status = 'failed' "+
			"AND send_error_code = 'SEND_UNKNOWN'", now.Format(jsonx.TimeFormat), messageID)
	}
	return affected > 0, nil
}

// SweepStaleOutboundActions turns a started action older than the cutoff into
// unknown. It covers a worker panic without a process restart; unknown is never
// auto-resent.
func (db *DB) SweepStaleOutboundActions(olderThan time.Duration) (int, error) {
	if olderThan <= 0 {
		olderThan = 2 * time.Minute
	}
	now := time.Now().UTC()
	cutoff := now.Add(-olderThan).UnixMilli()
	result, err := db.Exec("UPDATE outbound_actions SET status = 'unknown', "+
		"error_code = 'SEND_UNKNOWN', error_message = 'Sender không hoàn tất trong hạn; không tự gửi lại.', "+
		"finished_at_ms = ?, updated_at = ? "+
		"WHERE status = 'started' AND started_at_ms IS NOT NULL AND started_at_ms < ?",
		now.UnixMilli(), now.Format(jsonx.TimeFormat), cutoff)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	if affected > 0 {
		_, _ = db.Exec("UPDATE messages SET send_status = 'failed', send_error_code = 'SEND_UNKNOWN', "+
			"send_error_message = 'Sender không hoàn tất trong hạn; không tự gửi lại.', updated_at = ? "+
			"WHERE direction = 'outbound' AND send_status = 'pending' AND id IN "+
			"(SELECT message_id FROM outbound_actions WHERE status = 'unknown')",
			now.Format(jsonx.TimeFormat))
	}
	return int(affected), nil
}

// SetOutboundActionPending re-opens a failed action for the retry_failed plugin
// or an explicit operator retry. Unknown/succeeded outcomes are never reopened.
func (db *DB) SetOutboundActionPending(messageID string) (bool, error) {
	now := time.Now().UTC().Format(jsonx.TimeFormat)
	result, err := db.Exec("UPDATE outbound_actions SET status = 'prepared', start_token = NULL, "+
		"started_at_ms = NULL, finished_at_ms = NULL, error_code = NULL, error_message = NULL, "+
		"updated_at = ? WHERE message_id = ? AND part_index = 0 AND action_type = ? AND status = 'failed'",
		now, messageID, outboundActionType)
	if err != nil {
		return false, err
	}
	affected, _ := result.RowsAffected()
	return affected == 1, nil
}

// migrateOutboundLedger is the one-time pre-M2 bridge.
func (db *DB) migrateOutboundLedger() error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied int
	if err := tx.QueryRow("SELECT COUNT(*) FROM go_schema_migrations WHERE version = 1").Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return tx.Commit()
	}
	now := time.Now().UTC().Format(jsonx.TimeFormat)
	if _, err := tx.Exec(`INSERT INTO outbound_actions
		(action_key, message_id, bot_id, conversation_id, part_index, action_type, status, request_hash,
		 attempt, platform_message_id, error_code, error_message, created_at, updated_at)
		SELECT 'send:' || m.id, m.id, COALESCE(c.bot_id, ''), m.conversation_id, 0, 'send',
			CASE
				WHEN m.send_status IN ('sent', 'delivered', 'read') THEN 'succeeded'
				WHEN m.send_status = 'failed' THEN 'failed'
				ELSE 'unknown'
			END,
			'', 0, NULL,
			CASE
				WHEN m.send_status = 'failed' THEN COALESCE(m.send_error_code, 'SEND_LEGACY_UNKNOWN')
				WHEN m.send_status IN ('pending') OR m.send_status IS NULL THEN 'SEND_LEGACY_UNKNOWN'
				ELSE NULL
			END,
			CASE
				WHEN m.send_status = 'failed' THEN COALESCE(m.send_error_message, 'Lỗi gửi trước sender ledger; có thể thử lại thủ công.')
				WHEN m.send_status IN ('pending') OR m.send_status IS NULL
					THEN 'Trạng thái gửi trước sender ledger không xác định; không tự gửi lại.'
				ELSE NULL
			END,
			m.created_at, COALESCE(m.updated_at, m.created_at)
		FROM messages m LEFT JOIN conversations c ON c.id = m.conversation_id
		WHERE m.direction = 'outbound'
		ON CONFLICT(message_id, part_index, action_type) DO NOTHING`); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE messages SET send_status = 'failed', send_error_code = 'SEND_LEGACY_UNKNOWN', "+
		"send_error_message = 'Trạng thái gửi trước sender ledger không xác định; không tự gửi lại.', "+
		"updated_at = ? WHERE direction = 'outbound' AND (send_status = 'pending' OR send_status IS NULL)",
		now); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO go_schema_migrations (version, applied_at) VALUES (1, ?)", now); err != nil {
		return err
	}
	return tx.Commit()
}

// OutboundActionDepth is small observability for the sender ledger.
func (db *DB) OutboundActionDepth() (map[string]int, error) {
	rows, err := db.Query("SELECT status, COUNT(*) AS count FROM outbound_actions GROUP BY status")
	if err != nil {
		return nil, err
	}
	depth := map[string]int{"prepared": 0, "started": 0, "succeeded": 0, "failed": 0,
		"unknown": 0, "canceled": 0}
	for _, row := range rows {
		depth[asString(row["status"])] = asInt(row["count"])
	}
	return depth, nil
}
