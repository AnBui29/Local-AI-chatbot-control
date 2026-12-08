package store

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestContactProfileRoundTripAndClear(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "crm.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	profile := ContactProfile{
		DisplayName: "Nguyễn Minh Anh",
		Phone:       "0945299229",
		Email:       "minhanh@example.com",
		Gender:      "female",
		Age:         29,
		Avatar:      "https://example.com/a.png",
		Address:     "Hà Nội",
		Country:     "VN",
		Notes:       "Thích phòng view đẹp",
		TagsJSON:    `["VIP","Tour Hà Giang"]`,
	}
	if _, err := db.SaveContactProfile("u1", "whatsapp", "84945299229@c.us", profile); err != nil {
		t.Fatalf("save: %v", err)
	}
	row, err := db.GetContactProfile("u1", "whatsapp", "84945299229@c.us")
	if err != nil || row == nil {
		t.Fatalf("get: %v row=%v", err, row)
	}
	if asString(row["display_name"]) != profile.DisplayName || asString(row["phone"]) != profile.Phone {
		t.Fatalf("profile row = %#v", row)
	}
	if asString(row["tags_json"]) != profile.TagsJSON {
		t.Fatalf("tags = %s", asString(row["tags_json"]))
	}
	if asString(row["country"]) != "VN" {
		t.Fatalf("country = %q", asString(row["country"]))
	}
	if err := db.SetContactCountry("u1", "whatsapp", "84945299229@c.us", "fr", profile.DisplayName); err != nil {
		t.Fatalf("SetContactCountry: %v", err)
	}
	row, err = db.GetContactProfile("u1", "whatsapp", "84945299229@c.us")
	if err != nil || row == nil {
		t.Fatalf("get detected country: %v row=%v", err, row)
	}
	if asString(row["country"]) != "FR" || asString(row["display_name"]) != profile.DisplayName {
		t.Fatalf("detected country update = %#v", row)
	}

	profile.Notes = ""
	profile.Avatar = ""
	profile.Country = ""
	profile.TagsJSON = "[]"
	if _, err := db.SaveContactProfile("u1", "whatsapp", "84945299229@c.us", profile); err != nil {
		t.Fatalf("save cleared: %v", err)
	}
	row, err = db.GetContactProfile("u1", "whatsapp", "84945299229@c.us")
	if err != nil || row == nil {
		t.Fatalf("get cleared: %v row=%v", err, row)
	}
	if asString(row["notes"]) != "" || asString(row["avatar"]) != "" || asString(row["country"]) != "" {
		t.Fatalf("clear did not persist: %#v", row)
	}
}

func TestReplySuggestionsAreIdempotentPerSource(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "suggestions.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	if err := db.SetReplySuggestions("c1", "m1", []string{"a", "b", "c"}, "p1"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := db.SetReplySuggestions("c1", "m1", []string{"d", "e", "f"}, "p2"); err != nil {
		t.Fatalf("update: %v", err)
	}
	row, err := db.GetReplySuggestionBySource("c1", "m1")
	if err != nil || row == nil {
		t.Fatalf("by source: %v row=%v", err, row)
	}
	if asString(row["provider"]) != "p2" || asString(row["suggestions_json"]) != `["d","e","f"]` {
		t.Fatalf("row = %#v", row)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM reply_suggestions WHERE conversation_id = 'c1'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}

	if err := db.SetReplySuggestions("c1", "m2", []string{"g", "h", "i"}, "p3"); err != nil {
		t.Fatalf("second source: %v", err)
	}
	latest, err := db.GetReplySuggestions("c1")
	if err != nil || latest == nil {
		t.Fatalf("latest: %v row=%v", err, latest)
	}
	var decoded []string
	if err := json.Unmarshal([]byte(asString(latest["suggestions_json"])), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, []string{"g", "h", "i"}) {
		t.Fatalf("latest = %#v", decoded)
	}
}
