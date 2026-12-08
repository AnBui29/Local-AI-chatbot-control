package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

var ErrReplyPlanStale = errors.New("reply plan generation is stale")

// ReplyPlanPart is one frozen outbound message in a plan. The message id is
// allocated by the caller so the queue can be populated after the commit.
type ReplyPlanPart struct {
	MessageID    string
	Body         string
	ContentType  string
	DelaySeconds int
	MediaRef     string
	MediaPreview string
}

type ReplyPlanParams struct {
	BotID            string
	ConversationID   string
	SourceMessageID  string
	SourceGeneration int
	PlanKind         string
	ConfigRevision   string
	ProviderUsed     string
	LatencyMS        int
	NoReplyTo        bool
	Parts            []ReplyPlanPart
	Now              string
}

type ReplyPlanResult struct {
	PlanID     string
	MessageIDs []string
	Created    bool
}

// CommitReplyPlan inserts the whole reply (all text/image parts), their sender
// ledger rows and the plan marker in one transaction. A crash can therefore
// never leave a half reply; a duplicate generation returns the first plan.
func (db *DB) CommitReplyPlan(params ReplyPlanParams) (ReplyPlanResult, error) {
	if params.PlanKind == "" {
		params.PlanKind = "reply"
	}
	if params.SourceGeneration < 0 {
		return ReplyPlanResult{}, fmt.Errorf("invalid source generation")
	}
	if len(params.Parts) == 0 {
		return ReplyPlanResult{}, fmt.Errorf("empty reply plan")
	}
	if params.Now == "" {
		params.Now = Now()
	}
	for index := range params.Parts {
		if params.Parts[index].ContentType == "" {
			params.Parts[index].ContentType = "text"
		}
		if params.Parts[index].MessageID == "" {
			params.Parts[index].MessageID = jsonx.NewID("m")
		}
	}
	planHash, err := hashReplyPlan(params.Parts)
	if err != nil {
		return ReplyPlanResult{}, err
	}
	consumed, _ := json.Marshal([]string{params.SourceMessageID})
	frozen, _ := json.Marshal(params.Parts)
	planID := jsonx.NewID("pl")
	nowMS := time.Now().UTC().UnixMilli()

	tx, err := db.Begin()
	if err != nil {
		return ReplyPlanResult{}, err
	}
	defer tx.Rollback()

	var botID string
	var generation int
	if err := tx.QueryRow("SELECT bot_id, ai_generation FROM conversations WHERE id = ?",
		params.ConversationID).Scan(&botID, &generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ReplyPlanResult{}, fmt.Errorf("conversation not found")
		}
		return ReplyPlanResult{}, err
	}
	if generation != params.SourceGeneration {
		return ReplyPlanResult{}, ErrReplyPlanStale
	}
	if params.PlanKind == "followup" {
		// T14: a follow-up may only commit while the conversation is still
		// waiting on an outbound bot message. A concurrent inbound or operator
		// reply wins; the AI text is discarded, not sent late.
		var lastDirection, lastSource sql.NullString
		err := tx.QueryRow("SELECT direction, source FROM messages WHERE conversation_id = ? "+
			"ORDER BY created_at DESC, rowid DESC LIMIT 1", params.ConversationID).
			Scan(&lastDirection, &lastSource)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ReplyPlanResult{}, err
		}
		if !lastDirection.Valid || lastDirection.String != "outbound" ||
			(lastSource.Valid && lastSource.String == "operator") {
			return ReplyPlanResult{}, ErrReplyPlanStale
		}
		// A bot message may have been written after the human replied. The
		// customer has not spoken since that operator message, so the human
		// still owns the conversation and no follow-up may be committed.
		var lastInbound, lastOperator sql.NullString
		if err := tx.QueryRow("SELECT "+
			"(SELECT MAX(created_at) FROM messages WHERE conversation_id = ? AND direction = 'inbound'), "+
			"(SELECT MAX(created_at) FROM messages WHERE conversation_id = ? AND direction = 'outbound' "+
			"AND source = 'operator')", params.ConversationID, params.ConversationID).
			Scan(&lastInbound, &lastOperator); err != nil {
			return ReplyPlanResult{}, err
		}
		if lastOperator.Valid {
			operatorAt, ok := jsonx.ParseTime(lastOperator.String)
			inboundAt, inboundOK := jsonx.ParseTime(lastInbound.String)
			if ok && (!inboundOK || !operatorAt.Before(inboundAt)) {
				return ReplyPlanResult{}, ErrReplyPlanStale
			}
		}
	}
	if params.BotID != "" && botID != params.BotID {
		return ReplyPlanResult{}, fmt.Errorf("conversation bot mismatch")
	}
	if params.BotID == "" {
		params.BotID = botID
	}

	var inserted string
	err = tx.QueryRow("INSERT INTO reply_plans (plan_id, bot_id, conversation_id, source_generation, plan_kind, "+
		"consumed_ids_json, frozen_parts_json, config_revision, plan_hash, created_at_ms) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) "+
		"ON CONFLICT(bot_id, conversation_id, source_generation, plan_kind) DO NOTHING RETURNING plan_id",
		planID, params.BotID, params.ConversationID, params.SourceGeneration, params.PlanKind,
		string(consumed), string(frozen), params.ConfigRevision, planHash, nowMS).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.QueryRow("SELECT plan_id FROM reply_plans WHERE bot_id = ? AND conversation_id = ? "+
			"AND source_generation = ? AND plan_kind = ?",
			params.BotID, params.ConversationID, params.SourceGeneration, params.PlanKind).Scan(&inserted); err != nil {
			return ReplyPlanResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return ReplyPlanResult{}, err
		}
		return ReplyPlanResult{PlanID: inserted, Created: false}, nil
	}
	if err != nil {
		return ReplyPlanResult{}, err
	}

	messageIDs := make([]string, 0, len(params.Parts))
	for index, part := range params.Parts {
		body := part.Body
		status := "pending"
		insert := InsertMessageParams{
			MessageID:      part.MessageID,
			ConversationID: params.ConversationID,
			Direction:      "outbound",
			Source:         "bot",
			ContentType:    part.ContentType,
			Body:           &body,
			SendStatus:     &status,
			Now:            params.Now,
		}
		if part.MediaRef != "" {
			insert.MediaRef = &part.MediaRef
		}
		if part.MediaPreview != "" {
			insert.MediaPreviewRef = &part.MediaPreview
		}
		if index == 0 && !params.NoReplyTo {
			source := params.SourceMessageID
			insert.ReplyToMessageID = &source
			if params.ProviderUsed != "" {
				provider := params.ProviderUsed
				insert.ProviderUsed = &provider
			}
			if params.LatencyMS > 0 {
				insert.LatencyMS = &params.LatencyMS
			}
		}
		if err := insertMessageRaw(tx, insert); err != nil {
			return ReplyPlanResult{}, err
		}
		requestHash := hashSendRequest(part)
		if _, err := tx.Exec("INSERT INTO outbound_actions (action_key, message_id, bot_id, conversation_id, "+
			"part_index, action_type, status, request_hash, attempt, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 0, 'send', 'prepared', ?, 0, ?, ?)",
			"send:"+part.MessageID, part.MessageID, params.BotID, params.ConversationID,
			requestHash, params.Now, params.Now); err != nil {
			return ReplyPlanResult{}, err
		}
		messageIDs = append(messageIDs, part.MessageID)
	}
	if err := tx.Commit(); err != nil {
		return ReplyPlanResult{}, err
	}
	return ReplyPlanResult{PlanID: inserted, MessageIDs: messageIDs, Created: true}, nil
}

// ReplyPlanPartLocation identifies one committed reply part and the pause the
// sender must leave after the part before it was delivered.
type ReplyPlanPartLocation struct {
	Index             int
	DelaySeconds      int
	PreviousMessageID string
}

// ReplyPlanPartForMessage finds the frozen plan part that owns messageID.
// Messages that are not part of a committed reply plan return ok=false.
func (db *DB) ReplyPlanPartForMessage(botID, conversationID, messageID string) (ReplyPlanPartLocation, bool, error) {
	if botID == "" || conversationID == "" || messageID == "" {
		return ReplyPlanPartLocation{}, false, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(messageID)
	row, err := db.QueryOne(
		"SELECT frozen_parts_json FROM reply_plans WHERE bot_id = ? AND conversation_id = ? "+
			"AND frozen_parts_json LIKE ? ESCAPE '\\' ORDER BY created_at_ms DESC LIMIT 1",
		botID, conversationID, `%"MessageID":"`+escaped+`"%`)
	if err != nil || row == nil {
		return ReplyPlanPartLocation{}, false, err
	}
	var parts []struct {
		MessageID    string
		DelaySeconds int
	}
	if err := json.Unmarshal([]byte(asString(row["frozen_parts_json"])), &parts); err != nil {
		return ReplyPlanPartLocation{}, false, err
	}
	for index, part := range parts {
		if part.MessageID != messageID {
			continue
		}
		location := ReplyPlanPartLocation{Index: index, DelaySeconds: part.DelaySeconds}
		if index > 0 {
			location.PreviousMessageID = parts[index-1].MessageID
		}
		return location, true, nil
	}
	return ReplyPlanPartLocation{}, false, nil
}

// OutboundActionFinishedAtMS returns when the send action for messageID
// finished. found is false while the action is still prepared or in flight.
func (db *DB) OutboundActionFinishedAtMS(messageID string) (int64, bool, error) {
	row, err := db.QueryOne(
		"SELECT finished_at_ms FROM outbound_actions WHERE message_id = ? AND part_index = 0 "+
			"AND action_type = 'send' AND finished_at_ms IS NOT NULL LIMIT 1", messageID)
	if err != nil || row == nil {
		return 0, false, err
	}
	return int64(asInt(row["finished_at_ms"])), true, nil
}

func hashReplyPlan(parts []ReplyPlanPart) (string, error) {
	content := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		content = append(content, map[string]any{
			"body": part.Body, "content_type": part.ContentType, "delay_seconds": part.DelaySeconds,
			"media_ref": part.MediaRef, "media_preview_ref": part.MediaPreview,
		})
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func hashSendRequest(part ReplyPlanPart) string {
	encoded, _ := json.Marshal(map[string]any{
		"content_type": part.ContentType,
		"body":         part.Body,
		"media_ref":    part.MediaRef,
	})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:32]
}
