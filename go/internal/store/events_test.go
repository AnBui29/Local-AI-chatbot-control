package store

import "testing"

// TestListEventsQuery checks the free-text filter behind the logs search box:
// it must match the description, the event type and the bot (actor), keep the
// other filters working, and treat % and _ as literal characters.
func TestListEventsQuery(t *testing.T) {
	db := newStoreTestDB(t)
	rows := []struct {
		id, bot, eventType, severity, description string
	}{
		{"e1", "b1", "message.failed", "warning", "Gửi tin thất bại cho khách 100% lỗi _retry"},
		{"e2", "", "system.recovered", "info", "Hệ thống đã khôi phục sau khi khởi động lại"},
		{"e3", "b2", "bot.login_changed", "info", "Bot 2 đăng nhập thành công"},
	}
	for _, row := range rows {
		if err := db.AddEvent(row.id, row.bot, row.eventType, row.severity, row.description); err != nil {
			t.Fatalf("AddEvent(%s): %v", row.id, err)
		}
	}

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"matches type", "login_changed", []string{"e3"}},
		{"matches description", "khôi phục", []string{"e2"}},
		{"matches bot id", "b1", []string{"e1"}},
		{"escapes percent", "100%", []string{"e1"}},
		{"escapes underscore", "_retry", []string{"e1"}},
		{"no match", "không-có-gì", nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			items, err := db.ListEvents(EventFilter{Query: testCase.query, Limit: 50})
			if err != nil {
				t.Fatalf("ListEvents(%q): %v", testCase.query, err)
			}
			got := make([]string, 0, len(items))
			for _, item := range items {
				got = append(got, asString(item["id"]))
			}
			if len(got) != len(testCase.want) {
				t.Fatalf("ListEvents(%q) ids = %v, want %v", testCase.query, got, testCase.want)
			}
			for index, want := range testCase.want {
				if got[index] != want {
					t.Fatalf("ListEvents(%q) ids = %v, want %v", testCase.query, got, testCase.want)
				}
			}
		})
	}

	// The existing structured filters must keep narrowing the result.
	items, err := db.ListEvents(EventFilter{Query: "bot", Type: "bot.login_changed", Severity: "info", BotID: "b2", Limit: 50})
	if err != nil {
		t.Fatalf("ListEvents with structured filters: %v", err)
	}
	if len(items) != 1 || asString(items[0]["id"]) != "e3" {
		t.Fatalf("combined filters = %v, want [e3]", items)
	}
	if items, err := db.ListEvents(EventFilter{Query: "bot", BotID: "b1", Limit: 50}); err != nil || len(items) != 0 {
		t.Fatalf("query+bot filter = %v (err %v), want empty because e1/b2 do not contain 'bot'", items, err)
	}
}
