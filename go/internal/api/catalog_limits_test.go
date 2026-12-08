package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"botcontrolplane/internal/store"
)

func seedPlanOwner(t *testing.T, app *App, plan string) {
	t.Helper()
	now := "2026-10-24T00:00:00+00:00"
	if _, err := app.DB.Exec("INSERT INTO users (id, username, display_name, password_hash, role, created_at, updated_at) "+
		"VALUES ('u_plan', 'planowner', 'Plan Owner', 'x', 'user', ?, ?)", now, now); err != nil {
		t.Fatalf("insert plan user: %v", err)
	}
	if _, err := app.DB.Exec("UPDATE bots SET owner_id = 'u_plan' WHERE id = 'b1'"); err != nil {
		t.Fatalf("set bot owner: %v", err)
	}
	if err := app.DB.SetPlan("u_plan", plan, "active", ""); err != nil {
		t.Fatalf("set plan: %v", err)
	}
}

func TestProductLimitFollowsPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedPlanOwner(t, app, "starter")
	for index := 0; index < 30; index++ {
		if _, err := db.CreateBotProduct("b1", storeProductParams("Sản phẩm", index)); err != nil {
			t.Fatalf("seed product %d: %v", index, err)
		}
	}
	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/products",
		[]byte(`{"name":"Sản phẩm 31","kind":"tour","prices":[]}`))
	c.User["role"] = "user"
	c.User["id"] = "u_plan"
	c.User["username"] = "planowner"
	apiErr := app.createProduct(c)
	if apiErr == nil || apiErr.Spec.Code != "PLAN_LIMIT_PRODUCTS" {
		t.Fatalf("31st product error = %#v", apiErr)
	}

	// Deleting one frees a slot again.
	products, err := db.ListBotProducts("b1")
	if err != nil || len(products) != 30 {
		t.Fatalf("products = %d, %v", len(products), err)
	}
	if _, err := db.DeleteBotProduct(asString(products[0]["id"])); err != nil {
		t.Fatalf("delete product: %v", err)
	}
	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/products",
		[]byte(`{"name":"Sản phẩm mới","kind":"tour","prices":[]}`))
	c.User["role"] = "user"
	c.User["id"] = "u_plan"
	if apiErr := app.createProduct(c); apiErr != nil {
		t.Fatalf("create after delete: %v", apiErr)
	}
}

func TestImportProductsCannotExceedPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedPlanOwner(t, app, "starter")
	for index := 0; index < 29; index++ {
		if _, err := db.CreateBotProduct("b1", storeProductParams("Sản phẩm", index)); err != nil {
			t.Fatalf("seed product %d: %v", index, err)
		}
	}
	body, _ := json.Marshal(map[string]any{
		"products": []map[string]any{
			{"name": "Mới 1", "code": "new_1", "kind": "tour", "prices": []any{}},
			{"name": "Mới 2", "code": "new_2", "kind": "tour", "prices": []any{}},
		},
	})
	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/products/import", body)
	c.User["role"] = "user"
	c.User["id"] = "u_plan"
	if apiErr := app.importProducts(c); apiErr == nil || apiErr.Spec.Code != "PLAN_LIMIT_PRODUCTS" {
		t.Fatalf("import over limit error = %#v", apiErr)
	}
	products, _ := db.ListBotProducts("b1")
	if len(products) != 29 {
		t.Fatalf("import wrote partial products: %d", len(products))
	}
}

func TestAddonLimitsFollowPlan(t *testing.T) {
	app, db, _ := newPluginTestApp(t)
	seedPlanOwner(t, app, "starter")
	parent, err := db.CreateBotProduct("b1", store.ProductParams{Name: "Tour", Kind: "tour", Prices: []any{}})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	addonIDs := make([]string, 0, 11)
	for index := 0; index < 11; index++ {
		addon, err := db.CreateBotProduct("b1", store.ProductParams{
			Name: fmt.Sprintf("Addon %d", index), Kind: "service", Prices: []any{},
		})
		if err != nil {
			t.Fatalf("create addon %d: %v", index, err)
		}
		addonIDs = append(addonIDs, asString(addon["id"]))
	}
	ten := addonIDs[:10]
	if _, err := db.UpdateBotProduct(asString(parent["id"]), store.ProductPatch{Addons: &ten}); err != nil {
		t.Fatalf("attach addons: %v", err)
	}
	body, _ := json.Marshal(map[string]any{
		"name": "Tour 2", "prices": []any{}, "addons": []string{addonIDs[0]},
	})
	_, c := testCtx(t, app, http.MethodPost, "/api/bots/b1/products", body)
	c.User["role"] = "user"
	c.User["id"] = "u_plan"
	c.User["username"] = "planowner"
	if apiErr := app.createProduct(c); apiErr == nil || apiErr.Spec.Code != "PLAN_LIMIT_ADDONS" {
		t.Fatalf("plan addon limit error = %#v", apiErr)
	}

	body, _ = json.Marshal(map[string]any{
		"name": "Tour 3", "prices": []any{}, "addons": addonIDs,
	})
	_, c = testCtx(t, app, http.MethodPost, "/api/bots/b1/products", body)
	c.User["role"] = "user"
	c.User["id"] = "u_plan"
	c.User["username"] = "planowner"
	if apiErr := app.createProduct(c); apiErr == nil || apiErr.Spec.Code != "PLAN_LIMIT_PRODUCT_ADDONS" {
		t.Fatalf("per-product addon limit error = %#v", apiErr)
	}
}

func storeProductParams(name string, index int) store.ProductParams {
	return store.ProductParams{
		Name: name + " " + strconv.Itoa(index), Code: "p_" + strconv.Itoa(index), Kind: "tour", Prices: []any{},
	}
}
