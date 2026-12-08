package api

import (
	"net/http"
	"testing"
)

func paymentRequestEnv(t *testing.T) (*mailAdminEnv, *http.Cookie, string, *http.Cookie, string) {
	t.Helper()
	env := newMailAdminEnv(t)
	adminCookie, adminCSRF := env.login(t, "boss")
	rec, payload := env.request(t, http.MethodPut, "/api/admin/payment-settings", map[string]any{
		"enabled":          true,
		"payee_name":       "BUI QUOC AN",
		"bank_name":        "VietinBank",
		"account_number":   "100874984060",
		"transfer_note":    "NAPTOKEN {username}",
		"binance_pay_uid":  "123456789",
		"binance_pay_name": "ExampleUser",
	}, adminCookie, adminCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable payments = %d %+v", rec.Code, payload)
	}
	userCookie, userCSRF := env.login(t, "plain")
	return env, adminCookie, adminCSRF, userCookie, userCSRF
}

func paymentTokenTotals(t *testing.T, env *mailAdminEnv, cookie *http.Cookie, csrf string) (int, int) {
	t.Helper()
	rec, payload := env.request(t, http.MethodGet, "/api/license", nil, cookie, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("license = %d %+v", rec.Code, payload)
	}
	license, _ := payload["license"].(map[string]any)
	tokens, _ := license["tokens"].(map[string]any)
	return asInt(tokens["paid_balance"]), asInt(tokens["total"])
}

func TestPaymentRequestOnePendingAndReview(t *testing.T) {
	env, adminCookie, adminCSRF, userCookie, userCSRF := paymentRequestEnv(t)

	rec, payload := env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 2000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %+v", rec.Code, payload)
	}
	requestID := asString(payload["id"])
	if requestID == "" || payload["status"] != "pending" || payload["method"] != "bank" ||
		asInt(payload["tokens"]) != 2000 || asInt(payload["amount_vnd"]) != 200000 ||
		asInt(payload["amount_usd"]) != 8 {
		t.Fatalf("created request = %+v", payload)
	}
	if code := asString(payload["code"]); !validPaymentCode(code) {
		t.Fatalf("created request code = %q", code)
	}

	// The same user cannot open a second request while one is pending.
	rec, payload = env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 3000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second create = %d %+v", rec.Code, payload)
	}
	errorBody, _ := payload["error"].(map[string]any)
	if asString(errorBody["code"]) != "PAYMENT_REQUEST_PENDING" {
		t.Fatalf("second create error = %+v", payload)
	}

	// The payment page learns about the pending request.
	rec, payload = env.request(t, http.MethodGet, "/api/payment-info", nil, userCookie, userCSRF)
	infoRequest, _ := payload["request"].(map[string]any)
	if rec.Code != http.StatusOK || asString(infoRequest["id"]) != requestID ||
		asString(infoRequest["status"]) != "pending" {
		t.Fatalf("payment info = %d %+v", rec.Code, payload)
	}

	// Normal users cannot read or review the admin queue.
	rec, _ = env.request(t, http.MethodGet, "/api/admin/payment-requests", nil, userCookie, userCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user admin list = %d", rec.Code)
	}
	rec, _ = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+requestID+"/review",
		map[string]any{"status": "approved"}, userCookie, userCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user review = %d", rec.Code)
	}

	rec, payload = env.request(t, http.MethodGet, "/api/admin/payment-requests", nil, adminCookie, adminCSRF)
	items, _ := payload["items"].([]any)
	if rec.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("admin list = %d %+v", rec.Code, payload)
	}

	paidBefore, totalBefore := paymentTokenTotals(t, env, userCookie, userCSRF)
	rec, payload = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+requestID+"/review",
		map[string]any{"status": "approved"}, adminCookie, adminCSRF)
	if rec.Code != http.StatusOK || payload["status"] != "approved" || payload["reviewed_by"] != "boss" {
		t.Fatalf("approve = %d %+v", rec.Code, payload)
	}
	paidAfter, totalAfter := paymentTokenTotals(t, env, userCookie, userCSRF)
	if paidAfter != paidBefore+2000 || totalAfter != totalBefore+2000 {
		t.Fatalf("approve did not credit tokens: before paid=%d total=%d, after paid=%d total=%d",
			paidBefore, totalBefore, paidAfter, totalAfter)
	}

	// Replaying the approval must not credit the request twice.
	rec, _ = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+requestID+"/review",
		map[string]any{"status": "approved"}, adminCookie, adminCSRF)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("re-approve = %d", rec.Code)
	}
	paidReplay, totalReplay := paymentTokenTotals(t, env, userCookie, userCSRF)
	if paidReplay != paidAfter || totalReplay != totalAfter {
		t.Fatalf("re-approve credited tokens again: paid=%d total=%d", paidReplay, totalReplay)
	}

	// Approval frees the one-pending slot; the user can submit again.
	rec, payload = env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 4500, "method": "binancepay",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK || payload["status"] != "pending" ||
		asInt(payload["amount_vnd"]) != 450000 || payload["method"] != "binancepay" {
		t.Fatalf("create after approve = %d %+v", rec.Code, payload)
	}

	// Rejecting also frees the slot and must not credit any token.
	secondID := asString(payload["id"])
	rec, payload = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+secondID+"/review",
		map[string]any{"status": "rejected"}, adminCookie, adminCSRF)
	if rec.Code != http.StatusOK || payload["status"] != "rejected" {
		t.Fatalf("reject = %d %+v", rec.Code, payload)
	}
	paidRejected, totalRejected := paymentTokenTotals(t, env, userCookie, userCSRF)
	if paidRejected != paidAfter || totalRejected != totalAfter {
		t.Fatalf("reject credited tokens: paid=%d total=%d", paidRejected, totalRejected)
	}
	rec, payload = env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 1000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK || payload["status"] != "pending" {
		t.Fatalf("create after reject = %d %+v", rec.Code, payload)
	}
}

func validPaymentCode(code string) bool {
	if len(code) != len("NAP-0000-0000") || code[:4] != "NAP-" || code[8] != '-' {
		return false
	}
	for _, part := range []string{code[4:8], code[9:]} {
		for _, r := range part {
			if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
	}
	return true
}

// The customer-facing history lists every request with its outcome, so the
// payer can tell a successful top-up from a rejected one.
func TestPaymentRequestHistoryForUser(t *testing.T) {
	env, adminCookie, adminCSRF, userCookie, userCSRF := paymentRequestEnv(t)

	rec, payload := env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 2000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("create approved = %d %+v", rec.Code, payload)
	}
	approvedID := asString(payload["id"])
	if rec, payload = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+approvedID+"/review",
		map[string]any{"status": "approved"}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %+v", rec.Code, payload)
	}

	rec, payload = env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 3000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("create rejected = %d %+v", rec.Code, payload)
	}
	rejectedID := asString(payload["id"])
	if rec, payload = env.request(t, http.MethodPost, "/api/admin/payment-requests/"+rejectedID+"/review",
		map[string]any{"status": "rejected"}, adminCookie, adminCSRF); rec.Code != http.StatusOK {
		t.Fatalf("reject = %d %+v", rec.Code, payload)
	}

	rec, payload = env.request(t, http.MethodPost, "/api/payment-requests", map[string]any{
		"tokens": 1000, "method": "bank",
	}, userCookie, userCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("create pending = %d %+v", rec.Code, payload)
	}
	pendingID := asString(payload["id"])

	rec, payload = env.request(t, http.MethodGet, "/api/payment-requests", nil, userCookie, userCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("history = %d %+v", rec.Code, payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("history items = %d %+v", len(items), payload)
	}
	statusByID := map[string]string{}
	codeByID := map[string]string{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		statusByID[asString(item["id"])] = asString(item["status"])
		codeByID[asString(item["id"])] = asString(item["code"])
	}
	if statusByID[approvedID] != "approved" || statusByID[rejectedID] != "rejected" || statusByID[pendingID] != "pending" {
		t.Fatalf("history statuses = %+v", statusByID)
	}
	seenCodes := map[string]bool{}
	for id, code := range codeByID {
		if !validPaymentCode(code) {
			t.Fatalf("history code for %s = %q", id, code)
		}
		if seenCodes[code] {
			t.Fatalf("duplicate history code %q", code)
		}
		seenCodes[code] = true
	}

	// A signed-out or other user's history never includes these rows.
	otherCookie, otherCSRF := env.login(t, "boss")
	rec, payload = env.request(t, http.MethodGet, "/api/payment-requests", nil, otherCookie, otherCSRF)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin history = %d %+v", rec.Code, payload)
	}
	if items, _ := payload["items"].([]any); len(items) != 0 {
		t.Fatalf("admin history leaked rows: %+v", payload)
	}
}

func TestPaymentRequestValidation(t *testing.T) {
	env, _, _, userCookie, userCSRF := paymentRequestEnv(t)
	for _, body := range []map[string]any{
		{"tokens": 0, "method": "bank"},
		{"tokens": 2000, "method": "stripe"},
		{"tokens": 2000, "method": "usdt"},
	} {
		rec, payload := env.request(t, http.MethodPost, "/api/payment-requests", body, userCookie, userCSRF)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid %+v = %d %+v", body, rec.Code, payload)
		}
	}
}
