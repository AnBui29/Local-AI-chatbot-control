package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const botConfigSlots = 3

var (
	ErrBotConfigNotFound = errors.New("bot config not found")
	ErrBotConfigBotGone  = errors.New("bot not found")
	ErrBotConfigSlot     = errors.New("invalid bot config slot")
)

// BotConfigSlots is the number of AI profiles every bot owns.
const BotConfigSlots = botConfigSlots

func botConfigID(botID string, slot int) string {
	return botID + "-cfg-" + strconv.Itoa(slot)
}

// EnsureBotConfigs gives every bot the three configuration slots. The first
// slot inherits the bot's current training/plugins so existing bots keep their
// behavior; slots 2 and 3 start empty.
func (db *DB) EnsureBotConfigs(botID string) error {
	bot, err := db.GetBotRaw(botID)
	if err != nil {
		return err
	}
	if bot == nil {
		return ErrBotConfigBotGone
	}
	rows, err := db.Query("SELECT slot FROM bot_configs WHERE bot_id = ?", botID)
	if err != nil {
		return err
	}
	have := make(map[int]bool, len(rows))
	for _, row := range rows {
		have[asInt(row["slot"])] = true
	}
	now := Now()
	for slot := 1; slot <= botConfigSlots; slot++ {
		if have[slot] {
			continue
		}
		persona, knowledge := "", ""
		pluginsJSON := "{}"
		if len(have) == 0 && slot == 1 {
			persona = asString(bot["persona"])
			knowledge = asString(bot["knowledge"])
			pluginsJSON = defaultString(bot, "plugins_json", "{}")
		}
		if _, err := db.Exec("INSERT OR IGNORE INTO bot_configs "+
			"(id, bot_id, slot, name, persona, knowledge, plugins_json, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			botConfigID(botID, slot), botID, slot, fmt.Sprintf("Cấu hình %d", slot),
			persona, knowledge, pluginsJSON, now, now); err != nil {
			return err
		}
	}
	active := asString(bot["active_config_id"])
	if active == "" {
		active = botConfigID(botID, 1)
	}
	// A stale id (for example a bot restored from a backup) falls back to slot 1.
	var exists int
	if err := db.QueryRow("SELECT COUNT(*) FROM bot_configs WHERE id = ? AND bot_id = ?", active, botID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		active = botConfigID(botID, 1)
	}
	if asString(bot["active_config_id"]) != active {
		if _, err := db.Exec("UPDATE bots SET active_config_id = ?, updated_at = ? WHERE id = ?", active, now, botID); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) SeedBotConfigs() error {
	rows, err := db.Query("SELECT id FROM bots WHERE deleted_at IS NULL OR deleted_at = ''")
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := db.EnsureBotConfigs(asString(row["id"])); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) ListBotConfigs(botID string) ([]Row, string, error) {
	if err := db.EnsureBotConfigs(botID); err != nil {
		return nil, "", err
	}
	rows, err := db.Query("SELECT * FROM bot_configs WHERE bot_id = ? ORDER BY slot", botID)
	if err != nil {
		return nil, "", err
	}
	activeRow, err := db.QueryOne("SELECT active_config_id FROM bots WHERE id = ?", botID)
	if err != nil {
		return nil, "", err
	}
	activeID := ""
	if activeRow != nil {
		activeID = asString(activeRow["active_config_id"])
	}
	out := make([]Row, 0, len(rows))
	productCount, err := db.Count("SELECT COUNT(*) AS c FROM bot_products WHERE bot_id = ?", botID)
	if err != nil {
		return nil, "", err
	}
	for _, row := range rows {
		item := Row{
			"id":            row["id"],
			"slot":          asInt(row["slot"]),
			"name":          asString(row["name"]),
			"active":        asString(row["id"]) == activeID,
			"updated_at":    row["updated_at"],
			"product_count": productCount,
		}
		item["persona_preview"] = previewText(asString(row["persona"]), 180)
		item["knowledge_preview"] = previewText(asString(row["knowledge"]), 180)
		plugins := loadJSONObject(row["plugins_json"])
		enabled := 0
		for _, value := range plugins {
			entry, ok := value.(map[string]any)
			if ok && asBool(entry["enabled"]) {
				enabled++
			}
		}
		item["enabled_plugin_count"] = enabled
		item["plugin_count"] = len(plugins)
		out = append(out, item)
	}
	return out, activeID, nil
}

// ListBotTrainingConfigs returns the full training payload of every AI profile,
// including inactive slots. The scenario generator uses it so "all training"
// really means all three profiles, not only the active one.
func (db *DB) ListBotTrainingConfigs(botID string) ([]Row, error) {
	rows, err := db.Query("SELECT id, slot, name, persona, knowledge "+
		"FROM bot_configs WHERE bot_id = ? ORDER BY slot", botID)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, Row{
			"id":        asString(row["id"]),
			"slot":      asInt(row["slot"]),
			"name":      asString(row["name"]),
			"persona":   asString(row["persona"]),
			"knowledge": asString(row["knowledge"]),
		})
	}
	return out, nil
}

func (db *DB) GetBotConfig(botID, configID string) (Row, error) {
	if err := db.EnsureBotConfigs(botID); err != nil {
		return nil, err
	}
	row, err := db.QueryOne("SELECT * FROM bot_configs WHERE id = ? AND bot_id = ?", configID, botID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrBotConfigNotFound
	}
	return row, nil
}

// ActivateBotConfig copies the selected configuration into the bot row. The AI
// worker keeps reading the bot row, so switching is atomic for the next turn.
func (db *DB) ActivateBotConfig(botID, configID string) (Row, error) {
	if err := db.EnsureBotConfigs(botID); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var persona, knowledge, pluginsJSON string
	if err := tx.QueryRow("SELECT persona, knowledge, plugins_json "+
		"FROM bot_configs WHERE id = ? AND bot_id = ?", configID, botID).
		Scan(&persona, &knowledge, &pluginsJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBotConfigNotFound
		}
		return nil, err
	}
	if _, err := tx.Exec("UPDATE bots SET persona = ?, knowledge = ?, "+
		"plugins_json = ?, plugins_revision = plugins_revision + 1, active_config_id = ?, updated_at = ? "+
		"WHERE id = ?", persona, knowledge, pluginsJSON, configID, Now(), botID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.GetBotConfig(botID, configID)
}

func (db *DB) RenameBotConfig(botID, configID, name string) (Row, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 {
		return nil, fmt.Errorf("invalid config name")
	}
	if _, err := db.GetBotConfig(botID, configID); err != nil {
		return nil, err
	}
	if _, err := db.Exec("UPDATE bot_configs SET name = ?, updated_at = ? WHERE id = ? AND bot_id = ?",
		name, Now(), configID, botID); err != nil {
		return nil, err
	}
	return db.GetBotConfig(botID, configID)
}

func (db *DB) activeConfigID(botID string) (string, error) {
	row, err := db.QueryOne("SELECT active_config_id FROM bots WHERE id = ?", botID)
	if err != nil || row == nil {
		return "", err
	}
	return asString(row["active_config_id"]), nil
}

func (db *DB) syncActiveConfigTraining(botID string, persona, knowledge *string) error {
	if persona == nil && knowledge == nil {
		return nil
	}
	if err := db.EnsureBotConfigs(botID); err != nil {
		return err
	}
	active, err := db.activeConfigID(botID)
	if err != nil || active == "" {
		return err
	}
	sets := []string{}
	params := []any{}
	if persona != nil {
		sets = append(sets, "persona = ?")
		params = append(params, *persona)
	}
	if knowledge != nil {
		sets = append(sets, "knowledge = ?")
		params = append(params, *knowledge)
	}
	sets = append(sets, "updated_at = ?")
	params = append(params, Now(), active, botID)
	_, err = db.Exec("UPDATE bot_configs SET "+joinSets(sets)+" WHERE id = ? AND bot_id = ?", params...)
	return err
}

// GetBotConfigBySlot returns the row for one slot (1-based).
func (db *DB) GetBotConfigBySlot(botID string, slot int) (Row, error) {
	if err := db.EnsureBotConfigs(botID); err != nil {
		return nil, err
	}
	return db.QueryOne("SELECT * FROM bot_configs WHERE bot_id = ? AND slot = ?", botID, slot)
}

// ConfigHasData reports whether a config slot carries training or
// plugin settings. Copy overwrites always require an explicit confirmation
// when this is true.
func ConfigHasData(row Row) bool {
	if row == nil {
		return false
	}
	if strings.TrimSpace(asString(row["persona"])) != "" ||
		strings.TrimSpace(asString(row["knowledge"])) != "" {
		return true
	}
	if plugins := loadJSONObject(row["plugins_json"]); len(plugins) > 0 {
		for _, value := range plugins {
			entry, ok := value.(map[string]any)
			if !ok {
				continue
			}
			if enabled, ok := entry["enabled"].(bool); ok && enabled {
				return true
			}
			if config, ok := entry["config"].(map[string]any); ok && len(config) > 0 {
				return true
			}
		}
	}
	return false
}

func configCopyName(source Row, copyName bool) string {
	if copyName {
		return asString(source["name"])
	}
	return ""
}

// CopyBotConfig overwrites one target slot with a copy of a source config. The
// copy includes training and non-secret plugin settings; secrets are copied by
// the API layer because they live in the DPAPI store. Products are bot-wide,
// so they are intentionally not copied per config slot.
func (db *DB) CopyBotConfig(sourceBotID, sourceConfigID, targetBotID string, targetSlot int, copyName bool) (Row, error) {
	if targetSlot < 1 || targetSlot > botConfigSlots {
		return nil, ErrBotConfigSlot
	}
	if err := db.EnsureBotConfigs(sourceBotID); err != nil {
		return nil, err
	}
	if err := db.EnsureBotConfigs(targetBotID); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	source, err := configTxRow(tx, sourceBotID, "id = ?", sourceConfigID)
	if err != nil {
		return nil, err
	}
	if source == nil {
		return nil, ErrBotConfigNotFound
	}
	target, err := configTxRow(tx, targetBotID, "slot = ?", targetSlot)
	if err != nil {
		return nil, err
	}
	if target == nil {
		target = Row{"id": botConfigID(targetBotID, targetSlot), "bot_id": targetBotID, "slot": targetSlot}
		if _, err := tx.Exec("INSERT INTO bot_configs "+
			"(id, bot_id, slot, name, persona, knowledge, plugins_json, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, '', '', '{}', ?, ?)",
			target["id"], targetBotID, targetSlot, fmt.Sprintf("Cấu hình %d", targetSlot), Now(), Now()); err != nil {
			return nil, err
		}
	}
	if err := writeConfigTx(tx, targetBotID, target, source, copyName); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.GetBotConfig(targetBotID, asString(target["id"]))
}

// CopyAllBotConfigs maps slot 1->1, 2->2, 3->3 and keeps the target bot's
// active slot unchanged. If that active slot was overwritten, the bot row is
// mirrored so the running AI uses the new content from the next turn.
func (db *DB) CopyAllBotConfigs(sourceBotID, targetBotID string, copyNames bool) ([]Row, error) {
	if err := db.EnsureBotConfigs(sourceBotID); err != nil {
		return nil, err
	}
	if err := db.EnsureBotConfigs(targetBotID); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	sources := map[int]Row{}
	for slot := 1; slot <= botConfigSlots; slot++ {
		row, err := configTxRow(tx, sourceBotID, "slot = ?", slot)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, ErrBotConfigNotFound
		}
		sources[slot] = row
	}
	for slot := 1; slot <= botConfigSlots; slot++ {
		target, err := configTxRow(tx, targetBotID, "slot = ?", slot)
		if err != nil {
			return nil, err
		}
		if target == nil {
			target = Row{"id": botConfigID(targetBotID, slot), "bot_id": targetBotID, "slot": slot}
			if _, err := tx.Exec("INSERT INTO bot_configs "+
				"(id, bot_id, slot, name, persona, knowledge, plugins_json, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, '', '', '{}', ?, ?)",
				target["id"], targetBotID, slot, fmt.Sprintf("Cấu hình %d", slot), Now(), Now()); err != nil {
				return nil, err
			}
		}
		if err := writeConfigTx(tx, targetBotID, target, sources[slot], copyNames); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.ListBotConfigRows(targetBotID)
}

// ListBotConfigRows returns the raw rows ordered by slot.
func (db *DB) ListBotConfigRows(botID string) ([]Row, error) {
	return db.Query("SELECT * FROM bot_configs WHERE bot_id = ? ORDER BY slot", botID)
}

func configTxRow(tx *sql.Tx, botID, condition string, value any) (Row, error) {
	rows, err := tx.Query("SELECT * FROM bot_configs WHERE bot_id = ? AND "+condition, botID, value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if !rows.Next() {
		return nil, rows.Err()
	}
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	if err := rows.Scan(pointers...); err != nil {
		return nil, err
	}
	row := Row{}
	for i, column := range columns {
		row[column] = values[i]
	}
	return row, nil
}

func writeConfigTx(tx *sql.Tx, targetBotID string, target, source Row, copyName bool) error {
	name := asString(target["name"])
	if copyName {
		name = asString(source["name"])
	}
	if _, err := tx.Exec("UPDATE bot_configs SET name = ?, persona = ?, knowledge = ?, "+
		"plugins_json = ?, updated_at = ? WHERE id = ? AND bot_id = ?",
		name, asString(source["persona"]), asString(source["knowledge"]),
		defaultString(source, "plugins_json", "{}"),
		Now(), asString(target["id"]), targetBotID); err != nil {
		return err
	}
	return mirrorConfigToBotTx(tx, targetBotID, asString(target["id"]))
}

// mirrorConfigToBotTx refreshes the bots mirror when the overwritten slot is
// the active one, so the AI worker reads the new content next turn.
func mirrorConfigToBotTx(tx *sql.Tx, botID, configID string) error {
	var active string
	if err := tx.QueryRow("SELECT COALESCE(active_config_id, '') FROM bots WHERE id = ?", botID).Scan(&active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if active != configID {
		return nil
	}
	var persona, knowledge, pluginsJSON string
	if err := tx.QueryRow("SELECT persona, knowledge, plugins_json "+
		"FROM bot_configs WHERE id = ? AND bot_id = ?", configID, botID).
		Scan(&persona, &knowledge, &pluginsJSON); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE bots SET persona = ?, knowledge = ?, "+
		"plugins_json = ?, plugins_revision = plugins_revision + 1, updated_at = ? WHERE id = ?",
		persona, knowledge, pluginsJSON, Now(), botID)
	return err
}

func previewText(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	if len([]rune(value)) <= limit {
		return value
	}
	return string([]rune(value)[:limit]) + "…"
}
