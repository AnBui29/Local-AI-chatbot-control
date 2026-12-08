package store

import (
	"botcontrolplane/internal/jsonx"
)

// SyncPlatformAccount mirrors the bot's current session into platform_accounts.
// The table is additive: bots remain the source of truth, but adapters and
// diagnostics can read one uniform account row per platform.
func (db *DB) SyncPlatformAccount(botID string) error {
	bot, err := db.GetBotRaw(botID)
	if err != nil || bot == nil {
		return err
	}
	instanceID := asString(bot["instance_id"])
	platformName := asString(bot["platform"])
	if instanceID == "" || platformName == "" {
		return nil
	}
	now := jsonx.Now()
	session := asString(bot["login_status"])
	if session == "" {
		session = "disconnected"
	}
	_, err = db.Exec(
		"INSERT INTO platform_accounts (id, bot_id, platform, external_id, display_name, session_state, session_updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(bot_id, external_id) DO UPDATE SET platform = excluded.platform, "+
			"display_name = excluded.display_name, session_state = excluded.session_state, "+
			"session_updated_at = excluded.session_updated_at",
		"pa_"+botID+"_"+instanceID, botID, platformName, instanceID, asString(bot["name"]), session, now)
	return err
}

// PlatformAccounts lists session rows, optionally filtered by bot.
func (db *DB) PlatformAccounts(botID string) ([]Row, error) {
	if botID == "" {
		return db.Query("SELECT * FROM platform_accounts ORDER BY platform, external_id")
	}
	return db.Query("SELECT * FROM platform_accounts WHERE bot_id = ? ORDER BY platform, external_id", botID)
}
