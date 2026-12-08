package store

import (
	"strings"
	"testing"
)

func TestDefaultAnBQProductsHavePrices(t *testing.T) {
	if len(DefaultAnBQProducts) == 0 {
		t.Fatal("DefaultAnBQProducts is empty")
	}
	for _, product := range DefaultAnBQProducts {
		if strings.TrimSpace(product.Name) == "" || strings.TrimSpace(product.Code) == "" {
			t.Fatalf("product missing name/code: %#v", product)
		}
		if product.Kind != "service" {
			t.Fatalf("product %q kind = %q, want service", product.Name, product.Kind)
		}
		if len(product.Prices) == 0 {
			t.Fatalf("product %q has no prices", product.Name)
		}
		price, ok := product.Prices[0].(map[string]any)
		if !ok {
			t.Fatalf("product %q price has wrong type: %#v", product.Name, product.Prices[0])
		}
		if asString(price["currency"]) != "VND" {
			t.Fatalf("product %q currency = %q, want VND", product.Name, asString(price["currency"]))
		}
		if asInt(price["price"]) <= 0 {
			t.Fatalf("product %q price = %v, want > 0", product.Name, price["price"])
		}
	}
}

func TestSeedDefaultAnBQProductsOnlyWhenEmpty(t *testing.T) {
	db := newStoreTestDB(t)
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
		"instance_id, auth_dir, persona, knowledge, created_at, updated_at) "+
		"VALUES ('b_seed', 'Bot seed', 'zalo', 'zca-js', 0, 'disabled', 'logged_out', 'bot-seed', 'auth', ?, ?, ?, ?)",
		DefaultTrainingPersona, DefaultTrainingKnowledge, now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	if err := db.SeedDefaultAnBQProducts("b_seed"); err != nil {
		t.Fatalf("SeedDefaultAnBQProducts: %v", err)
	}
	products, err := db.ListBotProducts("b_seed")
	if err != nil {
		t.Fatalf("ListBotProducts: %v", err)
	}
	if len(products) != len(DefaultAnBQProducts) {
		t.Fatalf("product count = %d, want %d", len(products), len(DefaultAnBQProducts))
	}
	if err := db.SeedDefaultAnBQProducts("b_seed"); err != nil {
		t.Fatalf("second SeedDefaultAnBQProducts: %v", err)
	}
	products, err = db.ListBotProducts("b_seed")
	if err != nil {
		t.Fatalf("ListBotProducts after second seed: %v", err)
	}
	if len(products) != len(DefaultAnBQProducts) {
		t.Fatalf("product count after second seed = %d, want %d", len(products), len(DefaultAnBQProducts))
	}
}

func TestMigrateDefaultAnBQProductsBackfillsDefaultBots(t *testing.T) {
	db := newStoreTestDB(t)
	if _, err := db.Exec("DELETE FROM go_schema_migrations WHERE version = ?", defaultAnBQProductsMigration); err != nil {
		t.Fatalf("reset migration: %v", err)
	}
	now := Now()
	insertBot := func(id, knowledge string) {
		t.Helper()
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, login_status, "+
			"instance_id, auth_dir, persona, knowledge, created_at, updated_at) "+
			"VALUES (?, ?, 'zalo', 'zca-js', 0, 'disabled', 'logged_out', ?, 'auth', ?, ?, ?, ?)",
			id, id, "bot-"+id, DefaultTrainingPersona, knowledge, now, now); err != nil {
			t.Fatalf("insert bot %s: %v", id, err)
		}
	}
	insertBot("b_default", DefaultTrainingKnowledge)
	insertBot("b_custom", "Doanh nghiệp du lịch Hà Giang.")
	insertBot("b_hasproduct", DefaultTrainingKnowledge)
	if _, err := db.CreateBotProduct("b_hasproduct", ProductParams{
		Name: "Sản phẩm riêng", Kind: "service",
		Prices: []any{map[string]any{"label": "Giá", "price": 100000, "unit": "lần", "currency": "VND"}},
	}); err != nil {
		t.Fatalf("create custom product: %v", err)
	}
	if err := db.migrateDefaultAnBQProducts(); err != nil {
		t.Fatalf("migrateDefaultAnBQProducts: %v", err)
	}
	countProducts := func(botID string) int {
		t.Helper()
		products, err := db.ListBotProducts(botID)
		if err != nil {
			t.Fatalf("ListBotProducts %s: %v", botID, err)
		}
		return len(products)
	}
	if got := countProducts("b_default"); got != len(DefaultAnBQProducts) {
		t.Fatalf("default bot products = %d, want %d", got, len(DefaultAnBQProducts))
	}
	if got := countProducts("b_custom"); got != 0 {
		t.Fatalf("custom bot products = %d, want 0", got)
	}
	if got := countProducts("b_hasproduct"); got != 1 {
		t.Fatalf("bot with own product count = %d, want 1", got)
	}
	var applied int
	if err := db.QueryRow("SELECT COUNT(*) FROM go_schema_migrations WHERE version = ?", defaultAnBQProductsMigration).Scan(&applied); err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if applied != 1 {
		t.Fatalf("migration rows = %d, want 1", applied)
	}
	if err := db.migrateDefaultAnBQProducts(); err != nil {
		t.Fatalf("second migrateDefaultAnBQProducts: %v", err)
	}
	if got := countProducts("b_default"); got != len(DefaultAnBQProducts) {
		t.Fatalf("default bot products after second migration = %d, want %d", got, len(DefaultAnBQProducts))
	}
}
