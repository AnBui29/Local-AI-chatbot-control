package ai

import (
	"path/filepath"
	"strings"
	"testing"

	"botcontrolplane/internal/features"
	"botcontrolplane/internal/store"
)

func TestNormalizeGender(t *testing.T) {
	cases := map[string]string{
		"female":   "female",
		"Female.":  "female",
		"nữ":       "female",
		"nu":       "female",
		"male":     "male",
		"Nam":      "male",
		"other":    "other",
		"unknown":  "other",
		"không rõ": "other",
		"":         "",
	}
	for input, want := range cases {
		if got := normalizeGender(input); got != want {
			t.Fatalf("normalizeGender(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPreferredCustomerName(t *testing.T) {
	cases := []struct {
		full, country, want string
	}{
		{"BÙI QUỐC AN", "VN", "An"},
		{"BÙI QUỐC AN", "US", "An"},
		{"BÙI QUỐC AN", "", "An"},
		{"BÙI QUỐC AN 🌟", "VN", "An"},
		{"Nguyen Van A", "VN", "A"},
		{"Yamada Taro", "JP", "Taro"},
		{"John Smith", "US", "John"},
		{"John Smith", "", ""},
		{"An", "", "An"},
	}
	for _, item := range cases {
		if got := preferredCustomerName(item.full, item.country); got != item.want {
			t.Fatalf("preferredCustomerName(%q, %q) = %q, want %q",
				item.full, item.country, got, item.want)
		}
	}
}

func TestContactAddressingContextUsesGivenNameAndNotes(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "addressing.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := store.Now()
	if _, err := db.Exec("INSERT INTO contact_profiles "+
		"(owner_id, platform, contact_id, display_name, gender, country, notes, created_at, updated_at) "+
		"VALUES ('u1', 'zalo', 'c1', 'BÙI QUỐC AN', 'male', 'VN', 'Gọi tôi là anh An', ?, ?)",
		now, now); err != nil {
		t.Fatalf("insert profile: %v", err)
	}
	brain := &Brain{DB: db}
	resolved := map[string]features.Entry{
		"customer_addressing": {Enabled: true, Config: map[string]any{}},
	}
	got := brain.contactAddressingContext(
		store.Row{"owner_id": "u1"},
		store.Row{"platform": "zalo", "contact_id": "c1", "contact_name": "BÙI QUỐC AN"},
		resolved,
	)
	for _, want := range []string{
		"Tên đầy đủ: BÙI QUỐC AN",
		"Tên nên gọi: An",
		"Cách xưng hô gợi ý: anh An",
		"Ghi chú khách hàng: Gọi tôi là anh An",
		"TÓM TẮT HỘI THOẠI",
		"Chỉ gọi tên riêng, không gọi cả họ và tên.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("addressing context missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Cách xưng hô gợi ý: anh BÙI QUỐC AN") {
		t.Fatalf("addressing context still uses the full name:\n%s", got)
	}
}
