package store

// FacebookAppSettings is the system-wide Meta app configuration (single row,
// id = 1). The App Secret and admin token never live here; they are stored
// encrypted in the secrets store.
type FacebookAppSettings struct {
	AppID       string
	VerifyToken string
}

func (db *DB) GetFacebookAppSettings() (FacebookAppSettings, bool, error) {
	row, err := db.QueryOne("SELECT * FROM facebook_app_settings WHERE id = 1")
	if err != nil || row == nil {
		return FacebookAppSettings{}, false, err
	}
	return FacebookAppSettings{
		AppID:       asString(row["app_id"]),
		VerifyToken: asString(row["verify_token"]),
	}, true, nil
}

func (db *DB) SaveFacebookAppSettings(settings FacebookAppSettings) error {
	_, err := db.Exec("INSERT INTO facebook_app_settings (id, app_id, verify_token, updated_at) "+
		"VALUES (1, ?, ?, ?) "+
		"ON CONFLICT(id) DO UPDATE SET app_id = excluded.app_id, "+
		"verify_token = excluded.verify_token, updated_at = excluded.updated_at",
		settings.AppID, settings.VerifyToken, Now())
	return err
}

// MessengerPageBinding is one Page -> bot mapping used to route the shared app
// webhook to the bot that owns the Page.
type MessengerPageBinding struct {
	PageID     string
	BotID      string
	InstanceID string
	PageName   string
}

func (db *DB) UpsertMessengerPage(pageID, botID, instanceID, pageName string) error {
	_, err := db.Exec("INSERT INTO messenger_pages (page_id, bot_id, instance_id, page_name, updated_at) "+
		"VALUES (?, ?, ?, ?, ?) "+
		"ON CONFLICT(page_id) DO UPDATE SET bot_id = excluded.bot_id, "+
		"instance_id = excluded.instance_id, "+
		"page_name = COALESCE(NULLIF(excluded.page_name, ''), messenger_pages.page_name), "+
		"updated_at = excluded.updated_at",
		pageID, botID, instanceID, pageName, Now())
	return err
}

func (db *DB) MessengerPage(pageID string) (MessengerPageBinding, bool, error) {
	row, err := db.QueryOne("SELECT * FROM messenger_pages WHERE page_id = ?", pageID)
	if err != nil || row == nil {
		return MessengerPageBinding{}, false, err
	}
	return MessengerPageBinding{
		PageID:     asString(row["page_id"]),
		BotID:      asString(row["bot_id"]),
		InstanceID: asString(row["instance_id"]),
		PageName:   asString(row["page_name"]),
	}, true, nil
}

func (db *DB) DeleteMessengerPagesByBot(botID string) error {
	_, err := db.Exec("DELETE FROM messenger_pages WHERE bot_id = ?", botID)
	return err
}
