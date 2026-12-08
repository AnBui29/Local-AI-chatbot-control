package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"botcontrolplane/internal/jsonx"
)

// Payment token pricing mirrors the payment page: 100đ per token and 250
// tokens per US dollar. Amounts are always recomputed on the server so a
// request cannot claim a cheaper price.
const (
	PaymentTokenPriceVND int64 = 100
	PaymentTokensPerUSD  int64 = 250
)

// ErrPaymentRequestPending is returned when the user already has one request
// waiting for an admin decision. The partial unique index is the final guard.
var ErrPaymentRequestPending = errors.New("payment request already pending")

type PaymentRequest struct {
	ID          string  `json:"id"`
	Code        string  `json:"code"`
	UserID      string  `json:"user_id"`
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	Tokens      int64   `json:"tokens"`
	AmountVND   int64   `json:"amount_vnd"`
	AmountUSD   float64 `json:"amount_usd"`
	Method      string  `json:"method"`
	Status      string  `json:"status"`
	CreatedAt   string  `json:"created_at"`
	ReviewedAt  string  `json:"reviewed_at"`
	ReviewedBy  string  `json:"reviewed_by"`
}

// NewPaymentRequestCode returns the short reference the customer quotes when
// paying and the administrator quotes when reviewing: NAP-XXXX-XXXX.
func NewPaymentRequestCode() string {
	return fmt.Sprintf("NAP-%s-%s", strings.ToUpper(jsonx.Hex(2)), strings.ToUpper(jsonx.Hex(2)))
}

// PaymentRequestAmounts returns the server-side price for a token amount.
func PaymentRequestAmounts(tokens int64) (int64, float64) {
	if tokens < 0 {
		tokens = 0
	}
	return tokens * PaymentTokenPriceVND, float64(tokens) / float64(PaymentTokensPerUSD)
}

func paymentRequestFromRow(row Row) PaymentRequest {
	return PaymentRequest{
		ID:          asString(row["id"]),
		Code:        asString(row["code"]),
		UserID:      asString(row["user_id"]),
		Username:    asString(row["username"]),
		DisplayName: asString(row["display_name"]),
		Tokens:      int64(asInt(row["tokens"])),
		AmountVND:   int64(asInt(row["amount_vnd"])),
		AmountUSD:   asFloat(row["amount_usd"]),
		Method:      asString(row["method"]),
		Status:      asString(row["status"]),
		CreatedAt:   asString(row["created_at"]),
		ReviewedAt:  asString(row["reviewed_at"]),
		ReviewedBy:  asString(row["reviewed_by"]),
	}
}

const paymentRequestSelect = "SELECT id, code, user_id, username, display_name, tokens, amount_vnd, amount_usd, " +
	"method, status, created_at, reviewed_at, reviewed_by FROM payment_requests"

// CreatePaymentRequest records one pending request for a user. ON CONFLICT DO
// NOTHING turns a second pending request into a clean ErrPaymentRequestPending
// instead of a unique-constraint error.
func (db *DB) CreatePaymentRequest(userID, username, displayName string, tokens int64, method string) (*PaymentRequest, error) {
	amountVND, amountUSD := PaymentRequestAmounts(tokens)
	requestID := jsonx.NewID("payreq")
	result, err := db.Exec(
		"INSERT INTO payment_requests (id, code, user_id, username, display_name, tokens, amount_vnd, amount_usd, "+
			"method, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?) ON CONFLICT DO NOTHING",
		requestID, NewPaymentRequestCode(), userID, username, displayName, tokens, amountVND, amountUSD, method, Now())
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, ErrPaymentRequestPending
	}
	return db.GetPaymentRequest(requestID)
}

// backfillPaymentRequestCodes gives requests created before the code column a
// reference code, so old rows show the same NAP-XXXX-XXXX value as new ones.
func (db *DB) backfillPaymentRequestCodes() error {
	rows, err := db.Query("SELECT id FROM payment_requests WHERE code = ''")
	if err != nil {
		return err
	}
	for _, row := range rows {
		id := asString(row["id"])
		if id == "" {
			continue
		}
		for attempt := 0; attempt < 8; attempt++ {
			code := NewPaymentRequestCode()
			taken, err := db.QueryOne("SELECT id FROM payment_requests WHERE code = ?", code)
			if err != nil {
				return err
			}
			if taken != nil {
				continue
			}
			if _, err := db.Exec("UPDATE payment_requests SET code = ? WHERE id = ?", code, id); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (db *DB) GetPaymentRequest(requestID string) (*PaymentRequest, error) {
	row, err := db.QueryOne(paymentRequestSelect+" WHERE id = ?", requestID)
	if err != nil || row == nil {
		return nil, err
	}
	item := paymentRequestFromRow(row)
	return &item, nil
}

// GetLatestPaymentRequest backs the payment page status: the customer sees
// whether their last request is still pending, approved, or rejected.
func (db *DB) GetLatestPaymentRequest(userID string) (*PaymentRequest, error) {
	row, err := db.QueryOne(paymentRequestSelect+
		" WHERE user_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1", userID)
	if err != nil || row == nil {
		return nil, err
	}
	item := paymentRequestFromRow(row)
	return &item, nil
}

// ListUserPaymentRequests is the customer-facing history: every request the
// signed-in user sent, newest first, with its approved/rejected outcome.
func (db *DB) ListUserPaymentRequests(userID string, limit int) ([]PaymentRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.Query(paymentRequestSelect+
		" WHERE user_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?", userID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]PaymentRequest, 0, len(rows))
	for _, row := range rows {
		out = append(out, paymentRequestFromRow(row))
	}
	return out, nil
}

// ListPaymentRequests returns pending requests first, then the newest reviewed
// rows. The admin page filters the small list client-side.
func (db *DB) ListPaymentRequests(limit int) ([]PaymentRequest, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := db.Query(paymentRequestSelect+
		" ORDER BY CASE status WHEN 'pending' THEN 0 ELSE 1 END, created_at DESC, rowid DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	out := make([]PaymentRequest, 0, len(rows))
	for _, row := range rows {
		out = append(out, paymentRequestFromRow(row))
	}
	return out, nil
}

// ReviewPaymentRequest flips one pending request to approved or rejected.
// Approving credits the requested tokens as paid balance in the same
// transaction, and the ledger source key makes a retry harmless.
func (db *DB) ReviewPaymentRequest(requestID, status, reviewedBy, actorID string) (*PaymentRequest, error) {
	if status != "approved" && status != "rejected" {
		return nil, errors.New("invalid payment request status")
	}
	row, err := db.QueryOne("SELECT user_id FROM payment_requests WHERE id = ?", requestID)
	if err != nil || row == nil {
		return nil, err
	}
	userID := asString(row["user_id"])
	if status == "approved" && userID != "" {
		if _, err := db.EnsureBillingAccount(userID); err != nil {
			return nil, err
		}
	}

	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var username string
	var tokens int64
	if err := tx.QueryRow("SELECT username, tokens FROM payment_requests WHERE id = ?", requestID).
		Scan(&username, &tokens); err != nil {
		return nil, err
	}
	now := Now()
	result, err := tx.Exec(
		"UPDATE payment_requests SET status = ?, reviewed_at = ?, reviewed_by = ? "+
			"WHERE id = ? AND status = 'pending'",
		status, now, reviewedBy, requestID)
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, nil
	}

	if status == "approved" && tokens > 0 && userID != "" {
		sourceKey := "payment:" + requestID
		var existing string
		switch err := tx.QueryRow("SELECT id FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); err {
		case nil:
		case sql.ErrNoRows:
			updated, err := tx.Exec("UPDATE billing_accounts SET paid_tokens = paid_tokens + ?, updated_at = ? WHERE user_id = ?",
				tokens, now, userID)
			if err != nil {
				return nil, err
			}
			accounts, err := updated.RowsAffected()
			if err != nil {
				return nil, err
			}
			if accounts == 0 {
				return nil, ErrBillingUserMissing
			}
			if _, err := tx.Exec("INSERT INTO billing_grants (id, user_id, kind, units, reason, note, expires_at, created_by, created_at) "+
				"VALUES (?, ?, 'tokens', ?, 'grant', ?, NULL, ?, ?)",
				jsonx.NewID("gr"), userID, tokens, "Duyệt yêu cầu thanh toán "+requestID, actorID, now); err != nil {
				return nil, err
			}
			balance := db.balanceTx(tx, userID)
			if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, actor_id, created_at) "+
				"VALUES (?, ?, ?, ?, 'grant', ?, ?, ?, ?)",
				jsonx.NewID("tl"), userID, tokens, balance, sourceKey,
				"Duyệt yêu cầu thanh toán của "+username, actorID, now); err != nil {
				return nil, err
			}
		default:
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.GetPaymentRequest(requestID)
}
