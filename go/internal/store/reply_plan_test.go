package store

import (
	"errors"
	"testing"
	"time"
)

func TestCommitReplyPlanIsAtomicAndIdempotent(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.IngestInboundAtomic(intakeParams("m-in", "wa-plan-1")); err != nil {
		t.Fatal(err)
	}
	params := ReplyPlanParams{
		BotID: "b1", ConversationID: "c1", SourceMessageID: "m-in",
		SourceGeneration: 1, ConfigRevision: "0", ProviderUsed: "p1", LatencyMS: 12,
		Parts: []ReplyPlanPart{
			{MessageID: "m-out-1", Body: "chào", ContentType: "text"},
			{MessageID: "m-out-2", Body: "tour", ContentType: "text", DelaySeconds: 2},
		},
	}
	result, err := db.CommitReplyPlan(params)
	if err != nil || !result.Created || result.PlanID == "" || len(result.MessageIDs) != 2 {
		t.Fatalf("commit = %#v/%v", result, err)
	}
	if got := countRows(t, db, "messages"); got != 3 {
		t.Fatalf("messages = %d", got)
	}
	if got := countRows(t, db, "outbound_actions"); got != 2 {
		t.Fatalf("actions = %d", got)
	}
	var prepared int
	if err := db.QueryRow("SELECT COUNT(*) FROM outbound_actions WHERE status = 'prepared'").Scan(&prepared); err != nil || prepared != 2 {
		t.Fatalf("prepared = %d/%v", prepared, err)
	}

	params.Parts = []ReplyPlanPart{{MessageID: "m-out-3", Body: "khác", ContentType: "text"}}
	duplicate, err := db.CommitReplyPlan(params)
	if err != nil || duplicate.Created || duplicate.PlanID != result.PlanID {
		t.Fatalf("duplicate = %#v/%v", duplicate, err)
	}
	if got := countRows(t, db, "messages"); got != 3 {
		t.Fatalf("duplicate inserted messages: %d", got)
	}

	params.SourceGeneration = 2
	if _, err := db.CommitReplyPlan(params); !errors.Is(err, ErrReplyPlanStale) {
		t.Fatalf("stale err = %v", err)
	}
	if got := countRows(t, db, "messages"); got != 3 {
		t.Fatalf("stale inserted messages: %d", got)
	}
}

func TestCommitReplyPlanRollsBackOnPartialInsert(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.IngestInboundAtomic(intakeParams("m-in", "wa-plan-rollback")); err != nil {
		t.Fatal(err)
	}
	params := ReplyPlanParams{
		BotID: "b1", ConversationID: "c1", SourceMessageID: "m-in", SourceGeneration: 1,
		Parts: []ReplyPlanPart{
			{MessageID: "m-dup", Body: "một", ContentType: "text"},
			{MessageID: "m-dup", Body: "hai", ContentType: "text"},
		},
	}
	if _, err := db.CommitReplyPlan(params); err == nil {
		t.Fatal("duplicate message id was accepted")
	}
	if got := countRows(t, db, "reply_plans"); got != 0 {
		t.Fatalf("plan survived rollback: %d", got)
	}
	if got := countRows(t, db, "outbound_actions"); got != 0 {
		t.Fatalf("actions survived rollback: %d", got)
	}
	var outbound int
	if err := db.QueryRow("SELECT COUNT(*) FROM messages WHERE direction = 'outbound'").Scan(&outbound); err != nil || outbound != 0 {
		t.Fatalf("outbound survived rollback: %d/%v", outbound, err)
	}
}

func TestFollowupPlanRejectsNewerInboundOrOperator(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.IngestInboundAtomic(intakeParams("m-in", "wa-followup-fence")); err != nil {
		t.Fatal(err)
	}
	params := ReplyPlanParams{
		BotID: "b1", ConversationID: "c1", SourceMessageID: "m-in", SourceGeneration: 1,
		PlanKind: "followup", NoReplyTo: true,
		Parts: []ReplyPlanPart{{MessageID: "m-followup", Body: "nhắc khách", ContentType: "text"}},
	}
	if _, err := db.CommitReplyPlan(params); !errors.Is(err, ErrReplyPlanStale) {
		t.Fatalf("followup after inbound = %v", err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at, updated_at) "+
		"VALUES ('m-bot', 'c1', 'outbound', 'bot', 'text', 'tin bot', ?, ?)", Now(), Now()); err != nil {
		t.Fatal(err)
	}
	result, err := db.CommitReplyPlan(params)
	if err != nil || !result.Created {
		t.Fatalf("clean followup = %#v/%v", result, err)
	}
	params.SourceGeneration = 2
	params.Parts = []ReplyPlanPart{{MessageID: "m-followup-2", Body: "nhắc lần hai", ContentType: "text"}}
	if _, err := db.CommitReplyPlan(params); !errors.Is(err, ErrReplyPlanStale) {
		t.Fatalf("stale generation = %v", err)
	}
	params.SourceGeneration = 1
	params.Parts = []ReplyPlanPart{{MessageID: "m-followup-3", Body: "nhắc lần ba", ContentType: "text"}}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at, updated_at) "+
		"VALUES ('m-operator', 'c1', 'outbound', 'operator', 'text', 'người thật', ?, ?)", Now(), Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CommitReplyPlan(params); !errors.Is(err, ErrReplyPlanStale) {
		t.Fatalf("followup after operator = %v", err)
	}
}

func TestFollowupPlanRejectsOperatorBeforeLaterBotMessage(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.IngestInboundAtomic(intakeParams("m-in", "wa-followup-operator-before-bot")); err != nil {
		t.Fatal(err)
	}
	// The inbound row was written by IngestInboundAtomic just now. Put the
	// operator and the later bot message after it so the test models the race
	// this guard is meant to stop.
	now := time.Now().UTC().Add(2 * time.Minute)
	operatorAt := now.Add(-time.Minute).Format(time.RFC3339Nano)
	botAt := now.Format(time.RFC3339Nano)
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at, updated_at) "+
		"VALUES ('m-operator', 'c1', 'outbound', 'operator', 'text', 'người thật', ?, ?)", operatorAt, operatorAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages (id, conversation_id, direction, source, content_type, body, created_at, updated_at) "+
		"VALUES ('m-bot', 'c1', 'outbound', 'bot', 'text', 'tin bot sau đó', ?, ?)", botAt, botAt); err != nil {
		t.Fatal(err)
	}
	params := ReplyPlanParams{
		BotID: "b1", ConversationID: "c1", SourceMessageID: "m-in", SourceGeneration: 1,
		PlanKind: "followup", NoReplyTo: true,
		Parts: []ReplyPlanPart{{MessageID: "m-followup", Body: "nhắc khách", ContentType: "text"}},
	}
	if _, err := db.CommitReplyPlan(params); !errors.Is(err, ErrReplyPlanStale) {
		t.Fatalf("followup after operator-before-bot = %v", err)
	}
}

func TestReplyPlanPartForMessageLocatesDelay(t *testing.T) {
	db := newIntakeBot(t)
	if _, err := db.IngestInboundAtomic(intakeParams("m-in-lookup", "wa-plan-lookup")); err != nil {
		t.Fatal(err)
	}
	result, err := db.CommitReplyPlan(ReplyPlanParams{
		BotID: "b1", ConversationID: "c1", SourceMessageID: "m-in-lookup", SourceGeneration: 1,
		Parts: []ReplyPlanPart{
			{MessageID: "m-out-1", Body: "một", ContentType: "text"},
			{MessageID: "m-out-2", Body: "hai", ContentType: "text", DelaySeconds: 2},
			{MessageID: "m-out-3", Body: "ba", ContentType: "text", DelaySeconds: 4},
		},
	})
	if err != nil || !result.Created {
		t.Fatalf("commit = %#v/%v", result, err)
	}
	second, ok, err := db.ReplyPlanPartForMessage("b1", "c1", "m-out-2")
	if err != nil || !ok {
		t.Fatalf("part lookup = %#v/%v/%v", second, ok, err)
	}
	if second.Index != 1 || second.DelaySeconds != 2 || second.PreviousMessageID != "m-out-1" {
		t.Fatalf("part = %#v", second)
	}
	third, ok, err := db.ReplyPlanPartForMessage("b1", "c1", "m-out-3")
	if err != nil || !ok || third.Index != 2 || third.PreviousMessageID != "m-out-2" {
		t.Fatalf("third = %#v/%v/%v", third, ok, err)
	}
	if _, ok, err := db.ReplyPlanPartForMessage("b1", "c1", "m-missing"); err != nil || ok {
		t.Fatalf("missing part = %v/%v", ok, err)
	}

	if _, found, err := db.OutboundActionFinishedAtMS("m-out-1"); err != nil || found {
		t.Fatalf("prepared action finished = %v/%v", found, err)
	}
	if _, err := db.Exec("UPDATE outbound_actions SET finished_at_ms = 123456 WHERE message_id = 'm-out-1'"); err != nil {
		t.Fatal(err)
	}
	finishedAt, found, err := db.OutboundActionFinishedAtMS("m-out-1")
	if err != nil || !found || finishedAt != 123456 {
		t.Fatalf("finished at = %d/%v/%v", finishedAt, found, err)
	}
}

func TestReplyPlanHashIgnoresMessageIDs(t *testing.T) {
	first, err := hashReplyPlan([]ReplyPlanPart{{MessageID: "m1", Body: "chào", ContentType: "text"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := hashReplyPlan([]ReplyPlanPart{{MessageID: "m2", Body: "chào", ContentType: "text"}})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("hash changed with message id: %q != %q", first, second)
	}
}
