package api

import (
	"fmt"
	"math"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
)

type tokenPriceItem struct {
	Code        string  `json:"code"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Unit        string  `json:"unit"`
	Group       string  `json:"group"`
	Price       float64 `json:"price"`
	Default     float64 `json:"default"`
}

func isAIPlugin(manifest features.Manifest) bool {
	if manifest.Kind == "ai" || manifest.Runtime == "ai" {
		return true
	}
	for _, binding := range manifest.Bindings {
		if binding.Runtime == "ai" {
			return true
		}
	}
	return false
}

func (a *App) tokenPricesPayload() map[string]any {
	items := []tokenPriceItem{{
		Code:        "reply_base",
		Name:        "AI trả lời khách",
		Description: "Mỗi lượt bot AI tự gửi một câu trả lời cho khách.",
		Unit:        "token/lượt trả lời",
		Group:       "core",
		Price:       features.ReplyBaseCost(),
		Default:     features.DefaultReplyBaseTokenCost,
	}, {
		Code:        "inbound_display",
		Name:        "Tin khách gửi về (hiển thị inbox)",
		Description: "Mỗi tin khách gửi về được xử lý và hiển thị lên web; đã lọc spam, không tính tin trùng.",
		Unit:        "token/tin nhận",
		Group:       "core",
		Price:       features.InboundDisplayCost(),
		Default:     features.InboundDisplayTokenCost,
	}}
	for _, manifest := range a.Features.Load() {
		if !isAIPlugin(manifest) {
			continue
		}
		description := "Cộng vào lượt AI trả lời khi plugin này được bật."
		unit := "token/lượt trả lời"
		switch manifest.Code {
		case "reply_suggestions":
			description = "Tính riêng mỗi lượt khách nhắn sau khi gộp tin; vẫn chạy khi chat tự động bị chặn."
			unit = "token/lượt khách nhắn"
		case "image_reader":
			description = "Chỉ tính khi khách gửi ảnh/GIF và AI thực sự đọc ảnh."
			unit = "token/lượt có ảnh"
		}
		items = append(items, tokenPriceItem{
			Code:        manifest.Code,
			Name:        manifest.Name,
			Description: description,
			Unit:        unit,
			Group:       "plugin",
			Price:       features.ManifestTokenCost(manifest),
			Default:     features.DefaultManifestTokenCost(manifest),
		})
	}
	return map[string]any{
		"items":      items,
		"updated_at": jsonx.Now(),
	}
}

func (a *App) listTokenPrices(c *Ctx) *apierr.Error {
	if !c.IsAdmin() {
		return apierr.Raise("FORBIDDEN", nil)
	}
	return c.respond(a.tokenPricesPayload())
}

func (a *App) putTokenPrices(c *Ctx) *apierr.Error {
	if !c.IsAdmin() {
		return apierr.Raise("FORBIDDEN", nil)
	}
	rawPrices, ok := c.Body()["prices"].(map[string]any)
	if !ok {
		return apierr.Raise("PRICING_INVALID", map[string]any{"field": "prices"})
	}
	allowed := map[string]bool{"reply_base": true, "inbound_display": true}
	for _, manifest := range a.Features.Load() {
		if isAIPlugin(manifest) {
			allowed[manifest.Code] = true
		}
	}
	prices := make(map[string]float64, len(rawPrices))
	for code, raw := range rawPrices {
		if !allowed[code] {
			return apierr.Raise("PRICING_INVALID", map[string]any{"field": "prices", "code": code})
		}
		value, ok := raw.(float64)
		if !ok || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 100 {
			return apierr.Raise("PRICING_INVALID", map[string]any{"field": "prices", "code": code})
		}
		prices[code] = math.Round(value*1000) / 1000
	}
	if err := a.DB.SetTokenPrices(prices); err != nil {
		return apierr.Unexpected(err)
	}
	replyBase := features.DefaultReplyBaseTokenCost
	if price, present := prices["reply_base"]; present {
		replyBase = price
	}
	pluginPrices := make(map[string]float64, len(prices))
	for code, price := range prices {
		if code != "reply_base" {
			pluginPrices[code] = price
		}
	}
	features.SetTokenPrices(replyBase, pluginPrices)
	a.audit("billing.token_prices_changed", fmt.Sprintf(
		"Admin cập nhật giá token: AI trả lời %.3g token, %d plugin tùy chỉnh.", replyBase, len(pluginPrices)), "")
	if a.Hub != nil {
		a.Hub.Publish("pricing.changed", nil, "info", map[string]any{
			"reply_base":      features.ReplyBaseCost(),
			"suggestion":      features.PluginTokenCost("reply_suggestions"),
			"inbound_display": features.InboundDisplayCost(),
		})
	}
	return c.respond(a.tokenPricesPayload())
}
