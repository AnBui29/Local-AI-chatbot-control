package timers

import (
	"testing"

	"botcontrolplane/internal/store"
)

func TestInsightStale(t *testing.T) {
	cases := []struct {
		name         string
		conversation store.Row
		existing     map[string]any
		want         bool
	}{
		{
			name:         "no insight yet",
			conversation: store.Row{"last_message_at": "2026-10-20T10:00:00+00:00"},
			want:         true,
		},
		{
			name:         "insight matches newest message",
			conversation: store.Row{"last_message_at": "2026-10-20T10:00:00+00:00"},
			existing:     map[string]any{"source_message_at": "2026-10-20T10:00:00+00:00"},
		},
		{
			name:         "new customer message makes it stale",
			conversation: store.Row{"last_message_at": "2026-10-20T10:05:00+00:00"},
			existing:     map[string]any{"source_message_at": "2026-10-20T10:00:00+00:00"},
			want:         true,
		},
		{
			name:         "legacy insight without marker",
			conversation: store.Row{"last_message_at": "2026-10-20T10:05:00+00:00"},
			existing:     map[string]any{"analysis": map[string]any{"group": "khách ấm"}},
			want:         true,
		},
		{
			name:         "conversation without activity",
			conversation: store.Row{"last_message_at": nil},
			existing:     map[string]any{"source_message_at": "2026-10-20T10:00:00+00:00"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := InsightStale(testCase.conversation, testCase.existing); got != testCase.want {
				t.Fatalf("InsightStale = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestLabelNames(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  []string
	}{
		{
			name:  "plain strings",
			value: []any{"đang so giá", " hỏi tour ", ""},
			want:  []string{"đang so giá", "hỏi tour"},
		},
		{
			name: "contract objects and duplicates",
			value: []any{
				map[string]any{"name": "đang so giá", "confidence": 0.9},
				map[string]any{"name": "đang so giá", "confidence": 0.8},
				"chỉ nhắn chơi",
			},
			want: []string{"đang so giá", "chỉ nhắn chơi"},
		},
		{name: "nil", value: nil},
		{name: "unexpected shape", value: "not-a-list"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := labelNames(testCase.value)
			if len(got) != len(testCase.want) {
				t.Fatalf("labelNames = %#v, want %#v", got, testCase.want)
			}
			for index := range got {
				if got[index] != testCase.want[index] {
					t.Fatalf("labelNames = %#v, want %#v", got, testCase.want)
				}
			}
		})
	}
}

func TestInsightTimerSlotIsTerminalForSameWatermark(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_slot", `{"lead_insight":{"enabled":true}}`, "running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_slot", "b_slot", "ct_slot", lastAt, "replied")
	if _, err := db.Exec("UPDATE conversations SET insight_enabled = 1 WHERE id = 'c_slot'"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeAI{insightResult: map[string]any{
		"insight": map[string]any{"analysis": map[string]any{"group": "khách ấm"}},
	}}
	timers := New(db, nil, nil, fake, testRegistry(t), nil)
	timers.RunInsightOnce()
	if len(fake.insightCalls) != 1 {
		t.Fatalf("insight calls = %d, want 1", len(fake.insightCalls))
	}
	slots, err := db.Query("SELECT * FROM timer_slots WHERE bot_id = 'b_slot' AND kind = 'insight'")
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) != 1 || asString(slots[0]["status"]) != "succeeded" {
		t.Fatalf("insight slots = %#v", slots)
	}
	// Remove the freshness marker; the terminal slot must still stop a replay
	// for the same last_message_at watermark.
	if _, err := db.Exec("UPDATE conversations SET insight_json = NULL WHERE id = 'c_slot'"); err != nil {
		t.Fatal(err)
	}
	timers.RunInsightOnce()
	if len(fake.insightCalls) != 1 {
		t.Fatalf("terminal insight slot replayed AI: %d", len(fake.insightCalls))
	}
}

func TestInsightRefreshesOnlyStaleConversation(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1",
		`{"lead_insight":{"enabled":true},"auto_label":{"enabled":true}}`,
		"running", "connected")
	lastAt := idleStamp(10)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "replied")
	if _, err := db.Exec("UPDATE conversations SET insight_enabled = 1, label_enabled = 1 WHERE id = ?", "c_1"); err != nil {
		t.Fatalf("enable insight flags: %v", err)
	}

	fake := &fakeAI{insightResult: map[string]any{
		"insight": map[string]any{
			"analysis": map[string]any{"group": "khách ấm", "intent_score": float64(72)},
		},
		"labels": []any{
			map[string]any{"name": "đang so giá"},
			"hỏi tour gia đình",
		},
	}}
	timers := New(db, nil, nil, fake, testRegistry(t), nil)

	timers.RunInsightOnce()

	if len(fake.insightCalls) != 1 || fake.insightCalls[0] != "c_1" {
		t.Fatalf("insight calls = %#v, want c_1", fake.insightCalls)
	}
	if fake.insightForce[0] {
		t.Fatal("automatic refresh must not force")
	}
	insight, err := db.GetConversationInsight("c_1")
	if err != nil {
		t.Fatalf("GetConversationInsight: %v", err)
	}
	if got := asString(insight["source_message_at"]); got != lastAt {
		t.Fatalf("source_message_at = %q, want %q", got, lastAt)
	}
	analysis, _ := insight["analysis"].(map[string]any)
	if got := asString(analysis["group"]); got != "khách ấm" {
		t.Fatalf("analysis group = %q, want khách ấm", got)
	}
	labels, err := db.ListConversationLabels("c_1")
	if err != nil {
		t.Fatalf("ListConversationLabels: %v", err)
	}
	if len(labels) != 0 {
		t.Fatalf("AI labels were removed from chat, got %#v", labels)
	}

	// The marker now matches last_message_at: a second tick must not call the AI.
	timers.RunInsightOnce()
	if len(fake.insightCalls) != 1 {
		t.Fatalf("stale insight refreshed twice: %#v", fake.insightCalls)
	}
}
