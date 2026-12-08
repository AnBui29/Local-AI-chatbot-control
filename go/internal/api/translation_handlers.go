package api

import (
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

const translationPluginCode = "message_translate"

// messageTranslationConfig lets the message menu show the target language and
// whether the feature is enabled for this bot without loading the whole plugin
// page.
func (a *App) messageTranslationConfig(c *Ctx) *apierr.Error {
	bot, apiErr := a.requireBotAccess(c.User, c.Param("bot_id"))
	if apiErr != nil {
		return apiErr
	}
	language, apiErr := a.translationTarget(bot)
	if apiErr != nil {
		if apiErr.Spec.Code == "TRANSLATE_NOT_CONFIGURED" {
			return c.respond(map[string]any{
				"enabled": false, "language": "", "token_cost": TranslationCost,
			})
		}
		return apiErr
	}
	return c.respond(map[string]any{
		"enabled": true, "language": language, "token_cost": TranslationCost,
	})
}

func (a *App) loadTranslatableMessage(c *Ctx) (store.Row, store.Row, store.Row, *apierr.Error) {
	message, err := a.DB.GetMessage(c.Param("message_id"))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if message == nil || asString(message["hidden_at"]) != "" {
		return nil, nil, nil, apierr.Raise("MESSAGE_NOT_FOUND", nil)
	}
	conversation, err := a.DB.GetConversation(asString(message["conversation_id"]))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if conversation == nil {
		return nil, nil, nil, apierr.Raise("CONVERSATION_NOT_FOUND", nil)
	}
	if _, apiErr := a.requireConversationAccess(c.User, asString(conversation["id"])); apiErr != nil {
		return nil, nil, nil, apiErr
	}
	bot, err := a.DB.GetBotRaw(asString(conversation["bot_id"]))
	if err != nil {
		return nil, nil, nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, nil, nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	return message, conversation, bot, nil
}

func (a *App) translationTarget(bot store.Row) (string, *apierr.Error) {
	if a.Features == nil {
		return "", apierr.Raise("TRANSLATE_NOT_CONFIGURED", nil)
	}
	resolved := a.Features.ResolveForBot(asString(bot["plugins_json"]))
	entry, ok := resolved[translationPluginCode]
	if !ok || !entry.Enabled {
		return "", apierr.Raise("TRANSLATE_NOT_CONFIGURED", nil)
	}
	language := strings.TrimSpace(asString(entry.Config["language"]))
	if language == "" {
		return "", apierr.Raise("TRANSLATE_NOT_CONFIGURED", nil)
	}
	return language, nil
}

func (a *App) translateMessage(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadTranslatableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	text := strings.TrimSpace(asString(message["body"]))
	if text == "" {
		return apierr.Raise("TRANSLATE_EMPTY", nil)
	}
	language, apiErr := a.translationTarget(bot)
	if apiErr != nil {
		return apiErr
	}
	if a.Providers == nil {
		return apierr.Raise("ASSIST_NOT_CONFIGURED", nil)
	}
	if apiErr := a.checkAITokenBudget(c, TranslationCost); apiErr != nil {
		return apiErr
	}
	outcome, err := a.Providers.TranslateAssist(c.R.Context(), text, language)
	if err != nil {
		code := "ASSIST_CALL_FAILED"
		detail := err.Error()
		switch {
		case strings.Contains(detail, "ASSIST_NOT_CONFIGURED"):
			code = "ASSIST_NOT_CONFIGURED"
		case strings.Contains(detail, "ASSIST_INPUT_INVALID"):
			code = "TRANSLATE_EMPTY"
		}
		return apierr.Raise(code, map[string]any{"reason": detail})
	}
	if apiErr := a.chargeAIAction(c, TranslationCost, "ai_translate_message"); apiErr != nil {
		return apiErr
	}
	messageID := asString(message["id"])
	if err := a.DB.SetMessageTranslation(messageID, outcome.Text, language); err != nil {
		return apierr.Unexpected(err)
	}
	a.publishMessageAction(bot, "message.translated", map[string]any{
		"message_id":      messageID,
		"conversation_id": asString(conversation["id"]),
		"translated_text": outcome.Text,
		"language":        language,
		"visible":         true,
	})
	return c.respond(map[string]any{
		"message_id":      messageID,
		"translated_text": outcome.Text,
		"language":        language,
		"visible":         true,
		"token_cost":      TranslationCost,
		"fallback":        outcome.Fallback,
		"provider":        outcome.Provider,
	})
}

func (a *App) setMessageTranslationVisibility(c *Ctx) *apierr.Error {
	message, conversation, bot, apiErr := a.loadTranslatableMessage(c)
	if apiErr != nil {
		return apiErr
	}
	translated := strings.TrimSpace(asString(message["translated_text"]))
	if translated == "" {
		return apierr.Raise("TRANSLATE_NOT_AVAILABLE", nil)
	}
	visible := asBool(c.Body()["visible"])
	updated, err := a.DB.SetMessageTranslationVisible(asString(message["id"]), visible)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !updated {
		return apierr.Raise("TRANSLATE_NOT_AVAILABLE", nil)
	}
	a.publishMessageAction(bot, "message.translated", map[string]any{
		"message_id":      asString(message["id"]),
		"conversation_id": asString(conversation["id"]),
		"translated_text": translated,
		"language":        asString(message["translated_lang"]),
		"visible":         visible,
	})
	return c.respond(map[string]any{
		"message_id": asString(message["id"]),
		"language":   asString(message["translated_lang"]),
		"visible":    visible,
	})
}
