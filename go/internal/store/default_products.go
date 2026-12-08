package store

import (
	"database/sql"
	"strings"

	"botcontrolplane/internal/jsonx"
)

const defaultAnBQProductsMigration = 2

type defaultProductExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// SeedDefaultAnBQProducts inserts the standard AnBQ plan and token catalogue
// into a bot that has no products yet.
func (db *DB) SeedDefaultAnBQProducts(botID string) error {
	count, err := db.Count("SELECT COUNT(*) AS c FROM bot_products WHERE bot_id = ?", botID)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	return insertDefaultAnBQProducts(db, botID)
}

func insertDefaultAnBQProducts(exec defaultProductExecer, botID string) error {
	now := Now()
	for index, product := range DefaultAnBQProducts {
		prices, err := marshalJSON(product.Prices)
		if err != nil {
			return err
		}
		images, err := marshalJSON([]any{})
		if err != nil {
			return err
		}
		addons, err := marshalJSON([]string{})
		if err != nil {
			return err
		}
		sortOrder := product.SortOrder
		if sortOrder == 0 {
			sortOrder = index + 1
		}
		if _, err := exec.Exec("INSERT INTO bot_products (id, bot_id, name, code, kind, description, "+
			"prices_json, images_json, addons_json, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			jsonx.NewID("pr"), botID, product.Name, product.Code, product.Kind, product.Description,
			prices, images, addons, sortOrder, now, now); err != nil {
			return err
		}
	}
	return nil
}

// migrateDefaultAnBQProducts backfills the standard catalogue for existing
// bots that still use the built-in AnBQ training and have no products.
func (db *DB) migrateDefaultAnBQProducts() error {
	var applied int
	if err := db.QueryRow("SELECT COUNT(*) FROM go_schema_migrations WHERE version = ?", defaultAnBQProductsMigration).Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("SELECT id, knowledge FROM bots WHERE deleted_at IS NULL OR deleted_at = ''")
	if err != nil {
		return err
	}
	var candidates []string
	for rows.Next() {
		var id, knowledge string
		if err := rows.Scan(&id, &knowledge); err != nil {
			rows.Close()
			return err
		}
		if strings.Contains(knowledge, "# ANBQ AI CHATBOT") {
			candidates = append(candidates, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, botID := range candidates {
		var count int
		if err := tx.QueryRow("SELECT COUNT(*) FROM bot_products WHERE bot_id = ?", botID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		if err := insertDefaultAnBQProducts(tx, botID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO go_schema_migrations (version, applied_at) VALUES (?, ?)", defaultAnBQProductsMigration, Now()); err != nil {
		return err
	}
	return tx.Commit()
}
