package store

type GOWAInstance struct {
	ProxyID string
	Port    int
	DataDir string
}

func (db *DB) GetGOWAInstance(proxyID string) (GOWAInstance, bool, error) {
	row, err := db.QueryOne("SELECT * FROM proxy_gowa_instances WHERE proxy_id = ?", proxyID)
	if err != nil || row == nil {
		return GOWAInstance{}, false, err
	}
	return GOWAInstance{
		ProxyID: asString(row["proxy_id"]),
		Port:    asInt(row["port"]),
		DataDir: asString(row["data_dir"]),
	}, true, nil
}

func (db *DB) SaveGOWAInstance(instance GOWAInstance) error {
	now := Now()
	_, err := db.Exec(
		"INSERT INTO proxy_gowa_instances (proxy_id, port, data_dir, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?) "+
			"ON CONFLICT(proxy_id) DO UPDATE SET port = excluded.port, "+
			"data_dir = excluded.data_dir, updated_at = excluded.updated_at",
		instance.ProxyID, instance.Port, instance.DataDir, now, now)
	return err
}

func (db *DB) ListGOWAInstances() ([]GOWAInstance, error) {
	rows, err := db.Query("SELECT * FROM proxy_gowa_instances ORDER BY proxy_id")
	if err != nil {
		return nil, err
	}
	out := make([]GOWAInstance, 0, len(rows))
	for _, row := range rows {
		out = append(out, GOWAInstance{
			ProxyID: asString(row["proxy_id"]),
			Port:    asInt(row["port"]),
			DataDir: asString(row["data_dir"]),
		})
	}
	return out, nil
}

func (db *DB) GOWAInstanceForBot(instanceID string) (GOWAInstance, bool, error) {
	row, err := db.QueryOne(
		"SELECT g.* FROM proxy_gowa_instances g JOIN bots b ON b.proxy_id = g.proxy_id "+
			"WHERE b.instance_id = ?", instanceID)
	if err != nil || row == nil {
		return GOWAInstance{}, false, err
	}
	return GOWAInstance{
		ProxyID: asString(row["proxy_id"]),
		Port:    asInt(row["port"]),
		DataDir: asString(row["data_dir"]),
	}, true, nil
}
