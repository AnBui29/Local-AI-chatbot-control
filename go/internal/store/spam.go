package store

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// Inbound anti-spam limits are global for every bot. A contact is blocked when
// they send more than 20 messages in 20 seconds, or when the same message is
// repeated 10 times in 20 seconds. The first block is temporary; a repeat
// offence within the strike window is permanent until an administrator clears
// it.
const (
	InboundSpamWindowSeconds          = 20
	InboundSpamMessageLimit           = 20
	InboundSpamDuplicateWindowSeconds = 20
	InboundSpamDuplicateSuppressAt    = 2
	InboundSpamDuplicateBlockAt       = 10
	InboundSpamGibberishWindowSeconds = 120
	InboundSpamGibberishBlockAt       = 5
	InboundSpamSoftBlockMinutes       = 30
	InboundSpamStrikeResetHours       = 24 * 7
	InboundSpamForever                = "9999-12-31T23:59:59+00:00"

	InboundSpamAllowed          = "allowed"
	InboundSpamDuplicateIgnored = "duplicate_ignored"
	InboundSpamBlockedTemp      = "blocked_temp"
	InboundSpamBlockedPermanent = "blocked_permanent"
	InboundSpamGuardBlocked     = "guard_blocked"
)

// InboundSpamDecision is the result of checking one inbound attempt.
type InboundSpamDecision struct {
	Status           string `json:"status"`
	Blocked          bool   `json:"blocked"`
	NewBlock         bool   `json:"new_block"`
	Permanent        bool   `json:"permanent"`
	Duplicate        bool   `json:"duplicate"`
	Reason           string `json:"reason"`
	BlockedUntil     string `json:"blocked_until"`
	StrikeCount      int    `json:"strike_count"`
	WindowCount      int    `json:"window_count"`
	DuplicateCount   int    `json:"duplicate_count"`
	RemainingSeconds int64  `json:"remaining_seconds"`
}

type inboundSpamState struct {
	WindowStart          string
	WindowCount          int
	LastMessageAt        string
	LastTextHash         string
	LastText             string
	DuplicateWindowStart string
	DuplicateCount       int
	GibberishWindowStart string
	GibberishCount       int
	StrikeCount          int
	BlockedUntil         string
	Permanent            bool
	BlockReason          string
	BlockedAt            string
	LastUnblockedAt      string
}

func spamPreview(value string) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > 240 {
		runes = runes[:240]
	}
	return string(runes)
}

func normalizeSpamText(value string) string {
	value = strings.NewReplacer(
		"\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "",
	).Replace(value)
	fields := strings.Fields(strings.ToLower(value))
	return strings.Join(fields, " ")
}

func spamTextHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:12])
}

func parseSpamTime(value string) (time.Time, bool) {
	return jsonx.ParseTime(strings.TrimSpace(value))
}

func (db *DB) GetInboundSpamBlock(botID, contactID string) (Row, error) {
	return db.QueryOne("SELECT * FROM inbound_spam_state WHERE bot_id = ? AND contact_id = ?",
		botID, contactID)
}

// EvaluateInboundSpam records one inbound attempt and decides whether the
// webhook should be dropped. Callers must invoke it before media download or
// message persistence so a spam burst cannot reach the AI queue.
func (db *DB) EvaluateInboundSpam(botID, contactID, body, contentType string) (InboundSpamDecision, error) {
	row, err := db.GetInboundSpamBlock(botID, contactID)
	if err != nil {
		return InboundSpamDecision{}, err
	}
	state := inboundSpamState{}
	if row != nil {
		state = inboundSpamState{
			WindowStart:          asString(row["window_start"]),
			WindowCount:          asInt(row["window_count"]),
			LastMessageAt:        asString(row["last_message_at"]),
			LastTextHash:         asString(row["last_text_hash"]),
			LastText:             asString(row["last_text"]),
			DuplicateWindowStart: asString(row["duplicate_window_start"]),
			DuplicateCount:       asInt(row["duplicate_count"]),
			GibberishWindowStart: asString(row["gibberish_window_start"]),
			GibberishCount:       asInt(row["gibberish_count"]),
			StrikeCount:          asInt(row["strike_count"]),
			BlockedUntil:         asString(row["blocked_until"]),
			Permanent:            asBool(row["permanent"]),
			BlockReason:          asString(row["block_reason"]),
			BlockedAt:            asString(row["blocked_at"]),
			LastUnblockedAt:      asString(row["last_unblocked_at"]),
		}
	}

	now := time.Now().UTC()
	if state.Permanent {
		return spamDecision(InboundSpamBlockedPermanent, state, now), nil
	}
	if until, ok := parseSpamTime(state.BlockedUntil); ok && until.After(now) {
		return spamDecision(InboundSpamBlockedTemp, state, now), nil
	}
	// The temporary block expired (or was cleared): let the next message through
	// but keep the strike so a rapid repeat becomes permanent.
	if state.BlockedUntil != "" {
		state.BlockedUntil = ""
	}
	if blockedAt, ok := parseSpamTime(state.BlockedAt); ok &&
		now.Sub(blockedAt) > time.Duration(InboundSpamStrikeResetHours)*time.Hour {
		state.StrikeCount = 0
	}

	windowStart, hasWindow := parseSpamTime(state.WindowStart)
	if !hasWindow || now.Sub(windowStart) > InboundSpamWindowSeconds*time.Second {
		state.WindowStart = now.Format(jsonx.TimeFormat)
		state.WindowCount = 1
	} else {
		state.WindowCount++
	}

	normalized := normalizeSpamText(body)
	if normalized != "" {
		hash := spamTextHash(normalized)
		dupStart, hasDupWindow := parseSpamTime(state.DuplicateWindowStart)
		if state.LastTextHash == hash && hasDupWindow &&
			now.Sub(dupStart) <= InboundSpamDuplicateWindowSeconds*time.Second {
			state.DuplicateCount++
		} else {
			state.DuplicateWindowStart = now.Format(jsonx.TimeFormat)
			state.DuplicateCount = 1
			state.LastTextHash = hash
		}
	} else {
		state.DuplicateWindowStart = ""
		state.DuplicateCount = 0
		state.LastTextHash = ""
	}
	if normalized != "" && (contentType == "" || contentType == "text") && isGibberishMessage(normalized) {
		gibStart, hasGibWindow := parseSpamTime(state.GibberishWindowStart)
		if hasGibWindow && now.Sub(gibStart) <= InboundSpamGibberishWindowSeconds*time.Second {
			state.GibberishCount++
		} else {
			state.GibberishWindowStart = now.Format(jsonx.TimeFormat)
			state.GibberishCount = 1
		}
	}
	state.LastMessageAt = now.Format(jsonx.TimeFormat)
	state.LastText = spamPreview(body)

	reasons := make([]string, 0, 3)
	if state.WindowCount >= InboundSpamMessageLimit {
		reasons = append(reasons, "Gửi tin quá nhanh")
	}
	if state.DuplicateCount >= InboundSpamDuplicateBlockAt {
		reasons = append(reasons, "Gửi tin trùng lặp")
	}
	if state.GibberishCount >= InboundSpamGibberishBlockAt {
		reasons = append(reasons, "Tin nhắn linh tinh")
	}
	if len(reasons) > 0 {
		state.StrikeCount++
		state.Permanent = state.StrikeCount >= 2
		state.BlockReason = strings.Join(reasons, "; ")
		state.BlockedAt = now.Format(jsonx.TimeFormat)
		if state.Permanent {
			state.BlockedUntil = InboundSpamForever
		} else {
			state.BlockedUntil = now.Add(
				time.Duration(InboundSpamSoftBlockMinutes) * time.Minute).Format(jsonx.TimeFormat)
		}
		// Start clean after a block so an operator unlock gets a fresh window.
		state.WindowStart = now.Format(jsonx.TimeFormat)
		state.WindowCount = 0
		state.DuplicateWindowStart = now.Format(jsonx.TimeFormat)
		state.DuplicateCount = 0
		state.GibberishWindowStart = now.Format(jsonx.TimeFormat)
		state.GibberishCount = 0
		if err := db.saveInboundSpamState(botID, contactID, state, now); err != nil {
			return InboundSpamDecision{}, err
		}
		status := InboundSpamBlockedTemp
		if state.Permanent {
			status = InboundSpamBlockedPermanent
		}
		decision := spamDecision(status, state, now)
		decision.NewBlock = true
		return decision, nil
	}

	if err := db.saveInboundSpamState(botID, contactID, state, now); err != nil {
		return InboundSpamDecision{}, err
	}
	if state.DuplicateCount >= InboundSpamDuplicateSuppressAt {
		return spamDecision(InboundSpamDuplicateIgnored, state, now), nil
	}
	return spamDecision(InboundSpamAllowed, state, now), nil
}

func spamDecision(status string, state inboundSpamState, now time.Time) InboundSpamDecision {
	decision := InboundSpamDecision{
		Status:         status,
		Blocked:        status == InboundSpamBlockedTemp || status == InboundSpamBlockedPermanent,
		Permanent:      state.Permanent || status == InboundSpamBlockedPermanent,
		Duplicate:      status == InboundSpamDuplicateIgnored,
		Reason:         state.BlockReason,
		BlockedUntil:   state.BlockedUntil,
		StrikeCount:    state.StrikeCount,
		WindowCount:    state.WindowCount,
		DuplicateCount: state.DuplicateCount,
	}
	if decision.Permanent {
		decision.RemainingSeconds = 0
	} else if until, ok := parseSpamTime(state.BlockedUntil); ok && until.After(now) {
		decision.RemainingSeconds = int64(until.Sub(now) / time.Second)
	}
	return decision
}

func (db *DB) saveInboundSpamState(botID, contactID string, state inboundSpamState, now time.Time) error {
	_, err := db.Exec(`INSERT INTO inbound_spam_state
		(bot_id, contact_id, window_start, window_count, last_message_at, last_text_hash,
		 last_text, duplicate_window_start, duplicate_count, gibberish_window_start,
		 gibberish_count, strike_count, blocked_until, permanent, block_reason, blocked_at,
		 last_unblocked_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bot_id, contact_id) DO UPDATE SET
			window_start = excluded.window_start,
			window_count = excluded.window_count,
			last_message_at = excluded.last_message_at,
			last_text_hash = excluded.last_text_hash,
			last_text = excluded.last_text,
			duplicate_window_start = excluded.duplicate_window_start,
			duplicate_count = excluded.duplicate_count,
			gibberish_window_start = excluded.gibberish_window_start,
			gibberish_count = excluded.gibberish_count,
			strike_count = excluded.strike_count,
			blocked_until = excluded.blocked_until,
			permanent = excluded.permanent,
			block_reason = excluded.block_reason,
			blocked_at = excluded.blocked_at,
			last_unblocked_at = excluded.last_unblocked_at,
			updated_at = excluded.updated_at`,
		botID, contactID, state.WindowStart, state.WindowCount, state.LastMessageAt,
		state.LastTextHash, state.LastText, state.DuplicateWindowStart, state.DuplicateCount,
		state.GibberishWindowStart, state.GibberishCount,
		state.StrikeCount, state.BlockedUntil, boolToInt(state.Permanent), state.BlockReason,
		state.BlockedAt, state.LastUnblockedAt, now.Format(jsonx.TimeFormat))
	return err
}

// ListInboundSpamBlocks returns contacts that have a block history. Rows with
// strike_count = 0 and no block timestamp are not included.
func (db *DB) ListInboundSpamBlocks(botID string, limit int) ([]Row, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := db.Query("SELECT s.*, COALESCE(c.contact_name, '') AS contact_name, "+
		"COALESCE(c.contact_avatar, '') AS contact_avatar, COALESCE(c.id, '') AS conversation_id "+
		"FROM inbound_spam_state s "+
		"LEFT JOIN conversations c ON c.bot_id = s.bot_id AND c.contact_id = s.contact_id "+
		"WHERE s.bot_id = ? AND (s.strike_count > 0 OR s.permanent = 1 "+
		"OR s.blocked_at <> '' OR s.last_unblocked_at <> '') "+
		"ORDER BY s.permanent DESC, s.blocked_until DESC, s.updated_at DESC LIMIT ?",
		botID, limit)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for _, row := range rows {
		permanent := asBool(row["permanent"])
		active := permanent
		remaining := int64(0)
		if !permanent {
			if until, ok := parseSpamTime(asString(row["blocked_until"])); ok && until.After(now) {
				active = true
				remaining = int64(until.Sub(now) / time.Second)
			}
		}
		row["permanent"] = permanent
		row["active"] = active
		row["remaining_seconds"] = remaining
	}
	return rows, nil
}

// UnlockInboundSpam clears a temporary or permanent block. Only admins pass
// resetStrikes=true; a bot owner keeps the strike so a repeat offence escalates.
func (db *DB) UnlockInboundSpam(botID, contactID string, resetStrikes bool) (Row, error) {
	now := Now()
	query := "UPDATE inbound_spam_state SET blocked_until = '', permanent = 0, " +
		"window_start = ?, window_count = 0, duplicate_window_start = ?, duplicate_count = 0, " +
		"gibberish_window_start = ?, gibberish_count = 0, " +
		"last_text_hash = '', last_unblocked_at = ?, updated_at = ? WHERE bot_id = ? AND contact_id = ?"
	args := []any{now, now, now, now, now, botID, contactID}
	if resetStrikes {
		query = "UPDATE inbound_spam_state SET blocked_until = '', permanent = 0, strike_count = 0, " +
			"window_start = ?, window_count = 0, duplicate_window_start = ?, duplicate_count = 0, " +
			"gibberish_window_start = ?, gibberish_count = 0, " +
			"last_text_hash = '', last_unblocked_at = ?, updated_at = ? WHERE bot_id = ? AND contact_id = ?"
	}
	result, err := db.Exec(query, args...)
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, nil
	}
	return db.GetInboundSpamBlock(botID, contactID)
}

var spamVowels = "aeiouyâêôơưăáàảãạéèẻẽẹíìỉĩịóòỏõọúùủũụýỳỷỹỵấầẩẫậếềểễệốồổỗộớờởỡợứừửữựắằẳẵặ"

var spamDigraphs = strings.NewReplacer(
	"ngh", "g", "ng", "g", "kh", "k", "nh", "n", "tr", "t",
	"ph", "f", "th", "t", "ch", "c", "gi", "z", "qu", "q",
)

var spamWordAllowlist = map[string]bool{
	"shop": true, "test": true, "check": true, "ship": true, "code": true,
	"sale": true, "deal": true, "gift": true, "bank": true, "bill": true,
	"link": true, "help": true, "inbox": true, "thanks": true, "thank": true,
	"what": true, "when": true, "which": true, "want": true, "dont": true,
	"cant": true, "wont": true, "isnt": true, "lets": true, "thats": true,
	"whats": true,
}

func isSpamVowel(r rune) bool { return strings.ContainsRune(spamVowels, r) }

func spamGibberishWord(word string) bool {
	if spamWordAllowlist[word] {
		return false
	}
	runes := []rune(word)
	digits := 0
	for _, r := range runes {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	if digits == len(runes) {
		return digits >= 6
	}
	letters, vowels, run, maxRun := 0, 0, 0, 0
	hasDigit := false
	for _, r := range spamDigraphs.Replace(word) {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
			run = 0
		case isSpamVowel(r):
			letters++
			vowels++
			run = 0
		case r >= 'a' && r <= 'z':
			letters++
			run++
			if run > maxRun {
				maxRun = run
			}
		default:
			run = 0
		}
	}
	if letters < 4 {
		return false
	}
	if vowels == 0 || maxRun >= 4 {
		return true
	}
	ratio := float64(vowels) / float64(letters)
	if ratio <= 0.25 {
		return true
	}
	return hasDigit && ratio <= 0.3
}

// isGibberishMessage flags short messages made mostly of random-looking
// words (keyboard mashing, digit soup). Normal Vietnamese and English chat
// passes: common consonant digraphs are collapsed before scoring and a few
// frequent short words are allowlisted.
func isGibberishMessage(normalized string) bool {
	runes := []rune(normalized)
	if len(runes) == 0 || len(runes) > 60 {
		return false
	}
	words := strings.Fields(normalized)
	if len(words) == 0 || len(words) > 8 {
		return false
	}
	suspicious, total := 0, 0
	for _, word := range words {
		cleaned := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || isSpamVowel(r) {
				return r
			}
			return -1
		}, word)
		if len([]rune(cleaned)) < 3 {
			continue
		}
		total++
		if spamGibberishWord(cleaned) {
			suspicious++
		}
	}
	if total == 0 {
		return false
	}
	return suspicious == total || suspicious*2 >= total
}
