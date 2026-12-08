package store

import (
	"encoding/json"
	"strings"

	"botcontrolplane/internal/jsonx"
)

var ProductKinds = map[string]bool{"tour": true, "service": true, "room": true, "vehicle": true}
var ConversationStates = map[string]bool{"open": true, "processing": true, "needs_reply": true, "replied": true}

func (db *DB) ListBotProducts(botID string) ([]Row, error) {
	rows, err := db.Query("SELECT * FROM bot_products WHERE bot_id = ? ORDER BY sort_order ASC, created_at ASC", botID)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapProduct(row))
	}
	return out, nil
}

func (db *DB) GetBotProduct(productID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM bot_products WHERE id = ?", productID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapProduct(row), nil
}

type ProductParams struct {
	Name        string
	Code        string
	Kind        string
	Description string
	Prices      []any
	Images      []any
	Addons      []string
	SortOrder   int
}

func (db *DB) CreateBotProduct(botID string, params ProductParams) (Row, error) {
	if !ProductKinds[params.Kind] {
		params.Kind = "tour"
	}
	if params.Prices == nil {
		params.Prices = []any{}
	}
	if params.Images == nil {
		params.Images = []any{}
	}
	now := Now()
	productID := jsonx.NewID("pr")
	prices, err := marshalJSON(params.Prices)
	if err != nil {
		return nil, err
	}
	images, err := marshalJSON(params.Images)
	if err != nil {
		return nil, err
	}
	addons, err := marshalJSON(normalizeAddonIDs(params.Addons))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("INSERT INTO bot_products (id, bot_id, name, code, kind, description, "+
		"prices_json, images_json, addons_json, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		productID, botID, params.Name, params.Code, params.Kind, params.Description,
		prices, images, addons, params.SortOrder, now, now); err != nil {
		return nil, err
	}
	return db.GetBotProduct(productID)
}

type ProductPatch struct {
	Name        *string
	Code        *string
	Kind        *string
	Description *string
	Prices      *[]any
	Images      *[]any
	Addons      *[]string
	SortOrder   *int
}

func (db *DB) UpdateBotProduct(productID string, patch ProductPatch) (Row, error) {
	sets := []string{}
	params := []any{}
	if patch.Name != nil {
		sets = append(sets, "name = ?")
		params = append(params, *patch.Name)
	}
	if patch.Code != nil {
		sets = append(sets, "code = ?")
		params = append(params, *patch.Code)
	}
	if patch.Kind != nil {
		kind := *patch.Kind
		if !ProductKinds[kind] {
			kind = "tour"
		}
		sets = append(sets, "kind = ?")
		params = append(params, kind)
	}
	if patch.Description != nil {
		sets = append(sets, "description = ?")
		params = append(params, *patch.Description)
	}
	if patch.SortOrder != nil {
		sets = append(sets, "sort_order = ?")
		params = append(params, *patch.SortOrder)
	}
	if patch.Prices != nil {
		encoded, err := marshalJSON(patch.Prices)
		if err != nil {
			return nil, err
		}
		sets = append(sets, "prices_json = ?")
		params = append(params, encoded)
	}
	if patch.Images != nil {
		encoded, err := marshalJSON(patch.Images)
		if err != nil {
			return nil, err
		}
		sets = append(sets, "images_json = ?")
		params = append(params, encoded)
	}
	if patch.Addons != nil {
		encoded, err := marshalJSON(normalizeAddonIDs(*patch.Addons))
		if err != nil {
			return nil, err
		}
		sets = append(sets, "addons_json = ?")
		params = append(params, encoded)
	}
	if len(sets) == 0 {
		return db.GetBotProduct(productID)
	}
	sets = append(sets, "updated_at = ?")
	params = append(params, Now(), productID)
	if _, err := db.Exec("UPDATE bot_products SET "+joinSets(sets)+" WHERE id = ?", params...); err != nil {
		return nil, err
	}
	return db.GetBotProduct(productID)
}

func (db *DB) DeleteBotProduct(productID string) (bool, error) {
	row, err := db.QueryOne("SELECT id, bot_id FROM bot_products WHERE id = ?", productID)
	if err != nil || row == nil {
		return false, err
	}
	_, err = db.Exec("DELETE FROM bot_products WHERE id = ?", productID)
	if err != nil {
		return false, err
	}
	if err := db.stripAddonReferences(jsonx.AsString(row["bot_id"]), productID); err != nil {
		return true, err
	}
	return true, nil
}

// stripAddonReferences removes a deleted product from every other product's
// optional add-on list so quotes never point at a missing catalog item.
func (db *DB) stripAddonReferences(botID, productID string) error {
	rows, err := db.Query("SELECT id, addons_json FROM bot_products WHERE bot_id = ?", botID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		addons := addonIDsOf(row["addons_json"])
		kept := make([]string, 0, len(addons))
		for _, id := range addons {
			if id != productID {
				kept = append(kept, id)
			}
		}
		if len(kept) == len(addons) {
			continue
		}
		payload, err := marshalJSON(kept)
		if err != nil {
			return err
		}
		if _, err := db.Exec("UPDATE bot_products SET addons_json = ?, updated_at = ? WHERE id = ?",
			payload, Now(), jsonx.AsString(row["id"])); err != nil {
			return err
		}
	}
	return nil
}

func addonIDsOf(value any) []string {
	var raw []any
	_ = json.Unmarshal([]byte(jsonx.AsString(value)), &raw)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(jsonx.AsString(item))
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

func normalizeAddonIDs(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
