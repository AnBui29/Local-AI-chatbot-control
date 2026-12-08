package webhooks

// Shared Meta app webhook: one callback and one verify token for the whole
// system. Meta delivers every Page's entries here, so each entry is routed to
// the bot that owns its Page via the messenger_pages mapping.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/jsonx"
)

// VerifyMessengerApp answers the shared app subscription challenge.
func (s *Service) VerifyMessengerApp(params map[string]string) (string, bool) {
	if params["hub.mode"] != "subscribe" {
		return "", false
	}
	settings, found, err := s.DB.GetFacebookAppSettings()
	if err != nil || !found {
		return "", false
	}
	expected := strings.TrimSpace(settings.VerifyToken)
	if expected == "" {
		return "", false
	}
	if auth.SecureEqual(params["hub.verify_token"], expected) {
		return params["hub.challenge"], true
	}
	return "", false
}

// HandleMessengerApp verifies a delivery with the shared app secret and routes
// each Page's entries to its bot. It returns an aggregated result.
func (s *Service) HandleMessengerApp(headers map[string]string, raw []byte) (map[string]any, *apierr.Error) {
	secret := ""
	if s.Secrets != nil {
		secret = strings.TrimSpace(s.Secrets.GetFacebookAppSecret())
	}
	if secret == "" {
		return nil, apierr.Raise("WEBHOOK_SIGNATURE_INVALID", map[string]any{"platform": "messenger"})
	}
	provided := headerValue(headers, "X-Hub-Signature-256")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	if !auth.SecureEqual(provided, "sha256="+hex.EncodeToString(mac.Sum(nil))) {
		_ = s.DB.AddEvent("e_wh_"+jsonx.Hex(6), "", "webhook.received", "warning",
			"Webhook messenger (app) chữ ký không hợp lệ")
		return nil, apierr.Raise("WEBHOOK_SIGNATURE_INVALID", map[string]any{"platform": "messenger"})
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return map[string]any{"status": "ignored", "reason": "invalid_payload"}, nil
	}
	entries, _ := payload["entry"].([]any)
	if len(entries) == 0 {
		return map[string]any{"status": "ignored", "reason": "no_entries"}, nil
	}

	grouped := map[string][]any{}
	order := make([]string, 0, len(entries))
	for _, value := range entries {
		entry, _ := value.(map[string]any)
		pageID := strings.TrimSpace(asString(entry["id"]))
		if pageID == "" {
			continue
		}
		if _, seen := grouped[pageID]; !seen {
			order = append(order, pageID)
		}
		grouped[pageID] = append(grouped[pageID], value)
	}

	handled, messages, skipped := 0, 0, 0
	for _, pageID := range order {
		instanceID := s.messengerInstanceForPage(pageID)
		if instanceID == "" {
			skipped++
			continue
		}
		groupRaw, err := json.Marshal(map[string]any{
			"object": payload["object"],
			"entry":  grouped[pageID],
		})
		if err != nil {
			skipped++
			continue
		}
		result, apiErr := s.handleMessenger(instanceID, groupRaw)
		if apiErr != nil {
			// One bad Page must not make Meta redeliver every other Page's
			// batch; report it and keep processing.
			skipped++
			continue
		}
		if asString(result["status"]) == "ok" {
			handled++
			messages += intValue(result["messages"])
		}
	}
	return map[string]any{"status": "ok", "pages": handled, "messages": messages, "skipped": skipped}, nil
}

// messengerInstanceForPage resolves the bot instance bound to a Page. It uses
// the mapping table first and falls back to scanning instance configs so bots
// configured before the shared app existed keep receiving messages.
func (s *Service) messengerInstanceForPage(pageID string) string {
	if binding, found, err := s.DB.MessengerPage(pageID); err == nil && found && binding.InstanceID != "" {
		return binding.InstanceID
	}
	matches, err := filepath.Glob(filepath.Join(s.BotRoot, "data", "bots", "*", "data", "messenger-graph.json"))
	if err != nil {
		return ""
	}
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var values map[string]any
		if json.Unmarshal(raw, &values) != nil {
			continue
		}
		if strings.TrimSpace(asString(values["page_id"])) != pageID {
			continue
		}
		instanceID := filepath.Base(filepath.Dir(filepath.Dir(path)))
		if bot, err := s.DB.GetBotByInstance(instanceID); err == nil && bot != nil {
			_ = s.DB.UpsertMessengerPage(pageID, asString(bot["id"]), instanceID, "")
		}
		return instanceID
	}
	return ""
}

func intValue(value any) int {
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
