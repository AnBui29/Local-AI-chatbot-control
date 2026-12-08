package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/jsonx"

	_ "modernc.org/sqlite"
)

// Row is one SQLite row keyed by column name.
type Row map[string]any

// DB is a thin SQLite wrapper. The Go Control Plane is the writer of record.
type DB struct {
	*sql.DB
	Path      string
	billingMu sync.Mutex
}

// Open creates the database file, applies the schema and migrations.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(0)
	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, err
	}
	db := &DB{DB: sqlDB, Path: path}
	if err := db.migrate(); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) migrate() error {
	if _, err := db.Exec(Schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	if err := ensureColumns(db, "users", userColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "messages", messageColumns); err != nil {
		return err
	}
	if err := db.migrateMessageReadStatus(); err != nil {
		return err
	}
	if err := ensureColumns(db, "providers", providerColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "bots", botColumns); err != nil {
		return err
	}
	if err := db.reactivateRetainedIdentities(); err != nil {
		return err
	}
	if err := ensureColumns(db, "proxies", proxyColumns); err != nil {
		return err
	}
	if err := db.migrateLegacyUserProxies(); err != nil {
		return err
	}
	if err := db.backfillBotExpiry(); err != nil {
		return err
	}
	if err := ensureColumns(db, "conversations", conversationColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "bot_products", productColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "contact_profiles", contactProfileColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "customer_bookings", customerBookingColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "auth_sessions", authSessionColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "access_grants", accessGrantColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "announcements", announcementColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "announcement_token_pools", announcementTokenPoolColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "billing_accounts", billingAccountColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "inbound_spam_state", spamStateColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "payment_settings", paymentSettingsColumns); err != nil {
		return err
	}
	if err := ensureColumns(db, "payment_requests", paymentRequestColumns); err != nil {
		return err
	}
	if err := db.backfillPaymentRequestCodes(); err != nil {
		return err
	}
	indexes := []string{
		"CREATE INDEX IF NOT EXISTS idx_bots_owner ON bots (owner_id)",
		"CREATE INDEX IF NOT EXISTS idx_bots_owner_platform ON bots (owner_id, platform)",
		"CREATE INDEX IF NOT EXISTS idx_bots_expires ON bots (expires_at)",
		"CREATE INDEX IF NOT EXISTS idx_conversations_bot_last_message ON conversations (bot_id, last_message_at)",
		"CREATE INDEX IF NOT EXISTS idx_messages_conversation_created ON messages (conversation_id, created_at)",
		"CREATE INDEX IF NOT EXISTS idx_events_bot_created ON events (bot_id, created_at)",
		"CREATE INDEX IF NOT EXISTS idx_access_subject_user ON access_grants (subject_user_id, state, expires_at)",
		"CREATE INDEX IF NOT EXISTS idx_billing_customers_active ON billing_customers (owner_id, slot_state, last_activity_at)",
		"CREATE INDEX IF NOT EXISTS idx_bot_configs_bot ON bot_configs (bot_id, slot)",
		"CREATE INDEX IF NOT EXISTS idx_contact_profiles_purchased ON contact_profiles (owner_id, purchased_at)",
		"CREATE INDEX IF NOT EXISTS idx_payment_requests_code ON payment_requests (code)",
	}
	for _, statement := range indexes {
		if _, err := db.Exec(statement); err != nil {
			return err
		}
	}
	if _, err := db.Exec("UPDATE billing_accounts SET free_tokens = 0 WHERE plan <> 'free' AND free_tokens <> 0"); err != nil {
		return fmt.Errorf("disable paid free tokens: %w", err)
	}
	// Free tokens now expire at the weekly boundary. Existing rows predate the
	// column, so seed the next Monday 00:00 ICT instead of treating an empty
	// value as an overdue reset.
	if _, err := db.Exec("UPDATE billing_accounts SET free_week_reset_at = ? WHERE free_week_reset_at = ''",
		nextWeeklyResetICT(time.Now()).UTC().Format(jsonx.TimeFormat)); err != nil {
		return fmt.Errorf("seed weekly token reset: %w", err)
	}
	if err := db.SeedBotConfigs(); err != nil {
		return fmt.Errorf("seed bot configs: %w", err)
	}
	if err := db.MigrateBillingCustomers(); err != nil {
		return err
	}
	// Convert legacy service_prices_json rows into bot_products with kind=service.
	if err := db.migrateServicePricesToProducts(); err != nil {
		return err
	}
	if err := db.migrateDefaultAnBQProducts(); err != nil {
		return fmt.Errorf("seed default AnBQ products: %w", err)
	}
	// One-time pre-M2 pending outbound rows have no attempt ledger. They may
	// already have reached the platform before this build, so mark them unknown
	// instead of silently resending. New rows are covered by the live sender
	// ledger and this migration never runs again.
	if err := db.migrateOutboundLedger(); err != nil {
		return err
	}
	// AI defaults to off for NEW bots via the schema column default
	// (bots.ai_enabled INTEGER NOT NULL DEFAULT 0). The old every-boot
	// "UPDATE bots SET ai_enabled = 0" is gone on purpose: it silently turned
	// AI off for every existing bot on every restart.
	rows, err := db.Query("SELECT worker_port, COUNT(*) AS c FROM bots WHERE worker_port IS NOT NULL GROUP BY worker_port HAVING c > 1")
	if err != nil {
		return err
	}
	var duplicates []string
	for _, row := range rows {
		duplicates = append(duplicates, asString(row["worker_port"]))
	}
	if len(duplicates) > 0 {
		return fmt.Errorf("migration dừng lại: có nhiều bot dùng chung worker_port (%s)", strings.Join(duplicates, ", "))
	}
	_, err = db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_worker_port_unique ON bots (worker_port) WHERE worker_port IS NOT NULL")
	return err
}

// backfillBotExpiry gives existing non-admin bots the same 30-day lifetime as
// new ones. Admin-owned bots stay unlimited.
func (db *DB) backfillBotExpiry() error {
	rows, err := db.Query("SELECT b.id, b.created_at FROM bots b JOIN users u ON u.id = b.owner_id " +
		"WHERE b.deleted_at IS NULL AND b.expires_at = '' AND u.role <> 'admin'")
	if err != nil {
		return err
	}
	for _, row := range rows {
		created, ok := ParseTime(asString(row["created_at"]))
		if !ok {
			continue
		}
		expiresAt := created.AddDate(0, 0, BotLifetimeDays).UTC().Format(jsonx.TimeFormat)
		if _, err := db.Exec("UPDATE bots SET expires_at = ? WHERE id = ?", expiresAt, asString(row["id"])); err != nil {
			return err
		}
	}
	return nil
}

func ensureColumns(db *DB, table string, columns [][2]string) error {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for _, row := range rows {
		existing[asString(row["name"])] = true
	}
	for _, entry := range columns {
		if existing[entry[0]] {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN " + entry[0] + " " + entry[1]); err != nil {
			return err
		}
	}
	return nil
}

// Query runs a read and returns rows as maps.
func (db *DB) Query(query string, args ...any) ([]Row, error) {
	rows, err := db.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result []Row
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		row := Row{}
		for index, column := range columns {
			switch typed := values[index].(type) {
			case []byte:
				row[column] = string(typed)
			default:
				row[column] = typed
			}
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// QueryOne returns the first row or nil.
func (db *DB) QueryOne(query string, args ...any) (Row, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// Count returns a single COUNT(*) value.
func (db *DB) Count(query string, args ...any) (int, error) {
	row, err := db.QueryOne(query, args...)
	if err != nil {
		return 0, err
	}
	if row == nil {
		return 0, nil
	}
	for _, value := range row {
		return asInt(value), nil
	}
	return 0, nil
}

// Tx runs fn in a write transaction.
func (db *DB) Tx(fn func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// --- value conversion helpers ---------------------------------------------

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int64:
		return int(typed)
	case int:
		return typed
	case float64:
		return int(typed)
	case string:
		parsed, _ := strconv.Atoi(typed)
		return parsed
	case []byte:
		parsed, _ := strconv.Atoi(string(typed))
		return parsed
	default:
		return 0
	}
}

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int64:
		return float64(typed)
	case int:
		return float64(typed)
	case string:
		parsed, _ := strconv.ParseFloat(typed, 64)
		return parsed
	default:
		return 0
	}
}

// asBool accepts both raw SQLite values (0/1 int64) and already-mapped Go
// bools. Mapped rows (MapBot/MapProvider) carry real bools, so asInt alone
// would misread a bool true as 0.
func asBool(value any) bool {
	if typed, ok := value.(bool); ok {
		return typed
	}
	return asInt(value) != 0
}

func nullString(row Row, key string) any {
	value, ok := row[key]
	if !ok || value == nil || value == "" {
		return nil
	}
	if text, ok := value.(string); ok {
		return text
	}
	return value
}

func nullInt(row Row, key string) any {
	value, ok := row[key]
	if !ok || value == nil {
		return nil
	}
	return asInt(value)
}

func jsonOrNil(value any) any {
	text := asString(value)
	if text == "" {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return nil
	}
	return decoded
}

// --- domain mappers -------------------------------------------------------

func MapBot(row Row) Row {
	return Row{
		"id":                 row["id"],
		"owner_id":           nullString(row, "owner_id"),
		"owner_username":     nullString(row, "owner_username"),
		"owner_display_name": nullString(row, "owner_display_name"),
		"name":               row["name"],
		"platform":           row["platform"],
		"transport":          row["transport"],
		"enabled":            asBool(row["enabled"]),
		"activity_status":    row["activity_status"],
		"login_status":       row["login_status"],
		"instance_id":        row["instance_id"],
		"startup_progress":   asInt(row["startup_progress"]),
		"startup_stage":      nullString(row, "startup_stage"),
		"ai_enabled":         asBool(defaultValue(row, "ai_enabled", int64(0))),
		"block_mode":         defaultString(row, "block_mode", "none"),
		"block_limit":        asInt(defaultValue(row, "block_limit", int64(0))),
		"plugins_json":       defaultString(row, "plugins_json", "{}"),
		"plugins_revision":   asInt(defaultValue(row, "plugins_revision", int64(0))),
		"feature_flags_json": defaultString(row, "feature_flags_json", "{}"),
		"ai_suite_enabled":   asBool(defaultValue(row, "ai_suite_enabled", int64(0))),
		"active_config_id":   nullString(row, "active_config_id"),
		"identity_conflict":  defaultString(row, "identity_conflict_json", ""),
		"expires_at":         defaultString(row, "expires_at", ""),
		"proxy_id":           defaultString(row, "proxy_id", ""),
		"proxy_label":        defaultString(row, "proxy_label", ""),
		"proxy_status":       defaultString(row, "proxy_status", ""),
		"proxy_country":      defaultString(row, "proxy_country", ""),
		"proxy_error":        defaultString(row, "proxy_error", ""),
		"created_at":         row["created_at"],
		"updated_at":         row["updated_at"],
	}
}

func MapUser(row Row) Row {
	botCount := any(nil)
	if value, ok := row["bot_count"]; ok && value != nil {
		botCount = asInt(value)
	}
	lockLevel := asInt(defaultValue(row, "lock_level", int64(0)))
	lockedUntil := defaultString(row, "locked_until", "")
	locked := lockLevel == 2
	if lockLevel == 1 {
		if until, ok := ParseTime(lockedUntil); ok && time.Now().UTC().Before(until) {
			locked = true
		}
	}
	return Row{
		"id":                   row["id"],
		"username":             row["username"],
		"display_name":         row["display_name"],
		"role":                 row["role"],
		"status":               row["status"],
		"session_version":      asInt(defaultValue(row, "session_version", int64(1))),
		"failed_attempts":      asInt(defaultValue(row, "failed_attempts", int64(0))),
		"lock_level":           lockLevel,
		"lock_count":           asInt(defaultValue(row, "lock_count", int64(0))),
		"locked_until":         lockedUntil,
		"locked":               locked,
		"click_violations":     asInt(defaultValue(row, "click_violations", int64(0))),
		"click_blocked":        asBool(defaultValue(row, "click_blocked", int64(0))),
		"click_blocked_at":     defaultString(row, "click_blocked_at", ""),
		"click_block_reason":   defaultString(row, "click_block_reason", ""),
		"click_last_action":    defaultString(row, "click_last_action", ""),
		"click_last_at":        defaultString(row, "click_last_at", ""),
		"created_at":           row["created_at"],
		"updated_at":           row["updated_at"],
		"last_login_at":        nullString(row, "last_login_at"),
		"bot_count":            botCount,
		"bot_expires_at":       defaultString(row, "bot_expires_at", ""),
		"must_change_password": asBool(defaultValue(row, "must_change_password", int64(0))),
		"deleted_at":           nullString(row, "deleted_at"),
		"parent_id":            defaultString(row, "parent_id", ""),
		"sub_state":            defaultString(row, "sub_state", ""),
		"sub_expires_at":       defaultString(row, "sub_expires_at", ""),
		"permissions_json":     defaultString(row, "permissions_json", ""),
		"sub_limit":            asInt(defaultValue(row, "sub_limit", int64(0))),
		"email":                defaultString(row, "email", ""),
		"email_verified":       asBool(defaultValue(row, "email_verified", int64(0))),
	}
}

func MapConversation(row Row) Row {
	var escalation any
	if value, ok := row["insight_json"]; ok && value != nil {
		if decoded, ok := jsonOrNil(value).(map[string]any); ok {
			escalation = decoded["escalation"]
		}
	}
	return Row{
		"id":                row["id"],
		"bot_id":            row["bot_id"],
		"contact_id":        row["contact_id"],
		"contact_name":      nullString(row, "contact_name"),
		"contact_avatar":    nullString(row, "contact_avatar"),
		"platform":          row["platform"],
		"last_message_at":   nullString(row, "last_message_at"),
		"unread_count":      asInt(row["unread_count"]),
		"state":             row["state"],
		"ai_blocked":        asBool(defaultValue(row, "ai_blocked", int64(0))),
		"chat_blocked":      asBool(defaultValue(row, "chat_blocked", int64(0))),
		"insight_enabled":   asBool(defaultValue(row, "insight_enabled", int64(0))),
		"label_enabled":     asBool(defaultValue(row, "label_enabled", int64(0))),
		"thread_type":       nullString(row, "thread_type"),
		"last_inbound_at":   nullString(row, "last_inbound_at"),
		"window_expires_at": nullString(row, "window_expires_at"),
		"ai_generation":     asInt(row["ai_generation"]),
		"coalesce_deadline": nullString(row, "coalesce_deadline"),
		"escalation":        escalation,
	}
}

func MapMessage(row Row) Row {
	var attempts any
	if value, ok := row["provider_attempts"]; ok {
		attempts = jsonOrNil(value)
	}
	return Row{
		"id":                  row["id"],
		"conversation_id":     row["conversation_id"],
		"direction":           row["direction"],
		"source":              row["source"],
		"content_type":        row["content_type"],
		"body":                nullString(row, "body"),
		"media_ref":           nullString(row, "media_ref"),
		"sender_external_id":  nullString(row, "sender_external_id"),
		"sender_name":         nullString(row, "sender_name"),
		"sender_avatar":       nullString(row, "sender_avatar"),
		"media_preview_ref":   nullString(row, "media_preview_ref"),
		"media_width":         nullInt(row, "media_width"),
		"media_height":        nullInt(row, "media_height"),
		"media_status":        nullString(row, "media_status"),
		"send_status":         nullString(row, "send_status"),
		"send_error_code":     nullString(row, "send_error_code"),
		"send_error_message":  nullString(row, "send_error_message"),
		"provider_used":       nullString(row, "provider_used"),
		"provider_attempts":   attempts,
		"reply_to_message_id": nullString(row, "reply_to_message_id"),
		"quoted_message_id":   nullString(row, "quoted_message_id"),
		"latency_ms":          nullInt(row, "latency_ms"),
		"platform_message_id": nullString(row, "platform_message_id"),
		"hidden_at":           nullString(row, "hidden_at"),
		"revoked_at":          nullString(row, "revoked_at"),
		"reaction_emoji":      nullString(row, "reaction_emoji"),
		"translated_text":     nullString(row, "translated_text"),
		"translated_lang":     nullString(row, "translated_lang"),
		"translated_at":       nullString(row, "translated_at"),
		"translation_visible": asBool(row["translation_visible"]),
		"created_at":          row["created_at"],
		"updated_at":          nullString(row, "updated_at"),
	}
}

func MapProvider(row Row) Row {
	return Row{
		"id":                 row["id"],
		"name":               row["name"],
		"base_url":           nullString(row, "base_url"),
		"model":              nullString(row, "model"),
		"priority":           asInt(row["priority"]),
		"enabled":            asBool(row["enabled"]),
		"builtin":            asBool(row["builtin"]),
		"health_state":       row["health_state"],
		"last_check_at":      nullString(row, "last_check_at"),
		"error_rate":         asFloat(row["error_rate"]),
		"inflight":           asInt(row["inflight"]),
		"has_key":            asBool(row["has_key"]),
		"key_hint":           nullString(row, "key_hint"),
		"circuit_open_until": nullString(row, "circuit_open_until"),
		"failure_count":      asInt(defaultValue(row, "failure_count", int64(0))),
		"last_error_code":    nullString(row, "last_error_code"),
	}
}

func MapProduct(row Row) Row {
	prices := jsonOrNil(defaultValue(row, "prices_json", "[]"))
	if prices == nil {
		prices = []any{}
	}
	images := jsonOrNil(defaultValue(row, "images_json", "[]"))
	if images == nil {
		images = []any{}
	}
	addons := addonIDsOf(defaultValue(row, "addons_json", "[]"))
	return Row{
		"id":          row["id"],
		"bot_id":      row["bot_id"],
		"name":        defaultString(row, "name", ""),
		"code":        defaultString(row, "code", ""),
		"kind":        defaultString(row, "kind", "tour"),
		"description": defaultString(row, "description", ""),
		"prices":      prices,
		"images":      images,
		"addons":      addons,
		"sort_order":  asInt(row["sort_order"]),
		"created_at":  nullString(row, "created_at"),
		"updated_at":  nullString(row, "updated_at"),
	}
}

func MapAccessGrant(row Row) Row {
	scopes := []any{}
	if text := asString(row["scope"]); text != "" {
		for _, item := range strings.Split(text, ",") {
			if item != "" {
				scopes = append(scopes, item)
			}
		}
	}
	return Row{
		"id":              row["id"],
		"bot_id":          nullString(row, "bot_id"),
		"subject":         row["subject"],
		"subject_user_id": nullString(row, "subject_user_id"),
		"scope":           scopes,
		"state":           row["state"],
		"expires_at":      nullString(row, "expires_at"),
		"granted_at":      nullString(row, "granted_at"),
		"granted_by":      nullString(row, "granted_by"),
		"revoked_at":      nullString(row, "revoked_at"),
		"updated_at":      row["updated_at"],
	}
}

func defaultValue(row Row, key string, fallback any) any {
	if value, ok := row[key]; ok && value != nil {
		return value
	}
	return fallback
}

func defaultString(row Row, key, fallback string) string {
	value := asString(row[key])
	if value == "" {
		return fallback
	}
	return value
}

// Now is re-exported for callers that already depend on store.
func Now() string { return jsonx.Now() }

// ParseTime is re-exported for lock checks.
func ParseTime(value string) (time.Time, bool) { return jsonx.ParseTime(value) }

// ErrNotFound is a convenience sentinel.
var ErrNotFound = errors.New("not found")

// migrateMessageReadStatus rebuilds messages for databases created before the
// READ receipt state existed. SQLite cannot alter a CHECK constraint, so the
// table is copied inside one transaction; the unique indexes are recreated
// after the legacy table is dropped.
func (db *DB) migrateMessageReadStatus() error {
	var definition string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='messages'").Scan(&definition); err != nil {
		return err
	}
	if strings.Contains(definition, "'read'") {
		return nil
	}
	rows, err := db.Query("PRAGMA table_info(messages)")
	if err != nil {
		return err
	}
	columns := make([]string, 0, len(rows))
	for _, row := range rows {
		name := asString(row["name"])
		if name != "" {
			columns = append(columns, name)
		}
	}
	if len(columns) == 0 {
		return nil
	}
	quoted := make([]string, len(columns))
	for index, name := range columns {
		quoted[index] = `"` + name + `"`
	}
	columnList := strings.Join(quoted, ", ")
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	statements := []string{
		"ALTER TABLE messages RENAME TO messages_legacy",
		`CREATE TABLE messages (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    direction TEXT NOT NULL CHECK (direction IN ('inbound', 'outbound')),
    source TEXT NOT NULL CHECK (source IN ('contact', 'bot', 'operator')),
    content_type TEXT NOT NULL DEFAULT 'text',
    body TEXT,
    media_ref TEXT,
    media_preview_ref TEXT,
    parts_json TEXT,
    media_status TEXT NOT NULL DEFAULT 'none',
    media_source TEXT,
    media_meta_json TEXT,
    media_width INTEGER,
    media_height INTEGER,
    sender_external_id TEXT,
    sender_name TEXT,
    sender_avatar TEXT,
    send_status TEXT CHECK (
        send_status IS NULL OR send_status IN ('pending', 'sent', 'delivered', 'read', 'failed')
    ),
    send_error_code TEXT,
    send_error_message TEXT,
    provider_used TEXT,
    provider_attempts TEXT,
    reply_to_message_id TEXT,
    quoted_message_id TEXT,
    client_token TEXT,
    latency_ms INTEGER,
    attempt INTEGER NOT NULL DEFAULT 1,
    platform_message_id TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT,
    send_lease_until TEXT,
    hidden_at TEXT,
    revoked_at TEXT,
    reaction_emoji TEXT,
    translated_text TEXT,
    translated_lang TEXT,
    translated_at TEXT,
    translation_visible INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (conversation_id) REFERENCES conversations(id)
)`,
		"INSERT INTO messages (" + columnList + ") SELECT " + columnList + " FROM messages_legacy",
		"DROP TABLE messages_legacy",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_platform_dedup ON messages (conversation_id, platform_message_id) WHERE platform_message_id IS NOT NULL",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_reply_dedup ON messages (reply_to_message_id) WHERE reply_to_message_id IS NOT NULL",
		"CREATE INDEX IF NOT EXISTS idx_messages_conversation_created ON messages (conversation_id, created_at DESC)",
		"CREATE INDEX IF NOT EXISTS idx_messages_send_status ON messages (send_status)",
		"CREATE INDEX IF NOT EXISTS idx_messages_platform_id ON messages (platform_message_id)",
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("messages read migration: %w", err)
		}
	}
	return tx.Commit()
}
