package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCountryListEndpointReturnsAllCountries(t *testing.T) {
	f := newScopeFixture(t)
	rec := httptest.NewRecorder()
	c := &Ctx{
		App:  f.app,
		W:    rec,
		R:    httptest.NewRequest(http.MethodGet, "/api/meta/countries", nil),
		User: f.owner,
	}
	if apiErr := f.app.listCountries(c); apiErr != nil {
		t.Fatalf("listCountries: %v", apiErr)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	items, _ := body["items"].([]any)
	if len(items) < 190 {
		t.Fatalf("country count = %d, want at least 190", len(items))
	}
}

func TestContactProfileSavesAndValidatesCountry(t *testing.T) {
	f := newScopeFixture(t)
	body := []byte(`{"display_name":"Khách","phone":"","email":"","gender":"","age":null,` +
		`"avatar":"","address":"","country":"fr","notes":"","label_codes":[]}`)
	c := f.conversationCtx(t, http.MethodPatch, "/api/conversations/c_scope/profile", body, f.owner)
	if apiErr := f.app.patchContactProfile(c); apiErr != nil {
		t.Fatalf("patch profile: %v", apiErr)
	}
	profile, err := f.db.GetContactProfile("u_scope_owner", "whatsapp", "contact-scope")
	if err != nil || profile == nil {
		t.Fatalf("GetContactProfile: %v/%v", err, profile)
	}
	if got := asString(profile["country"]); got != "FR" {
		t.Fatalf("country = %q, want FR", got)
	}

	bad := []byte(`{"display_name":"Khách","phone":"","email":"","gender":"","age":null,` +
		`"avatar":"","address":"","country":"XX","notes":"","label_codes":[]}`)
	c = f.conversationCtx(t, http.MethodPatch, "/api/conversations/c_scope/profile", bad, f.owner)
	if apiErr := f.app.patchContactProfile(c); apiErr == nil ||
		apiErr.Spec.Code != "VALIDATION_NAME_INVALID" {
		t.Fatalf("invalid country = %#v", apiErr)
	}
}
