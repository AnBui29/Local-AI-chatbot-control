package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// The label palette is seeded with 20 labels; only the remaining slots up to the
// cap may be created so a client cannot grow the table without limit.
func TestCreateCustomerLabelStopsAtCap(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "label-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	seeded, err := db.OwnerCustomerLabels("u_cap")
	if err != nil {
		t.Fatal(err)
	}
	for index := len(seeded); index < 100; index++ {
		if _, err := db.CreateCustomerLabel("u_cap", fmt.Sprintf("Nhãn %d", index)); err != nil {
			t.Fatalf("create label %d: %v", index, err)
		}
	}
	if _, err := db.CreateCustomerLabel("u_cap", "Nhãn vượt hạn mức"); !errors.Is(err, ErrLabelLimit) {
		t.Fatalf("err = %v, want ErrLabelLimit", err)
	}
}
