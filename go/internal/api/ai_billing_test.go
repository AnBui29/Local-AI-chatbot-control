package api

import (
	"net/http"
	"testing"

	"botcontrolplane/internal/store"
)

func TestHelperAIActionsAreFree(t *testing.T) {
	if BasicAICost != 0 {
		t.Fatalf("BasicAICost = %v, want 0: only AI replies sent to customers are billed", BasicAICost)
	}
}

func TestAdminNeedsTokensForAIActions(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	if _, err := app.DB.CreateUser(store.CreateUserParams{
		ID: "u_admin", Username: "admin", DisplayName: "Admin",
		PasswordHash: "x", Role: "admin", Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.TokenBalance("u_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec("UPDATE billing_accounts SET free_tokens = 0, paid_tokens = 0 WHERE user_id = 'u_admin'"); err != nil {
		t.Fatal(err)
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/ai/translate", nil)
	c.User = store.Row{"id": "u_admin", "role": "admin"}
	if !c.IsAdmin() {
		t.Fatal("test context must be an admin")
	}
	if apiErr := app.checkAITokenBudget(c, TranslationCost); apiErr == nil || apiErr.Spec.Code != "INSUFFICIENT_TOKENS" {
		t.Fatalf("admin with zero tokens passed the AI budget check: %v", apiErr)
	}
	if apiErr := app.checkScenarioGenerationBudget(c); apiErr == nil || apiErr.Spec.Code != "INSUFFICIENT_TOKENS" {
		t.Fatalf("admin with zero tokens passed the scenario budget check: %v", apiErr)
	}
}
