package store

import (
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// InboundMedia is a source reference whose download/transcode is deferred to a
// media.ingest job. The webhook commits this descriptor, not the bytes.
type InboundMedia struct {
	Source string
	Kind   string
	MIME   string
}

// IngestInboundParams is one canonical inbound message. The transaction that
// consumes it writes the message, conversation counters/reset, and the durable
// guard job together: a webhook ACK can never leave only a subset behind.
type IngestInboundParams struct {
	Platform          string
	InstanceID        string
	ContactID         string
	ContactName       string
	ContactAvatar     string
	Body              string
	ContentType       string
	MediaRef          string
	MediaPreviewRef   string
	PlatformMessageID string
	// QuotedPlatformMessageID is the platform id of the message the customer
	// replied to (Zalo quote). It is resolved to the local message id inside
	// the intake transaction and stored on the inbound row.
	QuotedPlatformMessageID string
	ConversationID          string
	MessageID               string
	JobPayload              any
	JobTopic                string
	JobDedupeKey            string
	MediaStatus             string
	MediaSource             string
	SenderExternalID        string
	SenderName              string
	SenderAvatar            string
}

type IngestInboundResult struct {
	Status              string
	Bot                 Row
	Conversation        Row
	Message             Row
	ConversationCreated bool
}

func nullableValue(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// IngestInboundAtomic is the D01 intake transaction. It uses a targeted
// ON CONFLICT for the platform-message partial unique index; INSERT OR IGNORE
// would also hide FK/check failures. The caller's durable job is inserted in
// the same transaction, so a committed message always has a recovery row.
func (db *DB) IngestInboundAtomic(params IngestInboundParams) (IngestInboundResult, error) {
	bot, err := db.GetBotByInstance(params.InstanceID)
	if err != nil {
		return IngestInboundResult{}, err
	}
	if bot == nil {
		return IngestInboundResult{Status: "bot_not_found"}, nil
	}
	// The first, independent gate: a stopped bot keeps its connector "connected"
	// (webhook/GOWA/zalo session still alive), so activity/login status alone
	// must never admit traffic. Persist nothing, create no conversation and no
	// guard job; the caller still ACKs the platform so it does not retry forever.
	if !asBool(bot["enabled"]) {
		return IngestInboundResult{Status: "bot_disabled", Bot: bot}, nil
	}
	if params.ContentType == "" {
		params.ContentType = "text"
	}
	if params.MediaStatus == "" {
		params.MediaStatus = "ready"
	}
	if params.MessageID == "" {
		params.MessageID = jsonx.NewID("m")
	}
	if params.JobTopic == "" {
		params.JobTopic = "inbound.guard"
	}
	if params.JobDedupeKey == "" {
		if params.PlatformMessageID != "" {
			params.JobDedupeKey = "inbound:" + params.PlatformMessageID
		} else {
			params.JobDedupeKey = "inbound:" + params.MessageID
		}
	}
	payload, err := json.Marshal(params.JobPayload)
	if err != nil {
		return IngestInboundResult{}, err
	}
	now := Now()
	botID := asString(bot["id"])
	threadType := "user"
	if strings.HasPrefix(params.ContactID, "group:") || strings.HasSuffix(params.ContactID, "@g.us") {
		threadType = "group"
	}

	tx, err := db.Begin()
	if err != nil {
		return IngestInboundResult{}, err
	}
	defer tx.Rollback()

	var conversationID string
	var created bool
	err = tx.QueryRow("SELECT id FROM conversations WHERE bot_id = ? AND contact_id = ?",
		botID, params.ContactID).Scan(&conversationID)
	if err == sql.ErrNoRows {
		conversationID = params.ConversationID
		if conversationID == "" {
			conversationID = fmt.Sprintf("c_%s_%s", params.InstanceID, contactHash(params.ContactID))
		}
		_, err = tx.Exec("INSERT INTO conversations (id, bot_id, contact_id, contact_name, contact_avatar, platform, "+
			"last_message_at, unread_count, state) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 'open') "+
			"ON CONFLICT(bot_id, contact_id) DO NOTHING",
			conversationID, botID, params.ContactID, nullableValue(params.ContactName),
			nullableValue(params.ContactAvatar), params.Platform, now)
		if err != nil {
			return IngestInboundResult{}, err
		}
		// A concurrent intake may have created the same conversation between
		// our SELECT and INSERT. Resolve the actual winner.
		if err := tx.QueryRow("SELECT id FROM conversations WHERE bot_id = ? AND contact_id = ?",
			botID, params.ContactID).Scan(&conversationID); err != nil {
			return IngestInboundResult{}, err
		}
		created = true
	} else if err != nil {
		return IngestInboundResult{}, err
	}
	if params.ContactAvatar != "" {
		if _, err := tx.Exec("UPDATE conversations SET contact_avatar = ? WHERE id = ? AND COALESCE(contact_avatar, '') <> ?",
			params.ContactAvatar, conversationID, params.ContactAvatar); err != nil {
			return IngestInboundResult{}, err
		}
	}

	var chatBlocked int
	if err := tx.QueryRow("SELECT chat_blocked FROM conversations WHERE id = ?", conversationID).Scan(&chatBlocked); err != nil {
		return IngestInboundResult{}, err
	}
	if chatBlocked != 0 {
		if err := tx.Commit(); err != nil {
			return IngestInboundResult{}, err
		}
		conversation, convErr := db.GetConversation(conversationID)
		if convErr != nil {
			return IngestInboundResult{}, convErr
		}
		return IngestInboundResult{Status: "chat_blocked", Bot: bot, Conversation: conversation}, nil
	}

	if params.PlatformMessageID != "" {
		var existingID string
		err := tx.QueryRow("SELECT id FROM messages WHERE conversation_id = ? AND platform_message_id = ?",
			conversationID, params.PlatformMessageID).Scan(&existingID)
		if err == nil {
			if err := tx.Commit(); err != nil {
				return IngestInboundResult{}, err
			}
			message, lookupErr := db.GetMessage(existingID)
			conversation, convErr := db.GetConversation(conversationID)
			if lookupErr != nil {
				return IngestInboundResult{}, lookupErr
			}
			if convErr != nil {
				return IngestInboundResult{}, convErr
			}
			return IngestInboundResult{Status: "duplicate", Bot: bot, Conversation: conversation,
				Message: message, ConversationCreated: false}, nil
		}
		if err != sql.ErrNoRows {
			return IngestInboundResult{}, err
		}
	}

	messageID := params.MessageID
	quotedMessageID := ""
	if quotedPlatformID := strings.TrimSpace(params.QuotedPlatformMessageID); quotedPlatformID != "" {
		for _, candidate := range quotedPlatformCandidates(quotedPlatformID) {
			if err := tx.QueryRow("SELECT id FROM messages WHERE conversation_id = ? AND platform_message_id = ?",
				conversationID, candidate).Scan(&quotedMessageID); err == nil {
				break
			}
		}
	}
	var insertedID string
	if params.PlatformMessageID == "" {
		_, err = tx.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
			"media_ref, media_preview_ref, media_status, media_source, sender_external_id, sender_name, sender_avatar, "+
			"platform_message_id, quoted_message_id, created_at, updated_at) "+
			"VALUES (?, ?, 'inbound', 'contact', ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)",
			messageID, conversationID, params.ContentType, nullableValue(params.Body),
			nullableValue(params.MediaRef), nullableValue(params.MediaPreviewRef),
			params.MediaStatus, nullableValue(params.MediaSource),
			nullableValue(params.SenderExternalID), nullableValue(params.SenderName),
			nullableValue(params.SenderAvatar), nullableValue(quotedMessageID), now, now)
	} else {
		err = tx.QueryRow("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, "+
			"media_ref, media_preview_ref, media_status, media_source, sender_external_id, sender_name, sender_avatar, "+
			"platform_message_id, quoted_message_id, created_at, updated_at) "+
			"VALUES (?, ?, 'inbound', 'contact', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(conversation_id, platform_message_id) WHERE platform_message_id IS NOT NULL DO NOTHING "+
			"RETURNING id",
			messageID, conversationID, params.ContentType, nullableValue(params.Body),
			nullableValue(params.MediaRef), nullableValue(params.MediaPreviewRef),
			params.MediaStatus, nullableValue(params.MediaSource),
			nullableValue(params.SenderExternalID), nullableValue(params.SenderName),
			nullableValue(params.SenderAvatar), params.PlatformMessageID, nullableValue(quotedMessageID), now, now).Scan(&insertedID)
		if err == sql.ErrNoRows {
			// The unique index rejected a concurrent duplicate. This is the
			// only conflict we ignore; other constraint errors still surface.
			var existingID string
			if err := tx.QueryRow("SELECT id FROM messages WHERE conversation_id = ? AND platform_message_id = ?",
				conversationID, params.PlatformMessageID).Scan(&existingID); err != nil {
				return IngestInboundResult{}, err
			}
			if err := tx.Commit(); err != nil {
				return IngestInboundResult{}, err
			}
			message, lookupErr := db.GetMessage(existingID)
			conversation, convErr := db.GetConversation(conversationID)
			if lookupErr != nil {
				return IngestInboundResult{}, lookupErr
			}
			if convErr != nil {
				return IngestInboundResult{}, convErr
			}
			return IngestInboundResult{Status: "duplicate", Bot: bot, Conversation: conversation,
				Message: message, ConversationCreated: false}, nil
		}
		if err == nil {
			messageID = insertedID
		}
	}
	if err != nil {
		return IngestInboundResult{}, err
	}

	window := any(nil)
	if params.Platform == "messenger" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, now); parseErr == nil {
			window = parsed.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
		}
	}
	if _, err := tx.Exec(
		"UPDATE conversations SET last_message_at = ?, last_inbound_at = ?, window_expires_at = ?, "+
			"unread_count = unread_count + 1, state = 'needs_reply', ai_generation = ai_generation + 1, "+
			"coalesce_deadline = NULL, thread_type = CASE WHEN ? <> '' THEN ? ELSE thread_type END "+
			"WHERE id = ?",
		now, now, window, threadType, threadType, conversationID); err != nil {
		return IngestInboundResult{}, err
	}
	if _, err := tx.Exec("DELETE FROM bot_feature_state WHERE bot_id = ? AND contact_id = ? AND feature_code = 'followup'",
		botID, params.ContactID); err != nil {
		return IngestInboundResult{}, err
	}
	// Inbound activity promotes the contact into the owner's active LRU slots.
	// A failure here must not lose the message, so the error is intentionally
	// non-fatal after the conversation/message rows are committed.
	if ownerID := asString(bot["owner_id"]); ownerID != "" {
		_, _ = db.TouchCustomerTx(tx, ownerID, params.Platform, params.ContactID, time.Now().UTC())
	}
	if err := outboxEnqueueTx(tx, params.JobTopic, params.JobDedupeKey, string(payload),
		time.Now().UTC()); err != nil {
		return IngestInboundResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return IngestInboundResult{}, err
	}
	message, err := db.GetMessage(messageID)
	if err != nil {
		return IngestInboundResult{}, err
	}
	conversation, err := db.GetConversation(conversationID)
	if err != nil {
		return IngestInboundResult{}, err
	}
	return IngestInboundResult{Status: "stored", Bot: bot, Conversation: conversation,
		Message: message, ConversationCreated: created}, nil
}

// quotedPlatformCandidates accepts both the raw numeric id and the legacy
// "id.0" form stored by builds that formatted JSON numbers with str(float64).
func quotedPlatformCandidates(value string) []string {
	candidates := []string{value}
	if strings.HasSuffix(value, ".0") {
		if trimmed := strings.TrimSuffix(value, ".0"); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	} else {
		numeric := value != ""
		for _, char := range value {
			if char < '0' || char > '9' {
				numeric = false
				break
			}
		}
		if numeric {
			candidates = append(candidates, value+".0")
		}
	}
	return candidates
}

// contactHash matches messaging._contact_hash (sha1, first 12 hex chars).
func contactHash(contactID string) string {
	sum := sha1.Sum([]byte(contactID))
	return hex.EncodeToString(sum[:])[:12]
}
