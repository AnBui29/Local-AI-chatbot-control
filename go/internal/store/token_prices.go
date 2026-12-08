package store

import (
	"database/sql"
	"fmt"
	"math"
	"sort"

	"botcontrolplane/internal/jsonx"
)

// TokenPrices returns the explicit admin overrides. Codes without a row keep
// their built-in default in internal/features/pricing.go.
func (db *DB) TokenPrices() (map[string]float64, error) {
	rows, err := db.Query("SELECT code, price FROM token_prices")
	if err != nil {
		return nil, err
	}
	prices := make(map[string]float64, len(rows))
	for _, row := range rows {
		code := asString(row["code"])
		if code == "" {
			continue
		}
		prices[code] = asFloat(row["price"])
	}
	return prices, nil
}

// SetTokenPrices replaces every override atomically. An empty map restores the
// built-in defaults. Prices are stored with three decimal places, matching the
// token ledger's precision.
func (db *DB) SetTokenPrices(prices map[string]float64) error {
	for code, price := range prices {
		if code == "" {
			return fmt.Errorf("token price code is empty")
		}
		if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 || price > 100 {
			return fmt.Errorf("token price for %s is out of range", code)
		}
	}
	keys := make([]string, 0, len(prices))
	for code := range prices {
		keys = append(keys, code)
	}
	sort.Strings(keys)
	now := jsonx.Now()
	return db.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM token_prices"); err != nil {
			return err
		}
		for _, code := range keys {
			price := math.Round(prices[code]*1000) / 1000
			if _, err := tx.Exec("INSERT INTO token_prices (code, price, updated_at) VALUES (?, ?, ?)",
				code, price, now); err != nil {
				return err
			}
		}
		return nil
	})
}
