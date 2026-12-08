package api

import (
	"errors"
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// Scenario quick messages are owned by the signed-in operator, not by a bot:
// the same library is available in every conversation that operator opens.
func (a *App) listScenarios(c *Ctx) *apierr.Error {
	ownerID := asString(c.User["id"])
	if ownerID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	scenarios, err := a.DB.ListScenarios(ownerID, c.Query("q"))
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"scenarios":  scenarios,
		"updated_at": jsonx.Now(),
	})
}

func (a *App) createScenario(c *Ctx) *apierr.Error {
	ownerID := asString(c.User["id"])
	if ownerID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	body := strings.TrimSpace(asString(payload["body"]))
	if apiErr := validateScenarioBody(body); apiErr != nil {
		return apiErr
	}
	title := strings.TrimSpace(firstString(payload, "title"))
	if len([]rune(title)) > 120 {
		return apierr.Raise("VALIDATION_SCENARIO_TITLE", map[string]any{"field": "title"})
	}
	// Scenario create/bulk both funnel here; map the cap to a clear code.
	if count, countErr := a.DB.Count("SELECT COUNT(*) AS c FROM scenarios WHERE owner_id = ?", ownerID); countErr == nil && count >= store.MaxScenariosPerOwner {
		return apierr.Raise("SCENARIO_LIMIT_REACHED", map[string]any{"limit": store.MaxScenariosPerOwner})
	}
	scenario, err := a.DB.CreateScenario(ownerID, store.ScenarioParams{
		Title:     title,
		Body:      body,
		Keywords:  scenarioKeywords(payload["keywords"]),
		SortOrder: asInt(payload["sort_order"]),
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, map[string]any{
		"scenario":   scenario,
		"updated_at": jsonx.Now(),
	})
}

func (a *App) patchScenario(c *Ctx) *apierr.Error {
	ownerID := asString(c.User["id"])
	scenarioID := c.Param("scenario_id")
	existing, err := a.DB.GetScenario(ownerID, scenarioID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil {
		return apierr.Raise("SCENARIO_NOT_FOUND", nil)
	}
	payload := c.Body()
	patch := store.ScenarioPatch{}
	if value, ok := payload["title"]; ok {
		title := strings.TrimSpace(asString(value))
		if len([]rune(title)) > 120 {
			return apierr.Raise("VALIDATION_SCENARIO_TITLE", map[string]any{"field": "title"})
		}
		patch.Title = &title
	}
	if value, ok := payload["body"]; ok {
		body := strings.TrimSpace(asString(value))
		if apiErr := validateScenarioBody(body); apiErr != nil {
			return apiErr
		}
		patch.Body = &body
	}
	if value, ok := payload["keywords"]; ok {
		keywords := scenarioKeywords(value)
		patch.Keywords = &keywords
	}
	if value, ok := payload["sort_order"]; ok {
		order := asInt(value)
		patch.SortOrder = &order
	}
	scenario, err := a.DB.UpdateScenario(ownerID, scenarioID, patch)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"scenario":   scenario,
		"updated_at": jsonx.Now(),
	})
}

func (a *App) deleteScenario(c *Ctx) *apierr.Error {
	ownerID := asString(c.User["id"])
	scenarioID := c.Param("scenario_id")
	deleted, err := a.DB.DeleteScenario(ownerID, scenarioID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !deleted {
		return apierr.Raise("SCENARIO_NOT_FOUND", nil)
	}
	return c.respond(map[string]any{"deleted": scenarioID, "updated_at": jsonx.Now()})
}

// scenarioTrainingCorpus flattens every bot/profile in the account into the
// prompt payload. Active bot columns are included once; inactive AI profiles are
// added too so "all training" is not silently limited to the currently active
// profile.
func (a *App) scenarioTrainingCorpus(ownerID string) (string, error) {
	bots, err := a.DB.ListBots(store.BotFilter{OwnerID: ownerID})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	seen := map[string]bool{}
	appendTraining := func(label, persona, knowledge string) {
		persona = strings.TrimSpace(persona)
		knowledge = strings.TrimSpace(knowledge)
		if persona == "" && knowledge == "" {
			return
		}
		signature := persona + "\x00" + knowledge
		if seen[signature] {
			return
		}
		seen[signature] = true
		fmt.Fprintf(&out, "\n### %s\n", label)
		if persona != "" {
			fmt.Fprintf(&out, "Cách nói / persona:\n%s\n", persona)
		}
		if knowledge != "" {
			fmt.Fprintf(&out, "Kiến thức:\n%s\n", knowledge)
		}
	}
	for _, bot := range bots {
		botID := asString(bot["id"])
		botName := asString(bot["name"])
		if botName == "" {
			botName = botID
		}
		training, err := a.DB.GetBotTraining(botID)
		if err != nil {
			return "", err
		}
		appendTraining(fmt.Sprintf("Bot %s · cấu hình đang bật", botName),
			asString(training["persona"]), asString(training["knowledge"]))

		products, err := a.DB.ListBotProducts(botID)
		if err != nil {
			return "", err
		}
		if len(products) > 0 {
			fmt.Fprintf(&out, "\n### Sản phẩm của bot %s\n", botName)
			for _, product := range products {
				description := truncateRunes(asString(product["description"]), 1200)
				prices, _ := jsonx.Marshal(product["prices"])
				fmt.Fprintf(&out, "- %s (mã %s, loại %s): %s\n  Giá: %s\n",
					asString(product["name"]), asString(product["code"]), asString(product["kind"]),
					description, string(prices))
			}
		}

		configs, err := a.DB.ListBotTrainingConfigs(botID)
		if err != nil {
			return "", err
		}
		activeID := asString(bot["active_config_id"])
		for _, config := range configs {
			if asString(config["id"]) == activeID {
				continue
			}
			appendTraining(fmt.Sprintf("Bot %s · hồ sơ %s (slot %d)", botName,
				asString(config["name"]), asInt(config["slot"])),
				asString(config["persona"]), asString(config["knowledge"]))
		}
	}
	corpus := strings.TrimSpace(out.String())
	if runes := []rune(corpus); len(runes) > 40000 {
		corpus = string(runes[:40000])
	}
	return corpus, nil
}

func truncateRunes(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

func (a *App) generateScenarios(c *Ctx) *apierr.Error {
	ownerID := asString(c.User["id"])
	if ownerID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	// Scenario generation scales with the software plan: Starter 3, Growth 10,
	// Enterprise 20. Admins always get the full 20.
	maxScenarios := 3
	if license, err := a.DB.LicenseForUser(ownerID); err == nil && license != nil {
		switch asString(license["plan"]) {
		case "growth":
			maxScenarios = 10
		case "enterprise":
			maxScenarios = 20
		}
	}
	if c.IsAdmin() {
		maxScenarios = 20
	}
	count := asInt(payload["count"])
	if count <= 0 {
		count = maxScenarios
	}
	if count > maxScenarios {
		return apierr.Raise("VALIDATION_SCENARIO_BODY", map[string]any{"field": "count", "max": maxScenarios})
	}
	corpus, err := a.scenarioTrainingCorpus(ownerID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if strings.TrimSpace(corpus) == "" {
		return apierr.Raise("SCENARIO_TRAINING_EMPTY", nil)
	}
	if apiErr := a.checkScenarioGenerationBudget(c); apiErr != nil {
		return apiErr
	}
	if a.AI == nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": "AI service is not configured"})
	}
	result, callErr := a.AI.GenerateScenarios(c.R.Context(), corpus, "Ha Giang Top Travel", count)
	if callErr != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": callErr.Error()})
	}
	raw, ok := result["scenarios"].([]any)
	if !ok || len(raw) == 0 {
		return apierr.Raise("SCENARIO_GENERATION_INVALID", map[string]any{"count": 0})
	}
	drafts := make([]store.ScenarioParams, 0, count)
	for index, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		body := strings.TrimSpace(asString(entry["body"]))
		if apiErr := validateScenarioBody(body); apiErr != nil {
			continue
		}
		title := strings.TrimSpace(asString(entry["title"]))
		if len([]rune(title)) > 120 {
			title = truncateRunes(title, 120)
		}
		drafts = append(drafts, store.ScenarioParams{
			Title: title, Body: body, SortOrder: -count + index,
		})
	}
	if len(drafts) != count {
		return apierr.Raise("SCENARIO_GENERATION_INVALID", map[string]any{
			"count": len(drafts), "want": count,
		})
	}
	created, err := a.DB.CreateScenarios(ownerID, drafts)
	if errors.Is(err, store.ErrScenarioLimit) {
		return apierr.Raise("SCENARIO_LIMIT_REACHED", map[string]any{"limit": store.MaxScenariosPerOwner})
	}
	if err != nil {
		return apierr.Unexpected(err)
	}
	if apiErr := a.chargeScenarioGeneration(c); apiErr != nil {
		for _, scenario := range created {
			_, _ = a.DB.DeleteScenario(ownerID, scenario.ID)
		}
		return apiErr
	}
	balance, _ := a.DB.TokenBalance(ownerID)
	tokenCost := ScenarioGenerationCost
	if c.IsAdmin() {
		tokenCost = 0
	}
	return c.respond(map[string]any{
		"scenarios":  created,
		"count":      len(created),
		"provider":   result["provider"],
		"token_cost": tokenCost,
		"balance":    balance,
		"updated_at": jsonx.Now(),
	})
}

func validateScenarioBody(body string) *apierr.Error {
	length := len([]rune(body))
	if length < 1 || length > 4000 {
		return apierr.Raise("VALIDATION_SCENARIO_BODY", map[string]any{
			"field": "body", "min": 1, "max": 4000,
		})
	}
	return nil
}

func scenarioKeywords(value any) string {
	if list, ok := value.([]any); ok {
		parts := make([]string, 0, len(list))
		for _, item := range list {
			parts = append(parts, asString(item))
		}
		return strings.Join(parts, ", ")
	}
	return asString(value)
}
