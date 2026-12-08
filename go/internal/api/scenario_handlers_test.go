package api

import (
	"net/http"
	"testing"
)

func TestScenarioHandlersCreateListPatchDelete(t *testing.T) {
	app, _, _ := newPluginTestApp(t)

	rec, c := testCtx(t, app, http.MethodPost, "/api/scenarios",
		[]byte(`{"title":"Báo giá","body":"Dạ em gửi bảng giá ạ.","keywords":["giá","tour"]}`))
	if apiErr := app.createScenario(c); apiErr != nil {
		t.Fatalf("create scenario: %v", apiErr)
	}
	payload := decodeConfigResponse(t, rec.Body.Bytes())
	scenario, _ := payload["scenario"].(map[string]any)
	if scenario == nil || scenario["title"] != "Báo giá" {
		t.Fatalf("create response = %s", rec.Body.String())
	}
	scenarioID, _ := scenario["id"].(string)
	if scenarioID == "" {
		t.Fatalf("missing scenario id: %s", rec.Body.String())
	}
	if scenario["keywords"] != "giá, tour" {
		t.Fatalf("keywords = %v", scenario["keywords"])
	}

	rec, c = testCtx(t, app, http.MethodGet, "/api/scenarios", nil)
	if apiErr := app.listScenarios(c); apiErr != nil {
		t.Fatalf("list scenarios: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if items, _ := payload["scenarios"].([]any); len(items) != 1 {
		t.Fatalf("list response = %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodGet, "/api/scenarios?q=gi%C3%A1", nil)
	if apiErr := app.listScenarios(c); apiErr != nil {
		t.Fatalf("search scenarios: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	if items, _ := payload["scenarios"].([]any); len(items) != 1 {
		t.Fatalf("search response = %s", rec.Body.String())
	}

	rec, c = testCtx(t, app, http.MethodPatch, "/api/scenarios/"+scenarioID,
		[]byte(`{"title":"Báo giá mới","body":"Nội dung mới"}`))
	c.R.SetPathValue("scenario_id", scenarioID)
	if apiErr := app.patchScenario(c); apiErr != nil {
		t.Fatalf("patch scenario: %v", apiErr)
	}
	payload = decodeConfigResponse(t, rec.Body.Bytes())
	scenario, _ = payload["scenario"].(map[string]any)
	if scenario == nil || scenario["title"] != "Báo giá mới" || scenario["body"] != "Nội dung mới" {
		t.Fatalf("patch response = %s", rec.Body.String())
	}

	_, c = testCtx(t, app, http.MethodPatch, "/api/scenarios/"+scenarioID, []byte(`{"body":"  "}`))
	c.R.SetPathValue("scenario_id", scenarioID)
	apiErr := app.patchScenario(c)
	if apiErr == nil || apiErr.Spec.Code != "VALIDATION_SCENARIO_BODY" {
		t.Fatalf("empty body error = %#v", apiErr)
	}

	// Another account must not be able to read or delete the scenario.
	_, c = testCtx(t, app, http.MethodDelete, "/api/scenarios/"+scenarioID, nil)
	c.User["id"] = "u2"
	c.R.SetPathValue("scenario_id", scenarioID)
	apiErr = app.deleteScenario(c)
	if apiErr == nil || apiErr.Spec.Code != "SCENARIO_NOT_FOUND" {
		t.Fatalf("foreign delete error = %#v", apiErr)
	}

	rec, c = testCtx(t, app, http.MethodDelete, "/api/scenarios/"+scenarioID, nil)
	c.R.SetPathValue("scenario_id", scenarioID)
	if apiErr := app.deleteScenario(c); apiErr != nil {
		t.Fatalf("delete scenario: %v", apiErr)
	}
	if deleted, _ := decodeConfigResponse(t, rec.Body.Bytes())["deleted"].(string); deleted != scenarioID {
		t.Fatalf("delete response = %s", rec.Body.String())
	}
}
