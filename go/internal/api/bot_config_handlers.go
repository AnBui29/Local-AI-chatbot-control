package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

func (a *App) listBotConfigs(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	items, activeID, err := a.DB.ListBotConfigs(botID)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigBotGone) {
			return apierr.Raise("BOT_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"updated_at":       jsonx.Now(),
		"active_config_id": activeID,
		"items":            items,
	})
}

func (a *App) activateBotConfig(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	configID := c.Param("config_id")
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	config, err := a.DB.ActivateBotConfig(botID, configID)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	a.audit("bot.config_activated", asString(c.Raw["username"])+" chuyển bot "+asString(bot["name"])+
		" sang "+asString(config["name"])+".", botID)
	a.Hub.Publish("bot.config_changed", &botID, "info", map[string]any{
		"bot_id":           botID,
		"config_id":        configID,
		"active_config_id": configID,
		"action":           "activated",
	})
	return c.respond(map[string]any{
		"updated_at":       jsonx.Now(),
		"config_id":        configID,
		"active_config_id": configID,
	})
}

func (a *App) renameBotConfig(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	configID := c.Param("config_id")
	name := strings.TrimSpace(firstString(c.Body(), "name"))
	if name == "" || len([]rune(name)) > 60 {
		return apierr.Raise("BOT_CONFIG_NAME_INVALID", nil)
	}
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	config, err := a.DB.RenameBotConfig(botID, configID, name)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	a.audit("bot.config_renamed", asString(c.Raw["username"])+" đổi tên cấu hình bot "+
		asString(bot["name"])+" thành "+name+".", botID)
	a.Hub.Publish("bot.config_changed", &botID, "info", map[string]any{
		"bot_id":    botID,
		"config_id": configID,
		"action":    "renamed",
		"name":      name,
	})
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"config_id":  configID,
		"name":       asString(config["name"]),
	})
}

// --- copy config between bots of the same owner ---------------------------

func (a *App) configCopyPair(c *Ctx, sourceBotID, targetBotID string) (store.Row, store.Row, *apierr.Error) {
	sourceBotID = strings.TrimSpace(sourceBotID)
	targetBotID = strings.TrimSpace(targetBotID)
	if sourceBotID == "" || targetBotID == "" {
		return nil, nil, apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "target_bot_id"})
	}
	sourceBot, apiErr := a.requireBotAccess(c.User, sourceBotID)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	targetBot, apiErr := a.requireBotAccess(c.User, targetBotID)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	if asString(sourceBot["owner_id"]) != asString(targetBot["owner_id"]) {
		return nil, nil, apierr.Raise("CONFIG_COPY_OWNER_MISMATCH", nil)
	}
	return sourceBot, targetBot, nil
}

func configCopySlot(value any) (int, *apierr.Error) {
	slot := asInt(value)
	if slot < 1 || slot > store.BotConfigSlots {
		return 0, apierr.Raise("VALIDATION_CONFIG_SLOT", nil)
	}
	return slot, nil
}

func configCopyTargetInfo(row store.Row) map[string]any {
	if row == nil {
		return map[string]any{"slot": 0, "name": "", "has_data": false}
	}
	return map[string]any{
		"slot":     asInt(row["slot"]),
		"name":     asString(row["name"]),
		"has_data": store.ConfigHasData(row),
	}
}

func configCopyFields() []string {
	return []string{"persona", "knowledge", "plugins"}
}

func (a *App) previewBotConfigCopy(c *Ctx) *apierr.Error {
	sourceBotID := c.Param("bot_id")
	configID := c.Param("config_id")
	targetBotID := c.Query("target_bot_id")
	if _, _, apiErr := a.configCopyPair(c, sourceBotID, targetBotID); apiErr != nil {
		return apiErr
	}
	slot, apiErr := configCopySlot(c.Query("target_slot"))
	if apiErr != nil {
		return apiErr
	}
	source, err := a.DB.GetBotConfig(sourceBotID, configID)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	target, err := a.DB.GetBotConfigBySlot(targetBotID, slot)
	if err != nil {
		return apierr.Unexpected(err)
	}
	targetInfo := configCopyTargetInfo(target)
	sameTarget := sourceBotID == targetBotID && asInt(source["slot"]) == slot
	return c.respond(map[string]any{
		"source": map[string]any{
			"bot_id":    sourceBotID,
			"config_id": configID,
			"slot":      asInt(source["slot"]),
			"name":      asString(source["name"]),
		},
		"target": map[string]any{
			"bot_id":   targetBotID,
			"slot":     slot,
			"name":     targetInfo["name"],
			"has_data": targetInfo["has_data"],
		},
		"overwrite_required": targetInfo["has_data"] == true && !sameTarget,
		"same_target":        sameTarget,
		"fields":             configCopyFields(),
	})
}

func (a *App) copyBotConfig(c *Ctx) *apierr.Error {
	sourceBotID := c.Param("bot_id")
	configID := c.Param("config_id")
	payload := c.Body()
	targetBotID := strings.TrimSpace(firstString(payload, "target_bot_id"))
	if _, _, apiErr := a.configCopyPair(c, sourceBotID, targetBotID); apiErr != nil {
		return apiErr
	}
	slot, apiErr := configCopySlot(payload["target_slot"])
	if apiErr != nil {
		return apiErr
	}
	source, err := a.DB.GetBotConfig(sourceBotID, configID)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	if sourceBotID == targetBotID && asInt(source["slot"]) == slot {
		return apierr.Raise("CONFIG_COPY_SAME_TARGET", nil)
	}
	target, err := a.DB.GetBotConfigBySlot(targetBotID, slot)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if store.ConfigHasData(target) && !asBool(payload["overwrite"]) {
		return apierr.Raise("CONFIG_COPY_OVERWRITE_REQUIRED", configCopyTargetInfo(target))
	}
	copyName := asBool(payload["copy_name"])
	updated, err := a.DB.CopyBotConfig(sourceBotID, configID, targetBotID, slot, copyName)
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		if errors.Is(err, store.ErrBotConfigSlot) {
			return apierr.Raise("VALIDATION_CONFIG_SLOT", nil)
		}
		return apierr.Unexpected(err)
	}
	warnings := a.copyPluginSecrets(targetBotID, source)
	activeID, _ := a.DB.QueryOne("SELECT active_config_id FROM bots WHERE id = ?", targetBotID)
	activeConfigID := ""
	if activeID != nil {
		activeConfigID = asString(activeID["active_config_id"])
	}
	activeUpdated := activeConfigID == asString(updated["id"])
	a.audit("bot.config_copied", fmt.Sprintf(
		"%s sao chép %s của bot %s sang %s của bot %s.",
		asString(c.User["username"]), asString(source["name"]), sourceBotID,
		asString(updated["name"]), targetBotID), targetBotID)
	a.Hub.Publish("bot.config_changed", &targetBotID, "info", map[string]any{
		"bot_id":           targetBotID,
		"action":           "copied",
		"active_config_id": activeConfigID,
	})
	return c.respond(map[string]any{
		"updated_at":          jsonx.Now(),
		"config":              configCopySummary(updated),
		"active_slot_updated": activeUpdated,
		"secret_warnings":     warnings,
	})
}

func (a *App) copyAllBotConfigs(c *Ctx) *apierr.Error {
	sourceBotID := c.Param("bot_id")
	payload := c.Body()
	targetBotID := strings.TrimSpace(firstString(payload, "target_bot_id"))
	if _, _, apiErr := a.configCopyPair(c, sourceBotID, targetBotID); apiErr != nil {
		return apiErr
	}
	if sourceBotID == targetBotID {
		return apierr.Raise("CONFIG_COPY_SAME_TARGET", nil)
	}
	overwrite := asBool(payload["overwrite"])
	sources, err := a.DB.ListBotConfigRows(sourceBotID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if len(sources) == 0 {
		return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
	}
	conflicts := []map[string]any{}
	for slot := 1; slot <= store.BotConfigSlots; slot++ {
		target, err := a.DB.GetBotConfigBySlot(targetBotID, slot)
		if err != nil {
			return apierr.Unexpected(err)
		}
		if store.ConfigHasData(target) {
			info := configCopyTargetInfo(target)
			info["slot"] = slot
			conflicts = append(conflicts, info)
		}
	}
	if len(conflicts) > 0 && !overwrite {
		return apierr.Raise("CONFIG_COPY_OVERWRITE_REQUIRED", map[string]any{"slots": conflicts})
	}
	updated, err := a.DB.CopyAllBotConfigs(sourceBotID, targetBotID, asBool(payload["copy_names"]))
	if err != nil {
		if errors.Is(err, store.ErrBotConfigNotFound) {
			return apierr.Raise("BOT_CONFIG_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	warnings := a.copyPluginSecretsForConfigs(targetBotID, sources)
	activeRow, _ := a.DB.QueryOne("SELECT active_config_id FROM bots WHERE id = ?", targetBotID)
	activeConfigID := ""
	if activeRow != nil {
		activeConfigID = asString(activeRow["active_config_id"])
	}
	a.audit("bot.configs_copied", fmt.Sprintf(
		"%s sao chép toàn bộ cấu hình AI của bot %s sang bot %s.",
		asString(c.User["username"]), sourceBotID, targetBotID), targetBotID)
	a.Hub.Publish("bot.config_changed", &targetBotID, "info", map[string]any{
		"bot_id":           targetBotID,
		"action":           "copied_all",
		"active_config_id": activeConfigID,
	})
	items := make([]map[string]any, 0, len(updated))
	for _, row := range updated {
		items = append(items, configCopySummary(row))
	}
	return c.respond(map[string]any{
		"updated_at":      jsonx.Now(),
		"items":           items,
		"secret_warnings": warnings,
	})
}

func configCopySummary(row store.Row) map[string]any {
	return map[string]any{
		"id":         asString(row["id"]),
		"slot":       asInt(row["slot"]),
		"name":       asString(row["name"]),
		"updated_at": row["updated_at"],
	}
}

// copyPluginSecrets mirrors DPAPI plugin capabilities for the same owner. The
// secret values never leave this function; failures are surfaced as warnings
// so the operator can re-enter them on the target bot.
func loadPluginsObject(text string) map[string]any {
	out := map[string]any{}
	if err := json.Unmarshal([]byte(text), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func (a *App) copyPluginSecrets(targetBotID string, source store.Row) []string {
	return a.copyPluginSecretsForConfigs(targetBotID, []store.Row{source})
}

func (a *App) copyPluginSecretsForConfigs(targetBotID string, sources []store.Row) []string {
	warnings := []string{}
	if a.Secrets == nil || a.Features == nil {
		return warnings
	}
	seen := map[string]bool{}
	for _, source := range sources {
		plugins := map[string]any{}
		if text := asString(source["plugins_json"]); text != "" {
			plugins = loadPluginsObject(text)
		}
		for code := range plugins {
			if seen[code] {
				continue
			}
			seen[code] = true
			manifest, ok := a.Features.Get(code)
			if !ok {
				continue
			}
			for key := range manifest.SecretKeys() {
				value := a.Secrets.GetPluginSecret(asString(source["bot_id"]), code, key)
				if value == "" {
					continue
				}
				if err := a.Secrets.SetPluginSecret(targetBotID, code, key, value); err != nil {
					warnings = append(warnings, fmt.Sprintf(
						"Không sao chép được secret %s của plugin %s. Nhập lại ở bot đích.", key, code))
					continue
				}
				if a.Secrets.GetPluginSecret(targetBotID, code, key) != value {
					warnings = append(warnings, fmt.Sprintf(
						"Secret %s của plugin %s không đọc lại được ở bot đích. Nhập lại nếu cần.", key, code))
				}
			}
		}
	}
	return warnings
}
