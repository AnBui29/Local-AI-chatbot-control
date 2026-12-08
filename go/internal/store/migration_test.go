package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// A database created before READ receipts existed must be rebuilt without
// losing rows, otherwise every read receipt fails the old CHECK constraint.
func TestMigrateServicePricesToProducts(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b1', 'Bot 1', 'whatsapp', 'gowa', 1, 'running', 'connected', 'bot-1', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if _, err := db.Exec("UPDATE bots SET service_prices_json = ? WHERE id = 'b1'",
		`[{"name":"Easy Rider","code":"easy_rider","kind":"service","prices":[{"label":"","price":33,"unit":"1","currency":"USD"}]}]`); err != nil {
		t.Fatalf("seed bot service prices: %v", err)
	}
	if err := db.EnsureBotConfigs("b1"); err != nil {
		t.Fatalf("ensure bot configs: %v", err)
	}
	if _, err := db.Exec("UPDATE bot_configs SET service_prices_json = ? WHERE bot_id = 'b1' AND slot = 1",
		`[{"name":"Dorm","kind":"room","prices":[{"label":"","price":10,"unit":"1","currency":"USD"}]}]`); err != nil {
		t.Fatalf("seed config service prices: %v", err)
	}
	if err := db.migrateServicePricesToProducts(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	products, err := db.ListBotProducts("b1")
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	if len(products) != 2 {
		t.Fatalf("products = %d, want 2", len(products))
	}
	byName := map[string]Row{}
	for _, product := range products {
		byName[asString(product["name"])] = product
	}
	easy := byName["Easy Rider"]
	if easy == nil || asString(easy["kind"]) != "service" || asString(easy["code"]) != "easy_rider" {
		t.Fatalf("Easy Rider = %#v", easy)
	}
	dorm := byName["Dorm"]
	if dorm == nil || asString(dorm["kind"]) != "service" || asString(dorm["code"]) != "dorm" {
		t.Fatalf("Dorm = %#v", dorm)
	}
	// A second boot must not duplicate rows and must leave the legacy columns
	// empty so the prompt never sees the old list again.
	if err := db.migrateServicePricesToProducts(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	products, _ = db.ListBotProducts("b1")
	if len(products) != 2 {
		t.Fatalf("products after second migration = %d, want 2", len(products))
	}
	botRow, _ := db.QueryOne("SELECT service_prices_json FROM bots WHERE id = 'b1'")
	if asString(botRow["service_prices_json"]) != "[]" {
		t.Fatalf("bot service_prices_json = %v, want []", botRow["service_prices_json"])
	}
	cfgRow, _ := db.QueryOne("SELECT service_prices_json FROM bot_configs WHERE bot_id = 'b1' AND slot = 1")
	if asString(cfgRow["service_prices_json"]) != "[]" {
		t.Fatalf("config service_prices_json = %v, want []", cfgRow["service_prices_json"])
	}
}

func TestOpenBackfillsLegacyPaymentRequestCodes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-payreq.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE payment_requests (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			display_name TEXT NOT NULL DEFAULT '',
			tokens INTEGER NOT NULL DEFAULT 0,
			amount_vnd INTEGER NOT NULL DEFAULT 0,
			amount_usd REAL NOT NULL DEFAULT 0,
			method TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL,
			reviewed_at TEXT NOT NULL DEFAULT '',
			reviewed_by TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO payment_requests (id, user_id, username, tokens, amount_vnd, amount_usd, method, status, created_at)
		 VALUES ('payreq_old', 'u_plain', 'plain', 2000, 200000, 8, 'bank', 'approved', '2026-10-20T00:00:00Z')`,
	}
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			raw.Close()
			t.Fatal(err)
		}
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	row, err := db.QueryOne("SELECT code FROM payment_requests WHERE id = 'payreq_old'")
	if err != nil || row == nil {
		t.Fatalf("legacy payment request lost: %v", err)
	}
	if code := asString(row["code"]); len(code) != len("NAP-0000-0000") || code[:4] != "NAP-" {
		t.Fatalf("backfilled code = %q", code)
	}
}

func TestOpenMigratesMessageReadConstraint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE conversations (id TEXT PRIMARY KEY, bot_id TEXT, contact_id TEXT, platform TEXT, last_message_at TEXT, state TEXT)`,
		`INSERT INTO conversations (id, bot_id, contact_id, platform) VALUES ('c1', 'b1', 'u1', 'zalo')`,
		`CREATE TABLE messages (
			id TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL,
			direction TEXT NOT NULL CHECK (direction IN ('inbound', 'outbound')),
			source TEXT NOT NULL CHECK (source IN ('contact', 'bot', 'operator')),
			content_type TEXT NOT NULL DEFAULT 'text',
			body TEXT,
			media_ref TEXT,
			media_preview_ref TEXT,
			send_status TEXT CHECK (send_status IS NULL OR send_status IN ('pending', 'sent', 'delivered', 'failed')),
			send_error_code TEXT,
			send_error_message TEXT,
			provider_used TEXT,
			provider_attempts TEXT,
			reply_to_message_id TEXT,
			client_token TEXT,
			latency_ms INTEGER,
			attempt INTEGER NOT NULL DEFAULT 1,
			platform_message_id TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT,
			FOREIGN KEY (conversation_id) REFERENCES conversations(id)
		)`,
		`INSERT INTO messages (id, conversation_id, direction, source, send_status, created_at)
		 VALUES ('m_old', 'c1', 'outbound', 'bot', 'sent', '2026-10-20T00:00:00Z')`,
	}
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			raw.Close()
			t.Fatal(err)
		}
	}
	raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	row, err := db.QueryOne("SELECT id, send_status FROM messages WHERE id = 'm_old'")
	if err != nil || row == nil || asString(row["send_status"]) != "sent" {
		t.Fatalf("legacy row lost: %#v/%v", row, err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, send_status, created_at) " +
		"VALUES ('m_new', 'c1', 'outbound', 'bot', 'sent', '2026-10-20T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	won, err := db.MarkMessageDelivered("m_new", "read")
	if err != nil || !won {
		t.Fatalf("read update = %v/%v", won, err)
	}
	row, _ = db.QueryOne("SELECT send_status FROM messages WHERE id = 'm_new'")
	if asString(row["send_status"]) != "read" {
		t.Fatalf("send_status = %v, want read", row["send_status"])
	}
}
