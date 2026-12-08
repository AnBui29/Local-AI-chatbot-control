package api

import (
	"errors"
	"strconv"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// --- training -------------------------------------------------------------

const defaultTrainingPersona = store.DefaultTrainingPersona

const defaultTrainingKnowledge = store.DefaultTrainingKnowledge

// botCatalogLimits resolves the per-bot product and add-on caps from the bot
// owner's plan. Admin/ownerless bots are unlimited.
func (a *App) botCatalogLimits(botID string) (store.PlanLimits, *apierr.Error) {
	limits, err := a.DB.BotOwnerLimits(botID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.PlanLimits{}, apierr.Raise("BOT_NOT_FOUND", nil)
		}
		return store.PlanLimits{}, apierr.Unexpected(err)
	}
	return limits, nil
}

func catalogLimitError(code, kind string, used, limit int) *apierr.Error {
	return apierr.Raise(code, map[string]any{
		"kind": kind, "used": used, "limit": limit, "max": limit,
	})
}

func (a *App) checkProductRoom(botID string, extra int) *apierr.Error {
	limits, apiErr := a.botCatalogLimits(botID)
	if apiErr != nil {
		return apiErr
	}
	if limits.MaxProducts < 0 {
		return nil
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	used := len(products) + extra
	if used > limits.MaxProducts {
		return catalogLimitError("PLAN_LIMIT_PRODUCTS", "product", len(products), limits.MaxProducts)
	}
	return nil
}

// checkAddonRoom enforces the plan-wide add-on quota: the total number of
// add-on references across all products of the bot. excludeProductID drops the
// product being patched from the running total before the new list is added.
func (a *App) checkAddonRoom(botID string, addons []string, excludeProductID string) *apierr.Error {
	limits, apiErr := a.botCatalogLimits(botID)
	if apiErr != nil {
		return apiErr
	}
	if limits.MaxAddons < 0 {
		return nil
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	used := 0
	for _, product := range products {
		if excludeProductID != "" && asString(product["id"]) == excludeProductID {
			continue
		}
		if ids, ok := product["addons"].([]string); ok {
			used += len(ids)
		}
	}
	if used+len(addons) > limits.MaxAddons {
		return catalogLimitError("PLAN_LIMIT_ADDONS", "addon", used, limits.MaxAddons)
	}
	return nil
}

func (a *App) getTraining(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	training, err := a.DB.GetBotTraining(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	limits := store.PlanLimits{MaxProducts: -1, MaxAddons: -1, MaxAddonsPerProduct: -1}
	if resolved, apiErr := a.botCatalogLimits(botID); apiErr == nil {
		limits = resolved
	}
	addonsUsed := 0
	for _, product := range products {
		if ids, ok := product["addons"].([]string); ok {
			addonsUsed += len(ids)
		}
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"persona":    training["persona"],
		"knowledge":  training["knowledge"],
		"products":   products,
		"defaults": map[string]any{
			"persona":   defaultTrainingPersona,
			"knowledge": defaultTrainingKnowledge,
		},
		"using_defaults": map[string]any{
			"persona":   training["persona_default"],
			"knowledge": training["knowledge_default"],
		},
		"limits": map[string]any{
			"max_products":           limits.MaxProducts,
			"max_addons":             limits.MaxAddons,
			"max_addons_per_product": limits.MaxAddonsPerProduct,
		},
		"counts": map[string]any{
			"products_used": len(products),
			"addons_used":   addonsUsed,
		},
	})
}

func (a *App) patchTraining(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	payload := c.Body()
	var persona, knowledge *string
	if value, ok := payload["persona"]; ok && value != nil {
		text, isString := value.(string)
		if !isString {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "persona"})
		}
		persona = &text
	}
	if value, ok := payload["knowledge"]; ok && value != nil {
		text, isString := value.(string)
		if !isString {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "knowledge"})
		}
		knowledge = &text
	}
	training, err := a.DB.SetBotTraining(botID, persona, knowledge)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"persona":    training["persona"],
		"knowledge":  training["knowledge"],
		"using_defaults": map[string]any{
			"persona":   training["persona_default"],
			"knowledge": training["knowledge_default"],
		},
	})
}

func validatePrices(value any) ([]any, *apierr.Error) {
	if value == nil {
		return []any{}, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "prices"})
	}
	clean := make([]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "prices"})
		}
		price, ok := toFloat(object["price"])
		if !ok {
			return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "prices"})
		}
		currency := strings.ToUpper(strings.TrimSpace(asString(object["currency"])))
		if currency == "" {
			currency = "USD"
		}
		if currency != "USD" && currency != "VND" {
			currency = "USD"
		}
		clean = append(clean, map[string]any{
			"label":    asString(object["label"]),
			"price":    price,
			"unit":     asString(object["unit"]),
			"currency": currency,
		})
	}
	return clean, nil
}

// validateImages normalises the stored image list. max <= 0 means unlimited.
func validateImages(value any, max int) ([]any, *apierr.Error) {
	if value == nil {
		return []any{}, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "images"})
	}
	if max > 0 && len(items) > max {
		return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{
			"field": "images", "max": max, "got": len(items),
		})
	}
	clean := make([]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			if text, isString := item.(string); isString {
				object = map[string]any{"media_ref": text}
			} else {
				return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "images"})
			}
		}
		reference := strings.TrimSpace(asString(object["media_ref"]))
		if !strings.HasPrefix(reference, "chat_media/") {
			return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "images"})
		}
		clean = append(clean, map[string]any{
			"media_ref":         reference,
			"media_preview_ref": asString(object["media_preview_ref"]),
		})
	}
	return clean, nil
}

func toFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

// validateAddons checks one product's optional add-on list: every entry must
// reference another product of the same bot, never the product itself, with no
// duplicates, capped per product by the owner's plan.
func (a *App) validateAddons(botID, productID string, value any) ([]string, *apierr.Error) {
	if value == nil {
		return []string{}, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "addons"})
	}
	limits, apiErr := a.botCatalogLimits(botID)
	if apiErr != nil {
		return nil, apiErr
	}
	if limits.MaxAddonsPerProduct >= 0 && len(items) > limits.MaxAddonsPerProduct {
		return nil, catalogLimitError("PLAN_LIMIT_PRODUCT_ADDONS", "addon", len(items), limits.MaxAddonsPerProduct)
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	known := map[string]bool{}
	for _, product := range products {
		known[asString(product["id"])] = true
	}
	clean := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		id := strings.TrimSpace(asString(item))
		if id == "" || id == productID || !known[id] || seen[id] {
			return nil, apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "addons"})
		}
		seen[id] = true
		clean = append(clean, id)
	}
	return clean, nil
}

// aiDraft pulls the draft and provider name out of an AI service response.
func aiDraft(result map[string]any) (any, any) {
	if result == nil {
		return nil, nil
	}
	if draft, ok := result["draft"]; ok {
		return draft, result["provider"]
	}
	return result, result["provider"]
}

func (a *App) optimizeTraining(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	payload := c.Body()
	field := strings.ToLower(strings.TrimSpace(firstString(payload, "field")))
	if field != "persona" && field != "knowledge" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "field"})
	}
	text := strings.TrimSpace(firstString(payload, "text"))
	if text == "" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "text"})
	}
	if apiErr := a.checkAITokenBudget(c, BasicAICost); apiErr != nil {
		return apiErr
	}
	resolved := a.resolveBotFeatures(botID)
	result, callErr := a.AI.OptimizeTraining(c.R.Context(), text, field, asString(bot["name"]), resolved)
	if callErr != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": callErr.Error()})
	}
	draft, provider := aiDraft(result)
	if apiErr := a.chargeAIAction(c, BasicAICost, "ai_training_optimize"); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"field":      field,
		"provider":   provider,
		"draft":      draft,
		"saved":      false,
		"token_cost": BasicAICost,
	})
}

func (a *App) optimizeFullTraining(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	bot, err := a.DB.GetBot(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if bot == nil {
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	payload := c.Body()
	text := strings.TrimSpace(firstString(payload, "text"))
	if text == "" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "text"})
	}
	current, err := a.DB.GetBotTraining(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if apiErr := a.checkAITokenBudget(c, BasicAICost); apiErr != nil {
		return apiErr
	}
	resolved := a.resolveBotFeatures(botID)
	result, callErr := a.AI.OptimizeFullTraining(c.R.Context(), text, asString(bot["name"]), current, map[string]any{}, resolved)
	if callErr != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": callErr.Error()})
	}
	draft, provider := aiDraft(result)
	if apiErr := a.chargeAIAction(c, BasicAICost, "ai_training_full_optimize"); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(),
		"provider":   provider,
		"draft":      draft,
		"saved":      false,
		"token_cost": BasicAICost,
	})
}

func (a *App) importTraining(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	payload := c.Body()
	persona, personaOK := payload["persona"].(string)
	knowledge, knowledgeOK := payload["knowledge"].(string)
	if !personaOK || !knowledgeOK {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "training"})
	}
	rawProducts, ok := payload["products"].([]any)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "products"})
	}
	type importProduct struct {
		name        string
		code        string
		kind        string
		description string
		prices      []any
	}
	cleaned := make([]importProduct, 0, len(rawProducts))
	for _, item := range rawProducts {
		object, ok := item.(map[string]any)
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "products"})
		}
		name := strings.TrimSpace(asString(object["name"]))
		if len([]rune(name)) < 1 || len([]rune(name)) > 120 {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "name"})
		}
		kind := asString(object["kind"])
		if !store.ProductKinds[kind] {
			kind = "tour"
		}
		prices, apiErr := validatePrices(object["prices"])
		if apiErr != nil {
			return apiErr
		}
		cleaned = append(cleaned, importProduct{
			name: name, code: strings.TrimSpace(asString(object["code"])),
			kind: kind, description: asString(object["description"]), prices: prices,
		})
	}
	existing, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	byCode := map[string]store.Row{}
	for _, product := range existing {
		if code := asString(product["code"]); code != "" {
			byCode[code] = product
		}
	}
	importedCodes := map[string]bool{}
	newCount := 0
	for _, item := range cleaned {
		if item.code != "" {
			if _, found := byCode[item.code]; found {
				continue
			}
			if importedCodes[item.code] {
				continue
			}
			importedCodes[item.code] = true
		}
		newCount++
	}
	if apiErr := a.checkProductRoom(botID, newCount); apiErr != nil {
		return apiErr
	}
	added, updated := 0, 0
	tx, err := a.DB.Begin()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if _, err := tx.Exec("UPDATE bots SET persona = ?, knowledge = ?, updated_at = ? WHERE id = ?",
		persona, knowledge, jsonx.Now(), botID); err != nil {
		_ = tx.Rollback()
		return apierr.Unexpected(err)
	}
	for _, item := range cleaned {
		if found, ok := byCode[item.code]; ok && item.code != "" {
			if _, err := a.DB.UpdateBotProduct(asString(found["id"]), store.ProductPatch{
				Name: &item.name, Code: &item.code, Kind: &item.kind,
				Description: &item.description, Prices: &item.prices,
			}); err != nil {
				_ = tx.Rollback()
				return apierr.Unexpected(err)
			}
			updated++
			continue
		}
		if _, err := a.DB.CreateBotProduct(botID, store.ProductParams{
			Name: item.name, Code: item.code, Kind: item.kind,
			Description: item.description, Prices: item.prices,
		}); err != nil {
			_ = tx.Rollback()
			return apierr.Unexpected(err)
		}
		added++
	}
	if err := tx.Commit(); err != nil {
		return apierr.Unexpected(err)
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, map[string]any{
		"updated_at":       jsonx.Now(),
		"persona":          persona,
		"knowledge":        knowledge,
		"products_added":   added,
		"products_updated": updated,
		"products":         products,
	})
}

// --- products -------------------------------------------------------------

func (a *App) createProduct(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	payload := c.Body()
	name := strings.TrimSpace(firstString(payload, "name"))
	if len([]rune(name)) < 1 || len([]rune(name)) > 120 {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "name"})
	}
	prices, apiErr := validatePrices(payload["prices"])
	if apiErr != nil {
		return apiErr
	}
	images, apiErr := validateImages(payload["images"], 0)
	if apiErr != nil {
		return apiErr
	}
	addons, apiErr := a.validateAddons(botID, "", payload["addons"])
	if apiErr != nil {
		return apiErr
	}
	if apiErr := a.checkProductRoom(botID, 1); apiErr != nil {
		return apiErr
	}
	if apiErr := a.checkAddonRoom(botID, addons, ""); apiErr != nil {
		return apiErr
	}
	product, err := a.DB.CreateBotProduct(botID, store.ProductParams{
		Name:        name,
		Code:        strings.TrimSpace(firstString(payload, "code")),
		Kind:        defaultString(payload["kind"], "tour"),
		Description: asString(payload["description"]),
		Prices:      prices,
		Images:      images,
		Addons:      addons,
		SortOrder:   asInt(payload["sort_order"]),
	})
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, map[string]any{"updated_at": jsonx.Now(), "product": product})
}

func (a *App) patchProduct(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	productID := c.Param("product_id")
	existing, err := a.DB.GetBotProduct(productID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil || asString(existing["bot_id"]) != botID {
		return apierr.Raise("PRODUCT_NOT_FOUND", nil)
	}
	payload := c.Body()
	patch := store.ProductPatch{}
	if value, ok := payload["name"]; ok {
		name := strings.TrimSpace(asString(value))
		if len([]rune(name)) < 1 || len([]rune(name)) > 120 {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "name"})
		}
		patch.Name = &name
	}
	if value, ok := payload["code"]; ok {
		code := strings.TrimSpace(asString(value))
		patch.Code = &code
	}
	if value, ok := payload["kind"]; ok {
		kind := defaultString(value, "tour")
		patch.Kind = &kind
	}
	if value, ok := payload["description"]; ok {
		description := asString(value)
		patch.Description = &description
	}
	if value, ok := payload["prices"]; ok {
		prices, apiErr := validatePrices(value)
		if apiErr != nil {
			return apiErr
		}
		patch.Prices = &prices
	}
	if value, ok := payload["images"]; ok {
		images, apiErr := validateImages(value, 0)
		if apiErr != nil {
			return apiErr
		}
		patch.Images = &images
	}
	if value, ok := payload["addons"]; ok {
		addons, apiErr := a.validateAddons(botID, productID, value)
		if apiErr != nil {
			return apiErr
		}
		if apiErr := a.checkAddonRoom(botID, addons, productID); apiErr != nil {
			return apiErr
		}
		patch.Addons = &addons
	}
	if value, ok := payload["sort_order"]; ok {
		order := asInt(value)
		patch.SortOrder = &order
	}
	product, err := a.DB.UpdateBotProduct(productID, patch)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"updated_at": jsonx.Now(), "product": product})
}

func (a *App) deleteProduct(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	productID := c.Param("product_id")
	existing, err := a.DB.GetBotProduct(productID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if existing == nil || asString(existing["bot_id"]) != botID {
		return apierr.Raise("PRODUCT_NOT_FOUND", nil)
	}
	if _, err := a.DB.DeleteBotProduct(productID); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"deleted": productID})
}

func (a *App) optimizeProduct(c *Ctx) *apierr.Error {
	bot, apiErr := a.botForAI(c)
	if apiErr != nil {
		return apiErr
	}
	text := strings.TrimSpace(firstString(c.Body(), "text"))
	if text == "" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "text"})
	}
	if apiErr := a.checkAITokenBudget(c, BasicAICost); apiErr != nil {
		return apiErr
	}
	result, callErr := a.AI.OptimizeProduct(c.R.Context(), text, asString(bot["name"]))
	if callErr != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": callErr.Error()})
	}
	draft, provider := aiDraft(result)
	if apiErr := a.chargeAIAction(c, BasicAICost, "ai_product_optimize"); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(), "provider": provider, "draft": draft, "saved": false,
		"token_cost": BasicAICost,
	})
}

func (a *App) optimizeProductsBulk(c *Ctx) *apierr.Error {
	bot, apiErr := a.botForAI(c)
	if apiErr != nil {
		return apiErr
	}
	text := strings.TrimSpace(firstString(c.Body(), "text"))
	if text == "" {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "text"})
	}
	if apiErr := a.checkAITokenBudget(c, BasicAICost); apiErr != nil {
		return apiErr
	}
	result, callErr := a.AI.OptimizeServiceProducts(c.R.Context(), text, asString(bot["name"]))
	if callErr != nil {
		return apierr.Raise("AI_UNAVAILABLE", map[string]any{"reason": callErr.Error()})
	}
	draft, provider := aiDraft(result)
	if apiErr := a.chargeAIAction(c, BasicAICost, "ai_products_bulk_optimize"); apiErr != nil {
		return apiErr
	}
	return c.respond(map[string]any{
		"updated_at": jsonx.Now(), "provider": provider, "draft": draft, "saved": false,
		"token_cost": BasicAICost,
	})
}

func (a *App) botForAI(c *Ctx) (store.Row, *apierr.Error) {
	bot, err := a.DB.GetBot(c.Param("bot_id"))
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if bot == nil {
		return nil, apierr.Raise("BOT_NOT_FOUND", nil)
	}
	return bot, nil
}

func (a *App) importProducts(c *Ctx) *apierr.Error {
	botID := c.Param("bot_id")
	if bot, err := a.DB.GetBotRaw(botID); err != nil || bot == nil {
		if err != nil {
			return apierr.Unexpected(err)
		}
		return apierr.Raise("BOT_NOT_FOUND", nil)
	}
	rawProducts, ok := c.Body()["products"].([]any)
	if !ok {
		return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "products"})
	}
	type importProduct struct {
		name        string
		code        string
		kind        string
		description string
		prices      []any
	}
	cleaned := make([]importProduct, 0, len(rawProducts))
	for _, item := range rawProducts {
		object, ok := item.(map[string]any)
		if !ok {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "products"})
		}
		name := strings.TrimSpace(asString(object["name"]))
		if len([]rune(name)) < 1 || len([]rune(name)) > 120 {
			return apierr.Raise("VALIDATION_NAME_INVALID", map[string]any{"field": "name"})
		}
		kind := asString(object["kind"])
		if !store.ProductKinds[kind] {
			kind = "service"
		}
		prices, apiErr := validatePrices(object["prices"])
		if apiErr != nil {
			return apiErr
		}
		cleaned = append(cleaned, importProduct{
			name: name, code: strings.TrimSpace(asString(object["code"])),
			kind: kind, description: asString(object["description"]), prices: prices,
		})
	}
	existing, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	byCode := map[string]store.Row{}
	for _, product := range existing {
		if code := asString(product["code"]); code != "" {
			byCode[code] = product
		}
	}
	importedCodes := map[string]bool{}
	newCount := 0
	for _, item := range cleaned {
		if item.code != "" {
			if _, found := byCode[item.code]; found {
				continue
			}
			if importedCodes[item.code] {
				continue
			}
			importedCodes[item.code] = true
		}
		newCount++
	}
	if apiErr := a.checkProductRoom(botID, newCount); apiErr != nil {
		return apiErr
	}
	added, updated := 0, 0
	for _, item := range cleaned {
		if found, ok := byCode[item.code]; ok && item.code != "" {
			if _, err := a.DB.UpdateBotProduct(asString(found["id"]), store.ProductPatch{
				Name: &item.name, Code: &item.code, Kind: &item.kind,
				Description: &item.description, Prices: &item.prices,
			}); err != nil {
				return apierr.Unexpected(err)
			}
			updated++
			continue
		}
		if _, err := a.DB.CreateBotProduct(botID, store.ProductParams{
			Name: item.name, Code: item.code, Kind: item.kind,
			Description: item.description, Prices: item.prices,
		}); err != nil {
			return apierr.Unexpected(err)
		}
		byCode[item.code] = store.Row{"code": item.code}
		added++
	}
	products, err := a.DB.ListBotProducts(botID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respondStatus(201, map[string]any{
		"updated_at":       jsonx.Now(),
		"products_added":   added,
		"products_updated": updated,
		"products":         products,
	})
}
