package store

func (db *DB) ListProviders() ([]Row, error) {
	rows, err := db.Query("SELECT * FROM providers ORDER BY priority ASC, rowid ASC")
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, MapProvider(row))
	}
	return out, nil
}

func (db *DB) GetProvider(providerID string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM providers WHERE id = ?", providerID)
	if err != nil || row == nil {
		return nil, err
	}
	return MapProvider(row), nil
}

func (db *DB) GetProviderRaw(providerID string) (Row, error) {
	return db.QueryOne("SELECT * FROM providers WHERE id = ?", providerID)
}

func (db *DB) UpdateProvider(providerID string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}
	sets := []string{}
	params := []any{}
	for key, value := range fields {
		sets = append(sets, key+" = ?")
		params = append(params, value)
	}
	params = append(params, providerID)
	_, err := db.Exec("UPDATE providers SET "+joinSets(sets)+" WHERE id = ?", params...)
	return err
}
