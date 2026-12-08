package store

import (
	"strings"

	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/secrets"
)

type ProxyRecord struct {
	ID                string
	OwnerID           string
	Label             string
	Proxy             proxy.Proxy
	PasswordEncrypted string
	Status            string
	CountryCode       string
	CountryName       string
	ExitIP            string
	LatencyMS         int
	CheckedAt         string
	LastError         string
}

type ProxyReport struct {
	ProxyRecord
	Username    string
	DisplayName string
	BotCount    int
}

func proxyRecordFromRow(row Row) ProxyRecord {
	return ProxyRecord{
		ID:      asString(row["id"]),
		OwnerID: asString(row["owner_id"]),
		Label:   asString(row["label"]),
		Proxy: proxy.Proxy{
			Scheme:   asString(row["scheme"]),
			Host:     asString(row["host"]),
			Port:     asInt(row["port"]),
			Username: asString(row["username"]),
		},
		PasswordEncrypted: asString(row["password"]),
		Status:            asString(row["status"]),
		CountryCode:       asString(row["country_code"]),
		CountryName:       asString(row["country_name"]),
		ExitIP:            asString(row["exit_ip"]),
		LatencyMS:         asInt(row["latency_ms"]),
		CheckedAt:         asString(row["checked_at"]),
		LastError:         asString(row["last_error"]),
	}
}

func (db *DB) ListProxies(ownerID string) ([]ProxyRecord, error) {
	rows, err := db.Query("SELECT * FROM proxies WHERE owner_id = ? ORDER BY created_at, id", ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]ProxyRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, proxyRecordFromRow(row))
	}
	return out, nil
}

func (db *DB) GetProxy(ownerID, proxyID string) (ProxyRecord, bool, error) {
	row, err := db.QueryOne("SELECT * FROM proxies WHERE owner_id = ? AND id = ?", ownerID, proxyID)
	if err != nil || row == nil {
		return ProxyRecord{}, false, err
	}
	return proxyRecordFromRow(row), true, nil
}

func (db *DB) GetProxyByID(proxyID string) (ProxyRecord, bool, error) {
	row, err := db.QueryOne("SELECT * FROM proxies WHERE id = ?", proxyID)
	if err != nil || row == nil {
		return ProxyRecord{}, false, err
	}
	return proxyRecordFromRow(row), true, nil
}

func (db *DB) SaveProxy(record ProxyRecord) error {
	encrypted := ""
	if existing, found, err := db.GetProxy(record.OwnerID, record.ID); err != nil {
		return err
	} else if found {
		encrypted = existing.PasswordEncrypted
	}
	if strings.TrimSpace(record.Proxy.Password) != "" {
		encoded, err := secrets.Protect(record.Proxy.Password)
		if err != nil {
			return err
		}
		encrypted = encoded
	} else if strings.TrimSpace(record.Proxy.Username) == "" {
		encrypted = ""
	}
	now := Now()
	_, err := db.Exec(
		"INSERT INTO proxies (id, owner_id, label, scheme, host, port, username, password, status, "+
			"country_code, country_name, exit_ip, latency_ms, checked_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(id) DO UPDATE SET owner_id = excluded.owner_id, label = excluded.label, "+
			"scheme = excluded.scheme, host = excluded.host, port = excluded.port, "+
			"username = excluded.username, password = excluded.password, status = excluded.status, "+
			"country_code = excluded.country_code, country_name = excluded.country_name, "+
			"exit_ip = excluded.exit_ip, latency_ms = excluded.latency_ms, "+
			"checked_at = excluded.checked_at, last_error = '', updated_at = excluded.updated_at",
		record.ID, record.OwnerID, record.Label, record.Proxy.Scheme, record.Proxy.Host,
		record.Proxy.Port, record.Proxy.Username, encrypted, record.Status,
		record.CountryCode, record.CountryName, record.ExitIP, record.LatencyMS,
		record.CheckedAt, now, now)
	return err
}

func (db *DB) DeleteProxy(ownerID, proxyID string) error {
	_, err := db.Exec("DELETE FROM proxies WHERE owner_id = ? AND id = ?", ownerID, proxyID)
	return err
}

func (db *DB) CountBotsUsingProxy(proxyID string) (int, error) {
	return db.Count("SELECT COUNT(*) AS c FROM bots WHERE proxy_id = ? AND deleted_at IS NULL", proxyID)
}

func (db *DB) decryptProxy(record ProxyRecord) (proxy.Proxy, bool) {
	if strings.TrimSpace(record.Status) != "verified" || record.Proxy.Host == "" || record.Proxy.Port <= 0 {
		return proxy.Proxy{}, false
	}
	value := record.Proxy
	if record.PasswordEncrypted != "" {
		password, err := secrets.Unprotect(record.PasswordEncrypted)
		if err != nil {
			return proxy.Proxy{}, false
		}
		value.Password = password
	}
	return value, true
}

// RevealProxyPassword decrypts the stored proxy password for an explicit
// admin-only credentials view. Callers must audit the access.
func (db *DB) RevealProxyPassword(record ProxyRecord) (string, bool) {
	if record.PasswordEncrypted == "" {
		return "", true
	}
	password, err := secrets.Unprotect(record.PasswordEncrypted)
	if err != nil {
		return "", false
	}
	return password, true
}

func (db *DB) FirstVerifiedProxy(ownerID string) (ProxyRecord, bool, error) {
	row, err := db.QueryOne(
		"SELECT * FROM proxies WHERE owner_id = ? AND status = 'verified' ORDER BY created_at, id LIMIT 1",
		ownerID)
	if err != nil || row == nil {
		return ProxyRecord{}, false, err
	}
	return proxyRecordFromRow(row), true, nil
}

// VerifiedProxyForBot returns the proxy chosen for one bot. Bots created before
// proxy selection existed fall back to the owner's first verified proxy.
func (db *DB) VerifiedProxyForBot(bot Row) (ProxyRecord, proxy.Proxy, bool, error) {
	ownerID := asString(bot["owner_id"])
	proxyID := asString(bot["proxy_id"])
	var record ProxyRecord
	var found bool
	var err error
	if proxyID != "" {
		record, found, err = db.GetProxyByID(proxyID)
		if err != nil || !found || record.OwnerID != ownerID {
			return ProxyRecord{}, proxy.Proxy{}, false, err
		}
	} else {
		record, found, err = db.FirstVerifiedProxy(ownerID)
		if err != nil || !found {
			return ProxyRecord{}, proxy.Proxy{}, false, err
		}
	}
	value, ok := db.decryptProxy(record)
	if !ok {
		return ProxyRecord{}, proxy.Proxy{}, false, nil
	}
	return record, value, true, nil
}

func (db *DB) ListAllProxyRecords() ([]ProxyRecord, error) {
	rows, err := db.Query("SELECT * FROM proxies ORDER BY owner_id, created_at, id")
	if err != nil {
		return nil, err
	}
	out := make([]ProxyRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, proxyRecordFromRow(row))
	}
	return out, nil
}

func (db *DB) ListActiveProxyRecords() ([]ProxyRecord, error) {
	rows, err := db.Query(
		"SELECT DISTINCT p.* FROM proxies p JOIN bots b ON b.proxy_id = p.id " +
			"WHERE b.deleted_at IS NULL AND b.activity_status IN ('running','starting','stopping') " +
			"ORDER BY p.owner_id, p.created_at, p.id")
	if err != nil {
		return nil, err
	}
	out := make([]ProxyRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, proxyRecordFromRow(row))
	}
	return out, nil
}

func (record ProxyRecord) Value() (proxy.Proxy, bool) {
	if record.Proxy.Host == "" || record.Proxy.Port <= 0 {
		return proxy.Proxy{}, false
	}
	value := record.Proxy
	if record.PasswordEncrypted != "" {
		password, err := secrets.Unprotect(record.PasswordEncrypted)
		if err != nil {
			return proxy.Proxy{}, false
		}
		value.Password = password
	}
	return value, true
}

func (db *DB) MarkProxyVerified(proxyID string, check proxy.CheckResult) error {
	_, err := db.Exec(
		"UPDATE proxies SET status = 'verified', country_code = ?, country_name = ?, exit_ip = ?, "+
			"latency_ms = ?, checked_at = ?, last_error = '', updated_at = ? WHERE id = ?",
		check.CountryCode, check.CountryName, check.IP, check.LatencyMS,
		check.CheckedAt.UTC().Format("2006-01-02T15:04:05Z07:00"), Now(), proxyID)
	return err
}

func (db *DB) MarkProxyFailed(proxyID, message string) error {
	_, err := db.Exec(
		"UPDATE proxies SET status = 'failed', last_error = ?, checked_at = ?, updated_at = ? WHERE id = ?",
		message, Now(), Now(), proxyID)
	return err
}

func (db *DB) ListAllProxies() ([]ProxyReport, error) {
	rows, err := db.Query(
		"SELECT p.*, u.username, u.display_name, " +
			"(SELECT COUNT(*) FROM bots b WHERE b.proxy_id = p.id AND b.deleted_at IS NULL) AS bot_count " +
			"FROM proxies p JOIN users u ON u.id = p.owner_id " +
			"WHERE u.status = 'active' " +
			"ORDER BY u.username, p.created_at, p.id")
	if err != nil {
		return nil, err
	}
	out := make([]ProxyReport, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProxyReport{
			ProxyRecord: proxyRecordFromRow(row),
			Username:    asString(row["username"]),
			DisplayName: asString(row["display_name"]),
			BotCount:    asInt(row["bot_count"]),
		})
	}
	return out, nil
}
