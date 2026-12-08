package webhooks

import (
	"encoding/base64"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/media"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/store"
)

// ingestCanonical is the single inbound path used by all three adapters. It
// resolves platform media, stores derivatives and writes the canonical message.
func (s *Service) ingestCanonical(platformName, instanceID string, event canonical.Event) (string, store.Row, error) {
	if event.Kind == canonical.KindReaction {
		s.intakeCanonicalReaction(instanceID, event)
		return "reacted", nil, nil
	}
	if event.Kind == canonical.KindAck {
		s.intakeCanonicalAck(instanceID, event)
		return "acked", nil, nil
	}
	if event.Kind != canonical.KindMessage && event.Kind != canonical.KindPostback {
		return "ignored", nil, nil
	}
	contactID := strings.TrimSpace(event.Contact.ExternalID)
	if contactID == "" {
		return "ignored", nil, nil
	}
	// AnBQ only serves 1:1 chats. Group payloads must never create or update a
	// conversation, even if an older connector still forwards them.
	if event.Contact.ThreadType == "group" || strings.HasPrefix(contactID, "group:") {
		return "ignored", nil, nil
	}
	// First gate before any spam/media/intake work: drop traffic for a disabled
	// bot without persisting anything or running the guard.
	if !s.Messages.BotEnabled(instanceID) {
		return "bot_disabled", nil, nil
	}
	body := event.Text()
	contentType := "text"
	decision, spamErr := s.Messages.CheckInboundSpam(instanceID, contactID, body, contentType)
	if spamErr != nil {
		return "", nil, spamErr
	}
	if shouldDropInboundSpam(decision) {
		s.publishSpamDecision(instanceID, contactID, decision)
		return decision.Status, nil, nil
	}
	mediaRef, previewRef := "", ""
	var deferred *store.InboundMedia
	if part, ok := event.PrimaryMedia(); ok {
		source, kind, mime, err := s.spoolCanonicalMedia(platformName, instanceID, event, part)
		if err != nil {
			_ = s.DB.AddEvent(jsonx.NewID("e"), "", "webhook.media_failed", "warning",
				"Không nhận được tệp đính kèm của "+platformName+": "+err.Error())
			body = strings.TrimSpace(stripGenericMediaPlaceholders(body) + " [" + string(part.Kind) + "]")
		} else {
			deferred = &store.InboundMedia{Source: source, Kind: kind, MIME: mime}
			contentType = kind
			body = stripGenericMediaPlaceholders(body)
		}
	}
	sender := messaging.SenderInfo{
		ExternalID: event.Sender.ExternalID,
		Name:       event.Sender.Name,
		Avatar:     event.Sender.Avatar,
	}
	var status string
	var message store.Row
	var err error
	if deferred != nil {
		status, message, err = s.Messages.IntakeInboundWithMediaFromReply(platformName, instanceID, contactID,
			event.Contact.Name, event.Contact.Avatar, sender, body, contentType, event.PlatformID, event.ReplyTo, deferred)
	} else {
		status, message, err = s.Messages.IntakeInboundFromReply(platformName, instanceID, contactID,
			event.Contact.Name, event.Contact.Avatar, sender, body, contentType, mediaRef, previewRef, event.PlatformID, event.ReplyTo)
	}
	if err != nil {
		return "", nil, err
	}
	return status, message, nil
}

// stripGenericMediaPlaceholders drops the connector's "[Image] [image]" style
// labels when the attachment itself was stored. A real caption is preserved.
func stripGenericMediaPlaceholders(body string) string {
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return body
	}
	for _, field := range fields {
		switch strings.ToLower(field) {
		case "[image]", "[video]", "[audio]", "[attachment]", "[file]", "[tệp đính kèm]":
		default:
			return body
		}
	}
	return ""
}

// spoolCanonicalMedia commits a stable source descriptor without network I/O.
// Zalo temporary files/base64 are copied to the spool before ACK; Messenger and
// WhatsApp keep a URL/IDs that the media.ingest worker resolves later.
func (s *Service) spoolCanonicalMedia(platformName, instanceID string, event canonical.Event, part canonical.Part) (string, string, string, error) {
	ref := strings.TrimSpace(part.MediaRef)
	if ref == "" {
		return "", "", "", errMediaPath
	}
	kind := string(part.Kind)
	mimeType := part.MIME
	switch platformName {
	case "messenger":
		if !strings.HasPrefix(ref, "http://") && !strings.HasPrefix(ref, "https://") {
			return "", "", "", errMediaPath
		}
		return "url:" + ref, kind, mimeType, nil
	case "whatsapp":
		if event.PlatformID == "" || event.Contact.ExternalID == "" {
			return "", "", "", errMediaPath
		}
		return "whatsapp:" + event.PlatformID + "|" + event.Contact.ExternalID, kind, mimeType, nil
	case "zalo":
		var raw []byte
		if strings.HasPrefix(ref, "data:") {
			header, encoded, found := strings.Cut(ref, ",")
			if !found {
				return "", "", "", errMediaPath
			}
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return "", "", "", err
			}
			raw = decoded
			if mimeType == "" {
				mimeType = strings.TrimPrefix(strings.SplitN(header, ";", 2)[0], "data:")
			}
		} else {
			loaded, err := s.readMediaPath(ref, instanceID)
			if err != nil {
				return "", "", "", err
			}
			raw = loaded
		}
		path, err := s.spoolMediaBytes(raw)
		if err != nil {
			return "", "", "", err
		}
		return "spool:" + path, kind, mimeType, nil
	}
	return "", "", "", canonical.ErrUnsupported
}

// spoolGenericMediaPath moves a generic webhook upload (chat_media/) into the
// media spool and returns a descriptor for the asynchronous media.ingest job.
// The original upload is removed only after the spool copy is durable.
func (s *Service) spoolGenericMediaPath(mediaPath, instanceID string) (string, string, string, error) {
	target, raw, err := s.readMediaFile(mediaPath, instanceID)
	if err != nil {
		return "", "", "", err
	}
	mimeType := strings.ToLower(mime.TypeByExtension(strings.ToLower(filepath.Ext(target))))
	if mimeType == "" {
		mimeType = strings.ToLower(strings.TrimSpace(strings.SplitN(http.DetectContentType(raw), ";", 2)[0]))
	}
	kind := "document"
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		kind = "image"
	case strings.HasPrefix(mimeType, "video/"):
		kind = "video"
	case strings.HasPrefix(mimeType, "audio/"):
		kind = "audio"
	}
	spoolPath, err := s.spoolMediaBytes(raw)
	if err != nil {
		return "", "", "", err
	}
	_ = os.Remove(target)
	return "spool:" + spoolPath, mimeType, kind, nil
}

type mediaPathCandidate struct {
	root string
	rel  string
}

func (s *Service) mediaPathCandidates(mediaPath, instanceID string) ([]mediaPathCandidate, error) {
	value := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(mediaPath), "\\", "/"), "/")
	if !strings.HasPrefix(value, "chat_media/") {
		return nil, errMediaPath
	}
	relative := strings.TrimPrefix(value, "chat_media/")
	if relative == "" {
		return nil, errMediaPath
	}
	for _, segment := range strings.Split(relative, "/") {
		if segment == ".." {
			return nil, errMediaPath
		}
	}
	candidates := []mediaPathCandidate{
		{root: filepath.Join(s.BotRoot, "data", "chat_media"), rel: relative},
	}
	if instanceID != "" {
		name := filepath.Base(value)
		// Older connectors wrote to the bot's configured media_dir while still
		// sending the logical chat_media/<name> path. Keep those images readable.
		candidates = append(candidates,
			mediaPathCandidate{root: filepath.Join(s.BotRoot, "data", "bots", instanceID, "media"), rel: name},
			mediaPathCandidate{root: filepath.Join(s.BotRoot, "data", "bots", instanceID, "data", "chat_media"), rel: name},
		)
	}
	return candidates, nil
}

func (s *Service) readMediaPath(mediaPath, instanceID string) ([]byte, error) {
	_, raw, err := s.readMediaFile(mediaPath, instanceID)
	return raw, err
}

func (s *Service) readMediaFile(mediaPath, instanceID string) (string, []byte, error) {
	candidates, err := s.mediaPathCandidates(mediaPath, instanceID)
	if err != nil {
		return "", nil, err
	}
	for _, candidate := range candidates {
		target := filepath.Join(candidate.root, filepath.FromSlash(candidate.rel))
		if !pathWithin(candidate.root, target) {
			continue
		}
		raw, err := os.ReadFile(target)
		if err != nil {
			continue
		}
		if len(raw) == 0 || len(raw) > 25*1024*1024 {
			continue
		}
		return target, raw, nil
	}
	return "", nil, errMediaPath
}

func pathWithin(root, target string) bool {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetPath, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(rootPath, targetPath)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func (s *Service) spoolMediaBytes(raw []byte) (string, error) {
	if len(raw) == 0 || len(raw) > 25*1024*1024 {
		return "", errMediaPath
	}
	dir := filepath.Join(s.BotRoot, "data", "media_spool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "in-*.bin")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func (s *Service) storeCanonicalMedia(platformName, instanceID string, event canonical.Event, part canonical.Part) (string, string, string, error) {
	ref := strings.TrimSpace(part.MediaRef)
	if ref == "" {
		return "", "", "", errMediaPath
	}
	if platformName == "zalo" {
		if strings.HasPrefix(ref, "data:") {
			header, encoded, found := strings.Cut(ref, ",")
			if !found {
				return "", "", "", errMediaPath
			}
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return "", "", "", err
			}
			mimeType := part.MIME
			if mimeType == "" {
				mimeType = strings.TrimPrefix(strings.SplitN(header, ";", 2)[0], "data:")
			}
			return s.storeCanonicalBytes(part.Kind, raw, mimeType)
		}
		return s.ingestMediaPath(ref, part.MIME, instanceID)
	}
	if platformName == "messenger" {
		raw, downloadedType, err := downloadAttachment(ref, s.messengerToken(instanceID))
		if err != nil {
			return "", "", "", err
		}
		mimeType := part.MIME
		if mimeType == "" {
			mimeType = downloadedType
		}
		return s.storeCanonicalBytes(part.Kind, raw, mimeType)
	}
	if platformName == "whatsapp" {
		raw, downloadedMIME, err := s.downloadWhatsAppMedia(instanceID, event.PlatformID, event.Contact.ExternalID)
		if err != nil {
			return "", "", "", err
		}
		// GOWA's webhook media map often has no real mime_type (it may be
		// "image"), while DownloadMedia returns the MIME it actually saved.
		// Prefer the downloaded value whenever the webhook one is broad.
		return s.storeCanonicalBytes(part.Kind, raw, preferredMediaMIME(part.MIME, downloadedMIME))
	}
	return "", "", "", canonical.ErrUnsupported
}

// preferredMediaMIME keeps an explicit real webhook MIME, but uses GOWA's
// DownloadMedia result when the webhook value is absent, broad ("image") or a
// non-MIME token such as "application/octet-stream".
func preferredMediaMIME(declared, downloaded string) string {
	declared = strings.TrimSpace(declared)
	downloaded = strings.TrimSpace(downloaded)
	if downloaded == "" {
		return declared
	}
	if declared == "" || !strings.Contains(declared, "/") ||
		declared == "image" || declared == "application/octet-stream" {
		return downloaded
	}
	return declared
}

func (s *Service) storeCanonicalBytes(kind canonical.PartKind, raw []byte, mimeType string) (string, string, string, error) {
	if kind == canonical.PartImage || strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		stored, err := media.SaveBytes(s.BotRoot, raw, mimeType)
		if err != nil {
			return "", "", "", err
		}
		return stored.MediaRef, stored.MediaPreviewRef, stored.ContentType, nil
	}
	stored, err := media.StoreRaw(s.BotRoot, raw, mimeType)
	if err != nil {
		return "", "", "", err
	}
	return stored.MediaRef, stored.MediaPreviewRef, stored.ContentType, nil
}

func (s *Service) intakeCanonicalReaction(instanceID string, event canonical.Event) {
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	conversation, err := s.DB.GetConversationByContact(asString(bot["id"]), event.Contact.ExternalID)
	if err != nil || conversation == nil {
		return
	}
	message, err := s.DB.FindMessageByPlatformID(asString(conversation["id"]), event.PlatformID)
	if err != nil || message == nil {
		return
	}
	messageID := asString(message["id"])
	if _, err := s.DB.SetMessageReaction(messageID, event.Reaction); err != nil {
		return
	}
	if s.Hub != nil {
		botID := asString(bot["id"])
		s.Hub.Publish("message.reacted", &botID, "info", map[string]any{
			"message_id":      messageID,
			"conversation_id": asString(conversation["id"]),
			"emoji":           event.Reaction,
		})
	}
}

func (s *Service) intakeCanonicalAck(instanceID string, event canonical.Event) {
	status := event.AckStatus
	if status == "" {
		status = "delivered"
	}
	for _, platformID := range event.AckIDs {
		platformID = strings.TrimSpace(platformID)
		if platformID == "" {
			continue
		}
		row, err := s.DB.MessageByPlatformID(platformID)
		if err != nil || row == nil {
			continue
		}
		if won, markErr := s.DB.MarkMessageDelivered(jsonx.AsString(row["id"]), status); markErr == nil && won {
			s.publishStatus(row, status)
		}
	}
	if status != "read" || len(event.AckIDs) > 0 || event.Contact.ExternalID == "" {
		return
	}
	// Messenger read receipts carry a watermark, not mids. Mark the outbound
	// messages of that conversation as read.
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return
	}
	conversation, err := s.DB.GetConversationByContact(jsonx.AsString(bot["id"]), event.Contact.ExternalID)
	if err != nil || conversation == nil {
		return
	}
	rows, err := s.DB.Query("SELECT id, bot_id, conversation_id FROM messages "+
		"WHERE conversation_id = ? AND direction = 'outbound' "+
		"AND send_status IN ('sent','delivered') ORDER BY created_at DESC LIMIT 20",
		jsonx.AsString(conversation["id"]))
	if err != nil {
		return
	}
	for _, row := range rows {
		if won, markErr := s.DB.MarkMessageDelivered(jsonx.AsString(row["id"]), "read"); markErr == nil && won {
			s.publishStatus(row, "read")
		}
	}
}
