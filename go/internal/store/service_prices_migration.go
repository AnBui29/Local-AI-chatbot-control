package store

import (
	"strings"
	"unicode"

	"botcontrolplane/internal/jsonx"
)

// migrateServicePricesToProducts converts legacy service_prices_json rows on
// bots and bot_configs into bot_products rows with kind=service. The migration
// is idempotent: it only inserts items that do not match an existing product
// name and clears both legacy columns afterwards.
func (db *DB) migrateServicePricesToProducts() error {
	bots, err := db.Query("SELECT id FROM bots")
	if err != nil {
		return err
	}
	for _, bot := range bots {
		botID := jsonx.AsString(bot["id"])
		items := make([]any, 0)
		botRow, err := db.QueryOne("SELECT service_prices_json FROM bots WHERE id = ?", botID)
		if err != nil {
			return err
		}
		if botRow != nil {
			items = append(items, loadJSONList(botRow["service_prices_json"])...)
		}
		configs, err := db.Query("SELECT service_prices_json FROM bot_configs WHERE bot_id = ?", botID)
		if err != nil {
			return err
		}
		for _, cfg := range configs {
			items = append(items, loadJSONList(cfg["service_prices_json"])...)
		}
		if len(items) == 0 {
			continue
		}
		if err := db.migrateBotServicePrices(botID, items); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) migrateBotServicePrices(botID string, items []any) error {
	// Fetch existing products to avoid duplicates and to determine sort_order.
	existing, err := db.ListBotProducts(botID)
	if err != nil {
		return err
	}
	maxSort := 0
	existingNames := map[string]bool{}
	for _, p := range existing {
		if sort := asInt(p["sort_order"]); sort > maxSort {
			maxSort = sort
		}
		existingNames[strings.ToLower(strings.TrimSpace(jsonx.AsString(p["name"])))] = true
	}
	now := Now()
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(jsonx.AsString(obj["name"]))
		if name == "" {
			continue
		}
		// Skip if a product with this name already exists.
		if existingNames[strings.ToLower(name)] {
			continue
		}
		code := strings.TrimSpace(jsonx.AsString(obj["code"]))
		if code == "" {
			code = generateServiceCode(name)
		}
		// Every legacy service-price row becomes a service product in the
		// single catalogue, regardless of the old room/vehicle kind.
		kind := "service"
		description := strings.TrimSpace(jsonx.AsString(obj["description"]))
		prices := obj["prices"]
		if prices == nil {
			prices = []any{}
		}
		images := obj["images"]
		if images == nil {
			images = []any{}
		}
		pricesJSON, err := marshalJSON(prices)
		if err != nil {
			return err
		}
		imagesJSON, err := marshalJSON(images)
		if err != nil {
			return err
		}
		maxSort++
		productID := jsonx.NewID("pr")
		if _, err := db.Exec("INSERT INTO bot_products (id, bot_id, name, code, kind, description, "+
			"prices_json, images_json, addons_json, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '[]', ?, ?, ?)",
			productID, botID, name, code, kind, description, pricesJSON, imagesJSON, maxSort, now, now); err != nil {
			return err
		}
		existingNames[strings.ToLower(name)] = true
	}
	// Clear the bot's service_prices_json.
	if _, err := db.Exec("UPDATE bots SET service_prices_json = '[]', updated_at = ? WHERE id = ?", now, botID); err != nil {
		return err
	}
	// Clear all configs for this bot.
	if _, err := db.Exec("UPDATE bot_configs SET service_prices_json = '[]', updated_at = ? WHERE bot_id = ?", now, botID); err != nil {
		return err
	}
	return nil
}

// generateServiceCode creates a URL-friendly code from a service name.
// It lowercases, replaces non-alphanumeric chars with hyphens, and truncates.
func generateServiceCode(name string) string {
	var builder strings.Builder
	prevHyphen := false
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
			prevHyphen = false
		} else if !prevHyphen && builder.Len() > 0 {
			builder.WriteRune('-')
			prevHyphen = true
		}
	}
	code := strings.Trim(builder.String(), "-")
	if len(code) > 40 {
		code = code[:40]
		code = strings.TrimRight(code, "-")
	}
	if code == "" {
		code = "service"
	}
	return code
}
