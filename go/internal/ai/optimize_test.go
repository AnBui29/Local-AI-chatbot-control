package ai

import (
	"context"
	"strings"
	"testing"
)

func TestParseProductDraft(t *testing.T) {
	raw := "```json\n{\"name\":\"Tour HG\",\"code\":\"HG3D\",\"kind\":\"tour\",\"description\":\"3 ngày\",\"prices\":[{\"label\":\"1 khách\",\"price\":\"1,500,000\",\"unit\":\"khách\"}]}\n```"
	draft, err := parseProductDraft(raw)
	if err != nil {
		t.Fatalf("parseProductDraft error: %v", err)
	}
	if draft["code"] != "HG3D" || draft["kind"] != "tour" {
		t.Fatalf("draft = %v", draft)
	}
	prices := draft["prices"].([]any)
	if len(prices) != 1 || prices[0].(map[string]any)["price"].(float64) != 1500000 {
		t.Fatalf("prices = %v", prices)
	}
}

func TestParseProductsDraft(t *testing.T) {
	raw := `{"products":[{"name":"Xe 4 chỗ","code":"car_4_seat","kind":"vehicle","prices":[{"label":"","price":50,"unit":"day","currency":"usd"}]}]}`
	draft, err := parseProductsDraft(raw)
	if err != nil {
		t.Fatalf("parseProductsDraft error: %v", err)
	}
	products := draft["products"].([]any)
	if len(products) != 1 {
		t.Fatalf("products = %v", products)
	}
	product := products[0].(map[string]any)
	if product["kind"] != "vehicle" {
		t.Fatalf("kind = %v", product["kind"])
	}
	priceRow := product["prices"].([]any)[0].(map[string]any)
	if priceRow["currency"] != "USD" {
		t.Fatalf("currency = %v", priceRow["currency"])
	}
}

func TestParseScenariosDraft(t *testing.T) {
	raw := `[{"title":"Chào","body":"Dạ em chào anh"},{"title":"Hỏi ngày","body":"Anh đi ngày nào ạ"},{"title":"Giá","body":"Giá tham khảo ạ"}]`
	drafts, err := parseScenariosDraft(raw, 3)
	if err != nil {
		t.Fatalf("parseScenariosDraft error: %v", err)
	}
	if len(drafts) != 3 {
		t.Fatalf("len = %d", len(drafts))
	}
	if _, err := parseScenariosDraft(raw, 5); err == nil {
		t.Fatal("expected error when fewer drafts than requested")
	}
}

func TestParsePriceTables(t *testing.T) {
	source := "## PRODUCT PRICES: Easy Rider\n" +
		"| product_code | product_name | price_usd | unit |\n" +
		"| --- | --- | --- | --- |\n" +
		"| er_day | Easy Rider 1 ngày | 45 | guest |\n"
	draft := parsePriceTables(source)
	products := draft["products"].([]any)
	if len(products) != 1 {
		t.Fatalf("products = %v", products)
	}
	product := products[0].(map[string]any)
	if product["code"] != "er_day" || product["kind"] != "service" {
		t.Fatalf("product = %v", product)
	}
	priceRow := product["prices"].([]any)[0].(map[string]any)
	if priceRow["price"].(float64) != 45 || priceRow["label"] != "" || priceRow["currency"] != "USD" {
		t.Fatalf("price row = %v", priceRow)
	}
}

func TestOptimizeFullTraining(t *testing.T) {
	source := "Some knowledge preamble.\n" +
		"## TOUR: HG3D | Tour Hà Giang 3 ngày\n" +
		"- Product code: HG3D\n" +
		"- Tour type: Adventure\n" +
		"- Duration: 3 days\n"
	brain := &Brain{}
	result, err := brain.OptimizeFullTraining(context.Background(), source, "Bot", nil, nil, nil)
	if err != nil {
		t.Fatalf("OptimizeFullTraining error: %v", err)
	}
	draft := result["draft"].(map[string]any)
	products := draft["products"].([]any)
	if len(products) != 1 {
		t.Fatalf("products = %v", products)
	}
	product := products[0].(map[string]any)
	if product["code"] != "HG3D" || product["name"] != "Tour Hà Giang 3 ngày" {
		t.Fatalf("product = %v", product)
	}
	description := product["description"].(string)
	if !strings.Contains(description, "Loại tour: Adventure") || !strings.Contains(description, "Thời lượng: 3 days") {
		t.Fatalf("description = %q", description)
	}
	if !strings.Contains(draft["knowledge"].(string), "Some knowledge preamble") {
		t.Fatalf("knowledge = %q", draft["knowledge"])
	}
}
