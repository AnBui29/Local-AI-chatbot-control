package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBookingBatchPausesAtFiveAndResumes(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "bookings.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05+00:00")
	conversations := make([]BookingConversation, 0, 6)
	for i := 0; i < 6; i++ {
		conversations = append(conversations, BookingConversation{
			BotID:          "b1",
			ConversationID: fmt.Sprintf("c%d", i),
			Platform:       "zalo",
			ContactID:      fmt.Sprintf("ct%d", i),
			ContactName:    fmt.Sprintf("Khách %d", i),
		})
	}
	batch, items, err := db.CreateBookingBatch("u1", CreateBookingBatchParams{
		ScheduledDate:   now[:10],
		ScheduledAt:     now,
		MessageMode:     "manual",
		MessageTemplate: "Chào {ten}, hẹn {gio} ngày {ngay}.",
		Conversations:   conversations,
	})
	if err != nil {
		t.Fatalf("create batch: %v", err)
	}
	if len(items) != 6 {
		t.Fatalf("items = %d, want 6", len(items))
	}
	if !strings.Contains(asString(items[0]["message_text"]), "Khách 0") {
		t.Fatalf("placeholder not rendered: %#v", items[0])
	}

	for i := 0; i < BookingCap-1; i++ {
		row, err := db.ClaimDueBooking(now)
		if err != nil || row == nil {
			t.Fatalf("claim %d: row=%#v err=%v", i, row, err)
		}
		if _, status, reason, err := db.CompleteBooking(asString(row["id"])); err != nil || status != BookingActive {
			t.Fatalf("complete %d: status=%s reason=%s err=%v", i, status, reason, err)
		}
	}
	row, err := db.ClaimDueBooking(now)
	if err != nil || row == nil {
		t.Fatalf("fifth claim: row=%#v err=%v", row, err)
	}
	if _, status, reason, err := db.CompleteBooking(asString(row["id"])); err != nil {
		t.Fatalf("fifth complete: %v", err)
	} else if status != BookingPaused || reason != "limit_5" {
		t.Fatalf("status=%s reason=%s, want paused/limit_5", status, reason)
	}
	batch, err = db.GetBookingBatch("u1", asString(batch["id"]))
	if err != nil || asString(batch["status"]) != BookingPaused || asInt(batch["sent_count"]) != BookingCap {
		t.Fatalf("paused batch = %#v err=%v", batch, err)
	}
	if row, err := db.ClaimDueBooking(now); err != nil || row != nil {
		t.Fatalf("paused batch still claimed a row: %#v err=%v", row, err)
	}

	resumed, err := db.ResumeBookingBatch("u1", asString(batch["id"]), "manual",
		"Nội dung mới cho {ten}.", "", "")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if asString(resumed["status"]) != BookingActive || asInt(resumed["sent_count"]) != 0 {
		t.Fatalf("resumed batch = %#v", resumed)
	}
	pending, err := db.ListBookingsByBatch("u1", asString(batch["id"]))
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	foundPending := false
	for _, item := range pending {
		if asString(item["status"]) == "pending" {
			foundPending = true
			if !strings.Contains(asString(item["message_text"]), "Nội dung mới") {
				t.Fatalf("pending text not rerendered: %#v", item)
			}
		}
	}
	if !foundPending {
		t.Fatal("resume left no pending row")
	}

	row, err = db.ClaimDueBooking(now)
	if err != nil || row == nil {
		t.Fatalf("claim after resume: row=%#v err=%v", row, err)
	}
	if _, status, _, err := db.CompleteBooking(asString(row["id"])); err != nil || status != BookingCompleted {
		t.Fatalf("complete after resume: status=%s err=%v", status, err)
	}
}
