package api

import (
	"context"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

const bookingAITimeout = 55 * time.Second

func (a *App) createBooking(c *Ctx) *apierr.Error {
	body := c.Body()
	conversationIDs := bookingConversationIDs(body)
	if len(conversationIDs) == 0 {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "conversations"})
	}
	if len(conversationIDs) > 100 {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "conversations", "reason": "too_many"})
	}
	if !a.canSendMessages(c.User) {
		return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
			"reason": "Tài khoản con chỉ được xem, không được đặt lịch gửi tin.",
		})
	}

	dateText := strings.TrimSpace(asString(body["date"]))
	clockText := strings.TrimSpace(asString(body["time"]))
	scheduledDate, scheduledAt, apiErr := bookingSchedule(dateText, clockText)
	if apiErr != nil {
		return apiErr
	}
	mode := strings.TrimSpace(asString(body["message_mode"]))
	if mode == "" {
		mode = "manual"
	}
	if mode != "manual" && mode != "ai" && mode != "scenario" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "message_mode"})
	}

	seen := map[string]bool{}
	resolved := make([]store.BookingConversation, 0, len(conversationIDs))
	ownerID := ""
	for _, conversationID := range conversationIDs {
		conversationID = strings.TrimSpace(conversationID)
		if conversationID == "" || seen[conversationID] {
			continue
		}
		seen[conversationID] = true
		conversation, accessErr := a.requireConversationAccess(c.User, conversationID)
		if accessErr != nil {
			return accessErr
		}
		if scopeErr := a.requireConversationSendScope(c, conversation); scopeErr != nil {
			return scopeErr
		}
		bot, err := a.DB.GetBot(asString(conversation["bot_id"]))
		if err != nil {
			return apierr.Unexpected(err)
		}
		if bot == nil {
			return apierr.Raise("BOT_NOT_FOUND", nil)
		}
		conversationOwner := a.profileOwner(conversation)
		if conversationOwner == "" {
			conversationOwner = asString(bot["owner_id"])
		}
		if ownerID == "" {
			ownerID = conversationOwner
		} else if ownerID != conversationOwner {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
				"field": "conversations", "reason": "different_owners",
			})
		}
		name := asString(conversation["contact_name"])
		if strings.TrimSpace(name) == "" {
			name = asString(conversation["contact_id"])
		}
		resolved = append(resolved, store.BookingConversation{
			BotID:          asString(conversation["bot_id"]),
			ConversationID: conversationID,
			Platform:       asString(conversation["platform"]),
			ContactID:      asString(conversation["contact_id"]),
			ContactName:    name,
		})
	}
	if len(resolved) == 0 {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "conversations"})
	}
	if ownerID == "" {
		ownerID = asString(c.User["id"])
	}

	template, scenarioID, instruction, apiErr := a.resolveBookingTemplate(c, body, ownerID, resolved[0], mode)
	if apiErr != nil {
		return apiErr
	}
	batch, bookings, err := a.DB.CreateBookingBatch(ownerID, store.CreateBookingBatchParams{
		ScheduledDate:   scheduledDate,
		ScheduledAt:     scheduledAt,
		MessageMode:     mode,
		MessageTemplate: template,
		ScenarioID:      scenarioID,
		AIInstruction:   instruction,
		Conversations:   resolved,
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"batch":      batch,
		"items":      bookings,
	})
}

func bookingConversationIDs(body map[string]any) []string {
	values, ok := body["conversation_ids"].([]any)
	if !ok {
		if typed, ok := body["conversation_ids"].([]string); ok {
			return typed
		}
	}
	if len(values) == 0 {
		values, _ = body["conversations"].([]any)
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		switch typed := value.(type) {
		case string:
			out = append(out, typed)
		case map[string]any:
			out = append(out, asString(typed["conversation_id"]))
		}
	}
	if len(out) == 0 {
		if single := strings.TrimSpace(asString(body["conversation_id"])); single != "" {
			out = append(out, single)
		}
	}
	return out
}

func bookingSchedule(dateText, clockText string) (string, string, *apierr.Error) {
	if dateText == "" {
		dateText = time.Now().In(ictLocation).Format("2006-01-02")
	}
	if clockText == "" {
		clockText = "08:00"
	}
	if len(clockText) == 4 && clockText[1] == ':' {
		clockText = "0" + clockText
	}
	local, err := time.ParseInLocation("2006-01-02 15:04", dateText+" "+clockText, ictLocation)
	if err != nil {
		return "", "", apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "date/time"})
	}
	if local.Before(time.Now().Add(-2 * time.Minute)) {
		return "", "", apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{
			"field": "date/time", "reason": "in_the_past",
		})
	}
	return local.Format("2006-01-02"), local.UTC().Format(jsonx.TimeFormat), nil
}

func (a *App) resolveBookingTemplate(c *Ctx, body map[string]any, ownerID string,
	conversation store.BookingConversation, mode string) (template, scenarioID, instruction string, apiErr *apierr.Error) {
	switch mode {
	case "manual":
		template = strings.TrimSpace(asString(body["message_text"]))
		if template == "" {
			return "", "", "", apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "message_text"})
		}
	case "scenario":
		scenarioID = strings.TrimSpace(asString(body["scenario_id"]))
		scenario, err := a.DB.GetScenario(ownerID, scenarioID)
		if err != nil {
			return "", "", "", apierr.Unexpected(err)
		}
		if scenario == nil {
			return "", "", "", apierr.Raise("SCENARIO_NOT_FOUND", nil)
		}
		template = strings.TrimSpace(scenario.Body)
	case "ai":
		instruction = strings.TrimSpace(asString(body["ai_instruction"]))
		// The compose dialog previews the AI draft first and submits it as
		// message_text. Reuse that approved text instead of calling the model a
		// second time; a direct API caller without a preview still gets a draft.
		template = strings.TrimSpace(asString(body["message_text"]))
		if template == "" {
			text, _, err := a.bookingAIDraft(c, conversation, instruction,
				asString(body["date"]), asString(body["time"]))
			if err != nil {
				return "", "", "", err
			}
			template = text
		}
	}
	if len([]rune(template)) > 4000 {
		return "", "", "", apierr.Raise("VALIDATION_BODY_TOO_LONG", map[string]any{"field": "message"})
	}
	if strings.TrimSpace(template) == "" {
		return "", "", "", apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "message"})
	}
	return template, scenarioID, instruction, nil
}

func (a *App) bookingAIDraft(c *Ctx, conversation store.BookingConversation,
	instruction, dateText, clockText string) (string, string, *apierr.Error) {
	if a.AI == nil {
		return "", "", apierr.Raise("AI_UNAVAILABLE", nil)
	}
	bot, err := a.DB.GetBot(conversation.BotID)
	if err != nil {
		return "", "", apierr.Unexpected(err)
	}
	if bot == nil {
		return "", "", apierr.Raise("BOT_NOT_FOUND", nil)
	}
	training := strings.TrimSpace(asString(bot["persona"]) + "\n" + asString(bot["knowledge"]))
	ctx, cancel := context.WithTimeout(c.R.Context(), bookingAITimeout)
	defer cancel()
	text, provider, err := a.AI.BookingMessage(ctx, instruction, asString(bot["name"]),
		training, conversation.ContactName, dateText, clockText)
	if err != nil {
		return "", "", apierr.Raise("AI_UNAVAILABLE", map[string]any{"detail": err.Error()})
	}
	if strings.TrimSpace(text) == "" {
		return "", "", apierr.Raise("AI_UNAVAILABLE", nil)
	}
	return strings.TrimSpace(text), provider, nil
}

func (a *App) draftBookingMessage(c *Ctx) *apierr.Error {
	body := c.Body()
	conversationID := strings.TrimSpace(asString(body["conversation_id"]))
	if conversationID == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "conversation_id"})
	}
	conversation, apiErr := a.requireConversationAccess(c.User, conversationID)
	if apiErr != nil {
		return apiErr
	}
	name := asString(conversation["contact_name"])
	if strings.TrimSpace(name) == "" {
		name = asString(conversation["contact_id"])
	}
	text, provider, apiErr := a.bookingAIDraft(c, store.BookingConversation{
		BotID: asString(conversation["bot_id"]), ConversationID: conversationID,
		Platform: asString(conversation["platform"]), ContactID: asString(conversation["contact_id"]),
		ContactName: name,
	}, strings.TrimSpace(asString(body["ai_instruction"])), asString(body["date"]), asString(body["time"]))
	if apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{"text": text, "provider": provider})
}

func (a *App) listBookings(c *Ctx) *apierr.Error {
	from := strings.TrimSpace(c.Query("from"))
	to := strings.TrimSpace(c.Query("to"))
	if from == "" {
		from = time.Now().In(ictLocation).AddDate(0, 0, -7).Format("2006-01-02")
	}
	if to == "" {
		to = time.Now().In(ictLocation).AddDate(0, 0, 90).Format("2006-01-02")
	}
	limit := 500
	rows, err := a.DB.ListBookings(a.analyticsOwner(c), from, to, c.Query("status"), c.Query("q"), limit)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "items": rows, "from": from, "to": to})
}

func (a *App) resumeBookingBatch(c *Ctx) *apierr.Error {
	body := c.Body()
	batchID := c.Param("batch_id")
	ownerID := a.analyticsOwner(c)
	batch, err := a.DB.GetBookingBatch(ownerID, batchID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if batch == nil {
		return apierr.Raise("BOOKING_NOT_FOUND", nil)
	}
	mode := strings.TrimSpace(asString(body["message_mode"]))
	if mode == "" {
		mode = asString(batch["message_mode"])
	}
	if mode == "scenario" {
		scenario, err := a.DB.GetScenario(ownerID, asString(body["scenario_id"]))
		if err != nil {
			return apierr.Unexpected(err)
		}
		if scenario == nil {
			return apierr.Raise("SCENARIO_NOT_FOUND", nil)
		}
		body["message_text"] = scenario.Body
	}
	if mode == "ai" {
		conversationID := strings.TrimSpace(asString(body["conversation_id"]))
		if conversationID == "" {
			rows, queryErr := a.DB.ListBookingsByBatch(ownerID, batchID)
			if queryErr != nil {
				return apierr.Unexpected(queryErr)
			}
			for _, row := range rows {
				if asString(row["status"]) == "pending" {
					conversationID = asString(row["conversation_id"])
					break
				}
			}
		}
		if conversationID == "" {
			return apierr.Raise("BOOKING_NOT_RESUMABLE", nil)
		}
		conversation, accessErr := a.requireConversationAccess(c.User, conversationID)
		if accessErr != nil {
			return accessErr
		}
		name := asString(conversation["contact_name"])
		if name == "" {
			name = asString(conversation["contact_id"])
		}
		text, _, aiErr := a.bookingAIDraft(c, store.BookingConversation{
			BotID: asString(conversation["bot_id"]), ConversationID: conversationID,
			Platform: asString(conversation["platform"]), ContactID: asString(conversation["contact_id"]),
			ContactName: name,
		}, strings.TrimSpace(asString(body["ai_instruction"])), asString(body["date"]), asString(body["time"]))
		if aiErr != nil {
			return aiErr
		}
		body["message_text"] = text
	}
	updated, err := a.DB.ResumeBookingBatch(ownerID, batchID, mode,
		strings.TrimSpace(asString(body["message_text"])), strings.TrimSpace(asString(body["scenario_id"])),
		strings.TrimSpace(asString(body["ai_instruction"])))
	if err != nil {
		return apierr.Raise("BOOKING_NOT_RESUMABLE", map[string]any{"detail": err.Error()})
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "batch": updated})
}

func (a *App) cancelBooking(c *Ctx) *apierr.Error {
	if err := a.DB.CancelBooking(a.analyticsOwner(c), c.Param("booking_id")); err != nil {
		if strings.Contains(err.Error(), "not found") {
			return apierr.Raise("BOOKING_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "cancelled": true})
}

func (a *App) cancelBookingBatch(c *Ctx) *apierr.Error {
	if err := a.DB.CancelBookingBatch(a.analyticsOwner(c), c.Param("batch_id")); err != nil {
		if strings.Contains(err.Error(), "not found") {
			return apierr.Raise("BOOKING_NOT_FOUND", nil)
		}
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "cancelled": true})
}
