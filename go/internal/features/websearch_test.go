package features

import (
	"strings"
	"testing"
)

func TestNeedsSearch(t *testing.T) {
	if !NeedsSearch("Thời tiết Hà Giang ngày mai thế nào?", "auto") {
		t.Fatal("weather question should need search")
	}
	if !NeedsSearch("Báo giá tour đi ạ", "always") {
		t.Fatal("always mode should need search")
	}
	if NeedsSearch("Bên em có tour nào 2 người không ạ?", "auto") {
		t.Fatal("tour question should not need search")
	}
	if NeedsSearch("", "auto") {
		t.Fatal("empty text should not need search")
	}
}

func TestFormatSearchResults(t *testing.T) {
	if got := FormatSearchResults(nil); got != "" {
		t.Fatalf("nil results = %q", got)
	}
	results := []SearchResult{{Title: "T", URL: "https://x", Snippet: "S"}}
	out := FormatSearchResults(results)
	if !strings.Contains(out, "T: S") || !strings.Contains(out, "https://x") {
		t.Fatalf("format = %q", out)
	}
}

func TestCurrencyConfig(t *testing.T) {
	if _, _, ok := CurrencyConfig(map[string]Entry{"currency_convert": {Enabled: false}}); ok {
		t.Fatal("disabled currency should return ok=false")
	}
	rate, showBoth, ok := CurrencyConfig(map[string]Entry{
		"currency_convert": {Enabled: true, Config: map[string]any{"usd_to_vnd": float64(26000), "show_both": true}},
	})
	if !ok || rate != 26000 || !showBoth {
		t.Fatalf("got rate=%d showBoth=%v ok=%v", rate, showBoth, ok)
	}
}

func TestConvertPriceSuffix(t *testing.T) {
	if got := ConvertPriceSuffix(float64(50), "USD", 25000); !strings.Contains(got, "1.250.000 VND") {
		t.Fatalf("USD convert = %q", got)
	}
	if got := ConvertPriceSuffix(float64(25000), "VND", 25000); !strings.Contains(got, "$1") {
		t.Fatalf("VND convert = %q", got)
	}
	if got := ConvertPriceSuffix("abc", "USD", 25000); got != "" {
		t.Fatalf("non-numeric convert = %q", got)
	}
}
