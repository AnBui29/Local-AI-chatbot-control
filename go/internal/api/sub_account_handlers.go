package api

import (
	"encoding/json"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// subPermissions is the permission blob stored on a child account.
//
//	scope: "all"  -> every bot owned by the parent
//	scope: "selected" -> only the bots listed in bot_ids (access_grants rows)
//	conversation_scope: "all" -> every conversation of the allowed bots
//	conversation_scope: "selected" -> only contacts listed in contacts
//
// Each selected contact carries its own can_send flag, so an account can be
// read-only for one customer while still replying to another. The global
// can_send flag still gates every send.
type subPermissions struct {
	Scope             string       `json:"scope"`
	BotIDs            []string     `json:"bot_ids"`
	CanSend           bool         `json:"can_send"`
	CanEdit           bool         `json:"can_edit_bots"`
	ConversationScope string       `json:"conversation_scope"`
	Contacts          []subContact `json:"contacts"`
}

type subContact struct {
	BotID     string `json:"bot_id"`
	ContactID string `json:"contact_id"`
	CanSend   bool   `json:"can_send"`
}

const maxSubContacts = 300

func parseSubPermissions(raw string) subPermissions {
	perms := subPermissions{Scope: "selected", ConversationScope: "all"}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &perms)
	}
	if perms.Scope != "all" {
		perms.Scope = "selected"
	}
	if perms.ConversationScope != "selected" {
		perms.ConversationScope = "all"
	}
	cleaned := make([]string, 0, len(perms.BotIDs))
	seen := map[string]bool{}
	for _, id := range perms.BotIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	perms.BotIDs = cleaned
	contacts := make([]subContact, 0, len(perms.Contacts))
	contactSeen := map[string]bool{}
	for _, contact := range perms.Contacts {
		botID := strings.TrimSpace(contact.BotID)
		contactID := strings.TrimSpace(contact.ContactID)
		if botID == "" || contactID == "" {
			continue
		}
		key := botID + "\x1f" + contactID
		if contactSeen[key] {
			continue
		}
		contactSeen[key] = true
		contacts = append(contacts, subContact{BotID: botID, ContactID: contactID, CanSend: contact.CanSend})
		if len(contacts) >= maxSubContacts {
			break
		}
	}
	perms.Contacts = contacts
	if perms.ConversationScope != "selected" {
		perms.Contacts = nil
	}
	return perms
}

func encodeSubPermissions(perms subPermissions) string {
	raw, _ := json.Marshal(perms)
	return string(raw)
}

// childPermissions reports the parsed permissions and whether this user is a
// child account at all.
func (a *App) childPermissions(user store.Row) (subPermissions, bool) {
	if asString(user["parent_id"]) == "" {
		return subPermissions{}, false
	}
	return parseSubPermissions(asString(user["permissions_json"])), true
}

func (a *App) canSendMessages(user store.Row) bool {
	perms, isSub := a.childPermissions(user)
	return !isSub || perms.CanSend
}

func (a *App) canEditBots(user store.Row) bool {
	perms, isSub := a.childPermissions(user)
	return !isSub || perms.CanEdit
}

// conversationVisible reports whether a child account may read this
// conversation. A "selected" conversation scope hides every contact that was
// not explicitly ticked; non-child users are unaffected.
func (a *App) conversationVisible(user store.Row, conversation store.Row) bool {
	if asString(user["role"]) == "admin" {
		return true
	}
	perms, isSub := a.childPermissions(user)
	if !isSub || perms.ConversationScope != "selected" {
		return true
	}
	botID := asString(conversation["bot_id"])
	contactID := asString(conversation["contact_id"])
	for _, contact := range perms.Contacts {
		if contact.BotID == botID && contact.ContactID == contactID {
			return true
		}
	}
	return false
}

// conversationCanSend combines the account-wide send flag with the
// per-contact flag. A selected contact without can_send is read-only.
func (a *App) conversationCanSend(user store.Row, conversation store.Row) bool {
	if !a.canSendMessages(user) {
		return false
	}
	perms, isSub := a.childPermissions(user)
	if !isSub || perms.ConversationScope != "selected" {
		return true
	}
	botID := asString(conversation["bot_id"])
	contactID := asString(conversation["contact_id"])
	for _, contact := range perms.Contacts {
		if contact.BotID == botID && contact.ContactID == contactID {
			return contact.CanSend
		}
	}
	return false
}

// allowedConversationContacts returns a nil slice when the account is not
// contact-scoped, and a (possibly empty) slice when it is. The API passes the
// empty slice to the store so a selected scope with no contacts lists nothing.
func (a *App) allowedConversationContacts(user store.Row) []store.ConversationContact {
	perms, isSub := a.childPermissions(user)
	if !isSub || perms.ConversationScope != "selected" {
		return nil
	}
	out := make([]store.ConversationContact, 0, len(perms.Contacts))
	for _, contact := range perms.Contacts {
		out = append(out, store.ConversationContact{BotID: contact.BotID, ContactID: contact.ContactID})
	}
	return out
}

// ownedConversationContacts keeps only (bot, contact) pairs that really exist
// in conversations of bots owned by the parent. Client input cannot grant
// access to another owner's contact or invent a pair.
func (a *App) ownedConversationContacts(parentID string, value any) []subContact {
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]subContact); ok {
			return typed
		}
		return nil
	}
	rows, err := a.DB.Query("SELECT c.bot_id AS bot_id, c.contact_id AS contact_id "+
		"FROM conversations c JOIN bots b ON b.id = c.bot_id "+
		"WHERE b.owner_id = ? AND b.deleted_at IS NULL", parentID)
	if err != nil {
		return nil
	}
	owned := map[string]bool{}
	for _, row := range rows {
		owned[asString(row["bot_id"])+"\x1f"+asString(row["contact_id"])] = true
	}
	out := make([]subContact, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		botID := strings.TrimSpace(asString(entry["bot_id"]))
		contactID := strings.TrimSpace(asString(entry["contact_id"]))
		key := botID + "\x1f" + contactID
		if botID == "" || contactID == "" || seen[key] || !owned[key] {
			continue
		}
		seen[key] = true
		out = append(out, subContact{BotID: botID, ContactID: contactID, CanSend: asBool(entry["can_send"])})
		if len(out) >= maxSubContacts {
			break
		}
	}
	return out
}

// subAccountBlocked enforces the 30-day window and the parent's status on every
// login and session validation.
func (a *App) subAccountBlocked(raw store.Row) *apierr.Error {
	parentID := asString(raw["parent_id"])
	if parentID == "" {
		return nil
	}
	if asString(raw["sub_state"]) == "expired" {
		return apierr.Raise("AUTH_SUB_EXPIRED", nil)
	}
	if expires, ok := store.ParseTime(asString(raw["sub_expires_at"])); !ok || !time.Now().UTC().Before(expires) {
		_, _ = a.DB.ExpireSubAccounts(store.Now())
		return apierr.Raise("AUTH_SUB_EXPIRED", nil)
	}
	parent, err := a.DB.GetUserRaw(parentID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if parent == nil || asString(parent["status"]) != "active" || asString(parent["deleted_at"]) != "" {
		return apierr.Raise("AUTH_DISABLED", nil)
	}
	return nil
}

func subAccountExpiry() string {
	return time.Now().UTC().AddDate(0, 0, store.SubAccountLifetimeDays).Format(jsonx.TimeFormat)
}

// subAccountParent resolves the parent that owns the accounts being managed.
// A regular user manages their own children; an admin may target any parent.
func (a *App) subAccountParent(c *Ctx) (store.Row, *apierr.Error) {
	parentID := asString(c.User["id"])
	if c.IsAdmin() {
		if requested := strings.TrimSpace(firstString(c.Body(), "parent_id")); requested != "" {
			parentID = requested
		} else if requested := strings.TrimSpace(c.Query("parent_id")); requested != "" {
			parentID = requested
		}
	}
	parent, err := a.DB.GetUserRaw(parentID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if parent == nil || asString(parent["deleted_at"]) != "" {
		return nil, apierr.Raise("USER_NOT_FOUND", nil)
	}
	return parent, nil
}

func (a *App) listSubAccounts(c *Ctx) *apierr.Error {
	parent, apiErr := a.subAccountParent(c)
	if apiErr != nil {
		return apiErr
	}
	parentID := asString(parent["id"])
	accounts, err := a.DB.ListSubAccounts(parentID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	used, err := a.DB.CountSubAccounts(parentID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"accounts":   accounts,
		"limit":      asInt(parent["sub_limit"]),
		"used":       used,
		"can_create": asInt(parent["sub_limit"]) > used || asString(parent["role"]) == "admin",
	})
}

func (a *App) createSubAccount(c *Ctx) *apierr.Error {
	// A child account must never create its own children.
	if asString(c.User["parent_id"]) != "" {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con không được tạo tài khoản con.",
		})
	}
	parent, apiErr := a.subAccountParent(c)
	if apiErr != nil {
		return apiErr
	}
	parentID := asString(parent["id"])
	isAdmin := asString(parent["role"]) == "admin"
	used, err := a.DB.CountSubAccounts(parentID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	limit := asInt(parent["sub_limit"])
	if !isAdmin && used >= limit {
		return apierr.Raise("SUB_ACCOUNT_LIMIT", map[string]any{"limit": limit, "used": used})
	}
	payload := c.Body()
	username := auth.NormalizeUsername(firstString(payload, "username"))
	if !auth.ValidUsername(username, false) {
		return apierr.Raise("USERNAME_INVALID", nil)
	}
	password := asString(payload["password"])
	if apiErr := passwordValidationError(username, password); apiErr != nil {
		return apiErr
	}
	displayName := strings.TrimSpace(firstString(payload, "display_name"))
	if displayName == "" {
		displayName = username
	}
	name, ok := auth.ValidateDisplayName(displayName)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
	}
	if existing, err := a.DB.GetUserByUsername(username); err != nil {
		return apierr.Unexpected(err)
	} else if existing != nil {
		return apierr.Raise("USERNAME_TAKEN", nil)
	}
	perms := subPermissions{
		Scope:             strings.TrimSpace(firstString(payload, "scope")),
		CanSend:           asBool(payload["can_send"]),
		CanEdit:           asBool(payload["can_edit_bots"]),
		ConversationScope: strings.TrimSpace(firstString(payload, "conversation_scope")),
	}
	if perms.Scope != "all" {
		perms.Scope = "selected"
		perms.BotIDs = a.ownedBotIDs(parentID, payload["bot_ids"])
	}
	if perms.Scope == "selected" && len(perms.BotIDs) == 0 {
		return apierr.Raise("SUB_ACCOUNT_INVALID", map[string]any{"field": "bot_ids", "reason": "Chọn ít nhất một bot hoặc cấp toàn bộ bot."})
	}
	if perms.ConversationScope == "selected" {
		perms.Contacts = a.ownedConversationContacts(parentID, payload["contacts"])
		if len(perms.Contacts) == 0 {
			return apierr.Raise("SUB_ACCOUNT_INVALID", map[string]any{"field": "contacts", "reason": "Chọn ít nhất một người liên hệ."})
		}
	} else {
		perms.ConversationScope = "all"
		perms.Contacts = nil
	}
	expiresAt := subAccountExpiry()
	created, err := a.DB.CreateSubAccount(store.SubAccountParams{
		ID:              "u_" + jsonx.Hex(8),
		Username:        username,
		DisplayName:     name,
		PasswordHash:    auth.HashPassword(password),
		ParentID:        parentID,
		PermissionsJSON: encodeSubPermissions(perms),
		ExpiresAt:       expiresAt,
		BotIDs:          perms.BotIDs,
		CanSend:         perms.CanSend,
		CanEdit:         perms.CanEdit,
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("sub_account.created", asString(c.User["username"])+" tạo tài khoản con "+username+" (hết hạn "+expiresAt+").", "")
	return c.respondStatus(201, map[string]any{"account": created})
}

func (a *App) patchSubAccount(c *Ctx) *apierr.Error {
	parent, apiErr := a.subAccountParent(c)
	if apiErr != nil {
		return apiErr
	}
	parentID := asString(parent["id"])
	childID := c.Param("user_id")
	existing, err := a.DB.GetUserRaw(childID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil || asString(existing["parent_id"]) != parentID || asString(existing["deleted_at"]) != "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	payload := c.Body()
	perms := parseSubPermissions(asString(existing["permissions_json"]))
	if value, ok := payload["scope"]; ok {
		perms.Scope = strings.TrimSpace(asString(value))
	}
	if value, ok := payload["bot_ids"]; ok {
		perms.BotIDs = a.ownedBotIDs(parentID, value)
	}
	if value, ok := payload["can_send"]; ok {
		perms.CanSend = asBool(value)
	}
	if value, ok := payload["can_edit_bots"]; ok {
		perms.CanEdit = asBool(value)
	}
	if value, ok := payload["conversation_scope"]; ok {
		perms.ConversationScope = strings.TrimSpace(asString(value))
	}
	if value, ok := payload["contacts"]; ok {
		perms.Contacts = a.ownedConversationContacts(parentID, value)
	}
	if perms.Scope != "all" {
		perms.Scope = "selected"
	}
	if perms.Scope == "selected" && len(perms.BotIDs) == 0 {
		return apierr.Raise("SUB_ACCOUNT_INVALID", map[string]any{"field": "bot_ids"})
	}
	if perms.ConversationScope != "selected" {
		perms.ConversationScope = "all"
		perms.Contacts = nil
	} else if len(perms.Contacts) == 0 {
		return apierr.Raise("SUB_ACCOUNT_INVALID", map[string]any{"field": "contacts", "reason": "Chọn ít nhất một người liên hệ."})
	}
	displayName := ""
	if value, ok := payload["display_name"]; ok {
		name, nameOK := auth.ValidateDisplayName(strings.TrimSpace(asString(value)))
		if !nameOK {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "display_name"})
		}
		displayName = name
	}
	expiresAt := asString(existing["sub_expires_at"])
	if err := a.DB.UpdateSubAccount(parentID, childID, displayName, encodeSubPermissions(perms),
		expiresAt, perms.BotIDs, perms.CanSend, perms.CanEdit); err != nil {
		return apierr.Unexpected(err)
	}
	if password := asString(payload["password"]); password != "" {
		if apiErr := passwordValidationError(asString(existing["username"]), password); apiErr != nil {
			return apiErr
		}
		if err := a.DB.SetUserPasswordPolicy(childID, auth.HashPassword(password), false); err != nil {
			return apierr.Unexpected(err)
		}
	}
	a.audit("sub_account.updated", asString(c.User["username"])+" cập nhật tài khoản con "+asString(existing["username"])+".", "")
	updated, err := a.DB.GetUser(childID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"account": updated})
}

func (a *App) deleteSubAccount(c *Ctx) *apierr.Error {
	parent, apiErr := a.subAccountParent(c)
	if apiErr != nil {
		return apiErr
	}
	childID := c.Param("user_id")
	existing, err := a.DB.GetUserRaw(childID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil || asString(existing["parent_id"]) != asString(parent["id"]) {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if err := a.DB.DeleteSubAccount(asString(parent["id"]), childID); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("sub_account.deleted", asString(c.User["username"])+" xóa tài khoản con "+asString(existing["username"])+".", "")
	return c.respond(map[string]any{"deleted": childID})
}

func (a *App) approveSubAccount(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	childID := c.Param("user_id")
	existing, err := a.DB.GetUserRaw(childID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil || asString(existing["parent_id"]) == "" {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	expiresAt := subAccountExpiry()
	if err := a.DB.ApproveSubAccount(childID, expiresAt); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("sub_account.approved", asString(c.User["username"])+" duyệt lại tài khoản con "+
		asString(existing["username"])+" đến "+expiresAt+".", "")
	updated, err := a.DB.GetUser(childID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"account": updated, "expires_at": expiresAt})
}

func (a *App) setSubLimit(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	limit := asInt(c.Body()["sub_limit"])
	if limit < 0 || limit > 100 {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "sub_limit", "min": 0, "max": 100})
	}
	if err := a.DB.SetSubLimit(userID, limit); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("sub_account.limit", asString(c.User["username"])+" đặt hạn mức "+asString(limit)+
		" tài khoản con cho "+asString(target["username"])+".", "")
	updated, err := a.DB.GetUser(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"user": updated})
}

// ownedBotIDs filters a requested bot list down to bots the parent actually owns.
func (a *App) ownedBotIDs(parentID string, value any) []string {
	requested, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]string); ok {
			requested = make([]any, 0, len(typed))
			for _, item := range typed {
				requested = append(requested, item)
			}
		} else {
			return nil
		}
	}
	rows, err := a.DB.Query("SELECT id FROM bots WHERE owner_id = ? AND deleted_at IS NULL", parentID)
	if err != nil {
		return nil
	}
	owned := map[string]bool{}
	for _, row := range rows {
		owned[asString(row["id"])] = true
	}
	out := make([]string, 0, len(requested))
	for _, item := range requested {
		id := strings.TrimSpace(asString(item))
		if id != "" && owned[id] {
			out = append(out, id)
		}
	}
	return out
}
