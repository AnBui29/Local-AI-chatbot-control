package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"botcontrolplane/internal/jsonx"
)

const (
	// OrderCompletedCode is the stable code behind the one label that drives
	// purchased_at and the "khách đã mua" table. The code never changes even if
	// the operator is allowed to rename other labels.
	OrderCompletedCode = "order_completed"
	// OrderCompletedLabel is the locked Vietnamese display name.
	OrderCompletedLabel = "Đơn đã hoàn thành"
)

var (
	ErrLabelNotFound    = errors.New("customer label not found")
	ErrLabelLocked      = errors.New("customer label is locked")
	ErrLabelNameInvalid = errors.New("customer label name is invalid")
	ErrLabelNameExists  = errors.New("customer label name already exists")
	ErrLabelLimit       = errors.New("customer label limit reached")
	ErrLabelSelection   = errors.New("too many labels on one customer")
)

// CustomerLabel is one owner-scoped label. Codes are stable keys stored in
// contact_profiles.tags_json; names are what the operator sees and can edit.
type CustomerLabel struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Locked bool   `json:"locked"`
}

// DefaultCustomerLabels is a cross-industry starter set. It is intentionally
// generic (no tour or product names) so the same build works for many trades.
// The list is only copied into an owner's table when that owner has no labels.
var DefaultCustomerLabels = []CustomerLabel{
	{Code: "new_lead", Name: "Khách mới"},
	{Code: "potential", Name: "Khách tiềm năng"},
	{Code: "consulting", Name: "Đang tư vấn"},
	{Code: "quoted", Name: "Đã báo giá"},
	{Code: "waiting_customer", Name: "Đang chờ khách"},
	{Code: "call_back", Name: "Cần gọi lại"},
	{Code: "deposit_paid", Name: "Đã đặt cọc"},
	{Code: OrderCompletedCode, Name: OrderCompletedLabel, Locked: true},
	{Code: "order_cancelled", Name: "Đơn đã hủy"},
	{Code: "vip_guest", Name: "Khách VIP"},
	{Code: "returning", Name: "Khách quay lại"},
	{Code: "referral", Name: "Khách giới thiệu"},
	{Code: "wholesale", Name: "Khách sỉ / đại lý"},
	{Code: "partner", Name: "Đối tác"},
	{Code: "shipping", Name: "Đang giao hàng"},
	{Code: "delivered", Name: "Đã giao hàng"},
	{Code: "complaint", Name: "Khiếu nại"},
	{Code: "satisfied", Name: "Hài lòng"},
	{Code: "no_response", Name: "Chưa phản hồi"},
	{Code: "inactive", Name: "Ngừng hợp tác"},
}

// CustomerLabelNames returns the starter display names. Kept for callers that
// only need the defaults; per-owner lists come from OwnerCustomerLabels.
func CustomerLabelNames() []string {
	out := make([]string, 0, len(DefaultCustomerLabels))
	for _, item := range DefaultCustomerLabels {
		out = append(out, item.Name)
	}
	return out
}

// IsCustomerLabel reports whether value is a starter label name. Custom labels
// are resolved per owner through ResolveCustomerLabelCodes instead.
func IsCustomerLabel(value string) bool {
	value = strings.TrimSpace(value)
	for _, item := range DefaultCustomerLabels {
		if item.Name == value {
			return true
		}
	}
	return false
}

// NormalizeCustomerLabels trims and de-duplicates label values without forcing
// the fixed starter catalog. Validation happens against an owner's table.
func NormalizeCustomerLabels(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// EnsureCustomerLabels seeds the generic starter set once per owner and makes
// sure the locked completed label always exists.
func (db *DB) EnsureCustomerLabels(ownerID string) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return fmt.Errorf("%w: empty owner", ErrLabelNameInvalid)
	}
	count, err := db.Count("SELECT COUNT(*) AS c FROM customer_labels WHERE owner_id = ?", ownerID)
	if err != nil {
		return err
	}
	if count == 0 {
		now := jsonx.Now()
		return db.Tx(func(tx *sql.Tx) error {
			for index, item := range DefaultCustomerLabels {
				locked := 0
				if item.Locked {
					locked = 1
				}
				if _, err := tx.Exec(
					"INSERT INTO customer_labels (owner_id, code, name, locked, sort_order, created_at, updated_at) "+
						"VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING",
					ownerID, item.Code, item.Name, locked, index, now, now,
				); err != nil {
					return err
				}
			}
			return nil
		})
	}
	// A database created before this table existed, or an owner that kept only
	// custom labels, must still have the completed row for the purchased table.
	if _, err := db.Exec(
		"INSERT INTO customer_labels (owner_id, code, name, locked, sort_order, created_at, updated_at) "+
			"VALUES (?, ?, ?, 1, 0, ?, ?) ON CONFLICT (owner_id, code) DO UPDATE SET locked = 1",
		ownerID, OrderCompletedCode, OrderCompletedLabel, jsonx.Now(), jsonx.Now(),
	); err != nil {
		// A conflicting display name means an operator already has a row named
		// "Đơn đã hoàn thành" with a custom code. Keep the original row; the
		// API refuses creating/renaming to that reserved name from now on.
		if !strings.Contains(strings.ToLower(err.Error()), "unique") {
			return err
		}
	}
	return nil
}

// OwnerCustomerLabels returns all labels for one owner in display order.
func (db *DB) OwnerCustomerLabels(ownerID string) ([]CustomerLabel, error) {
	if err := db.EnsureCustomerLabels(ownerID); err != nil {
		return nil, err
	}
	rows, err := db.Query(
		"SELECT code, name, locked FROM customer_labels WHERE owner_id = ? "+
			"ORDER BY sort_order ASC, name COLLATE NOCASE ASC",
		ownerID,
	)
	if err != nil {
		return nil, err
	}
	out := make([]CustomerLabel, 0, len(rows))
	for _, row := range rows {
		out = append(out, CustomerLabel{
			Code:   asString(row["code"]),
			Name:   asString(row["name"]),
			Locked: asInt(row["locked"]) == 1,
		})
	}
	return out, nil
}

func (db *DB) customerLabel(ownerID, code string) (CustomerLabel, error) {
	row, err := db.QueryOne(
		"SELECT code, name, locked FROM customer_labels WHERE owner_id = ? AND code = ?",
		ownerID, code,
	)
	if err != nil {
		return CustomerLabel{}, err
	}
	if row == nil {
		return CustomerLabel{}, ErrLabelNotFound
	}
	return CustomerLabel{Code: asString(row["code"]), Name: asString(row["name"]), Locked: asInt(row["locked"]) == 1}, nil
}

func normalizeCustomerLabelName(name string) (string, error) {
	name = strings.Join(strings.Fields(strings.TrimSpace(name)), " ")
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return "", ErrLabelNameInvalid
	}
	return name, nil
}

func (db *DB) labelNameTaken(ownerID, name, exceptCode string) (bool, error) {
	rows, err := db.Query(
		"SELECT code, name FROM customer_labels WHERE owner_id = ? AND code <> ?",
		ownerID, exceptCode,
	)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		// strings.EqualFold handles Vietnamese diacritics, unlike SQLite NOCASE.
		if strings.EqualFold(asString(row["name"]), name) {
			return true, nil
		}
	}
	return false, nil
}

// CreateCustomerLabel adds one custom label to the owner's list.
func (db *DB) CreateCustomerLabel(ownerID, name string) (CustomerLabel, error) {
	if err := db.EnsureCustomerLabels(ownerID); err != nil {
		return CustomerLabel{}, err
	}
	name, err := normalizeCustomerLabelName(name)
	if err != nil {
		return CustomerLabel{}, err
	}
	if strings.EqualFold(name, OrderCompletedLabel) {
		return CustomerLabel{}, ErrLabelLocked
	}
	count, err := db.Count("SELECT COUNT(*) AS c FROM customer_labels WHERE owner_id = ?", ownerID)
	if err != nil {
		return CustomerLabel{}, err
	}
	if count >= 100 {
		return CustomerLabel{}, ErrLabelLimit
	}
	taken, err := db.labelNameTaken(ownerID, name, "")
	if err != nil {
		return CustomerLabel{}, err
	}
	if taken {
		return CustomerLabel{}, ErrLabelNameExists
	}
	maxOrder, err := db.Count("SELECT COALESCE(MAX(sort_order), 0) AS c FROM customer_labels WHERE owner_id = ?", ownerID)
	if err != nil {
		return CustomerLabel{}, err
	}
	now := jsonx.Now()
	code := jsonx.NewID("cl")
	if _, err := db.Exec(
		"INSERT INTO customer_labels (owner_id, code, name, locked, sort_order, created_at, updated_at) "+
			"VALUES (?, ?, ?, 0, ?, ?, ?)",
		ownerID, code, name, maxOrder+1, now, now,
	); err != nil {
		return CustomerLabel{}, err
	}
	return CustomerLabel{Code: code, Name: name}, nil
}

// RenameCustomerLabel edits a label in place. Codes stay stable, so every
// customer keeps the label without rewriting profile rows.
func (db *DB) RenameCustomerLabel(ownerID, code, name string) (CustomerLabel, error) {
	if err := db.EnsureCustomerLabels(ownerID); err != nil {
		return CustomerLabel{}, err
	}
	label, err := db.customerLabel(ownerID, code)
	if err != nil {
		return CustomerLabel{}, err
	}
	if label.Locked || code == OrderCompletedCode {
		return CustomerLabel{}, ErrLabelLocked
	}
	name, err = normalizeCustomerLabelName(name)
	if err != nil {
		return CustomerLabel{}, err
	}
	if strings.EqualFold(name, OrderCompletedLabel) {
		return CustomerLabel{}, ErrLabelLocked
	}
	taken, err := db.labelNameTaken(ownerID, name, code)
	if err != nil {
		return CustomerLabel{}, err
	}
	if taken {
		return CustomerLabel{}, ErrLabelNameExists
	}
	if _, err := db.Exec(
		"UPDATE customer_labels SET name = ?, updated_at = ? WHERE owner_id = ? AND code = ?",
		name, jsonx.Now(), ownerID, code,
	); err != nil {
		return CustomerLabel{}, err
	}
	return CustomerLabel{Code: code, Name: name}, nil
}

// DeleteCustomerLabel removes a custom label and strips its code from every
// customer profile. The completed label is intentionally protected.
func (db *DB) DeleteCustomerLabel(ownerID, code string) error {
	if err := db.EnsureCustomerLabels(ownerID); err != nil {
		return err
	}
	label, err := db.customerLabel(ownerID, code)
	if err != nil {
		return err
	}
	if label.Locked || code == OrderCompletedCode {
		return ErrLabelLocked
	}
	return db.Tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(
			"DELETE FROM customer_labels WHERE owner_id = ? AND code = ?",
			ownerID, code,
		); err != nil {
			return err
		}
		rows, err := tx.Query(
			"SELECT platform, contact_id, tags_json FROM contact_profiles WHERE owner_id = ?",
			ownerID,
		)
		if err != nil {
			return err
		}
		type profileTags struct {
			platform  string
			contactID string
			tags      []string
			changed   bool
		}
		pending := []profileTags{}
		for rows.Next() {
			var platform, contactID, raw string
			if err := rows.Scan(&platform, &contactID, &raw); err != nil {
				rows.Close()
				return err
			}
			tags := customerLabelsFromJSON(raw)
			kept := make([]string, 0, len(tags))
			changed := false
			for _, value := range tags {
				if value == code || strings.EqualFold(value, label.Name) {
					changed = true
					continue
				}
				kept = append(kept, value)
			}
			if changed {
				pending = append(pending, profileTags{platform: platform, contactID: contactID, tags: kept, changed: true})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, item := range pending {
			raw, err := json.Marshal(item.tags)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(
				"UPDATE contact_profiles SET tags_json = ?, updated_at = ? "+
					"WHERE owner_id = ? AND platform = ? AND contact_id = ?",
				string(raw), jsonx.Now(), ownerID, item.platform, item.contactID,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// ResolveCustomerLabelCodes maps a mix of codes, current names and legacy
// starter names to stable codes. Unknown values are rejected so a stale UI
// cannot silently write free-form tags.
func (db *DB) ResolveCustomerLabelCodes(ownerID string, values []string) ([]string, error) {
	labels, err := db.OwnerCustomerLabels(ownerID)
	if err != nil {
		return nil, err
	}
	byCode := map[string]bool{}
	byName := map[string]string{}
	for _, item := range labels {
		byCode[item.Code] = true
		byName[strings.ToLower(item.Name)] = item.Code
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		code := value
		if !byCode[code] {
			code = byName[strings.ToLower(value)]
		}
		if code == "" {
			return nil, fmt.Errorf("%w: %s", ErrLabelNotFound, value)
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out, nil
}

// CustomerLabelNamesForCodes renders codes for API/UI responses, falling back
// to the raw stored value so legacy names remain visible.
func (db *DB) CustomerLabelNamesForCodes(ownerID string, codes []string) ([]string, error) {
	labels, err := db.OwnerCustomerLabels(ownerID)
	if err != nil {
		return nil, err
	}
	byCode := map[string]string{}
	byName := map[string]string{}
	for _, item := range labels {
		byCode[item.Code] = item.Name
		byName[strings.ToLower(item.Name)] = item.Name
	}
	out := make([]string, 0, len(codes))
	for _, code := range codes {
		if name, ok := byCode[code]; ok {
			out = append(out, name)
			continue
		}
		if name, ok := byName[strings.ToLower(code)]; ok {
			out = append(out, name)
			continue
		}
		out = append(out, code)
	}
	return out, nil
}

// labelCodesMatch accepts both a stable code and its current/legacy display
// name, which keeps old bookmarks and filter links working.
func labelCodesMatch(labels []CustomerLabel, value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	for _, item := range labels {
		if item.Code == value || strings.EqualFold(item.Name, value) {
			return item.Code, true
		}
	}
	return "", false
}
