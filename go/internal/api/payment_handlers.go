package api

import (
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

// --- Payment settings and the public payment page -------------------------
//
// This feature is deliberately manual: there is no payment gateway API call.
// The admin stores a receiving name, a transfer memo and a payment link; the
// page shows them to the signed-in user, who pays outside the app and reports
// back so the admin can grant tokens by hand.

// paymentSettingsView is the admin projection. Every field is plain text that
// the admin typed, so it can be echoed back for editing.
func (a *App) paymentSettingsView() (map[string]any, error) {
	row, found, err := a.DB.GetPaymentSettings()
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]any{
			"enabled":          false,
			"payee_name":       "",
			"bank_name":        "",
			"account_number":   "",
			"transfer_note":    "",
			"paypal_link":      "",
			"paypal_name":      "",
			"momo_number":      "",
			"momo_name":        "",
			"usdt_network":     "",
			"usdt_address":     "",
			"usdt_name":        "",
			"binance_pay_uid":  "",
			"binance_pay_name": "",
			"support_contact":  "",
			"instructions":     "",
			"source":           "none",
		}, nil
	}
	return map[string]any{
		"enabled":          row.Enabled,
		"payee_name":       row.PayeeName,
		"bank_name":        row.BankName,
		"account_number":   row.AccountNumber,
		"transfer_note":    row.TransferNote,
		"paypal_link":      row.PayPalLink,
		"paypal_name":      row.PayPalName,
		"momo_number":      row.MomoNumber,
		"momo_name":        row.MomoName,
		"usdt_network":     row.UsdtNetwork,
		"usdt_address":     row.UsdtAddress,
		"usdt_name":        row.UsdtName,
		"binance_pay_uid":  row.BinancePayUID,
		"binance_pay_name": row.BinancePayName,
		"support_contact":  row.SupportContact,
		"instructions":     row.Instructions,
		"source":           "db",
	}, nil
}

func (a *App) getPaymentSettings(c *Ctx) *apierr.Error {
	view, err := a.paymentSettingsView()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(view)
}

func (a *App) putPaymentSettings(c *Ctx) *apierr.Error {
	payload := c.Body()
	base := store.PaymentSettings{}
	if row, found, err := a.DB.GetPaymentSettings(); err != nil {
		return apierr.Unexpected(err)
	} else if found {
		base = row
	}
	if _, ok := payload["enabled"]; ok {
		base.Enabled = asBool(payload["enabled"])
	}
	if _, ok := payload["payee_name"]; ok {
		base.PayeeName = clipText(asString(payload["payee_name"]), 120)
	}
	if _, ok := payload["bank_name"]; ok {
		base.BankName = clipText(asString(payload["bank_name"]), 120)
	}
	if _, ok := payload["account_number"]; ok {
		base.AccountNumber = clipText(asString(payload["account_number"]), 60)
	}
	if _, ok := payload["transfer_note"]; ok {
		base.TransferNote = clipText(asString(payload["transfer_note"]), 200)
	}
	if _, ok := payload["support_contact"]; ok {
		base.SupportContact = clipText(asString(payload["support_contact"]), 200)
	}
	if _, ok := payload["instructions"]; ok {
		base.Instructions = clipText(asString(payload["instructions"]), 2000)
	}
	if _, ok := payload["paypal_link"]; ok {
		link := strings.TrimSpace(asString(payload["paypal_link"]))
		if link != "" && !validPaymentLink(link) {
			return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "paypal_link"})
		}
		base.PayPalLink = clipText(link, 500)
	}
	if _, ok := payload["paypal_name"]; ok {
		base.PayPalName = clipText(asString(payload["paypal_name"]), 120)
	}
	if _, ok := payload["momo_number"]; ok {
		base.MomoNumber = clipText(asString(payload["momo_number"]), 40)
	}
	if _, ok := payload["momo_name"]; ok {
		base.MomoName = clipText(asString(payload["momo_name"]), 120)
	}
	if _, ok := payload["usdt_network"]; ok {
		base.UsdtNetwork = clipText(asString(payload["usdt_network"]), 60)
	}
	if _, ok := payload["usdt_address"]; ok {
		base.UsdtAddress = clipText(asString(payload["usdt_address"]), 160)
	}
	if _, ok := payload["usdt_name"]; ok {
		base.UsdtName = clipText(asString(payload["usdt_name"]), 120)
	}
	if _, ok := payload["binance_pay_uid"]; ok {
		base.BinancePayUID = clipText(asString(payload["binance_pay_uid"]), 40)
	}
	if _, ok := payload["binance_pay_name"]; ok {
		base.BinancePayName = clipText(asString(payload["binance_pay_name"]), 120)
	}
	if err := a.DB.SavePaymentSettings(base); err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("payment.settings_updated", "Cập nhật hướng dẫn thanh toán thủ công.", "")
	view, err := a.paymentSettingsView()
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(view)
}

// paymentInfo returns what every signed-in user needs to pay by hand. It is
// readable without the admin scope because the payer is the customer.
func (a *App) paymentInfo(c *Ctx) *apierr.Error {
	row, found, err := a.DB.GetPaymentSettings()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found || !row.Enabled {
		return c.respond(map[string]any{
			"enabled":  false,
			"username": asString(c.User["username"]),
		})
	}
	latest, err := a.DB.GetLatestPaymentRequest(asString(c.User["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"enabled":          true,
		"payee_name":       row.PayeeName,
		"bank_name":        row.BankName,
		"account_number":   row.AccountNumber,
		"transfer_note":    row.TransferNote,
		"paypal_link":      row.PayPalLink,
		"paypal_name":      row.PayPalName,
		"momo_number":      row.MomoNumber,
		"momo_name":        row.MomoName,
		"usdt_network":     row.UsdtNetwork,
		"usdt_address":     row.UsdtAddress,
		"usdt_name":        row.UsdtName,
		"binance_pay_uid":  row.BinancePayUID,
		"binance_pay_name": row.BinancePayName,
		"support_contact":  row.SupportContact,
		"instructions":     row.Instructions,
		"request":          latest,
		"username":         asString(c.User["username"]),
	})
}

// validPaymentLink accepts absolute http(s) URLs only, so the stored link can
// never become a javascript: or data: target.
func validPaymentLink(link string) bool {
	lower := strings.ToLower(link)
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return false
	}
	host := strings.SplitN(strings.TrimPrefix(strings.TrimPrefix(lower, "https://"), "http://"), "/", 2)[0]
	return host != ""
}

// clipText trims surrounding space and caps the rune length.
func clipText(value string, limit int) string {
	trimmed := strings.TrimSpace(value)
	if limit <= 0 || len([]rune(trimmed)) <= limit {
		return trimmed
	}
	return string([]rune(trimmed)[:limit])
}
