package api

import (
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/store"
)

// BasicAICost is the price of an AI helper action that the operator reviews
// before sending (rewrite, training/product optimisation, AI price editing).
// Those actions do not send anything to the customer, so they are free. Only
// an automatic AI reply sent to the customer is billed, in aiworker.
const BasicAICost = 0.0

// TranslationCost is the fixed price of translating one message from the
// per-message menu. The operator sees the price before the call.
const TranslationCost = 1.0

// ScenarioGenerationCost covers the one AI helper that is deliberately priced:
// it reads all training and creates a full 20-message library in one call.
const ScenarioGenerationCost = 20.0

// checkScenarioGenerationBudget fails before the provider call when the
// account cannot afford the fixed 20-credit generation. Admins are billed too.
func (a *App) checkScenarioGenerationBudget(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("UNAUTHORIZED", nil)
	}
	balance, err := a.DB.TokenBalance(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if balance+0.0005 < ScenarioGenerationCost {
		return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{
			"required": ScenarioGenerationCost,
			"balance":  balance,
		})
	}
	return nil
}

func (a *App) chargeScenarioGeneration(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("UNAUTHORIZED", nil)
	}
	sourceKey := "ai_scenarios:" + userID + ":" + jsonx.NewID("gen")
	if _, err := a.DB.ConsumeTokens(userID, sourceKey, ScenarioGenerationCost, "ai_scenario_generate"); err != nil {
		if err == store.ErrInsufficientTokens {
			return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{"required": ScenarioGenerationCost})
		}
		return apierr.Unexpected(err)
	}
	return nil
}

// checkAITokenBudget blocks a helper action before it calls the provider. The
// real deduction still happens after a successful result, matching the reply
// worker: a failed provider call is free.
func (a *App) checkAITokenBudget(c *Ctx, cost float64) *apierr.Error {
	if cost <= 0 {
		return nil
	}
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("UNAUTHORIZED", nil)
	}
	balance, err := a.DB.TokenBalance(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if balance+0.0005 < cost {
		return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{
			"required": cost,
			"balance":  balance,
		})
	}
	return nil
}

// chargeAIAction deducts a successful helper action. The client idempotency
// key is reused when supplied so an explicit retry cannot double-charge.
// The manual AI reply is the only caller with a non-zero cost, so a short
// retry here absorbs the SQLite write contention that used to fail after the
// reply had already been queued for the customer.
func (a *App) chargeAIAction(c *Ctx, cost float64, reason string) *apierr.Error {
	if cost <= 0 {
		return nil
	}
	userID := strings.TrimSpace(asString(c.User["id"]))
	if userID == "" {
		return apierr.Raise("UNAUTHORIZED", nil)
	}
	sourceKey := strings.TrimSpace(c.R.Header.Get("Idempotency-Key"))
	if sourceKey == "" {
		sourceKey = jsonx.NewID("use")
	} else {
		sourceKey = "api:" + userID + ":" + sourceKey
	}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if _, err := a.DB.ConsumeTokens(userID, sourceKey, cost, reason); err == nil {
			return nil
		} else if err == store.ErrInsufficientTokens {
			return apierr.Raise("INSUFFICIENT_TOKENS", map[string]any{"required": cost})
		} else {
			lastErr = err
		}
		if attempt < 3 {
			time.Sleep(time.Duration(attempt*100) * time.Millisecond)
		}
	}
	if a.Logger != nil {
		a.Logger.Error("billing.charge_failed", "user_id", userID, "reason", reason,
			"cost", cost, "error", lastErr.Error())
	}
	return apierr.Unexpected(lastErr)
}
