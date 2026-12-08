package webhooks_test

import (
	"fmt"
	"testing"

	"botcontrolplane/internal/store"
)

func TestInboundSpamDropsBurstBeforeStorage(t *testing.T) {
	fixture := newGOWAFixture(t, gowaSecret)

	for index := 1; index < 20; index++ {
		raw := mustJSON(t, gowaMessageEnvelope(
			fmt.Sprintf("SPAM%d", index), fmt.Sprintf("unique message %d", index), false))
		result, apiErr := fixture.service.IntakeGOWA(raw,
			gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
		if apiErr != nil {
			t.Fatalf("message %d: %v (%s)", index, apiErr, apiErr.Spec.Code)
		}
		if status := asString(result["status"]); status != "stored" {
			t.Fatalf("message %d status = %q result=%v", index, status, result)
		}
	}
	if count := countMessages(t, fixture.db); count != 19 {
		t.Fatalf("messages before block = %d, want 19", count)
	}

	raw := mustJSON(t, gowaMessageEnvelope("SPAM20", "the blocking message", false))
	result, apiErr := fixture.service.IntakeGOWA(raw,
		gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("blocking message: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if status := asString(result["status"]); status != "blocked_temp" {
		t.Fatalf("blocking status = %q result=%v", status, result)
	}
	if count := countMessages(t, fixture.db); count != 19 {
		t.Fatalf("blocked message was stored: count=%d", count)
	}

	// A delivery during the block is also dropped.
	raw = mustJSON(t, gowaMessageEnvelope("SPAM21", "during block", false))
	result, apiErr = fixture.service.IntakeGOWA(raw,
		gowaHeaders(signGOWA(raw, gowaSecret)), "192.0.2.10:54321")
	if apiErr != nil {
		t.Fatalf("blocked delivery: %v (%s)", apiErr, apiErr.Spec.Code)
	}
	if status := asString(result["status"]); status != "blocked_temp" {
		t.Fatalf("during-block status = %q result=%v", status, result)
	}
	if count := countMessages(t, fixture.db); count != 19 {
		t.Fatalf("during-block message was stored: count=%d", count)
	}

	blocks, err := fixture.db.ListInboundSpamBlocks(gowaBotID, 10)
	if err != nil || len(blocks) != 1 {
		t.Fatalf("spam blocks = %#v err=%v", blocks, err)
	}
	if active, _ := blocks[0]["active"].(bool); !active {
		t.Fatalf("block should be active: %#v", blocks[0])
	}

	events, err := fixture.db.ListEvents(store.EventFilter{
		BotID: gowaBotID, Type: "spam.blocked", Limit: 50, AllowAll: true,
	})
	if err != nil || len(events) != 1 {
		t.Fatalf("spam.blocked events = %d err=%v, want exactly 1", len(events), err)
	}
}
