package webhooks

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/graphclient"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

// handleMessenger normalises the real Meta webhook shape:
//
//	{"object":"page","entry":[{"id":"PAGE","messaging":[{...}]}]}
//
// Each messaging item can be a message, delivery, read, postback or reaction.
// Echo messages are dropped so the bot never answers itself.
func (s *Service) handleMessenger(instanceID string, raw []byte) (map[string]any, *apierr.Error) {
	raw, reason := s.filterMessengerEntries(instanceID, raw)
	if reason != "" {
		return map[string]any{"status": "ignored", "reason": reason}, nil
	}
	events, err := canonical.Messenger{}.ParseEvent(raw, nil)
	if err != nil {
		return map[string]any{"status": "ignored", "reason": "invalid_payload"}, nil
	}
	messages, handles, skipped, failed := 0, 0, 0, 0
	for _, event := range events {
		handles++
		status, _, ingestErr := s.ingestCanonical("messenger", instanceID, event)
		if ingestErr != nil {
			// Retrying cannot create the missing bot; acknowledge instead of
			// making Meta redeliver the same batch forever.
			var apiErr *apierr.Error
			if errors.As(ingestErr, &apiErr) && apiErr.Spec.Code == "BOT_NOT_FOUND" {
				skipped++
				continue
			}
			failed++
			continue
		}
		switch status {
		case "stored", "duplicate":
			messages++
		case "acked":
		default:
			skipped++
		}
	}
	senders := map[string]bool{}
	for _, event := range events {
		if event.Contact.ExternalID != "" {
			senders[event.Contact.ExternalID] = true
		}
	}
	if len(senders) > 0 {
		ids := make([]string, 0, len(senders))
		for id := range senders {
			ids = append(ids, id)
		}
		go s.enrichMessengerContacts(instanceID, ids)
	}
	if failed > 0 {
		// A non-2xx answer makes Meta retry the delivery. Answering 200 here
		// would acknowledge events that were never stored (old bot behaviour).
		return nil, apierr.Unexpected(errors.New(
			strconv.Itoa(failed) + " messenger webhook event(s) were not captured"))
	}
	return map[string]any{"status": "ok", "handled": handles, "messages": messages, "skipped": skipped}, nil
}

// filterMessengerEntries drops entries whose Page does not match the bot's
// configured page_id. Meta delivers every entry of an app subscription, so an
// app subscribed to several Pages would otherwise attribute another Page's
// conversation to this bot and reply with the wrong Page token, which is
// exactly the "(#100) No matching user found" failure. An unconfigured page_id
// keeps accepting deliveries so an existing bot does not go silent on upgrade.
func (s *Service) filterMessengerEntries(instanceID string, raw []byte) ([]byte, string) {
	pageID := s.messengerPageID(instanceID)
	if pageID == "" {
		return raw, ""
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return raw, ""
	}
	entries, _ := payload["entry"].([]any)
	if len(entries) == 0 {
		return raw, ""
	}
	kept := make([]any, 0, len(entries))
	mismatched := 0
	for _, value := range entries {
		entry, _ := value.(map[string]any)
		if id := strings.TrimSpace(asString(entry["id"])); id != "" && id != pageID {
			mismatched++
			continue
		}
		kept = append(kept, value)
	}
	if len(kept) == 0 {
		s.recordMessengerPageMismatch(instanceID, pageID)
		return nil, "page_mismatch"
	}
	if mismatched == 0 {
		return raw, ""
	}
	payload["entry"] = kept
	encoded, err := json.Marshal(payload)
	if err != nil {
		return raw, ""
	}
	return encoded, ""
}

// BackfillMessengerProfiles refreshes name/avatar for conversations that are
// still missing one. Existing threads never receive a new webhook by
// themselves, so this runs after the operator saves a fresh Page token.
func (s *Service) BackfillMessengerProfiles(instanceID string) {
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	rows, err := s.DB.Query(
		"SELECT contact_id FROM conversations WHERE bot_id = ? AND platform = 'messenger' "+
			"AND (contact_name IS NULL OR contact_name = '' OR contact_avatar IS NULL OR contact_avatar = '')",
		asString(bot["id"]))
	if err != nil {
		return
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if id := asString(row["contact_id"]); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	s.enrichMessengerContacts(instanceID, ids)
}

// recentEvent reports whether this bot already logged eventType inside window,
// so a failing Graph call on every message does not flood the activity log.
func (s *Service) recentEvent(botID, eventType string, window time.Duration) bool {
	row, err := s.DB.QueryOne(
		"SELECT created_at FROM events WHERE bot_id = ? AND type = ? ORDER BY created_at DESC LIMIT 1",
		botID, eventType)
	if err != nil || row == nil {
		return false
	}
	created, err := time.Parse(time.RFC3339, asString(row["created_at"]))
	if err != nil {
		return false
	}
	return time.Since(created) < window
}

// recordMessengerTokenExpired marks the bot as auth_error so the UI stops
// showing it as connected while every Graph call (send, name, avatar) fails.
func (s *Service) recordMessengerTokenExpired(botID, message string) {
	_ = s.DB.SetLoginStatus(botID, "auth_error")
	if s.recentEvent(botID, "messenger.token_expired", 10*time.Minute) {
		return
	}
	_ = s.DB.AddEvent(jsonx.NewID("e"), botID, "messenger.token_expired", "error",
		"Page Access Token đã hết hạn hoặc bị thu hồi: "+message+
			" — mở Cấu hình Messenger, dán token mới rồi xác nhận lại.")
	if s.Hub != nil {
		s.Hub.Publish("messenger.token_expired", &botID, "error", map[string]any{"message": message})
	}
}

func (s *Service) recordMessengerProfileFailure(botID, message string) {
	if s.recentEvent(botID, "messenger.profile_failed", 10*time.Minute) {
		return
	}
	_ = s.DB.AddEvent(jsonx.NewID("e"), botID, "messenger.profile_failed", "warning",
		"Không lấy được tên/avatar của khách từ Meta: "+message)
}

func (s *Service) recordMessengerPageMismatch(instanceID, pageID string) {
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	botID := asString(bot["id"])
	_ = s.DB.AddEvent(jsonx.NewID("e"), botID, "webhook.page_mismatch", "warning",
		"Bỏ qua webhook Messenger vì Page nhận tin không phải Page "+pageID+" đã cấu hình cho bot này.")
	if s.Hub != nil {
		s.Hub.Publish("webhook.page_mismatch", &botID, "warning", map[string]any{
			"instance_id":     instanceID,
			"configured_page": pageID,
		})
	}
}

// enrichMessengerContacts fills contact_name/contact_avatar from the Graph API.
// Meta no longer ships the sender name in the webhook payload, so the old bot
// manager and this service both need an extra profile lookup. PSIDs are batched
// (50 per request) so a burst of new senders costs a few calls, not one per
// sender.
func (s *Service) enrichMessengerContacts(instanceID string, senderIDs []string) {
	token := s.messengerToken(instanceID)
	if token == "" {
		return
	}
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	botID := asString(bot["id"])
	needed := make([]string, 0, len(senderIDs))
	for _, senderID := range senderIDs {
		if senderID == "" {
			continue
		}
		existing, _ := s.DB.GetConversationByContact(botID, senderID)
		if existing != nil && asString(existing["contact_name"]) != "" && asString(existing["contact_avatar"]) != "" {
			continue
		}
		needed = append(needed, senderID)
	}
	if len(needed) == 0 {
		return
	}

	for _, contactID := range needed {
		data, err := graphclient.Get(context.Background(), token, "", contactID, url.Values{
			"fields": {"name,first_name,last_name,profile_pic"},
		})
		if err != nil {
			var graphErr *graphclient.Error
			if errors.As(err, &graphErr) && (graphErr.Code == 190 || graphErr.Code == 102 || graphErr.Subcode == 463) {
				s.recordMessengerTokenExpired(botID, graphErr.Message)
				return
			}
			s.recordMessengerProfileFailure(botID, "không gọi được Graph: "+err.Error())
			continue
		}
		if failure, hasErr := data["error"].(map[string]any); hasErr {
			if graphAuthFailure(failure) {
				s.recordMessengerTokenExpired(botID, strings.TrimSpace(asString(failure["message"])))
				return
			}
			continue
		}
		name := strings.TrimSpace(asString(data["name"]))
		if name == "" {
			name = strings.TrimSpace(asString(data["first_name"]) + " " + asString(data["last_name"]))
		}
		pic := profilePictureURL(data["profile_pic"])
		if name == "" && pic == "" {
			continue
		}
		result, execErr := s.DB.Exec("UPDATE conversations SET contact_name = COALESCE(NULLIF(?, ''), contact_name), "+
			"contact_avatar = COALESCE(NULLIF(?, ''), contact_avatar) "+
			"WHERE bot_id = ? AND platform = 'messenger' AND contact_id = ?",
			name, pic, botID, contactID)
		if execErr != nil {
			continue
		}
		affected, _ := result.RowsAffected()
		if affected > 0 && s.Hub != nil {
			conv, _ := s.DB.GetConversationByContact(botID, contactID)
			if conv != nil {
				s.Hub.Publish("conversation.updated", &botID, "info", map[string]any{
					"conversation_id": asString(conv["id"]),
					"contact_name":    name,
					"contact_avatar":  pic,
				})
			}
		}
	}
}

// profilePictureURL extracts the URL from Meta's profile_pic, which is a plain
// string in some responses and a {url,width,height} object in others.
func profilePictureURL(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		return strings.TrimSpace(asString(typed["url"]))
	}
	return ""
}

// graphAuthFailure reports whether a Graph error envelope is a dead token
// (code 190/102 or subcode 463).
func graphAuthFailure(value map[string]any) bool {
	code := graphErrorInt(value["code"])
	subcode := graphErrorInt(value["error_subcode"])
	return code == 190 || code == 102 || subcode == 463
}

func graphErrorInt(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	}
	return 0
}

func (s *Service) intakeMessengerMessage(instanceID, senderID string, item map[string]any, token string) bool {
	message, _ := item["message"].(map[string]any)
	if message == nil {
		return false
	}
	if truthy(message["is_echo"]) || truthy(item["is_echo"]) {
		return false
	}
	mid := asString(message["mid"])
	body := asString(message["text"])
	contentType := "text"
	var mediaPart *store.InboundMedia
	if attachments, ok := message["attachments"].([]any); ok && len(attachments) > 0 {
		attachment, _ := attachments[0].(map[string]any)
		kind := strings.ToLower(asString(attachment["type"]))
		url := nestedString(attachment, "payload", "url")
		mimeType := strings.ToLower(nestedString(attachment, "payload", "mime_type"))
		if url != "" {
			// Legacy direct path: never download inside the webhook. The media
			// handler resolves the URL after the message + job are durable.
			mediaPart = &store.InboundMedia{Source: "url:" + url, Kind: kind, MIME: mimeType}
			if kind == "image" || strings.HasPrefix(mimeType, "image/") {
				contentType = "image"
			} else if kind != "" {
				contentType = kind
			}
		}
		if mediaPart == nil && kind != "" {
			body = strings.TrimSpace(body + " [" + kind + "]")
		}
	}
	status, _, err := s.Messages.IntakeInboundWithMedia("messenger", instanceID, senderID, "", "",
		body, contentType, mid, mediaPart)
	if err != nil {
		return false
	}
	return status == "stored" || status == "duplicate"
}

func (s *Service) intakeMessengerPostback(instanceID, senderID string, item map[string]any) bool {
	postback, _ := item["postback"].(map[string]any)
	if postback == nil {
		return false
	}
	body := strings.TrimSpace(asString(postback["title"]))
	payload := strings.TrimSpace(asString(postback["payload"]))
	if body == "" {
		body = payload
	}
	if body == "" {
		return false
	}
	timestamp := asString(item["timestamp"])
	mid := "pb_" + senderID + "_" + timestamp
	_, _, err := s.Messages.IntakeInbound("messenger", instanceID, senderID, "", "",
		body, "text", "", "", mid)
	return err == nil
}

func (s *Service) intakeMessengerDelivery(item map[string]any, senderID string) int {
	delivery, _ := item["delivery"].(map[string]any)
	if delivery == nil {
		return 0
	}
	mids, _ := delivery["mids"].([]any)
	updated := 0
	for _, value := range mids {
		mid := asString(value)
		if mid == "" {
			continue
		}
		row, err := s.DB.MessageByPlatformID(mid)
		if err != nil || row == nil {
			continue
		}
		if won, err := s.DB.MarkMessageDelivered(asString(row["id"]), "delivered"); err == nil && won {
			updated++
			s.publishStatus(row, "delivered")
		}
	}
	return updated
}

func (s *Service) intakeMessengerRead(instanceID, senderID string, item map[string]any) int {
	read, _ := item["read"].(map[string]any)
	if read == nil {
		return 0
	}
	// Meta only sends a watermark, not message ids. Mark the outbound messages
	// of the matching conversation, never another bot's traffic.
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return 0
	}
	conversation, err := s.DB.GetConversationByContact(asString(bot["id"]), senderID)
	if err != nil || conversation == nil {
		return 0
	}
	rows, err := s.DB.Query("SELECT id, bot_id, conversation_id FROM messages "+
		"WHERE conversation_id = ? AND direction = 'outbound' "+
		"AND send_status IN ('sent','delivered') ORDER BY created_at DESC LIMIT 20",
		asString(conversation["id"]))
	if err != nil {
		return 0
	}
	updated := 0
	for _, row := range rows {
		if won, markErr := s.DB.MarkMessageDelivered(asString(row["id"]), "read"); markErr == nil && won {
			updated++
			s.publishStatus(row, "read")
		}
	}
	return updated
}

func (s *Service) publishStatus(row map[string]any, status string) {
	if s.Hub == nil {
		return
	}
	botID := asString(row["bot_id"])
	s.Hub.Publish("message.send_status_changed", &botID, "info", map[string]any{
		"message_id":      asString(row["id"]),
		"conversation_id": asString(row["conversation_id"]),
		"send_status":     status,
	})
}

// messengerPageID is the Page this instance is bound to. Webhook entries for
// any other Page are ignored instead of being attributed to this bot.
func (s *Service) messengerPageID(instanceID string) string {
	dataDir := filepath.Join(s.BotRoot, "data", "bots", instanceID, "data")
	raw, err := os.ReadFile(filepath.Join(dataDir, "messenger-graph.json"))
	if err != nil {
		return ""
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return ""
	}
	return strings.TrimSpace(asString(values["page_id"]))
}

func (s *Service) messengerVerifyToken(instanceID string) string {
	dataDir := filepath.Join(s.BotRoot, "data", "bots", instanceID, "data")
	raw, err := os.ReadFile(filepath.Join(dataDir, "messenger-graph.json"))
	if err == nil {
		var values map[string]any
		if json.Unmarshal(raw, &values) == nil {
			if value := strings.TrimSpace(asString(values["verify_token"])); value != "" {
				return value
			}
		}
	}
	return s.secret(instanceID, "messenger")
}

func (s *Service) messengerToken(instanceID string) string {
	dataDir := filepath.Join(s.BotRoot, "data", "bots", instanceID, "data")
	for _, name := range []string{".messenger-graph.dpapi.json", "messenger-graph.json"} {
		raw, err := os.ReadFile(filepath.Join(dataDir, name))
		if err != nil {
			continue
		}
		var values map[string]any
		if json.Unmarshal(raw, &values) != nil {
			continue
		}
		if value := strings.TrimSpace(asString(values["page_access_token"])); value != "" {
			return unprotectSecret(value)
		}
	}
	return ""
}

// messengerAppSecret reads the Meta App Secret used to verify
// X-Hub-Signature-256. The old bot manager stored it in the instance's
// messenger-graph secret file; the Go UI mirrors it into the webhook secret
// store, but older configs only have the file.
func (s *Service) messengerAppSecret(instanceID string) string {
	dataDir := filepath.Join(s.BotRoot, "data", "bots", instanceID, "data")
	raw, err := os.ReadFile(filepath.Join(dataDir, ".messenger-graph.dpapi.json"))
	if err != nil {
		return ""
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return ""
	}
	return unprotectSecret(strings.TrimSpace(asString(values["app_secret"])))
}

func unprotectSecret(value string) string {
	if strings.HasPrefix(value, "plain:") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "plain:"))
		if err != nil {
			return ""
		}
		return string(raw)
	}
	plain, err := secrets.Unprotect(value)
	if err != nil {
		return ""
	}
	return plain
}

func downloadAttachment(url, token string) ([]byte, string, error) {
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "", &httpError{status: response.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 25*1024*1024+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) > 25*1024*1024 {
		return nil, "", &httpError{status: 413}
	}
	return raw, strings.ToLower(strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0]), nil
}

type httpError struct{ status int }

func (e *httpError) Error() string {
	return "tải tệp thất bại (HTTP " + jsonx.AsString(e.status) + ")"
}

func nestedString(value map[string]any, keys ...string) string {
	var current any = value
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[key]
	}
	return strings.TrimSpace(asString(current))
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed == "true" || typed == "1"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return false
	}
}
