package store

import (
	"strings"

	"botcontrolplane/internal/jsonx"
)

// IdentityConflict describes the bot that already owns a platform identity.
type IdentityConflict struct {
	Platform      string
	IdentityKey   string
	HolderBotID   string
	HolderBotName string
	HolderOwnerID string
	HolderOwner   string
	DisplayName   string
	// SameOwner means the holder belongs to the same web account. The caller
	// may move the binding to another bot of that account instead of rejecting
	// it as a cross-account share.
	SameOwner bool
}

// ClaimPlatformIdentity binds one platform identity to botID. It returns the
// active row, or a conflict when another bot already owns the identity. A
// conflict with SameOwner set is a same-account move, not a cross-account
// share. The identity survives logout and bot deletion; only an explicit
// release frees it for another account.
func (db *DB) ClaimPlatformIdentity(botID, platformName, identityKey, displayName, phone, metadataJSON string) (Row, *IdentityConflict, error) {
	botID = strings.TrimSpace(botID)
	platformName = strings.ToLower(strings.TrimSpace(platformName))
	identityKey = strings.TrimSpace(identityKey)
	if botID == "" || platformName == "" || identityKey == "" {
		return nil, nil, ErrNotFound
	}
	if strings.TrimSpace(metadataJSON) == "" {
		metadataJSON = "{}"
	}
	bot, err := db.GetBotRaw(botID)
	if err != nil {
		return nil, nil, err
	}
	if bot == nil || asString(bot["deleted_at"]) != "" {
		return nil, nil, ErrNotFound
	}
	ownerID := asString(bot["owner_id"])
	now := Now()

	for attempt := 0; attempt < 4; attempt++ {
		existing, err := db.QueryOne(
			"SELECT * FROM platform_identities WHERE platform = ? AND identity_key = ? AND state = 'active'",
			platformName, identityKey)
		if err != nil {
			return nil, nil, err
		}
		if existing != nil {
			holderID := asString(existing["bot_id"])
			if holderID == botID {
				_, err := db.Exec(
					"UPDATE platform_identities SET owner_id = ?, display_name = ?, phone = ?, metadata_json = ?, updated_at = ? "+
						"WHERE id = ? AND (owner_id IS NOT ? OR display_name <> ? OR phone <> ? OR metadata_json <> ?)",
					ownerID, displayName, phone, metadataJSON, now,
					existing["id"], ownerID, displayName, phone, metadataJSON)
				if err != nil {
					return nil, nil, err
				}
				if err := db.ClearBotIdentityConflict(botID); err != nil {
					return nil, nil, err
				}
				updated, err := db.QueryOne("SELECT * FROM platform_identities WHERE id = ?", existing["id"])
				if err != nil {
					return nil, nil, err
				}
				return updated, nil, nil
			}
			holder, err := db.GetBotRaw(holderID)
			if err != nil {
				return nil, nil, err
			}
			holderOwner := asString(holder["owner_id"])
			holderName := ""
			if holderOwner != "" {
				if user, _ := db.GetUserRaw(holderOwner); user != nil {
					holderName = asString(user["username"])
				}
			}
			return nil, &IdentityConflict{
				Platform:      platformName,
				IdentityKey:   identityKey,
				HolderBotID:   holderID,
				HolderBotName: asString(holder["name"]),
				HolderOwnerID: holderOwner,
				HolderOwner:   holderName,
				DisplayName:   displayName,
				SameOwner:     holderOwner != "" && holderOwner == ownerID,
			}, nil
		}

		id := jsonx.NewID("pi")
		_, err = db.Exec(
			"INSERT INTO platform_identities (id, platform, identity_key, bot_id, owner_id, display_name, phone, metadata_json, state, bound_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?)",
			id, platformName, identityKey, botID, ownerID, displayName, phone, metadataJSON, now, now)
		if err == nil {
			if err := db.ClearBotIdentityConflict(botID); err != nil {
				return nil, nil, err
			}
			row, err := db.QueryOne("SELECT * FROM platform_identities WHERE id = ?", id)
			return row, nil, err
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, nil, err
		}
		// Another bot claimed the same identity between the SELECT and INSERT.
		// Re-read and report the winner instead of retrying blindly.
	}

	existing, err := db.QueryOne(
		"SELECT * FROM platform_identities WHERE platform = ? AND identity_key = ? AND state = 'active'",
		platformName, identityKey)
	if err != nil {
		return nil, nil, err
	}
	if existing == nil {
		return nil, nil, ErrNotFound
	}
	holder, _ := db.GetBotRaw(asString(existing["bot_id"]))
	holderName := ""
	holderOwnerID := asString(existing["owner_id"])
	if holder != nil {
		holderName = asString(holder["name"])
		holderOwnerID = asString(holder["owner_id"])
	}
	return nil, &IdentityConflict{
		Platform:      platformName,
		IdentityKey:   identityKey,
		HolderBotID:   asString(existing["bot_id"]),
		HolderBotName: holderName,
		HolderOwnerID: holderOwnerID,
		DisplayName:   displayName,
		SameOwner:     holderOwnerID != "" && holderOwnerID == ownerID,
	}, nil
}

// ListActivePlatformIdentities returns every active binding with the bot and
// web account that hold it, including bindings retained for deleted bots.
func (db *DB) ListActivePlatformIdentities() ([]Row, error) {
	return db.Query(
		"SELECT pi.id, pi.platform, pi.identity_key, pi.bot_id, pi.owner_id, " +
			"pi.display_name, pi.phone, pi.bound_at, pi.updated_at, " +
			"COALESCE(b.name, '') AS bot_name, " +
			"CASE WHEN COALESCE(b.deleted_at, '') <> '' THEN 1 ELSE 0 END AS bot_deleted, " +
			"COALESCE(u.username, '') AS owner_username, " +
			"COALESCE(u.display_name, '') AS owner_display_name " +
			"FROM platform_identities pi " +
			"LEFT JOIN bots b ON b.id = pi.bot_id " +
			"LEFT JOIN users u ON u.id = COALESCE(NULLIF(pi.owner_id, ''), b.owner_id) " +
			"WHERE pi.state = 'active' " +
			"ORDER BY pi.updated_at DESC")
}

// PlatformIdentityByID returns one identity row, including released rows.
func (db *DB) PlatformIdentityByID(id string) (Row, error) {
	return db.QueryOne("SELECT * FROM platform_identities WHERE id = ?", id)
}

// ReleasePlatformIdentityByID frees one active binding. It returns ErrNotFound
// when the row is missing or already released.
func (db *DB) ReleasePlatformIdentityByID(id, releasedBy string) error {
	now := Now()
	result, err := db.Exec(
		"UPDATE platform_identities SET state = 'released', released_at = ?, released_by = ?, updated_at = ? "+
			"WHERE id = ? AND state = 'active'", now, releasedBy, now, id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ActivePlatformIdentity returns the active binding for a bot, if any.
func (db *DB) ActivePlatformIdentity(botID string) (Row, error) {
	return db.QueryOne(
		"SELECT * FROM platform_identities WHERE bot_id = ? AND state = 'active' ORDER BY updated_at DESC, bound_at DESC LIMIT 1",
		botID)
}

// ReleasePlatformIdentitiesForBot frees every active binding of a bot. platform
// may be empty to release every platform.
func (db *DB) ReleasePlatformIdentitiesForBot(botID, platformName, releasedBy string) error {
	now := Now()
	if platformName == "" {
		_, err := db.Exec(
			"UPDATE platform_identities SET state = 'released', released_at = ?, released_by = ?, updated_at = ? "+
				"WHERE bot_id = ? AND state = 'active'", now, releasedBy, now, botID)
		return err
	}
	_, err := db.Exec(
		"UPDATE platform_identities SET state = 'released', released_at = ?, released_by = ?, updated_at = ? "+
			"WHERE bot_id = ? AND platform = ? AND state = 'active'", now, releasedBy, now, botID, platformName)
	return err
}

// ReleasePlatformIdentity frees one identity only when this bot still owns it.
func (db *DB) ReleasePlatformIdentity(botID, platformName, identityKey, releasedBy string) error {
	now := Now()
	_, err := db.Exec(
		"UPDATE platform_identities SET state = 'released', released_at = ?, released_by = ?, updated_at = ? "+
			"WHERE bot_id = ? AND platform = ? AND identity_key = ? AND state = 'active'",
		now, releasedBy, now, botID, platformName, identityKey)
	return err
}

// SetBotIdentityConflict records the latest conflict so the UI can explain why
// the bot was stopped.
func (db *DB) SetBotIdentityConflict(botID, payloadJSON string) error {
	_, err := db.Exec("UPDATE bots SET identity_conflict_json = ?, updated_at = ? WHERE id = ?",
		payloadJSON, Now(), botID)
	return err
}

// ClearBotIdentityConflict removes a previously recorded conflict.
func (db *DB) ClearBotIdentityConflict(botID string) error {
	_, err := db.Exec("UPDATE bots SET identity_conflict_json = '' WHERE id = ? AND identity_conflict_json <> ''", botID)
	return err
}

// reactivateRetainedIdentities repairs bindings that the old page-change and
// bot-deletion paths released. Identities are retained across both events, so
// those rows must be active again unless another active row owns the key.
// updated_at returns to bound_at so the newest Page stays current.
func (db *DB) reactivateRetainedIdentities() error {
	rows, err := db.Query(
		"SELECT pi.id, pi.platform, pi.identity_key FROM platform_identities pi " +
			"JOIN bots b ON b.id = pi.bot_id " +
			"WHERE pi.state = 'released' AND pi.released_by IN ('page_changed', 'bot_deleted') " +
			"ORDER BY pi.bound_at DESC, pi.id DESC")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		platformName := asString(row["platform"])
		identityKey := asString(row["identity_key"])
		key := platformName + "|" + identityKey
		if seen[key] {
			continue
		}
		seen[key] = true
		active, err := db.QueryOne(
			"SELECT id FROM platform_identities WHERE platform = ? AND identity_key = ? AND state = 'active'",
			platformName, identityKey)
		if err != nil {
			return err
		}
		if active != nil {
			continue
		}
		if _, err := db.Exec(
			"UPDATE platform_identities SET state = 'active', released_at = NULL, released_by = '', updated_at = bound_at "+
				"WHERE id = ? AND state = 'released'", row["id"]); err != nil {
			return err
		}
	}
	return nil
}
