package store

func (db *DB) RegisterMedia(references []string, ownerID string) error {
	now := Now()
	for _, reference := range references {
		ref := reference
		if ref == "" {
			continue
		}
		if _, err := db.Exec("INSERT OR IGNORE INTO media_assets (reference, owner_id, created_at) "+
			"VALUES (?, ?, ?)", ref, ownerID, now); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) GetMediaOwner(reference string) (string, error) {
	row, err := db.QueryOne("SELECT owner_id FROM media_assets WHERE reference = ?", reference)
	if err != nil || row == nil {
		return "", err
	}
	return asString(row["owner_id"]), nil
}

// ResolveMediaOwner resolves a media reference to exactly one owner.
func (db *DB) ResolveMediaOwner(reference string) (string, error) {
	owner, err := db.GetMediaOwner(reference)
	if err != nil || owner != "" {
		return owner, err
	}
	rows, err := db.Query("SELECT DISTINCT b.owner_id FROM messages m "+
		"JOIN conversations c ON c.id = m.conversation_id "+
		"JOIN bots b ON b.id = c.bot_id "+
		"WHERE (m.media_ref = ? OR m.media_preview_ref = ?) AND b.owner_id IS NOT NULL",
		reference, reference)
	if err != nil {
		return "", err
	}
	owners := map[string]bool{}
	for _, row := range rows {
		if value := asString(row["owner_id"]); value != "" {
			owners[value] = true
		}
	}
	if len(owners) == 1 {
		for key := range owners {
			return key, nil
		}
	}
	return "", nil
}

func (db *DB) ReassignMediaOwner(fromID, toID string) error {
	_, err := db.Exec("UPDATE media_assets SET owner_id = ? WHERE owner_id = ?", toID, fromID)
	return err
}

func (db *DB) BackfillMediaAssets(adminID string) error {
	rows, err := db.Query("SELECT media_ref AS ref FROM messages WHERE media_ref IS NOT NULL " +
		"UNION SELECT media_preview_ref AS ref FROM messages WHERE media_preview_ref IS NOT NULL")
	if err != nil {
		return err
	}
	for _, row := range rows {
		reference := asString(row["ref"])
		if reference == "" {
			continue
		}
		owner, err := db.GetMediaOwner(reference)
		if err != nil {
			return err
		}
		if owner != "" {
			continue
		}
		resolved, err := db.ResolveMediaOwner(reference)
		if err != nil {
			return err
		}
		if resolved == "" {
			resolved = adminID
		}
		if err := db.RegisterMedia([]string{reference}, resolved); err != nil {
			return err
		}
	}
	return nil
}
