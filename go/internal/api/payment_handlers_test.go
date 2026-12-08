package api

import (
	"net/http"
	"testing"
)

func TestPaymentSettingsAdminRoundTrip(t *testing.T) {
	env := newMailAdminEnv(t)
	cookie, csrf := env.login(t, "boss")

	rec, payload := env.request(t, http.MethodGet, "/api/admin/payment-settings", nil, cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty get = %d %+v", rec.Code, payload)
	}
	if payload["enabled"] != false || payload["source"] != "none" {
		t.Fatalf("empty get payload = %+v", payload)
	}

	rec, payload = env.request(t, http.MethodPut, "/api/admin/payment-settings", map[string]any{
		"enabled":          true,
		"payee_name":       "NGUYEN VAN A",
		"bank_name":        "Vietcombank",
		"account_number":   "0123456789",
		"transfer_note":    "NAPTOKEN {username}",
		"paypal_link":      "https://www.paypal.com/paypalme/example",
		"paypal_name":      "example / example-user",
		"momo_number":      "0900000000",
		"momo_name":        "NGUYEN VAN A",
		"usdt_network":     "BEP20 (BSC)",
		"usdt_address":     "0x0000000000000000000000000000000000000000",
		"usdt_name":        "ExampleUser",
		"binance_pay_uid":  "123456789",
		"binance_pay_name": "ExampleUser",
		"support_contact":  "Telegram @support",
		"instructions":     "1. Chuyen dung so tien.\n2. Gui bill.",
	}, cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %+v", rec.Code, payload)
	}
	if payload["enabled"] != true || payload["payee_name"] != "NGUYEN VAN A" ||
		payload["paypal_link"] != "https://www.paypal.com/paypalme/example" {
		t.Fatalf("put payload = %+v", payload)
	}

	rec, payload = env.request(t, http.MethodGet, "/api/admin/payment-settings", nil, cookie, csrf)
	if rec.Code != http.StatusOK || payload["bank_name"] != "Vietcombank" ||
		payload["transfer_note"] != "NAPTOKEN {username}" || payload["support_contact"] != "Telegram @support" {
		t.Fatalf("get = %d %+v", rec.Code, payload)
	}
	if payload["paypal_name"] != "example / example-user" || payload["momo_number"] != "0900000000" ||
		payload["momo_name"] != "NGUYEN VAN A" || payload["usdt_network"] != "BEP20 (BSC)" ||
		payload["usdt_address"] != "0x0000000000000000000000000000000000000000" ||
		payload["usdt_name"] != "ExampleUser" || payload["binance_pay_uid"] != "123456789" ||
		payload["binance_pay_name"] != "ExampleUser" {
		t.Fatalf("get new payment fields = %+v", payload)
	}

	// A partial update keeps the fields it does not mention.
	rec, payload = env.request(t, http.MethodPut, "/api/admin/payment-settings", map[string]any{
		"account_number": "9999999999",
	}, cookie, csrf)
	if rec.Code != http.StatusOK || payload["account_number"] != "9999999999" ||
		payload["payee_name"] != "NGUYEN VAN A" || payload["enabled"] != true {
		t.Fatalf("partial put = %d %+v", rec.Code, payload)
	}
}

func TestPaymentSettingsRejectsUnsafeLink(t *testing.T) {
	env := newMailAdminEnv(t)
	cookie, csrf := env.login(t, "boss")
	for _, link := range []string{"javascript:alert(1)", "paypal.me/example", "data:text/html,x"} {
		rec, payload := env.request(t, http.MethodPut, "/api/admin/payment-settings", map[string]any{
			"paypal_link": link,
		}, cookie, csrf)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("link %q = %d %+v", link, rec.Code, payload)
		}
	}
}

func TestPaymentInfoForRegularUser(t *testing.T) {
	env := newMailAdminEnv(t)
	adminCookie, adminCSRF := env.login(t, "boss")

	// Disabled settings hide the details from the payment page.
	rec, payload := env.request(t, http.MethodGet, "/api/payment-info", nil, adminCookie, adminCSRF)
	if rec.Code != http.StatusOK || payload["enabled"] != false {
		t.Fatalf("disabled info = %d %+v", rec.Code, payload)
	}

	if rec, payload := env.request(t, http.MethodPut, "/api/admin/payment-settings", map[string]any{
		"enabled":         true,
		"payee_name":      "NGUYEN VAN A",
		"transfer_note":   "NAPTOKEN {username}",
		"paypal_link":     "https://www.paypal.com/paypalme/example",
		"momo_number":     "0900000000",
		"usdt_address":    "0x0000000000000000000000000000000000000000",
		"binance_pay_uid": "123456789",
	}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("admin put = %d %+v", rec.Code, payload)
	}

	// The payer is a normal user: the page must be readable without admin scope.
	userCookie, userCSRF := env.login(t, "plain")
	rec, payload = env.request(t, http.MethodGet, "/api/payment-info", nil, userCookie, userCSRF)
	if rec.Code != http.StatusOK || payload["enabled"] != true ||
		payload["payee_name"] != "NGUYEN VAN A" || payload["username"] != "plain" {
		t.Fatalf("user info = %d %+v", rec.Code, payload)
	}
	if payload["momo_number"] != "0900000000" ||
		payload["usdt_address"] != "0x0000000000000000000000000000000000000000" ||
		payload["binance_pay_uid"] != "123456789" {
		t.Fatalf("user info new fields = %+v", payload)
	}

	// Only admins may read or write the admin projection.
	if rec, _ := env.request(t, http.MethodGet, "/api/admin/payment-settings", nil, userCookie, userCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("user admin get = %d", rec.Code)
	}
}
