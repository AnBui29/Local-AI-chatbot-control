package timers

import (
	"fmt"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

// RunBookingOnce sends at most one due booking per tick. The ten-second loop
// therefore gives the requested spacing even when a batch has many customers.
func (t *Timers) RunBookingOnce() {
	if t.DB == nil {
		return
	}
	// A Control Plane crash between "sending" and the actual commit must not
	// strand a row forever. Two minutes is safely longer than one queue handoff.
	_ = t.DB.RecoverStuckBookings(time.Now().UTC().Add(-2 * time.Minute).Format(jsonx.TimeFormat))

	row, err := t.DB.ClaimDueBooking(jsonx.Now())
	if err != nil {
		t.log().Error("feature.booking.error", "error_code", "INTERNAL_ERROR", "detail", err.Error())
		return
	}
	if row == nil {
		return
	}
	bookingID := asString(row["id"])
	botID := asString(row["bot_id"])
	conversationID := asString(row["conversation_id"])
	contactID := asString(row["contact_id"])
	text := strings.TrimSpace(asString(row["message_text"]))
	if text == "" {
		_, _, _ = t.DB.FailBooking(bookingID, "empty booking message")
		t.addEvent(botID, "booking.failed", "error",
			"Không gửi được tin đặt lịch cho "+contactID+": nội dung trống.")
		return
	}
	bot, err := t.DB.GetBot(botID)
	if err != nil || bot == nil {
		_, _, _ = t.DB.FailBooking(bookingID, "bot not found")
		t.addEvent(botID, "booking.failed", "error",
			"Không tìm thấy bot để gửi tin đặt lịch.")
		return
	}
	if !asBool(bot["enabled"]) ||
		asString(bot["activity_status"]) != "running" || asString(bot["login_status"]) != "connected" {
		_, _, _ = t.DB.FailBooking(bookingID, "bot not ready")
		t.addEvent(botID, "booking.failed", "warning",
			"Không gửi được tin đặt lịch: bot đang tắt hoặc chưa kết nối nền tảng.")
		return
	}
	conversation, err := t.DB.GetConversation(conversationID)
	if err != nil || conversation == nil {
		_, _, _ = t.DB.FailBooking(bookingID, "conversation not found")
		t.addEvent(botID, "booking.failed", "error",
			"Không gửi được tin đặt lịch: không tìm thấy hội thoại.")
		return
	}
	messageID := jsonx.NewID("m")
	plan, err := t.DB.CommitReplyPlan(store.ReplyPlanParams{
		BotID:            botID,
		ConversationID:   conversationID,
		SourceGeneration: asInt(conversation["ai_generation"]),
		PlanKind:         "booking:" + bookingID,
		ConfigRevision:   asString(bot["plugins_revision"]),
		NoReplyTo:        true,
		Parts:            []store.ReplyPlanPart{{MessageID: messageID, Body: text, ContentType: "text"}},
	})
	if err != nil {
		batchID, _, _ := t.DB.FailBooking(bookingID, err.Error())
		t.addEvent(botID, "booking.failed", "error",
			"Không lưu được tin đặt lịch cho "+contactID+": "+truncate(err.Error(), 160))
		t.publish("booking.failed", botID, "error", map[string]any{
			"booking_id": bookingID, "batch_id": batchID, "contact_id": contactID,
		})
		return
	}
	if !plan.Created {
		// A crash replay found the already-frozen plan. Do not enqueue a second
		// message; just close the booking row.
		_, _, _, _ = t.DB.CompleteBooking(bookingID)
		return
	}
	if err := t.DB.TouchConversation(conversationID, false); err != nil {
		t.log().Warn("timers.touch_failed", "conversation_id", conversationID, "error", err.Error())
	}
	if t.Queue != nil {
		t.Queue.Put(&queue.Job{
			JobID:          jsonx.NewID("j"),
			MessageID:      messageID,
			ConversationID: conversationID,
			BotID:          botID,
			ContactID:      contactID,
			Queue:          queue.OutboundSend,
		})
	}
	batchID, status, reason, err := t.DB.CompleteBooking(bookingID)
	if err != nil {
		t.log().Warn("timers.booking_complete_failed", "booking_id", bookingID, "error", err.Error())
	}
	t.addEvent(botID, "booking.sent", "info",
		fmt.Sprintf("Đã gửi tin nhắn đặt lịch cho %s.", contactID))
	t.publish("booking.sent", botID, "info", map[string]any{
		"booking_id": bookingID, "batch_id": batchID, "message_id": messageID,
		"conversation_id": conversationID, "contact_id": contactID,
	})
	if status == store.BookingPaused && reason == "limit_5" {
		t.addEvent(botID, "booking.paused", "warning",
			"Đã gửi 5 tin trong đợt đặt lịch. Đổi nội dung rồi bấm Gửi tiếp để gửi các khách còn lại.")
		t.publish("booking.paused", botID, "warning", map[string]any{
			"batch_id": batchID, "reason": "limit_5", "sent": store.BookingCap,
		})
	}
	t.log().Info("booking.sent", "bot_id", botID, "booking_id", bookingID,
		"conversation_id", conversationID, "batch_id", batchID, "batch_status", status)
}
