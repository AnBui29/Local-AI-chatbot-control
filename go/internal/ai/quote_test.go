package ai

import (
	"strings"
	"testing"

	"botcontrolplane/internal/store"
)

func quoteTestRow(name, kind string, prices ...map[string]any) store.Row {
	list := make([]any, 0, len(prices))
	for _, price := range prices {
		list = append(list, price)
	}
	return store.Row{"name": name, "kind": kind, "prices": list}
}

func quoteTestCatalog() []quoteProduct {
	return buildQuoteCatalog(
		[]store.Row{
			quoteTestRow("Tour Hà Giang 3N2Đ", "tour",
				map[string]any{"label": "2 khách", "price": float64(2500000), "unit": "per_guest", "currency": "VND"},
				map[string]any{"label": "4 khách", "price": float64(2200000), "unit": "per_guest", "currency": "VND"},
			),
		},
		[]store.Row{
			quoteTestRow("Xe 4 chỗ", "vehicle",
				map[string]any{"label": "", "price": float64(1200000), "unit": "per_day", "currency": "VND"},
			),
		},
	)
}

func TestCalculateQuoteMultipliesQuantityAndUnits(t *testing.T) {
	catalog := quoteTestCatalog()
	result, err := calculateQuote(catalog, map[string]any{
		"items": []any{
			map[string]any{
				"product": "Tour Hà Giang 3N2Đ", "price_label": "2 khách",
				"quantity": float64(2), "units": float64(1),
			},
			map[string]any{
				"product": "Xe 4 chỗ", "price_label": "",
				"quantity": float64(1), "units": float64(2),
			},
		},
	})
	if err != nil {
		t.Fatalf("calculateQuote returned error: %v", err)
	}
	lines, _ := result["lines"].([]any)
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
	first := lines[0].(map[string]any)
	if got := first["subtotal"].(float64); got != 5000000 {
		t.Fatalf("tour subtotal = %v, want 5000000", got)
	}
	second := lines[1].(map[string]any)
	if got := second["subtotal"].(float64); got != 2400000 {
		t.Fatalf("vehicle subtotal = %v, want 2400000", got)
	}
	totals, _ := result["totals"].([]any)
	if len(totals) != 1 {
		t.Fatalf("expected one currency total, got %d", len(totals))
	}
	if got := totals[0].(map[string]any)["amount"].(float64); got != 7400000 {
		t.Fatalf("total = %v, want 7400000", got)
	}
	formatted, _ := result["formatted"].(string)
	if !strings.Contains(formatted, "7.400.000đ") {
		t.Fatalf("formatted quote missing total: %s", formatted)
	}
	if !strings.Contains(formatted, "2.500.000đ × 2 × 1") {
		t.Fatalf("formatted quote missing calculation: %s", formatted)
	}
}

func TestCalculateQuoteRequiresPriceLabelWhenTiered(t *testing.T) {
	catalog := quoteTestCatalog()
	_, err := calculateQuote(catalog, map[string]any{
		"items": []any{
			map[string]any{
				"product": "Tour Hà Giang 3N2Đ", "price_label": "",
				"quantity": float64(2), "units": float64(1),
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "price_label") {
		t.Fatalf("expected price_label error, got %v", err)
	}
}

func TestCalculateQuoteRejectsUnknownProduct(t *testing.T) {
	_, err := calculateQuote(quoteTestCatalog(), map[string]any{
		"items": []any{
			map[string]any{
				"product": "Tour không tồn tại", "price_label": "",
				"quantity": float64(1), "units": float64(1),
			},
		},
	})
	if err == nil {
		t.Fatal("expected an error for an unknown product")
	}
}

func TestCalculateQuoteKeepsCurrenciesSeparate(t *testing.T) {
	catalog := buildQuoteCatalog([]store.Row{
		quoteTestRow("Tour USD", "tour", map[string]any{"price": float64(100), "currency": "USD"}),
		quoteTestRow("Tour VND", "tour", map[string]any{"price": float64(1000000), "currency": "VND"}),
	})
	result, err := calculateQuote(catalog, map[string]any{
		"items": []any{
			map[string]any{"product": "Tour USD", "price_label": "", "quantity": float64(1), "units": float64(1)},
			map[string]any{"product": "Tour VND", "price_label": "", "quantity": float64(1), "units": float64(1)},
		},
	})
	if err != nil {
		t.Fatalf("calculateQuote returned error: %v", err)
	}
	totals, _ := result["totals"].([]any)
	if len(totals) != 2 {
		t.Fatalf("expected two currency totals, got %d", len(totals))
	}
	formatted, _ := result["formatted"].(string)
	if !strings.Contains(formatted, "TỔNG (VND)") || !strings.Contains(formatted, "TỔNG (USD)") {
		t.Fatalf("formatted quote should name each currency: %s", formatted)
	}
}

func TestQuoteToolDefinitionEnumeratesCatalogue(t *testing.T) {
	definition := quoteToolDefinition(quoteTestCatalog())
	parameters := definition["parameters"].(map[string]any)
	properties := parameters["properties"].(map[string]any)
	items := properties["items"].(map[string]any)
	item := items["items"].(map[string]any)
	product := item["properties"].(map[string]any)["product"].(map[string]any)
	enum, _ := product["enum"].([]any)
	if len(enum) != 2 {
		t.Fatalf("expected 2 enum values, got %v", enum)
	}
	if enum[0] != "Tour Hà Giang 3N2Đ" || enum[1] != "Xe 4 chỗ" {
		t.Fatalf("unexpected enum values: %v", enum)
	}
}

func TestCalculateQuoteAddsAddonPriceToParent(t *testing.T) {
	catalog := buildQuoteCatalog([]store.Row{
		{
			"id": "p1", "name": "Tour", "kind": "tour",
			"prices": []any{map[string]any{"label": "", "price": float64(100), "currency": "USD"}},
			"addons": []string{"p2"},
		},
		{
			"id": "p2", "name": "Xe", "kind": "service",
			"prices": []any{map[string]any{"label": "", "price": float64(20), "currency": "USD"}},
		},
	})
	result, err := calculateQuote(catalog, map[string]any{
		"items": []any{
			map[string]any{"product": "Tour", "price_label": "", "quantity": float64(2), "units": float64(1)},
		},
	})
	if err != nil {
		t.Fatalf("calculateQuote returned error: %v", err)
	}
	lines, _ := result["lines"].([]any)
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d", len(lines))
	}
	line := lines[0].(map[string]any)
	if got := line["subtotal"].(float64); got != 240 {
		t.Fatalf("subtotal = %v, want 240", got)
	}
	addons, _ := line["addons"].([]map[string]any)
	if len(addons) != 1 || addons[0]["name"] != "Xe" {
		t.Fatalf("addon details = %#v", addons)
	}
}

func TestCalculateQuoteRejectsAddonAsStandaloneLine(t *testing.T) {
	catalog := buildQuoteCatalog([]store.Row{
		{
			"id": "p1", "name": "Tour", "kind": "tour",
			"prices": []any{map[string]any{"label": "", "price": float64(100), "currency": "USD"}},
			"addons": []string{"p2"},
		},
		{
			"id": "p2", "name": "Xe", "kind": "service",
			"prices": []any{map[string]any{"label": "", "price": float64(20), "currency": "USD"}},
		},
	})
	_, err := calculateQuote(catalog, map[string]any{
		"items": []any{
			map[string]any{"product": "Tour", "price_label": "", "quantity": float64(1), "units": float64(1)},
			map[string]any{"product": "Xe", "price_label": "", "quantity": float64(1), "units": float64(1)},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "addon") {
		t.Fatalf("expected addon double-count error, got %v", err)
	}
}

func TestRunQuoteToolReturnsErrorJSON(t *testing.T) {
	output := runQuoteTool(quoteResponseCall{
		Name:      "calculate_quote",
		CallID:    "call_1",
		Arguments: `{"items":[{"product":"Không có","price_label":"","quantity":1,"units":1}]}`,
	}, quoteTestCatalog())
	if !strings.Contains(output, `"error"`) {
		t.Fatalf("expected an error payload, got %s", output)
	}
}
