// Package messaging implements inbound intake, manual send and AI queueing.
package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/platform"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

const ClientTokenTTLSeconds = 600

// AIClient is the inbound guard surface messaging needs. *ai.Brain implements
// it in the in-process runtime.
type AIClient interface {
	FeatureInbound(ctx context.Context, botID, conversationID, messageID string) (map[string]any, error)
	PluginsRun(ctx context.Context, botID, conversationID, messageID string,
		bindings []features.PlanBinding, planHash string) (map[string]any, error)
}

type Service struct {
	DB      *store.DB
	Hub     *realtime.Hub
	Queue   *queue.Queue
	BotRoot string
	AI      AIClient
	Logger  *slog.Logger

	guardMu        sync.Mutex
	guardFailures  map[string]int
	guardOpenUntil map[string]time.Time

	// spamMu keeps read/modify/write of sliding windows accurate even when a
	// contact's webhook deliveries arrive concurrently.
	spamMu sync.Mutex
}

func New(db *store.DB, hub *realtime.Hub, q *queue.Queue, botRoot string, aiClient AIClient, logger *slog.Logger) *Service {
	return &Service{
		DB: db, Hub: hub, Queue: q, BotRoot: botRoot, AI: aiClient, Logger: logger,
		guardFailures: map[string]int{}, guardOpenUntil: map[string]time.Time{},
	}
}

// NewID mirrors the Python prefix + 8 random bytes contract.
func NewID(prefix string) string { return jsonx.NewID(prefix) }

func preview(body *string) string {
	if body == nil {
		return ""
	}
	runes := []rune(*body)
	if len(runes) > 80 {
		runes = runes[:80]
	}
	return string(runes)
}

func botPtr(value string) *string { return &value }

// botCanAutoReply reports whether a bot is enabled and connected enough to run
// automatic AI work (guard, queueing, requeue). `enabled` is the first and
// independent condition: StopBot sets activity/login status too, but a bot can
// also be disabled while its connector stays "connected", so status alone must
// never admit automatic work.
func botCanAutoReply(bot store.Row) bool {
	return bot != nil &&
		asBool(bot["enabled"]) &&
		asString(bot["activity_status"]) == "running" &&
		asString(bot["login_status"]) == "connected"
}

// BotEnabled reports whether the bot's `enabled` flag is on. It is the first
// gate every inbound path must pass before any spam/media/intake work.
func (s *Service) BotEnabled(instanceID string) bool {
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return false
	}
	return asBool(bot["enabled"])
}

// CheckInboundSpam applies the global per-contact anti-spam limits before any
// webhook media or message is persisted. unknown instances are left to the
// normal intake path so the caller can return the existing bot_not_found error.
func (s *Service) CheckInboundSpam(instanceID, contactID, body, contentType string) (store.InboundSpamDecision, error) {
	bot, err := s.DB.GetBotByInstance(instanceID)
	if err != nil || bot == nil {
		return store.InboundSpamDecision{Status: store.InboundSpamAllowed}, err
	}
	botID := asString(bot["id"])
	if code, blocked, guardErr := s.DB.PersistentGuardBlock(botID, contactID); guardErr != nil {
		return store.InboundSpamDecision{}, guardErr
	} else if blocked {
		return store.InboundSpamDecision{
			Status:  store.InboundSpamGuardBlocked,
			Blocked: true,
			Reason:  code,
		}, nil
	}
	s.spamMu.Lock()
	defer s.spamMu.Unlock()
	return s.DB.EvaluateInboundSpam(botID, contactID, body, contentType)
}

// SenderInfo is who wrote a message inside a group thread. It is empty for 1:1
// chats, where the contact is the only participant that matters.
type SenderInfo struct {
	ExternalID string
	Name       string
	Avatar     string
}

// IntakeInbound persists an inbound message, publishes the event and queues AI.
func (s *Service) IntakeInbound(platformName, instanceID, contactID, contactName, contactAvatar string, body, contentType, mediaRef, mediaPreviewRef, platformMessageID string) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		SenderInfo{}, body, contentType, mediaRef, mediaPreviewRef, platformMessageID, "", nil)
}

// IntakeInboundFrom is IntakeInbound plus the group sender identity.
func (s *Service) IntakeInboundFrom(platformName, instanceID, contactID, contactName, contactAvatar string, sender SenderInfo, body, contentType, mediaRef, mediaPreviewRef, platformMessageID string) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		sender, body, contentType, mediaRef, mediaPreviewRef, platformMessageID, "", nil)
}

// IntakeInboundFromReply is IntakeInboundFrom plus the platform id of the
// message the customer quoted/replied to, if the adapter provides one.
func (s *Service) IntakeInboundFromReply(platformName, instanceID, contactID, contactName, contactAvatar string,
	sender SenderInfo, body, contentType, mediaRef, mediaPreviewRef, platformMessageID, quotedPlatformMessageID string) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		sender, body, contentType, mediaRef, mediaPreviewRef, platformMessageID, quotedPlatformMessageID, nil)
}

// IntakeInboundWithMedia defers the download/transcode to a durable media.ingest
// job. Only the stable source descriptor and a pending status are committed in
// the webhook transaction; guard/model start after media.ready.
func (s *Service) IntakeInboundWithMedia(platformName, instanceID, contactID, contactName, contactAvatar string,
	body, contentType, platformMessageID string, media *store.InboundMedia) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		SenderInfo{}, body, contentType, "", "", platformMessageID, "", media)
}

// IntakeInboundWithMediaFrom is IntakeInboundWithMedia plus the group sender.
func (s *Service) IntakeInboundWithMediaFrom(platformName, instanceID, contactID, contactName, contactAvatar string,
	sender SenderInfo, body, contentType, platformMessageID string, media *store.InboundMedia) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		sender, body, contentType, "", "", platformMessageID, "", media)
}

// IntakeInboundWithMediaFromReply is IntakeInboundWithMediaFrom plus the quoted
// platform message id.
func (s *Service) IntakeInboundWithMediaFromReply(platformName, instanceID, contactID, contactName, contactAvatar string,
	sender SenderInfo, body, contentType, platformMessageID, quotedPlatformMessageID string,
	media *store.InboundMedia) (string, store.Row, error) {
	return s.intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar,
		sender, body, contentType, "", "", platformMessageID, quotedPlatformMessageID, media)
}

func (s *Service) intakeInbound(platformName, instanceID, contactID, contactName, contactAvatar string,
	sender SenderInfo, body, contentType, mediaRef, mediaPreviewRef, platformMessageID, quotedPlatformMessageID string,
	media *store.InboundMedia) (string, store.Row, error) {
	messageID := NewID("m")
	conversationID := fmt.Sprintf("c_%s_%s", instanceID, contactHash(contactID))
	guardJob := &queue.Job{
		JobID:          NewID("j"),
		MessageID:      messageID,
		ConversationID: conversationID,
		ContactID:      contactID,
		Queue:          queue.AIReply,
	}
	params := store.IngestInboundParams{
		Platform:                platformName,
		InstanceID:              instanceID,
		ContactID:               contactID,
		ContactName:             contactName,
		ContactAvatar:           contactAvatar,
		Body:                    body,
		ContentType:             contentType,
		MediaRef:                mediaRef,
		MediaPreviewRef:         mediaPreviewRef,
		PlatformMessageID:       platformMessageID,
		QuotedPlatformMessageID: quotedPlatformMessageID,
		ConversationID:          conversationID,
		MessageID:               messageID,
		SenderExternalID:        sender.ExternalID,
		SenderName:              sender.Name,
		SenderAvatar:            sender.Avatar,
		JobPayload:              guardJob,
		JobDedupeKey:            "inbound:" + messageID,
	}
	if media != nil {
		params.MediaStatus = "pending"
		params.MediaSource = media.Source
		params.JobTopic = "media.ingest"
		params.JobDedupeKey = "media:" + messageID
		params.JobPayload = map[string]any{
			"message_id":          messageID,
			"platform":            platformName,
			"instance_id":         instanceID,
			"contact_id":          contactID,
			"platform_message_id": platformMessageID,
			"kind":                media.Kind,
			"mime":                media.MIME,
			"source":              media.Source,
		}
	}
	result, err := s.DB.IngestInboundAtomic(params)
	if err != nil {
		return "", nil, err
	}
	if result.Status == "bot_not_found" {
		return "bot_not_found", nil, nil
	}
	if result.Status == "bot_disabled" {
		// Nothing was persisted; do not publish conversation/message events for
		// traffic that belongs to a stopped bot.
		return "bot_disabled", nil, nil
	}
	if result.Status == "chat_blocked" {
		return "chat_blocked", nil, nil
	}
	bot := result.Bot
	conversation := result.Conversation
	message := result.Message
	if result.Status == "duplicate" {
		return "duplicate", message, nil
	}
	guardJob.BotID = asString(bot["id"])
	if result.ConversationCreated {
		s.Hub.Publish("conversation.created", botPtr(asString(bot["id"])), "info", map[string]any{
			"conversation_id": conversation["id"],
			"contact_id":      contactID,
			"contact_name":    nullableString(contactName),
			"contact_avatar":  conversation["contact_avatar"],
			"platform":        platformName,
		})
	}
	s.Hub.Publish("message.received", botPtr(asString(bot["id"])), "info", map[string]any{
		"message_id":      messageID,
		"conversation_id": conversation["id"],
		"body_preview":    preview(optional(body)),
		"content_type":    contentType,
	})

	// F2: the webhook only commits the message + durable guard job. Guard and
	// model dispatch happen in the outbox dispatcher, outside the request path.
	// The row is the source of truth; there is no in-process inbound queue.
	return "stored", message, nil
}

func (s *Service) processInboundGuard(bot, conversation, message store.Row) error {
	botID := asString(bot["id"])
	conversationID := asString(conversation["id"])
	messageID := asString(message["id"])
	// A replayed/stale guard job must never call the guard AI for a bot that has
	// been turned off since the job was created.
	if !asBool(bot["enabled"]) {
		_ = s.DB.SetConversationState(conversationID, "needs_reply")
		return nil
	}
	blocked, warn, reason, err := s.guardVerdict(botID, conversationID, messageID, bot)
	if err != nil {
		// Fail closed: a guard verdict that could not be obtained must not let
		// the model run. The outbox row stays pending and is retried.
		return err
	}
	if err := s.DB.ResetFeatureState(botID, asString(conversation["contact_id"]), "followup"); err != nil && s.Logger != nil {
		s.Logger.Warn("followup.reset_failed", "bot_id", botID,
			"contact_id", asString(conversation["contact_id"]), "error", err.Error())
	}
	if blocked {
		s.recordFeatureBlock(bot, conversation, messageID, asString(conversation["contact_id"]), reason, warn)
		return nil
	}
	_, err = s.enqueueAI(bot, conversation, message)
	return err
}

// HandleOutboxJob runs durable work that must not live only in the webhook.
// Today it owns the inbound guard bridge; F2 can move the body into the AI
// worker without changing the row contract.
func (s *Service) HandleOutboxJob(topic string, payload []byte) error {
	if topic != "inbound.guard" {
		return fmt.Errorf("unsupported outbox topic %q", topic)
	}
	var job queue.Job
	if err := json.Unmarshal(payload, &job); err != nil {
		return err
	}
	if job.MessageID == "" {
		return fmt.Errorf("inbound.guard payload has no message_id")
	}
	message, err := s.DB.GetMessage(job.MessageID)
	if err != nil {
		return err
	}
	if message == nil {
		return nil
	}
	conversationID := asString(message["conversation_id"])
	conversation, err := s.DB.GetConversation(conversationID)
	if err != nil {
		return err
	}
	if conversation == nil {
		return nil
	}
	bot, err := s.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return err
	}
	if bot == nil {
		return nil
	}
	s.chargeInboundDisplay(bot, message)
	return s.processInboundGuard(bot, conversation, message)
}

func (s *Service) chargeInboundDisplay(bot store.Row, message store.Row) {
	if asString(message["direction"]) != "inbound" {
		return
	}
	ownerID := asString(bot["owner_id"])
	if ownerID == "" {
		return
	}
	if owner, err := s.DB.GetUserRaw(ownerID); err == nil && owner != nil && asString(owner["role"]) == "admin" {
		return
	}
	messageID := asString(message["id"])
	_, err := s.DB.ConsumeTokens(ownerID, "inbound:"+messageID, features.InboundDisplayCost(), "inbound_display")
	if err == store.ErrInsufficientTokens {
		_ = s.DB.AddEvent(NewID("e"), asString(bot["id"]), "billing.inbound_insufficient", "warning",
			"Không đủ token để tính phí tin khách gửi về; tin vẫn được hiển thị.")
		return
	}
	if err != nil && s.Logger != nil {
		s.Logger.Warn("billing.inbound_charge_failed", "bot_id", asString(bot["id"]),
			"message_id", messageID, "error", err.Error())
	}
}

// guardBindings returns the AI-run guard segment in global plan order. Go
// bindings and plugins not implemented by the Python endpoint are omitted.
func guardBindings(botRoot string) []features.PlanBinding {
	if strings.TrimSpace(botRoot) == "" {
		return nil
	}
	manifests := features.New(botRoot).Load()
	if len(manifests) == 0 {
		return nil
	}
	plan := features.ExecutionPlan(manifests, "inbound.pre_ai")
	out := make([]features.PlanBinding, 0, len(plan))
	for _, binding := range plan {
		if binding.Runtime != "ai" {
			continue
		}
		switch binding.Code {
		case "injection_guard", "profanity_filter", "ai_auto_off":
			out = append(out, binding)
		}
	}
	return out
}

func guardBindingsForBot(botRoot string, bot store.Row) []features.PlanBinding {
	if !featureFlag(bot, "guard_async", true) {
		return nil
	}
	return guardBindings(botRoot)
}

// featureFlag reads bots.feature_flags_json; invalid/missing values fall back
// to the caller's default so a canary flag cannot fail open by accident.
func featureFlag(bot store.Row, key string, fallback bool) bool {
	flags := map[string]any{}
	if raw := asString(bot["feature_flags_json"]); raw != "" {
		_ = json.Unmarshal([]byte(raw), &flags)
	}
	value, ok := flags[key]
	if !ok {
		return fallback
	}
	enabled, ok := value.(bool)
	if !ok {
		return fallback
	}
	return enabled
}

// guardVerdict caches the guard decision in plugin_runs by message. A replay
// reuses the terminal row and does not call Python again; a crashed claim is
// reclaimed only after its lease expires.
func (s *Service) guardVerdict(botID, conversationID, messageID string, bot store.Row) (bool, string, string, error) {
	runKey := "guard:inbound:" + messageID
	leaseToken := NewID("lease")
	fence := 1
	bindings := guardBindingsForBot(s.BotRoot, bot)
	planHash := features.SegmentHash(bindings)
	row, created, err := s.DB.ClaimPluginRun(store.PluginRunParams{
		RunKey: runKey, BotID: botID, ConversationID: conversationID, SourceKey: messageID,
		Plugin: "core.guard", BindingID: "core.guard.inbound", Hook: "inbound.pre_ai",
		ConfigVersion: 1, ConfigRevision: asInt(bot["plugins_revision"]), PlanHash: planHash,
		LeaseToken: leaseToken, Fence: fence,
		LeaseUntilMS: time.Now().UTC().Add(10 * time.Second).UnixMilli(),
	})
	if err != nil {
		return false, "", "", err
	}
	if !created {
		if row == nil {
			return false, "", "", fmt.Errorf("guard run disappeared")
		}
		status := asString(row["status"])
		if status != store.PluginRunClaimed {
			blocked, warn, reason := decodeGuardVerdict(asString(row["result_json"]))
			return blocked, warn, reason, nil
		}
		fence = asInt(row["fence"]) + 1
		taken, reclaimErr := s.DB.ReclaimPluginRun(runKey, leaseToken, fence,
			time.Now().UTC().Add(10*time.Second).UnixMilli())
		if reclaimErr != nil {
			return false, "", "", reclaimErr
		}
		if !taken {
			return false, "", "", fmt.Errorf("guard run %s is still leased", runKey)
		}
	}
	blocked, warn, reason, err := s.featureOnInboundPlan(botID, conversationID, messageID, bindings, planHash)
	if err != nil {
		_ = s.DB.ReleasePluginRunLease(runKey, leaseToken, fence)
		return false, "", "", err
	}
	resultJSON, _ := json.Marshal(map[string]any{
		"block_ai": blocked, "warn": warn, "reason": reason,
	})
	status := store.PluginRunSucceeded
	if blocked {
		status = store.PluginRunBlocked
	}
	if _, err := s.DB.CompletePluginRun(runKey, status, json.RawMessage(resultJSON), "", leaseToken, fence); err != nil {
		return false, "", "", err
	}
	return blocked, warn, reason, nil
}

func decodeGuardVerdict(raw string) (bool, string, string) {
	var result struct {
		BlockAI bool   `json:"block_ai"`
		Warn    string `json:"warn"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(raw), &result)
	return result.BlockAI, result.Warn, result.Reason
}

func (s *Service) featureOnInbound(botID, conversationID, messageID string) (bool, string, string, error) {
	bindings := guardBindings(s.BotRoot)
	return s.featureOnInboundPlan(botID, conversationID, messageID, bindings, features.SegmentHash(bindings))
}

func (s *Service) featureOnInboundPlan(botID, conversationID, messageID string,
	bindings []features.PlanBinding, planHash string) (bool, string, string, error) {
	if s.AI == nil {
		return false, "", "", nil
	}
	if s.guardCircuitOpen(botID) {
		return false, "", "", fmt.Errorf("guard circuit open for bot %s", botID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var reply map[string]any
	var err error
	if len(bindings) > 0 {
		reply, err = s.AI.PluginsRun(ctx, botID, conversationID, messageID, bindings, planHash)
	} else {
		// Legacy fallback for a checkout without manifests (tests, first boot
		// before shared/ is installed). Production always uses the plan path.
		reply, err = s.AI.FeatureInbound(ctx, botID, conversationID, messageID)
	}
	if err != nil {
		s.recordGuardFailure(botID)
		return false, "", "", err
	}
	s.recordGuardSuccess(botID)
	blocked, _ := reply["block_ai"].(bool)
	warn, _ := reply["warn"].(string)
	reason, _ := reply["reason"].(string)
	return blocked, warn, reason, nil
}

const (
	guardFailureThreshold = 3
	guardCooldown         = 30 * time.Second
)

func (s *Service) guardCircuitOpen(botID string) bool {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	until, ok := s.guardOpenUntil[botID]
	if !ok || time.Now().UTC().After(until) {
		if ok {
			delete(s.guardOpenUntil, botID)
			delete(s.guardFailures, botID)
		}
		return false
	}
	return true
}

func (s *Service) recordGuardFailure(botID string) {
	s.guardMu.Lock()
	s.guardFailures[botID]++
	opened := s.guardFailures[botID] >= guardFailureThreshold
	if opened {
		s.guardOpenUntil[botID] = time.Now().UTC().Add(guardCooldown)
	}
	s.guardMu.Unlock()
	if opened && s.DB != nil {
		_ = s.DB.AddEvent(NewID("e"), botID, "feature.guard_unavailable", "warning",
			"Guard AI không khả dụng; circuit mở 30 giây cho bot "+botID+".")
	}
}

func (s *Service) recordGuardSuccess(botID string) {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	delete(s.guardFailures, botID)
	delete(s.guardOpenUntil, botID)
}

func (s *Service) recordFeatureBlock(bot, conversation store.Row, messageID, contactID, reason, warn string) {
	// A disabled bot must not emit a warning bubble or a "contact blocked" event:
	// the guard would otherwise fabricate an outbound message that the sender
	// then rejects.
	if !asBool(bot["enabled"]) {
		_ = s.DB.SetConversationState(asString(conversation["id"]), "needs_reply")
		return
	}
	eventType := "feature.contact_blocked"
	description := fmt.Sprintf("Plugin chặn khách %s (%s), bỏ qua tin %s.", contactID, reason, messageID)
	if reason == "ai_auto_off_threshold" || reason == "ai_auto_off_blocked" {
		eventType = "feature.ai_auto_disabled"
	}
	_ = s.DB.AddEvent(NewID("e"), asString(bot["id"]), eventType, "warning", description)
	s.Hub.Publish("feature.contact_blocked", botPtr(asString(bot["id"])), "warning", map[string]any{
		"conversation_id": conversation["id"],
		"contact_id":      contactID,
		"reason":          reason,
	})
	if warn != "" {
		if existing, lookupErr := s.DB.FindOutboundReply(messageID); lookupErr == nil && existing != nil {
			// A replayed guard step must not create a second warning message or
			// enqueue a send for an ID that was never inserted.
			_ = s.DB.SetConversationState(asString(conversation["id"]), "needs_reply")
			return
		}
		replyID := NewID("m")
		plan, planErr := s.DB.CommitReplyPlan(store.ReplyPlanParams{
			BotID:            asString(bot["id"]),
			ConversationID:   asString(conversation["id"]),
			SourceMessageID:  messageID,
			SourceGeneration: asInt(conversation["ai_generation"]),
			PlanKind:         "warning",
			ConfigRevision:   asString(bot["plugins_revision"]),
			Parts: []store.ReplyPlanPart{{
				MessageID: replyID, Body: warn, ContentType: "text",
			}},
		})
		if planErr != nil || !plan.Created {
			_ = s.DB.SetConversationState(asString(conversation["id"]), "needs_reply")
			return
		}
		s.Queue.Put(&queue.Job{
			JobID: NewID("j"), MessageID: replyID, ConversationID: asString(conversation["id"]),
			BotID: asString(bot["id"]), ContactID: contactID, Queue: queue.OutboundSend,
		})
		s.Hub.Publish("message.created_outbound", botPtr(asString(bot["id"])), "info", map[string]any{
			"message_id": replyID, "conversation_id": conversation["id"],
			"source": "bot", "body_preview": preview(&warn),
		})
	}
	_ = s.DB.SetConversationState(asString(conversation["id"]), "needs_reply")
}

// IntakeOperatorMessage implements the manual-send idempotency contract.
func (s *Service) IntakeOperatorMessage(conversationID, body, clientToken, contentType, mediaRef, mediaPreviewRef, replyToMessageID string) (string, store.Row, *apierr.Error) {
	conversation, err := s.DB.GetConversation(conversationID)
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return "conversation_not_found", nil, nil
	}
	tokenRow, err := s.DB.GetClientToken(clientToken)
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if tokenRow != nil {
		if asString(tokenRow["conversation_id"]) != conversationID {
			return "", nil, apierr.Raise("DUPLICATE_CLIENT_TOKEN", map[string]any{"client_token": clientToken})
		}
		createdAt, ok := store.ParseTime(asString(tokenRow["created_at"]))
		if ok && time.Since(createdAt) <= ClientTokenTTLSeconds*time.Second {
			existing, _ := s.DB.GetMessage(asString(tokenRow["message_id"]))
			return "duplicate", existing, nil
		}
	}
	bot, err := s.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if bot == nil || !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		return "bot_not_ready", nil, nil
	}
	messageID := NewID("m")
	message, err := s.DB.InsertMessage(store.InsertMessageParams{
		MessageID:       messageID,
		ConversationID:  conversationID,
		Direction:       "outbound",
		Source:          "operator",
		ContentType:     contentType,
		Body:            optional(body),
		SendStatus:      optional("pending"),
		ClientToken:     optional(clientToken),
		MediaRef:        optional(mediaRef),
		MediaPreviewRef: optional(mediaPreviewRef),
		QuotedMessageID: optional(replyToMessageID),
	})
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	_ = s.DB.SaveClientToken(clientToken, conversationID, messageID)
	_ = s.DB.TouchConversation(conversationID, false)
	_ = s.DB.SetConversationState(conversationID, "replied")
	// A human reply ends the current silence cycle. Clearing the follow-up
	// counter prevents a later bot message from reusing an old quota if the
	// conversation changes hands without a fresh inbound.
	_ = s.DB.ResetFeatureState(asString(bot["id"]), asString(conversation["contact_id"]), "followup")
	if ownerID := asString(bot["owner_id"]); ownerID != "" {
		// A manual reply is an explicit signal that this customer is worth a
		// live slot, so it promotes a locked contact just like inbound traffic.
		_, _ = s.DB.TouchCustomer(ownerID, asString(conversation["platform"]), asString(conversation["contact_id"]))
	}
	s.Hub.Publish("message.created_outbound", botPtr(asString(bot["id"])), "info", map[string]any{
		"message_id":      messageID,
		"conversation_id": conversationID,
		"source":          "operator",
		"body_preview":    preview(optional(body)),
	})
	s.Queue.Put(&queue.Job{
		JobID: NewID("j"), MessageID: messageID, ConversationID: conversationID,
		BotID: asString(bot["id"]), ContactID: asString(conversation["contact_id"]), Queue: queue.OutboundSend,
	})
	return "stored", message, nil
}

// IntakeBotMessage stores an operator-triggered AI reply (source "bot") and
// queues it for the outbound sender. It deliberately does not check the AI
// auto-reply gates (ai_enabled / block_mode / ai_blocked): a manual "send with
// AI" must still work when auto-reply is turned off.
func (s *Service) IntakeBotMessage(conversationID, body, contentType string) (string, store.Row, *apierr.Error) {
	conversation, err := s.DB.GetConversation(conversationID)
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return "conversation_not_found", nil, nil
	}
	bot, err := s.DB.GetBot(asString(conversation["bot_id"]))
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	if bot == nil || !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		return "bot_not_ready", nil, nil
	}
	body = strings.TrimSpace(body)
	if contentType == "" {
		contentType = "text"
	}
	messageID := NewID("m")
	manualToken := "manual-ai:" + messageID
	message, err := s.DB.InsertMessage(store.InsertMessageParams{
		MessageID:      messageID,
		ConversationID: conversationID,
		Direction:      "outbound",
		Source:         "bot",
		ContentType:    contentType,
		Body:           optional(body),
		SendStatus:     optional("pending"),
		ClientToken:    &manualToken,
	})
	if err != nil {
		return "", nil, apierr.Unexpected(err)
	}
	_ = s.DB.TouchConversation(conversationID, false)
	_ = s.DB.SetConversationState(conversationID, "replied")
	s.Hub.Publish("message.created_outbound", botPtr(asString(bot["id"])), "info", map[string]any{
		"message_id":      messageID,
		"conversation_id": conversationID,
		"source":          "bot",
		"body_preview":    preview(optional(body)),
	})
	s.Queue.Put(&queue.Job{
		JobID: NewID("j"), MessageID: messageID, ConversationID: conversationID,
		BotID: asString(bot["id"]), ContactID: asString(conversation["contact_id"]), Queue: queue.OutboundSend,
	})
	return "stored", message, nil
}

// RecordOperatorOutbound stores a message a human sent outside the app (for
// example from the WhatsApp phone). It is deliberately not queued for AI or
// for GOWA: the message already exists on the platform. Recording it keeps the
// transcript complete and makes the follow-up timer treat the human as the
// owner of the conversation until the customer writes again.
func (s *Service) RecordOperatorOutbound(conversationID, body, contentType, platformMessageID string) (string, store.Row, error) {
	conversation, err := s.DB.GetConversation(conversationID)
	if err != nil {
		return "", nil, err
	}
	if conversation == nil {
		return "conversation_not_found", nil, nil
	}
	body = strings.TrimSpace(body)
	if contentType == "" {
		contentType = "text"
	}
	if platformMessageID != "" {
		existing, err := s.DB.FindMessageByPlatformID(conversationID, platformMessageID)
		if err != nil {
			return "", nil, err
		}
		if existing != nil {
			return "duplicate", existing, nil
		}
		// GOWA can echo an app send before the sender goroutine has stored the
		// platform id. Attach the id to that row instead of inserting a second
		// "Bạn" bubble for the same outgoing message. Captionless media has no
		// body to compare, so fall back to the content type for that echo.
		const echoQuery = "SELECT * FROM messages WHERE conversation_id = ? " +
			"AND direction = 'outbound' AND source IN ('bot', 'operator') " +
			"AND platform_message_id IS NULL AND created_at >= ? "
		var echo store.Row
		if body != "" {
			echo, err = s.DB.QueryOne(echoQuery+
				"AND TRIM(COALESCE(body, '')) = ? "+
				"ORDER BY created_at DESC, rowid DESC LIMIT 1",
				conversationID, time.Now().UTC().Add(-10*time.Minute).Format(jsonx.TimeFormat), body)
		} else {
			echo, err = s.DB.QueryOne(echoQuery+
				"AND content_type = ? AND COALESCE(body, '') = '' "+
				"ORDER BY created_at DESC, rowid DESC LIMIT 1",
				conversationID, time.Now().UTC().Add(-10*time.Minute).Format(jsonx.TimeFormat),
				contentType)
		}
		if err != nil {
			return "", nil, err
		}
		if echo != nil {
			if _, err := s.DB.Exec("UPDATE messages SET platform_message_id = ?, updated_at = ? WHERE id = ?",
				platformMessageID, store.Now(), asString(echo["id"])); err != nil {
				return "", nil, err
			}
			message, err := s.DB.GetMessage(asString(echo["id"]))
			return "duplicate", message, err
		}
	}
	if body == "" {
		body = "[tệp đính kèm]"
		contentType = "text"
	}
	messageID := NewID("m")
	var platformPtr *string
	if platformMessageID != "" {
		platformPtr = &platformMessageID
	}
	message, err := s.DB.InsertMessage(store.InsertMessageParams{
		MessageID:         messageID,
		ConversationID:    conversationID,
		Direction:         "outbound",
		Source:            "operator",
		ContentType:       contentType,
		Body:              optional(body),
		SendStatus:        optional("sent"),
		PlatformMessageID: platformPtr,
	})
	if err != nil {
		if platformMessageID != "" {
			if existing, findErr := s.DB.FindMessageByPlatformID(conversationID, platformMessageID); findErr == nil && existing != nil {
				return "duplicate", existing, nil
			}
		}
		return "", nil, err
	}
	botID := asString(conversation["bot_id"])
	_ = s.DB.ResetFeatureState(botID, asString(conversation["contact_id"]), "followup")
	_ = s.DB.TouchConversation(conversationID, false)
	_ = s.DB.SetConversationState(conversationID, "replied")
	s.Hub.Publish("message.created_outbound", botPtr(botID), "info", map[string]any{
		"message_id":      messageID,
		"conversation_id": conversationID,
		"source":          "operator",
		"body_preview":    preview(optional(body)),
	})
	return "stored", message, nil
}

// enqueueAI creates the ai:reply job after the DB write. The outbox row is
// written before the RAM signal: if the process dies after this call, the
// dispatcher can reconstruct the job, and Queue.Put is never the only copy.
func (s *Service) enqueueAI(bot, conversation store.Row, message store.Row) (bool, error) {
	botID := asString(bot["id"])
	conversationID := asString(conversation["id"])
	messageID := asString(message["id"])
	if !asBool(bot["enabled"]) {
		_ = s.DB.AddEvent(NewID("e"), botID, "ai.job_skipped", "info",
			fmt.Sprintf("Bỏ qua job AI cho tin %s vì bot đang tắt.", messageID))
		_ = s.DB.SetConversationState(conversationID, "needs_reply")
		return false, nil
	}
	if asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		runningButOffline := asString(bot["activity_status"]) == "running"
		severity := "info"
		description := fmt.Sprintf("Bỏ qua job AI cho tin %s vì bot %s/%s.", messageID,
			asString(bot["activity_status"]), asString(bot["login_status"]))
		if runningButOffline {
			severity = "warning"
			description += " Bot đang chạy nhưng chưa kết nối nền tảng; sẽ trả lời lại khi kết nối khôi phục."
		}
		_ = s.DB.AddEvent(NewID("e"), botID, "ai.job_skipped", severity, description)
		_ = s.DB.SetConversationState(conversationID, "needs_reply")
		return false, nil
	}
	// An image-only/sticker message has neither text nor a stored media path the
	// AI could read; answering produces an empty, confusing reply.
	if strings.TrimSpace(asString(message["body"])) == "" {
		_ = s.DB.AddEvent(NewID("e"), botID, "ai.job_skipped", "info",
			fmt.Sprintf("Bỏ qua job AI cho tin %s vì tin nhắn không có nội dung chữ.", messageID))
		_ = s.DB.SetConversationState(conversationID, "needs_reply")
		return false, nil
	}
	blocked, reason := s.BotAIBlocked(bot, conversation)
	if blocked {
		labels := map[string]string{
			"ai_off":          "AI trả lời đang tắt cho bot này.",
			"bot_disabled":    "Bot đang tắt.",
			"blocked_all":     "Bot đang chặn mọi khách (chặn tất cả).",
			"blocked_limit":   fmt.Sprintf("Bot đã chặn sau khi phục vụ đủ %v khách.", bot["block_limit"]),
			"blocked_contact": "Khách này đang bị chặn chat tự động từ hộp thư.",
			"blocked_chat":    "Khách này đang bị chặn chat (không nhận tin, không gửi tin).",
			"blocked_guard":   "Khách này đang bị plugin bảo vệ chặn (spam/chửi).",
		}
		// Still enqueue: the worker skips the customer-facing reply but keeps
		// reply_suggestions (customer care) working for this turn.
		_ = s.DB.AddEvent(NewID("e"), botID, "ai.chat_blocked", "info",
			fmt.Sprintf("Bỏ qua trả lời tự động cho tin %s: %s Gợi ý chăm sóc khách hàng vẫn chạy nếu plugin bật.",
				messageID, labels[reason]))
		_ = s.DB.SetConversationState(conversationID, "needs_reply")
	}
	job := &queue.Job{
		JobID: NewID("j"), MessageID: messageID, ConversationID: conversationID,
		BotID: botID, ContactID: asString(conversation["contact_id"]), Queue: queue.AIReply,
		Attempt: 1,
	}
	if err := s.DB.OutboxEnqueue("ai.reply", "ai:"+messageID, job, time.Now().Add(30*time.Second)); err != nil {
		return false, err
	}
	s.Queue.Put(job)
	return true, nil
}

// BotAIBlocked reports whether customer-facing automatic replies are blocked.
// It deliberately does not gate reply_suggestions: that plugin is an operator
// customer-care aid, not a chat message sent to the customer.
func (s *Service) BotAIBlocked(bot, conversation store.Row) (bool, string) {
	if !asBool(bot["enabled"]) {
		return true, "bot_disabled"
	}
	if value, ok := bot["ai_enabled"]; ok && !asBool(value) {
		return true, "ai_off"
	}
	if conversation != nil {
		if value, ok := conversation["chat_blocked"]; ok && asBool(value) {
			return true, "blocked_chat"
		}
		if value, ok := conversation["ai_blocked"]; ok && asBool(value) {
			return true, "blocked_contact"
		}
		if _, blocked, err := s.DB.PersistentGuardBlock(asString(bot["id"]), asString(conversation["contact_id"])); err == nil && blocked {
			return true, "blocked_guard"
		}
	}
	mode := asString(bot["block_mode"])
	switch mode {
	case "all":
		return true, "blocked_all"
	case "limit":
		limit := asInt(bot["block_limit"])
		if limit > 0 {
			count, _ := s.DB.CountBotContacts(asString(bot["id"]))
			if count >= limit {
				return true, "blocked_limit"
			}
		}
	}
	return false, ""
}

// RequeueWaitingAI queues AI jobs for conversations with unanswered inbound.
func (s *Service) RequeueWaitingAI(botID, conversationID string) (int, error) {
	clauses := []string{"c.state != 'replied'"}
	params := []any{}
	if botID != "" {
		clauses = append(clauses, "c.bot_id = ?")
		params = append(params, botID)
	}
	if conversationID != "" {
		clauses = append(clauses, "c.id = ?")
		params = append(params, conversationID)
	}
	where := ""
	for index, clause := range clauses {
		if index == 0 {
			where = clause
		} else {
			where += " AND " + clause
		}
	}
	rows, err := s.DB.Query("SELECT c.id AS conversation_id, c.bot_id, c.contact_id FROM conversations c WHERE "+where, params...)
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, row := range rows {
		bot, err := s.DB.GetBot(asString(row["bot_id"]))
		if err != nil {
			return queued, err
		}
		if !botCanAutoReply(bot) {
			continue
		}
		unanswered, err := s.DB.ListUnansweredInbound(asString(row["conversation_id"]))
		if err != nil {
			return queued, err
		}
		if len(unanswered) == 0 {
			continue
		}
		// The worker keys the coalesced turn and the suggestion row by
		// MessageID; an empty id would be acknowledged and silently dropped.
		// Blocked conversations are intentionally included: the worker skips
		// the customer reply but still runs reply_suggestions (customer care).
		latest := unanswered[len(unanswered)-1]
		job := &queue.Job{
			JobID: NewID("j"), MessageID: asString(latest["id"]),
			ConversationID: asString(row["conversation_id"]),
			BotID:          asString(row["bot_id"]), ContactID: asString(row["contact_id"]),
			Queue: queue.AIReply, Attempt: 1,
		}
		// An operator-triggered retry must also reopen a completed/terminal
		// outbox row, otherwise the stale-job guard would drop it.
		if err := s.DB.OutboxReset("ai.reply", "ai:"+job.MessageID, job, time.Now().UTC()); err != nil {
			return queued, err
		}
		s.Queue.Put(job)
		queued++
	}
	if queued > 0 && s.Logger != nil {
		s.Logger.Info("ai.requeued_waiting", "count", queued, "bot_id", botID)
	}
	return queued, nil
}

func (s *Service) IsSystemContact(platformName, contactID string) bool {
	return platform.IsSystemContact(platformName, contactID)
}

func contactHash(contactID string) string {
	// sha1, first 12 hex chars, matching messaging._contact_hash.
	sum := sha1Sum([]byte(contactID))
	return sum[:12]
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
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
	}
	return 0
}

// asBool accepts both mapped rows (bool) and raw SQLite rows (0/1 int64).
func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	}
	return false
}
