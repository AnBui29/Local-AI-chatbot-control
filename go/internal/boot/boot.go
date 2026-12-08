// Package boot mirrors apps/control_plane/bootstrap.py: first-run bot seeding,
// the first administrator, bot.json ownership mirroring and the restart
// recovery sequence.
package boot

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/instancecfg"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

type seedBot struct {
	InstanceID string
	Platform   string
	Transport  string
	Port       int
}

var defaultBots = []seedBot{
	{"zalo-01", "zalo", "zca-js", 5010},
	{"messenger-01", "messenger", "graph", 5410},
	{"whatsapp-01", "whatsapp", "gowa", 5110},
}

// freeSeedPort returns port when no bot holds it, otherwise the next unused
// port in the platform's range. A seeded insert must never abort the process
// because another bot already owns that port.
func freeSeedPort(db *store.DB, port int) (int, error) {
	for candidate := port; candidate < port+200; candidate++ {
		row, err := db.QueryOne("SELECT id FROM bots WHERE worker_port = ?", candidate)
		if err != nil {
			return 0, err
		}
		if row == nil {
			return candidate, nil
		}
	}
	return 0, fmt.Errorf("bootstrap bots: no free worker port at or above %d", port)
}

func seedID(platformName, instanceID string) string {
	suffix := instanceID
	for index, char := range instanceID {
		if char == '-' {
			suffix = instanceID[index+1:]
			break
		}
	}
	return "b_" + platformName + "_" + suffix
}

func loadBotJSON(settings *config.Settings, instanceID string) map[string]any {
	path := filepath.Join(settings.BotsDir, instanceID, "bot.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return map[string]any{}
	}
	return decoded
}

// EnsureDirs creates the data directories the runtime writes into.
func EnsureDirs(settings *config.Settings) error {
	for _, dir := range []string{
		filepath.Join(settings.Root, "data"),
		filepath.Join(settings.Root, "data", "chat_media"),
		settings.BotsDir,
		settings.LogDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// EnsureBotPaths repairs the on-disk layout for every bot: an instance
// directory, bot.json when missing, the configured auth/log directories and
// the shared chat_media root. It never overwrites an existing bot.json, so an
// operator's custom paths survive.
func EnsureBotPaths(settings *config.Settings, db *store.DB, logger *slog.Logger) error {
	rows, err := db.Query("SELECT id, instance_id, name, platform, transport, enabled, login_status, " +
		"owner_id, worker_port, auth_dir FROM bots " +
		"WHERE instance_id IS NOT NULL AND instance_id != '' AND deleted_at IS NULL")
	if err != nil {
		return err
	}
	for _, row := range rows {
		instanceID := strings.TrimSpace(asString(row["instance_id"]))
		if instanceID == "" {
			continue
		}
		instanceDir := filepath.Join(settings.BotsDir, instanceID)
		document := instancecfg.DefaultDocument(instancecfg.BotDefaults{
			InstanceID:  instanceID,
			Name:        asString(row["name"]),
			Platform:    asString(row["platform"]),
			Transport:   asString(row["transport"]),
			LoginStatus: asString(row["login_status"]),
			OwnerID:     asString(row["owner_id"]),
			AuthDir:     asString(row["auth_dir"]),
			Enabled:     asInt(row["enabled"]) != 0,
			WorkerPort:  asInt(row["worker_port"]),
		})
		created, err := instancecfg.WriteBotJSONIfMissing(instanceDir, document)
		if err != nil {
			logger.Warn("bot.json repair failed", "instance_id", instanceID, "error", err)
			continue
		}
		if created {
			logger.Info("created missing bot.json", "instance_id", instanceID)
		}
		if cfg, loadErr := instancecfg.Load(instanceID, settings.Root); loadErr == nil {
			document = cfg.Raw
		} else if !created {
			logger.Warn("bot.json invalid; keeping it for manual repair",
				"instance_id", instanceID, "error", loadErr)
		}
		if err := instancecfg.EnsureInstanceLayout(instanceDir, settings.Root, document); err != nil {
			logger.Warn("bot directory repair failed", "instance_id", instanceID, "error", err)
		}
	}
	return nil
}

// BootstrapBots seeds the three platform bots plus the stale-login cleanup.
func BootstrapBots(settings *config.Settings, db *store.DB) error {
	now := jsonx.Now()
	// A stopped worker cannot prove its session is alive.
	if _, err := db.Exec("UPDATE bots SET login_status = 'paused', updated_at = ? "+
		"WHERE activity_status IN ('stopped', 'disabled') AND login_status = 'connected'", now); err != nil {
		return err
	}
	for _, seed := range defaultBots {
		existing, err := db.QueryOne("SELECT id FROM bots WHERE instance_id = ?", seed.InstanceID)
		if err != nil {
			return err
		}
		if existing != nil {
			continue
		}
		// Deleting a seeded bot is an explicit operator choice: do not resurrect
		// it once the install already has a bot for that platform. Re-inserting
		// also collided with the replacement bot's worker_port (UNIQUE
		// constraint), which used to abort the whole control plane on boot.
		other, err := db.QueryOne("SELECT id FROM bots WHERE platform = ? LIMIT 1", seed.Platform)
		if err != nil {
			return err
		}
		if other != nil {
			continue
		}
		data := loadBotJSON(settings, seed.InstanceID)
		name := asString(data["name"])
		if name == "" {
			name = seed.InstanceID
		}
		authDir := "auth"
		port := seed.Port
		if paths, ok := data["paths"].(map[string]any); ok {
			if value := asString(paths["auth_dir"]); value != "" {
				authDir = value
			}
		}
		if ports, ok := data["ports"].(map[string]any); ok {
			if value := asInt(ports["worker"]); value != 0 {
				port = value
			}
		}
		if port, err = freeSeedPort(db, port); err != nil {
			return err
		}
		priority := data["ai_provider_priority"]
		if priority == nil {
			priority = []any{1, 2, 3, 4}
		}
		encodedPriority, err := json.Marshal(priority)
		if err != nil {
			return err
		}
		if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
			"login_status, instance_id, auth_dir, worker_port, provider_priority, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 0, 'disabled', 'logged_out', ?, ?, ?, ?, ?, ?)",
			seedID(seed.Platform, seed.InstanceID), name, seed.Platform, seed.Transport,
			seed.InstanceID, authDir, port, string(encodedPriority), now, now); err != nil {
			return err
		}
	}
	return nil
}

// BootstrapAccounts creates the first administrator from the environment.
func BootstrapAccounts(settings *config.Settings, db *store.DB, logger *slog.Logger) error {
	if purged, err := db.PurgeDeletedUserSecrets(); err != nil {
		logger.Warn("purge deleted account secrets failed", "error", err)
	} else if purged > 0 {
		logger.Info("purged deleted account secrets", "accounts", purged)
	}
	count, err := db.CountUsers()
	if err != nil {
		return err
	}
	if count > 0 {
		admin, err := db.QueryOne("SELECT id FROM users WHERE role = 'admin' ORDER BY created_at ASC LIMIT 1")
		if err != nil {
			return err
		}
		if admin != nil {
			if err := AssignLegacyAssets(db, asString(admin["id"])); err != nil {
				return err
			}
		}
		SyncBotJSONOwners(settings, db, logger)
		return nil
	}
	password := settings.AdminPassword
	if password == "" {
		password = settings.AuthPassword
	}
	if password == "" {
		return nil
	}
	username := auth.NormalizeUsername(settings.AdminUsername)
	if username == "" {
		username = "admin"
	}
	if !auth.ValidUsername(username, true) || !auth.ValidPassword(password) {
		logger.Error("bootstrap admin credentials invalid", "username", username)
		return nil
	}
	raw, err := db.CreateUser(store.CreateUserParams{
		ID:           auth.NewUserID(),
		Username:     username,
		DisplayName:  "Administrator",
		PasswordHash: auth.HashPassword(password),
		Role:         "admin",
	})
	if err != nil {
		return err
	}
	if err := AssignLegacyAssets(db, asString(raw["id"])); err != nil {
		return err
	}
	SyncBotJSONOwners(settings, db, logger)
	logger.Info("bootstrap admin created", "username", username)
	return nil
}

// AssignLegacyAssets gives unowned bots and media to the first administrator.
func AssignLegacyAssets(db *store.DB, adminID string) error {
	if _, err := db.ClaimUnownedBots(adminID); err != nil {
		return err
	}
	return db.BackfillMediaAssets(adminID)
}

// SyncBotJSONOwners mirrors ownership into bot.json (observability only).
func SyncBotJSONOwners(settings *config.Settings, db *store.DB, logger *slog.Logger) {
	rows, err := db.Query("SELECT b.instance_id, b.owner_id, u.username AS owner_username " +
		"FROM bots b LEFT JOIN users u ON u.id = b.owner_id WHERE b.owner_id IS NOT NULL")
	if err != nil {
		return
	}
	for _, row := range rows {
		target := filepath.Join(settings.BotsDir, asString(row["instance_id"]), "bot.json")
		raw, err := os.ReadFile(target)
		if err != nil {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil || data == nil {
			continue
		}
		changed := false
		if asString(data["owner_id"]) != asString(row["owner_id"]) {
			data["owner_id"] = row["owner_id"]
			changed = true
		}
		if asString(data["owner_username"]) != asString(row["owner_username"]) {
			data["owner_username"] = row["owner_username"]
			changed = true
		}
		if !changed {
			continue
		}
		encoded, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			continue
		}
		if err := os.WriteFile(target, encoded, 0o644); err != nil {
			logger.Warn("bot.json owner sync failed", "instance_id", row["instance_id"], "error", err)
		}
	}
}

// Recovery is the summary published as system.recovered.
type Recovery struct {
	AffectedBots   []string
	FailedMessages []string
	DesiredRunning []string
}

// RecoverAfterRestart applies 02_ARCHITECTURE.md section 13.
func RecoverAfterRestart(settings *config.Settings, db *store.DB) (Recovery, error) {
	summary := Recovery{AffectedBots: []string{}, FailedMessages: []string{}, DesiredRunning: []string{}}
	rows, err := db.Query("SELECT id FROM bots WHERE activity_status IN ('starting','running','stopping')")
	if err != nil {
		return summary, err
	}
	for _, row := range rows {
		botID := asString(row["id"])
		if err := db.SetActivityStatus(botID, "stopped"); err != nil {
			return summary, err
		}
		summary.AffectedBots = append(summary.AffectedBots, botID)
	}
	desired, err := db.Query("SELECT id FROM bots WHERE enabled = 1")
	if err != nil {
		return summary, err
	}
	for _, row := range desired {
		summary.DesiredRunning = append(summary.DesiredRunning, asString(row["id"]))
	}
	// Orphaned instance locks and their auth/.lock files.
	locks, err := db.Query("SELECT instance_id, heartbeat_at FROM instance_locks")
	if err != nil {
		return summary, err
	}
	for _, lock := range locks {
		instanceID := asString(lock["instance_id"])
		heartbeat, ok := jsonx.ParseTime(asString(lock["heartbeat_at"]))
		age := 9e9
		if ok {
			age = time.Since(heartbeat).Seconds()
		}
		if age <= 60 {
			continue
		}
		if _, err := db.Exec("DELETE FROM instance_locks WHERE instance_id = ?", instanceID); err != nil {
			return summary, err
		}
		_ = os.Remove(filepath.Join(settings.BotsDir, instanceID, "auth", ".lock"))
	}
	// Interrupted sends are resolved from the sender ledger, not by a blanket
	// "every pending outbound failed" sweep. A row that was never attempted has
	// no action and can be safely reclaimed by Sender.RecoverPending; a row with
	// an started/unknown action may have reached the platform and must not be
	// resent automatically.
	pending, err := db.Query("SELECT m.id, COALESCE(a.status, '') AS action_state FROM messages m " +
		"LEFT JOIN outbound_actions a ON a.message_id = m.id AND a.part_index = 0 AND a.action_type = 'send' " +
		"WHERE m.direction = 'outbound' AND m.send_status = 'pending'")
	if err != nil {
		return summary, err
	}
	for _, message := range pending {
		messageID := asString(message["id"])
		actionState := asString(message["action_state"])
		switch actionState {
		case "succeeded":
			_, _ = db.Exec("UPDATE messages SET send_status = 'sent', updated_at = ? WHERE id = ?", store.Now(), messageID)
			continue
		case "started":
			_, _ = db.FinishOutboundAction(messageID, "unknown", "", "SEND_UNKNOWN",
				"Process dừng khi đang gửi; không xác định được tin đã tới nền tảng.")
			actionState = "unknown"
		}
		if actionState != "unknown" {
			continue
		}
		if _, err := db.Exec("UPDATE messages SET send_status = 'failed', send_error_code = 'SEND_UNKNOWN', "+
			"send_error_message = 'Không xác định được tin đã gửi; không tự gửi lại.', updated_at = ? WHERE id = ?",
			store.Now(), messageID); err != nil {
			return summary, err
		}
		summary.FailedMessages = append(summary.FailedMessages, messageID)
	}
	return summary, nil
}

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		parsed := 0
		for _, char := range typed {
			if char < '0' || char > '9' {
				return 0
			}
			parsed = parsed*10 + int(char-'0')
		}
		return parsed
	}
	return 0
}

// PruneEvents deletes audit/event rows older than the retention window. The
// events table grew without bound and every dashboard query scanned it.
func PruneEvents(db *store.DB, days int) (int64, error) {
	if db == nil {
		return 0, nil
	}
	if days <= 0 {
		days = 30
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days).Format(jsonx.TimeFormat)
	result, err := db.Exec("DELETE FROM events WHERE created_at < ?", cutoff)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return affected, nil
}
