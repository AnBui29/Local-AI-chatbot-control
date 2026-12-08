package api

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// --- response plumbing ----------------------------------------------------

func (c *Ctx) respond(payload any) *apierr.Error {
	writeJSON(c.W, 200, payload)
	return nil
}

func (c *Ctx) respondStatus(status int, payload any) *apierr.Error {
	writeJSON(c.W, status, payload)
	return nil
}

// --- payload helpers ------------------------------------------------------

// firstString returns the first non-empty string value among keys.
func firstString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := payload[key]; ok {
			if text := strings.TrimSpace(jsonx.AsString(value)); text != "" {
				return text
			}
		}
	}
	return ""
}

func stringList(value any) []string {
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]string); ok {
			return typed
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, jsonx.AsString(item))
	}
	return out
}

func objectList(value any) []map[string]any {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}

// --- authorization helpers ------------------------------------------------

func (a *App) allowedBotIDs(user store.Row) ([]string, bool) {
	if asString(user["role"]) == "admin" {
		return nil, true
	}
	// A child account with scope=all follows the parent's current bots.
	if perms, isSub := a.childPermissions(user); isSub && perms.Scope == "all" {
		parentID := asString(user["parent_id"])
		if parentID == "" {
			return []string{}, false
		}
		owned, err := a.DB.Query("SELECT id FROM bots WHERE owner_id = ? AND deleted_at IS NULL", parentID)
		if err != nil {
			return []string{}, false
		}
		ids := make([]string, 0, len(owned))
		for _, row := range owned {
			ids = append(ids, asString(row["id"]))
		}
		return ids, false
	}
	rows, err := a.DB.Query("SELECT id FROM bots WHERE owner_id = ? AND deleted_at IS NULL UNION "+
		"SELECT bot_id AS id FROM access_grants WHERE state = 'active' "+
		"AND (expires_at IS NULL OR expires_at = '' OR expires_at > ?) "+
		"AND (subject_user_id = ? OR subject = ?) AND bot_id IS NOT NULL",
		asString(user["id"]), store.Now(), asString(user["id"]), asString(user["username"]))
	if err != nil {
		return []string{}, false
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, asString(row["id"]))
	}
	return out, false
}

// requireBotAccess returns the raw bot row when the caller may access it.
func (a *App) requireBotAccess(user store.Row, botID string) (store.Row, *apierr.Error) {
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if asString(user["role"]) != "admin" && asString(bot["owner_id"]) != asString(user["id"]) {
		// A child account with scope=all follows the parent's bots without
		// needing one grant row per bot.
		if perms, isSub := a.childPermissions(user); isSub && perms.Scope == "all" &&
			asString(user["parent_id"]) != "" && asString(bot["owner_id"]) == asString(user["parent_id"]) {
			return bot, nil
		}
		_ = a.DB.ExpireAccessGrants()
		allowed, grantErr := a.DB.HasBotGrant(asString(user["id"]), asString(user["username"]), botID)
		if grantErr != nil {
			return nil, apierr.Unexpected(grantErr)
		}
		if !allowed {
			expired, _ := a.DB.ListAccessGrantsForUser(asString(user["id"]), asString(user["username"]))
			for _, grant := range expired {
				if asString(grant["bot_id"]) == botID && asString(grant["state"]) == "expired" {
					return nil, apierr.Raise("ACCESS_EXPIRED", nil)
				}
			}
			return nil, apierr.Raise("BOT_NOT_FOUND", nil)
		}
	}
	return bot, nil
}

// requireBotGrantScope keeps "may open the bot" separate from "may perform
// this action". Admins, owners and child accounts keep their existing model;
// a direct access grant must contain the exact scope requested.
func (a *App) requireBotGrantScope(user store.Row, botID, scope string) *apierr.Error {
	if asString(user["role"]) == "admin" {
		return nil
	}
	if _, isSub := a.childPermissions(user); isSub {
		return nil
	}
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if asString(bot["owner_id"]) == asString(user["id"]) {
		return nil
	}
	allowed, err := a.DB.HasBotGrantScope(asString(user["id"]), asString(user["username"]), botID, scope)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !allowed {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Quyền truy cập bot không bao gồm " + scope + ".",
		})
	}
	return nil
}

// requireBotManageScope gates actions that expose or change bot credentials
// (login QR, worker controls). Owners and admins pass; a child account needs
// can_edit_bots; a delegated user needs the manage_bot grant scope.
func (a *App) requireBotManageScope(user store.Row, botID string) *apierr.Error {
	if asString(user["role"]) == "admin" {
		return nil
	}
	bot, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	if asString(bot["owner_id"]) == asString(user["id"]) {
		return nil
	}
	if !a.canEditBots(user) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con không có quyền quản lý bot.",
		})
	}
	return a.requireBotGrantScope(user, botID, "manage_bot")
}

func (a *App) requireConversationAccess(user store.Row, conversationID string) (store.Row, *apierr.Error) {
	conversation, err := a.DB.GetConversation(conversationID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return nil, apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if _, apiErr := a.requireBotAccess(user, asString(conversation["bot_id"])); apiErr != nil {
		return nil, apiErr
	}
	if !a.conversationVisible(user, conversation) {
		return nil, apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	return conversation, nil
}

// requireMediaAccess lets an admin read anything; a user only sees media they
// uploaded or that belongs to a bot they may view through ownership, a child
// account or an access grant.
func (a *App) requireMediaAccess(user store.Row, reference string) (string, *apierr.Error) {
	owner, err := a.DB.ResolveMediaOwner(reference)
	if err != nil {
		return "", apierr.Unexpected(err)
	}
	if asString(user["role"]) == "admin" {
		return owner, nil
	}
	if owner == asString(user["id"]) {
		return owner, nil
	}
	// Announcement images are readable by every signed-in account while the
	// notice is live, even though an administrator uploaded them.
	announcementRows, err := a.DB.Query("SELECT 1 AS found FROM announcements "+
		"WHERE enabled = 1 AND (expires_at = '' OR julianday(expires_at) > julianday(?)) "+
		"AND (image_ref = ? OR image_preview_ref = ?) LIMIT 1",
		store.Now(), reference, reference)
	if err != nil {
		return "", apierr.Unexpected(err)
	}
	if len(announcementRows) > 0 {
		return owner, nil
	}
	rows, err := a.DB.Query("SELECT DISTINCT b.id AS bot_id, b.owner_id, c.contact_id AS contact_id FROM messages m "+
		"JOIN conversations c ON c.id = m.conversation_id "+
		"JOIN bots b ON b.id = c.bot_id WHERE (m.media_ref = ? OR m.media_preview_ref = ?)",
		reference, reference)
	if err != nil {
		return "", apierr.Unexpected(err)
	}
	for _, row := range rows {
		if _, apiErr := a.requireBotAccess(user, asString(row["bot_id"])); apiErr == nil {
			conversation := store.Row{
				"bot_id":     asString(row["bot_id"]),
				"contact_id": asString(row["contact_id"]),
			}
			if !a.conversationVisible(user, conversation) {
				continue
			}
			if botOwner := asString(row["owner_id"]); botOwner != "" {
				return botOwner, nil
			}
			return owner, nil
		}
	}
	return "", apierr.Raise("MEDIA_NOT_FOUND", nil)
}

// --- bot summary ----------------------------------------------------------

// botSummary mirrors api._bot_summary.
func (a *App) botSummary(bot store.Row, isAdmin bool) (store.Row, error) {
	conversations, err := a.DB.Count("SELECT COUNT(*) AS c FROM conversations WHERE bot_id = ?", asString(bot["id"]))
	if err != nil {
		return nil, err
	}
	unread, err := a.DB.Count("SELECT COALESCE(SUM(unread_count), 0) AS c FROM conversations WHERE bot_id = ?", asString(bot["id"]))
	if err != nil {
		return nil, err
	}
	lastInbound, err := a.DB.QueryOne("SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id "+
		"WHERE c.bot_id = ? AND m.direction = 'inbound' ORDER BY m.created_at DESC LIMIT 1", asString(bot["id"]))
	if err != nil {
		return nil, err
	}
	pending, err := a.DB.ListBotPendingMessageIDs(asString(bot["id"]))
	if err != nil {
		return nil, err
	}
	out := a.publicBot(bot, isAdmin)
	out["active_conversations"] = conversations
	out["unread_count"] = unread
	out["pending_messages"] = len(pending)
	out["pending_message_count"] = len(pending)
	lastInboundAt := ""
	if lastInbound != nil {
		lastInboundAt = asString(lastInbound["created_at"])
	}
	out["last_inbound_at"] = lastInboundAt
	out["last_error"] = nil
	return out, nil
}

// botIdentityPayload returns the active platform identity and the latest
// conflict recorded for a bot. Both are UI-facing objects, not raw rows.
func (a *App) botIdentityPayload(botID string, includeOwner bool) (any, any, error) {
	identity, err := a.DB.ActivePlatformIdentity(botID)
	if err != nil {
		return nil, nil, err
	}
	var identityPayload any
	if identity != nil {
		identityPayload = map[string]any{
			"platform":     identity["platform"],
			"identity_key": identity["identity_key"],
			"display_name": identity["display_name"],
			"phone":        identity["phone"],
			"owner_id":     identity["owner_id"],
			"bound_at":     identity["bound_at"],
		}
	}
	raw, err := a.DB.GetBotRaw(botID)
	if err != nil {
		return nil, nil, err
	}
	var conflictPayload any
	if raw != nil {
		if encoded := strings.TrimSpace(asString(raw["identity_conflict_json"])); encoded != "" {
			var parsed map[string]any
			if json.Unmarshal([]byte(encoded), &parsed) == nil {
				if !includeOwner {
					delete(parsed, "holder_owner")
					delete(parsed, "holder_owner_id")
				}
				conflictPayload = parsed
			}
		}
	}
	return identityPayload, conflictPayload, nil
}

// --- bot.json -------------------------------------------------------------

func (a *App) botConfigPath(instanceID string) string {
	return filepath.Join(a.Settings.BotsDir, instanceID, "bot.json")
}

func (a *App) readBotJSON(instanceID string) map[string]any {
	raw, err := os.ReadFile(a.botConfigPath(instanceID))
	if err != nil {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return map[string]any{}
	}
	return decoded
}

// writeBotJSON persists instance configuration, optionally merging dotted keys.
func (a *App) writeBotJSON(instanceID string, data map[string]any, merge bool) error {
	target := a.botConfigPath(instanceID)
	existing := map[string]any{}
	if merge {
		existing = a.readBotJSON(instanceID)
		for key, value := range data {
			setDotted(existing, key, value)
		}
	} else {
		existing = data
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(target, raw, 0o644)
}

func setDotted(target map[string]any, key string, value any) {
	parts := strings.Split(key, ".")
	node := target
	for _, part := range parts[:len(parts)-1] {
		child, ok := node[part].(map[string]any)
		if !ok {
			child = map[string]any{}
			node[part] = child
		}
		node = child
	}
	node[parts[len(parts)-1]] = value
}

// readPrompt returns prompt_override or the referenced prompt file.
func (a *App) readPrompt(instanceID string) string {
	config := a.readBotJSON(instanceID)
	override := asString(config["prompt_override"])
	if override != "" {
		return override
	}
	paths, _ := config["paths"].(map[string]any)
	if paths == nil {
		return ""
	}
	promptPath := asString(paths["prompt_file"])
	if promptPath == "" {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(a.botConfigPath(instanceID)), promptPath)
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() || info.Size() >= 200_000 {
		return ""
	}
	raw, err := os.ReadFile(candidate)
	if err != nil {
		return ""
	}
	return string(raw)
}

// --- ports and identities -------------------------------------------------

func defaultPort(platform string) int {
	switch platform {
	case "zalo":
		return 5010
	case "messenger":
		return 5410
	case "whatsapp":
		return 5110
	}
	return 5000
}

func portOpen(port int) bool {
	connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	connection.Close()
	return true
}

func (a *App) assertPortAvailable(port int, botID string) *apierr.Error {
	if port < 1 || port > 65535 {
		return apierr.Raise("PORT_IN_USE", map[string]any{"reason": "worker_port nằm ngoài khoảng hợp lệ"})
	}
	row, err := a.DB.QueryOne("SELECT id FROM bots WHERE worker_port = ? AND id != ?", port, botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if row != nil || portOpen(port) {
		return apierr.Raise("PORT_IN_USE", map[string]any{"port": port})
	}
	return nil
}

func (a *App) allocateWorkerPort(platformName string, requested *int) (int, *apierr.Error) {
	if requested != nil {
		if apiErr := a.assertPortAvailable(*requested, ""); apiErr != nil {
			return 0, apiErr
		}
		return *requested, nil
	}
	rows, err := a.DB.Query("SELECT worker_port FROM bots WHERE worker_port IS NOT NULL")
	if err != nil {
		return 0, apierr.Unexpected(err)
	}
	used := map[int]bool{}
	for _, row := range rows {
		used[asInt(row["worker_port"])] = true
	}
	base := defaultPort(platformName)
	for port := base; port < base+200; port++ {
		if used[port] || portOpen(port) {
			continue
		}
		return port, nil
	}
	return 0, apierr.Raise("PORT_IN_USE", map[string]any{"reason": "Không còn cổng worker trống cho nền tảng này."})
}

// nextBotIdentity generates "<username>-<platform>-<nn>" and the bot id.
func (a *App) nextBotIdentity(ownerID, username, platformName string) (string, string, *apierr.Error) {
	prefix := fmt.Sprintf("%s-%s-", username, platformName)
	rows, err := a.DB.Query("SELECT instance_id FROM bots WHERE owner_id = ? AND platform = ? AND instance_id LIKE ?",
		ownerID, platformName, prefix+"%")
	if err != nil {
		return "", "", apierr.Unexpected(err)
	}
	highest := 0
	for _, row := range rows {
		suffix := strings.TrimPrefix(asString(row["instance_id"]), prefix)
		if number, err := strconv.Atoi(suffix); err == nil && number > highest {
			highest = number
		}
	}
	number := highest + 1
	if number > 99 {
		return "", "", apierr.Raise("INSTANCE_ID_TAKEN", map[string]any{
			"reason": "Tài khoản đã đạt giới hạn 99 bot cho nền tảng này.",
		})
	}
	instanceID := fmt.Sprintf("%s%02d", prefix, number)
	botID := fmt.Sprintf("b_%s_%s_%02d", username, platformName, number)
	for {
		existing, err := a.DB.GetBotByInstance(instanceID)
		if err != nil {
			return "", "", apierr.Unexpected(err)
		}
		if existing == nil {
			break
		}
		number++
		if number > 99 {
			return "", "", apierr.Raise("INSTANCE_ID_TAKEN", nil)
		}
		instanceID = fmt.Sprintf("%s%02d", prefix, number)
		botID = fmt.Sprintf("b_%s_%s_%02d", username, platformName, number)
	}
	return instanceID, botID, nil
}

// --- misc -----------------------------------------------------------------

func truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// normalizeBotName keeps letters (not modifier/superscript letters), digits,
// spaces and - _ . & ' only, capped at 20 runes. Symbols such as 《》 and the
// superscript letters in "ᵗʳᵉⁿᵈⁱⁿᵍ" are rejected so a name cannot spoof tabs or
// break layouts.
func normalizeBotName(raw string) (string, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", false
	}
	joined := strings.Join(fields, " ")
	var builder strings.Builder
	for _, r := range joined {
		switch {
		case unicode.IsLetter(r) && !unicode.Is(unicode.Lm, r):
			builder.WriteRune(r)
		case unicode.IsDigit(r):
			builder.WriteRune(r)
		case r == ' ' || r == '-' || r == '_' || r == '.' || r == '&' || r == '\'':
			builder.WriteRune(r)
		default:
			return "", false
		}
	}
	name := strings.TrimSpace(builder.String())
	if name == "" || utf8.RuneCountInString(name) > 20 {
		return "", false
	}
	return name, true
}
