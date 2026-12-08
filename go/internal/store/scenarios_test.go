package store

import (
	"path/filepath"
	"testing"
)

func TestScenariosCRUDAndOwnerIsolation(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "scenarios.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	first, err := db.CreateScenario("u_owner", ScenarioParams{
		Body:     "Dạ em chào anh/chị, em có thể gửi bảng giá tour ạ.",
		Keywords: "giá, bảng giá, tour",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first == nil {
		t.Fatal("expected created scenario")
	}
	if first.Title == "" {
		t.Fatal("expected title derived from body")
	}

	if _, err := db.CreateScenario("u_owner", ScenarioParams{
		Title: "Chốt đơn",
		Body:  "Anh/chị chốt giúp em qua tin nhắn này nhé.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateScenario("u_other", ScenarioParams{
		Title: "Của người khác",
		Body:  "Không được thấy ở tài khoản khác.",
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := db.ListScenarios("u_owner", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("owner scenarios = %d, want 2", len(rows))
	}
	rows, err = db.ListScenarios("u_owner", "Chốt")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Title != "Chốt đơn" {
		t.Fatalf("title search = %#v, want Chốt đơn", rows)
	}
	rows, err = db.ListScenarios("u_owner", "qua tin nhắn")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("body/keyword text must not match: %#v", rows)
	}
	rows, err = db.ListScenarios("u_other", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("other owner scenarios = %d, want 1", len(rows))
	}

	title := "Báo giá mới"
	body := "Dạ bảng giá mới đã cập nhật, em gửi anh/chị ạ."
	keywords := "báo giá, giá mới"
	updated, err := db.UpdateScenario("u_owner", first.ID, ScenarioPatch{
		Title: &title, Body: &body, Keywords: &keywords,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated == nil || updated.Title != title || updated.Body != body {
		t.Fatalf("updated scenario = %#v", updated)
	}
	if updated.Keywords != "báo giá, giá mới" {
		t.Fatalf("keywords = %q", updated.Keywords)
	}
	if _, err := db.GetScenario("u_other", first.ID); err != nil {
		t.Fatal(err)
	}
	other, err := db.GetScenario("u_other", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if other != nil {
		t.Fatal("scenario leaked to another owner")
	}

	deleted, err := db.DeleteScenario("u_owner", first.ID)
	if err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	if _, err := db.GetScenario("u_owner", first.ID); err != nil {
		t.Fatal(err)
	}
	missing, err := db.GetScenario("u_owner", first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if missing != nil {
		t.Fatal("scenario still exists after delete")
	}
}

func TestScenarioTitleFollowsBodyWhenDerived(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "scenario-title.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	created, err := db.CreateScenario("u_owner", ScenarioParams{Body: "Nội dung cũ"})
	if err != nil {
		t.Fatal(err)
	}
	body := "Nội dung mới"
	updated, err := db.UpdateScenario("u_owner", created.ID, ScenarioPatch{Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != body {
		t.Fatalf("derived title = %q, want %q", updated.Title, body)
	}

	custom, err := db.CreateScenario("u_owner", ScenarioParams{Title: "Tên riêng", Body: "Nội dung"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err = db.UpdateScenario("u_owner", custom.ID, ScenarioPatch{Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Tên riêng" {
		t.Fatalf("custom title changed to %q", updated.Title)
	}
}
