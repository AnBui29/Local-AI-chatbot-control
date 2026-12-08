package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// A profile stores its labels as JSON; the selection is capped at 30 codes.
func TestSetCustomerLabelsRejectsMoreThanThirty(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "label-selection.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	labels, err := db.OwnerCustomerLabels("u_sel")
	if err != nil {
		t.Fatal(err)
	}
	for index := len(labels); index < 31; index++ {
		if _, err := db.CreateCustomerLabel("u_sel", fmt.Sprintf("Nhãn %d", index)); err != nil {
			t.Fatalf("create label %d: %v", index, err)
		}
	}
	labels, err = db.OwnerCustomerLabels("u_sel")
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 0, len(labels))
	for _, label := range labels {
		codes = append(codes, label.Code)
	}
	if len(codes) < 31 {
		t.Fatalf("need at least 31 labels, got %d", len(codes))
	}
	if _, err := db.SetCustomerLabels("u_sel", "zalo", "contact-1", codes[:30]); err != nil {
		t.Fatalf("30 labels must be accepted: %v", err)
	}
	if _, err := db.SetCustomerLabels("u_sel", "zalo", "contact-1", codes[:31]); !errors.Is(err, ErrLabelSelection) {
		t.Fatalf("err = %v, want ErrLabelSelection", err)
	}
}
