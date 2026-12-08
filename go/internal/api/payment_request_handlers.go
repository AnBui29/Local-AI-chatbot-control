package api

import (
	"errors"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

const (
	maxPaymentRequestTokens = 10000000
	paymentRequestListLimit = 200
	paymentHistoryLimit     = 50
)

// paymentMethodAvailable mirrors the gateways the payment page can render.
// A request for a gateway without receiving details would be impossible for
// the user to pay, so it is rejected server-side.
func paymentMethodAvailable(settings store.PaymentSettings, method string) bool {
	switch method {
	case "bank":
		return settings.PayeeName != "" || settings.BankName != "" || settings.AccountNumber != ""
	case "momo":
		return settings.MomoNumber != "" || settings.MomoName != ""
	case "paypal":
		return settings.PayPalLink != ""
	case "usdt":
		return settings.UsdtAddress != ""
	case "binancepay":
		return settings.BinancePayUID != ""
	default:
		return false
	}
}

// createPaymentRequest records the customer's "I have paid" click. The
// partial unique index on pending rows makes a second click impossible until
// an admin approves or rejects the first one.
func (a *App) createPaymentRequest(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	payload := c.Body()
	tokens := asInt(payload["tokens"])
	if tokens <= 0 || tokens > maxPaymentRequestTokens {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "tokens"})
	}
	method := strings.TrimSpace(asString(payload["method"]))
	settings, found, err := a.DB.GetPaymentSettings()
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found || !settings.Enabled || !paymentMethodAvailable(settings, method) {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "method"})
	}

	request, err := a.DB.CreatePaymentRequest(
		userID,
		asString(c.User["username"]),
		asString(c.User["display_name"]),
		int64(tokens),
		method,
	)
	if errors.Is(err, store.ErrPaymentRequestPending) {
		return apierr.Raise("PAYMENT_REQUEST_PENDING", nil)
	}
	if err != nil {
		return apierr.Unexpected(err)
	}
	a.audit("payment.request_created", "Người dùng gửi xác nhận đã thanh toán.", "")
	return c.respond(request)
}

func (a *App) listPaymentRequests(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	items, err := a.DB.ListPaymentRequests(paymentRequestListLimit)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"items": items,
	})
}

// listMyPaymentRequests is the signed-in customer's payment history: one row
// per request with its approved/rejected outcome, so the payer can see whether
// a top-up succeeded or failed without asking the administrator.
func (a *App) listMyPaymentRequests(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	items, err := a.DB.ListUserPaymentRequests(userID, paymentHistoryLimit)
	if err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{
		"items": items,
	})
}

func (a *App) reviewPaymentRequest(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	requestID := c.R.PathValue("request_id")
	if requestID == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "request_id"})
	}
	status := strings.TrimSpace(asString(c.Body()["status"]))
	if status != "approved" && status != "rejected" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "status"})
	}
	request, err := a.DB.ReviewPaymentRequest(requestID, status, asString(c.User["username"]), asString(c.Raw["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	if request == nil {
		return apierr.Raise("PAYMENT_REQUEST_NOT_FOUND", nil)
	}
	eventType := "payment.request_" + status
	description := "Từ chối yêu cầu thanh toán của " + request.Username + "."
	if status == "approved" {
		description = "Duyệt yêu cầu thanh toán của " + request.Username + " và cộng token."
		if a.Hub != nil {
			a.Hub.Publish("user.tokens_changed", nil, "info", map[string]any{"user_id": request.UserID})
		}
	}
	a.audit(eventType, description, "")
	return c.respond(request)
}
