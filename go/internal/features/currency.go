package features

// Currency helpers for the currency_convert plugin, ported from
// shared/features/engine.py. The directive itself is in PromptDirectives; this
// file produces the "≈ X VND" / "≈ $X" suffix appended to a price row when the
// plugin is enabled.

import (
	"strconv"
	"strings"
)

// CurrencyConfig returns {usdToVnd, showBoth} for the currency_convert plugin.
func CurrencyConfig(resolved map[string]Entry) (usdToVnd int, showBoth bool, ok bool) {
	entry, found := resolved["currency_convert"]
	if !found || !entry.Enabled {
		return 0, false, false
	}
	rate := 25000
	if value, valid := toInt(entry.Config["usd_to_vnd"]); valid && value > 0 {
		rate = value
	}
	showBoth = true
	if value, exists := entry.Config["show_both"]; exists {
		showBoth = toBool(value)
	}
	return rate, showBoth, true
}

// ConvertPriceSuffix returns a converted amount for one price row, or "" when
// not applicable (non-numeric price or unknown currency).
func ConvertPriceSuffix(price any, currency string, usdToVnd int) string {
	amount, ok := toFloat(price)
	if !ok {
		return ""
	}
	if usdToVnd <= 0 {
		usdToVnd = 25000
	}
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "USD":
		return "≈ " + formatThousandsInt(int(amount*float64(usdToVnd)+0.5)) + " VND"
	case "VND":
		return "≈ $" + formatFloatRound(amount/float64(usdToVnd))
	default:
		return ""
	}
}

func toFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case string:
		text := strings.TrimSpace(strings.ReplaceAll(typed, ",", ""))
		if text == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func formatFloatRound(value float64) string {
	rounded := int(value + 0.5)
	return formatThousandsInt(rounded)
}
