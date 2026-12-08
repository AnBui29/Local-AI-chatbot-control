package api

import (
	"net/http"
	"testing"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

func TestAdminTokenPricesPersistAndApply(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	defer features.ResetTokenPrices()

	body := []byte(`{"prices":{"reply_base":1.4,"reply_suggestions":1.7,"image_reader":0.8,"smart_chat":0.6}}`)
	rec, c := testCtx(t, app, http.MethodPut, "/api/admin/token-prices", body)
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putTokenPrices(c); apiErr != nil {
		t.Fatalf("put token prices: %v", apiErr)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := features.ReplyBaseCost(); got != 1.4 {
		t.Fatalf("reply base = %v, want 1.4", got)
	}
	if got := features.PluginTokenCost("reply_suggestions"); got != 1.7 {
		t.Fatalf("suggestions = %v, want 1.7", got)
	}
	stored, err := db.TokenPrices()
	if err != nil {
		t.Fatal(err)
	}
	if stored["reply_base"] != 1.4 || stored["image_reader"] != 0.8 {
		t.Fatalf("stored prices = %#v", stored)
	}

	// A fresh App process would load the same overrides from SQLite. Verify the
	// payload reflects them and that an empty map restores defaults.
	body = []byte(`{"prices":{}}`)
	rec, c = testCtx(t, app, http.MethodPut, "/api/admin/token-prices", body)
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putTokenPrices(c); apiErr != nil {
		t.Fatalf("reset token prices: %v", apiErr)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d", rec.Code)
	}
	if got := features.ReplyBaseCost(); got != features.DefaultReplyBaseTokenCost {
		t.Fatalf("reset reply base = %v", got)
	}
	if got := features.PluginTokenCost("reply_suggestions"); got != 1.4 {
		t.Fatalf("reset suggestions = %v", got)
	}
}

func TestInboundDisplayPriceOverride(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	defer features.ResetTokenPrices()

	body := []byte(`{"prices":{"inbound_display":0.2}}`)
	rec, c := testCtx(t, app, http.MethodPut, "/api/admin/token-prices", body)
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putTokenPrices(c); apiErr != nil {
		t.Fatalf("put inbound price: %v", apiErr)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := features.InboundDisplayCost(); got != 0.2 {
		t.Fatalf("InboundDisplayCost = %v, want 0.2", got)
	}
	stored, err := db.TokenPrices()
	if err != nil || stored["inbound_display"] != 0.2 {
		t.Fatalf("stored = %#v/%v", stored, err)
	}
	items, _ := app.tokenPricesPayload()["items"].([]tokenPriceItem)
	found := false
	for _, item := range items {
		if item.Code == "inbound_display" {
			found = true
			if item.Price != 0.2 || item.Default != features.InboundDisplayTokenCost {
				t.Fatalf("payload item = %#v", item)
			}
		}
	}
	if !found {
		t.Fatal("payload missing inbound_display item")
	}

	body = []byte(`{"prices":{}}`)
	rec, c = testCtx(t, app, http.MethodPut, "/api/admin/token-prices", body)
	c.Raw = store.Row{"id": "u1", "username": "admin"}
	if apiErr := app.putTokenPrices(c); apiErr != nil {
		t.Fatalf("reset: %v", apiErr)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d", rec.Code)
	}
	if got := features.InboundDisplayCost(); got != features.InboundDisplayTokenCost {
		t.Fatalf("after reset InboundDisplayCost = %v, want %v", got, features.InboundDisplayTokenCost)
	}
}

func TestAdminTokenPricesRejectCodePluginAndOutOfRange(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	defer features.ResetTokenPrices()

	for _, body := range []string{
		`{"prices":{"message_coalesce":2}}`,
		`{"prices":{"reply_base":-1}}`,
		`{"prices":{"reply_base":101}}`,
		`{"prices":{"unknown_service":1}}`,
		`{"prices":{"inbound_display":-0.5}}`,
		`{"prices":{"inbound_display":101}}`,
	} {
		_, c := testCtx(t, app, http.MethodPut, "/api/admin/token-prices", []byte(body))
		c.Raw = store.Row{"id": "u1", "username": "admin"}
		if apiErr := app.putTokenPrices(c); apiErr == nil {
			t.Fatalf("body %s unexpectedly accepted", body)
		}
	}
	stored, err := db.TokenPrices()
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 0 {
		t.Fatalf("invalid writes changed prices: %#v", stored)
	}
}
