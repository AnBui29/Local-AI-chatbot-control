package webhooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"botcontrolplane/internal/canonical"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/media"
	"botcontrolplane/internal/queue"
)

type mediaIngestJob struct {
	MessageID         string `json:"message_id"`
	Platform          string `json:"platform"`
	InstanceID        string `json:"instance_id"`
	ContactID         string `json:"contact_id"`
	PlatformMessageID string `json:"platform_message_id"`
	Kind              string `json:"kind"`
	MIME              string `json:"mime"`
	Source            string `json:"source"`
}

// HandleMediaJob is the media.ingest outbox handler: no network or transcode
// runs in the webhook. A successful or failed ingest always enqueues the inbound
// guard afterwards, so the message is still classified exactly once.
func (s *Service) HandleMediaJob(topic string, payload []byte) error {
	if topic != "media.ingest" {
		return fmt.Errorf("unsupported outbox topic %q", topic)
	}
	var job mediaIngestJob
	if err := json.Unmarshal(payload, &job); err != nil {
		return err
	}
	if job.MessageID == "" {
		return fmt.Errorf("media.ingest payload has no message_id")
	}
	message, err := s.DB.GetMessage(job.MessageID)
	if err != nil {
		return err
	}
	if message == nil {
		return nil
	}
	status := jsonx.AsString(message["media_status"])
	if status == "ready" || status == "failed" {
		return s.enqueueGuardAfterMedia(job.MessageID)
	}
	if status != "pending" {
		return nil
	}
	botPtr := s.mediaBotPtr(jsonx.AsString(message["conversation_id"]))

	raw, downloadedMIME, err := s.loadMediaSource(job)
	if err != nil {
		_ = s.DB.AddEvent(jsonx.NewID("e"), "", "media.ingest_failed", "warning",
			"Không tải được tệp đính kèm của "+job.Platform+": "+err.Error())
		_, _ = s.DB.UpdateMessageMedia(job.MessageID, "", "", jsonx.AsString(message["content_type"]), "failed", 0, 0)
		_ = s.DB.AppendMessageBody(job.MessageID, " ["+job.Kind+"]")
		_ = s.Hub.Publish("media.failed", botPtr, "warning", map[string]any{
			"message_id": job.MessageID, "conversation_id": jsonx.AsString(message["conversation_id"]),
			"error": err.Error(),
		})
		return s.enqueueGuardAfterMedia(job.MessageID)
	}
	// The WhatsApp webhook often carries a broad media_type ("image") while
	// GOWA's download result has the real image/jpeg or image/gif. Prefer the
	// downloaded MIME so media.SaveBytes does not reject a valid attachment.
	mimeType := preferredMediaMIME(job.MIME, downloadedMIME)
	mediaRef, previewRef, contentType, err := s.storeCanonicalBytes(canonical.PartKind(job.Kind), raw, mimeType)
	if err != nil {
		_ = s.DB.AddEvent(jsonx.NewID("e"), "", "media.store_failed", "warning",
			"Không lưu được tệp đính kèm của "+job.Platform+": "+err.Error())
		_, _ = s.DB.UpdateMessageMedia(job.MessageID, "", "", jsonx.AsString(message["content_type"]), "failed", 0, 0)
		_ = s.DB.AppendMessageBody(job.MessageID, " ["+job.Kind+"]")
		return s.enqueueGuardAfterMedia(job.MessageID)
	}
	width, height := media.Dimensions(s.BotRoot, mediaRef)
	if _, err := s.DB.UpdateMessageMedia(job.MessageID, mediaRef, previewRef, contentType, "ready", width, height); err != nil {
		return err
	}
	_ = s.Hub.Publish("media.ready", botPtr, "info", map[string]any{
		"message_id": job.MessageID, "conversation_id": jsonx.AsString(message["conversation_id"]),
		"media_ref": mediaRef, "preview_ref": previewRef, "content_type": contentType,
		"media_width": width, "media_height": height,
	})
	return s.enqueueGuardAfterMedia(job.MessageID)
}

func (s *Service) loadMediaSource(job mediaIngestJob) ([]byte, string, error) {
	switch {
	case strings.HasPrefix(job.Source, "url:"):
		return downloadAttachment(strings.TrimPrefix(job.Source, "url:"), s.messengerToken(job.InstanceID))
	case strings.HasPrefix(job.Source, "whatsapp:"):
		parts := strings.SplitN(strings.TrimPrefix(job.Source, "whatsapp:"), "|", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, "", errMediaPath
		}
		return s.downloadWhatsAppMedia(job.InstanceID, parts[0], parts[1])
	case strings.HasPrefix(job.Source, "spool:"):
		path := strings.TrimPrefix(job.Source, "spool:")
		root := filepath.Join(s.BotRoot, "data", "media_spool")
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, "", err
		}
		absolutePath, err := filepath.Abs(path)
		if err != nil {
			return nil, "", err
		}
		relative, err := filepath.Rel(absoluteRoot, absolutePath)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			return nil, "", errMediaPath
		}
		raw, err := os.ReadFile(absolutePath)
		if err != nil {
			return nil, "", err
		}
		if len(raw) == 0 || len(raw) > 25*1024*1024 {
			return nil, "", errMediaPath
		}
		return raw, job.MIME, nil
	}
	return nil, "", errMediaPath
}

func (s *Service) enqueueGuardAfterMedia(messageID string) error {
	message, err := s.DB.GetMessage(messageID)
	if err != nil || message == nil {
		return err
	}
	job := &queue.Job{
		JobID:          jsonx.NewID("j"),
		MessageID:      messageID,
		ConversationID: jsonx.AsString(message["conversation_id"]),
		Queue:          queue.AIReply,
	}
	return s.DB.OutboxEnqueue("inbound.guard", "inbound:"+messageID, job, time.Now().UTC())
}

// mediaBotPtr resolves the owning bot so realtime media events reach the
// operator; events published without a bot_id are admin-only.
func (s *Service) mediaBotPtr(conversationID string) *string {
	if conversationID == "" {
		return nil
	}
	conversation, err := s.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		return nil
	}
	botID := jsonx.AsString(conversation["bot_id"])
	if botID == "" {
		return nil
	}
	return &botID
}
