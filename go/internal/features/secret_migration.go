package features

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// MigratePluginSecrets moves plaintext secret fields out of bots.plugins_json
// into the DPAPI plugin store. It is idempotent: the encrypted value is written
// and verified before the plaintext key is removed, so a crash at any point can
// be retried without losing the capability. botsDir may be empty when the caller
// does not want the bot.json mirror redacted.
func MigratePluginSecrets(db *store.DB, registry *Registry, botsDir string, secretStore *secrets.Store) (int, error) {
	if db == nil || registry == nil || secretStore == nil {
		return 0, nil
	}
	rows, err := db.Query("SELECT id, instance_id, plugins_json FROM bots")
	if err != nil {
		return 0, err
	}
	migrated := 0
	for _, row := range rows {
		botID := strings.TrimSpace(fmt.Sprint(row["id"]))
		if botID == "" {
			continue
		}
		state := parsePlugins(fmt.Sprint(row["plugins_json"]))
		if len(state) == 0 {
			continue
		}
		changed := false
		for _, manifest := range registry.Load() {
			entry, _ := state[manifest.Code].(map[string]any)
			if entry == nil {
				continue
			}
			config, _ := entry["config"].(map[string]any)
			if config == nil {
				continue
			}
			for key := range manifest.SecretKeys() {
				value, _ := config[key].(string)
				value = strings.TrimSpace(value)
				if value == "" {
					continue
				}
				if err := secretStore.SetPluginSecret(botID, manifest.Code, key, value); err != nil {
					return migrated, err
				}
				if got := secretStore.GetPluginSecret(botID, manifest.Code, key); got != value {
					return migrated, fmt.Errorf("secret verify failed for bot %s plugin %s/%s", botID, manifest.Code, key)
				}
				delete(config, key)
				config["secret_ref"] = "secret://bot/" + botID + "/plugin/" + manifest.Code + "/" + key
				entry["config"] = config
				state[manifest.Code] = entry
				changed = true
			}
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(state)
		if err != nil {
			return migrated, err
		}
		if _, err := db.Exec("UPDATE bots SET plugins_json = ?, plugins_revision = plugins_revision + 1, "+
			"updated_at = ? WHERE id = ?", string(encoded), store.Now(), botID); err != nil {
			return migrated, err
		}
		if botsDir != "" {
			_ = redactBotJSONSecrets(registry, botsDir, fmt.Sprint(row["instance_id"]), state)
		}
		migrated++
	}
	return migrated, nil
}

func redactBotJSONSecrets(registry *Registry, botsDir, instanceID string, state map[string]any) error {
	if instanceID == "" {
		return nil
	}
	path := filepath.Join(botsDir, instanceID, "bot.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	document := map[string]any{}
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	document["plugins"] = RedactPluginState(registry.Load(), state)
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, encoded, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
