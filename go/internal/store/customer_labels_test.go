package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCustomerLabelsAreSeededAndExtensible(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "labels.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	labels, err := db.OwnerCustomerLabels("u1")
	if err != nil {
		t.Fatalf("seed labels: %v", err)
	}
	if len(labels) != 20 {
		t.Fatalf("seeded %d labels, want 20", len(labels))
	}
	completed := false
	for _, label := range labels {
		if label.Code == OrderCompletedCode {
			completed = label.Locked && label.Name == OrderCompletedLabel
		}
	}
	if !completed {
		t.Fatalf("completed label is missing or not locked: %#v", labels)
	}

	custom, err := db.CreateCustomerLabel("u1", "Khách doanh nghiệp")
	if err != nil {
		t.Fatalf("create custom label: %v", err)
	}
	if custom.Code == "" || custom.Name != "Khách doanh nghiệp" {
		t.Fatalf("created label = %#v", custom)
	}
	if _, err := db.CreateCustomerLabel("u1", "khách DOANH nghiệp"); !errors.Is(err, ErrLabelNameExists) {
		t.Fatalf("duplicate name error = %v, want ErrLabelNameExists", err)
	}
	if _, err := db.CreateCustomerLabel("u1", OrderCompletedLabel); !errors.Is(err, ErrLabelLocked) {
		t.Fatalf("reserved name error = %v, want ErrLabelLocked", err)
	}
	if _, err := db.RenameCustomerLabel("u1", OrderCompletedCode, "Đã mua"); !errors.Is(err, ErrLabelLocked) {
		t.Fatalf("rename completed error = %v, want ErrLabelLocked", err)
	}
	renamed, err := db.RenameCustomerLabel("u1", custom.Code, "Khách công ty")
	if err != nil || renamed.Name != "Khách công ty" {
		t.Fatalf("rename custom = %#v err=%v", renamed, err)
	}
	if err := db.DeleteCustomerLabel("u1", OrderCompletedCode); !errors.Is(err, ErrLabelLocked) {
		t.Fatalf("delete completed error = %v, want ErrLabelLocked", err)
	}
}

func TestSetCustomerLabelsDrivesPurchasedAtAndDeleteStripsCodes(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "profile-labels.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	custom, err := db.CreateCustomerLabel("u1", "Khách công ty")
	if err != nil {
		t.Fatalf("create label: %v", err)
	}
	if _, err := db.SaveContactProfile("u1", "zalo", "ct1", ContactProfile{
		DisplayName: "Khách QA",
		TagsJSON:    `[]`,
	}); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	row, err := db.SetCustomerLabels("u1", "zalo", "ct1", []string{custom.Code, OrderCompletedLabel})
	if err != nil {
		t.Fatalf("set labels: %v", err)
	}
	if asString(row["display_name"]) != "Khách QA" {
		t.Fatalf("label edit lost the CRM name: %#v", row)
	}
	if asString(row["purchased_at"]) == "" {
		t.Fatalf("completed label did not set purchased_at: %#v", row)
	}
	labels, err := db.CustomerLabels("u1", "zalo", "ct1")
	if err != nil || len(labels) != 2 {
		t.Fatalf("labels = %#v err=%v", labels, err)
	}
	if labels[0] != custom.Code || labels[1] != OrderCompletedCode {
		t.Fatalf("labels stored = %#v, want stable codes", labels)
	}

	if err := db.DeleteCustomerLabel("u1", custom.Code); err != nil {
		t.Fatalf("delete custom label: %v", err)
	}
	labels, err = db.CustomerLabels("u1", "zalo", "ct1")
	if err != nil || len(labels) != 1 || labels[0] != OrderCompletedCode {
		t.Fatalf("labels after delete = %#v err=%v", labels, err)
	}
	row, err = db.SetCustomerLabels("u1", "zalo", "ct1", []string{})
	if err != nil {
		t.Fatalf("remove completed: %v", err)
	}
	if asString(row["purchased_at"]) != "" {
		t.Fatalf("removing completed label did not clear purchased_at: %#v", row)
	}
	if _, err := db.SetCustomerLabels("u1", "zalo", "ct1", []string{"không tồn tại"}); !errors.Is(err, ErrLabelNotFound) {
		t.Fatalf("unknown label error = %v, want ErrLabelNotFound", err)
	}
}

func TestCustomerAnalyticsUsesOwnerLabelsByCodeAndName(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "analytics-labels.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
	if _, err := db.Exec(
		"INSERT INTO billing_customers (owner_id, platform, contact_id, slot_state, last_activity_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'active', ?, ?, ?)",
		"u1", "zalo", "ct1", now, now, now,
	); err != nil {
		t.Fatalf("insert billing customer: %v", err)
	}
	custom, err := db.CreateCustomerLabel("u1", "Khách công ty")
	if err != nil {
		t.Fatalf("create label: %v", err)
	}
	if _, err := db.SetCustomerLabels("u1", "zalo", "ct1", []string{custom.Code, OrderCompletedLabel}); err != nil {
		t.Fatalf("set labels: %v", err)
	}
	from := time.Now().Add(-24 * time.Hour)
	to := time.Now().Add(24 * time.Hour)
	for _, filter := range []string{custom.Code, custom.Name} {
		result, err := db.CustomerAnalytics("u1", from, to, "", "", filter, 50)
		if err != nil {
			t.Fatalf("analytics filter %q: %v", filter, err)
		}
		if len(result.Customers) != 1 || len(result.Purchased) != 1 {
			t.Fatalf("filter %q customers=%d purchased=%d", filter, len(result.Customers), len(result.Purchased))
		}
		if len(result.Customers[0].Labels) != 2 || result.Customers[0].LabelCodes[0] != custom.Code {
			t.Fatalf("labels = %#v / codes = %#v", result.Customers[0].Labels, result.Customers[0].LabelCodes)
		}
	}
}
