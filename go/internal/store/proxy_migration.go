package store

import "strings"

// migrateLegacyUserProxies moves the single-proxy-per-user rows created by the
// first proxy build into the multi-proxy table, then renames the old table so
// the migration is not replayed after a user deletes a migrated proxy.
func (db *DB) migrateLegacyUserProxies() error {
	table, err := db.QueryOne(
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'user_proxies'")
	if err != nil || table == nil {
		return err
	}
	rows, err := db.Query("SELECT * FROM user_proxies")
	if err != nil {
		return err
	}
	now := Now()
	for _, row := range rows {
		userID := asString(row["user_id"])
		if userID == "" {
			continue
		}
		proxyID := "px-" + userID
		updated := strings.TrimSpace(asString(row["updated_at"]))
		if updated == "" {
			updated = now
		}
		if _, err := db.Exec(
			"INSERT OR IGNORE INTO proxies (id, owner_id, label, scheme, host, port, username, password, "+
				"status, country_code, country_name, exit_ip, latency_ms, checked_at, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			proxyID, userID, "Proxy chính", asString(row["scheme"]), asString(row["host"]),
			asInt(row["port"]), asString(row["username"]), asString(row["password"]),
			asString(row["status"]), asString(row["country_code"]), asString(row["country_name"]),
			asString(row["exit_ip"]), asInt(row["latency_ms"]), asString(row["checked_at"]),
			updated, updated); err != nil {
			return err
		}
		if _, err := db.Exec(
			"UPDATE bots SET proxy_id = ? WHERE owner_id = ? AND (proxy_id IS NULL OR proxy_id = '')",
			proxyID, userID); err != nil {
			return err
		}
	}
	if _, err := db.Exec("ALTER TABLE user_proxies RENAME TO user_proxies_migrated"); err != nil {
		if _, dropErr := db.Exec("DROP TABLE IF EXISTS user_proxies"); dropErr != nil {
			return err
		}
	}
	return nil
}
