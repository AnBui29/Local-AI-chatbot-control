package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func newSpamTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "spam.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := Now()
	if _, err := db.Exec("INSERT INTO bots (id, name, platform, transport, enabled, activity_status, "+
		"login_status, instance_id, auth_dir, created_at, updated_at) "+
		"VALUES ('b_spam', 'Spam Bot', 'whatsapp', 'gowa', 0, 'disabled', 'logged_out', "+
		"'spam-bot', 'auth', ?, ?)", now, now); err != nil {
		t.Fatalf("insert bot: %v", err)
	}
	return db
}

func TestInboundSpamBurstEscalatesToPermanent(t *testing.T) {
	db := newSpamTestDB(t)
	contactID := "628111@s.whatsapp.net"

	for index := 1; index <= InboundSpamMessageLimit-1; index++ {
		decision, err := db.EvaluateInboundSpam("b_spam", contactID, fmt.Sprintf("message %d", index), "text")
		if err != nil {
			t.Fatalf("message %d: %v", index, err)
		}
		if decision.Status != InboundSpamAllowed {
			t.Fatalf("message %d status = %s", index, decision.Status)
		}
	}
	decision, err := db.EvaluateInboundSpam("b_spam", contactID, "message limit", "text")
	if err != nil {
		t.Fatalf("limit message: %v", err)
	}
	if decision.Status != InboundSpamBlockedTemp || !decision.Blocked || decision.Permanent || !decision.NewBlock {
		t.Fatalf("first block = %#v", decision)
	}
	if decision.StrikeCount != 1 {
		t.Fatalf("strike count = %d", decision.StrikeCount)
	}

	// Messages during the block are dropped without extending the strike.
	decision, err = db.EvaluateInboundSpam("b_spam", contactID, "during block", "text")
	if err != nil || decision.Status != InboundSpamBlockedTemp || decision.NewBlock {
		t.Fatalf("during block = %#v err=%v", decision, err)
	}

	unlocked, err := db.UnlockInboundSpam("b_spam", contactID, false)
	if err != nil || unlocked == nil {
		t.Fatalf("unlock: %#v err=%v", unlocked, err)
	}
	if asString(unlocked["blocked_until"]) != "" || asInt(unlocked["strike_count"]) != 1 {
		t.Fatalf("unexpected soft unlock state: %#v", unlocked)
	}

	for index := 1; index <= InboundSpamMessageLimit-1; index++ {
		decision, err = db.EvaluateInboundSpam("b_spam", contactID, fmt.Sprintf("again %d", index), "text")
		if err != nil || decision.Status != InboundSpamAllowed {
			t.Fatalf("again %d = %#v err=%v", index, decision, err)
		}
	}
	decision, err = db.EvaluateInboundSpam("b_spam", contactID, "again limit", "text")
	if err != nil {
		t.Fatalf("repeat limit: %v", err)
	}
	if decision.Status != InboundSpamBlockedPermanent || !decision.Permanent || decision.StrikeCount != 2 {
		t.Fatalf("second block = %#v", decision)
	}

	final, err := db.UnlockInboundSpam("b_spam", contactID, true)
	if err != nil || final == nil {
		t.Fatalf("admin unlock: %#v err=%v", final, err)
	}
	if asBool(final["permanent"]) || asInt(final["strike_count"]) != 0 ||
		asString(final["blocked_until"]) != "" {
		t.Fatalf("unexpected admin unlock state: %#v", final)
	}

	rows, err := db.ListInboundSpamBlocks("b_spam", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list blocks = %#v err=%v", rows, err)
	}
	if rows[0]["active"] != false {
		t.Fatalf("row should be inactive after admin unlock: %#v", rows[0])
	}
}

func TestInboundSpamDuplicateBurstIsBlocked(t *testing.T) {
	db := newSpamTestDB(t)
	contactID := "628222@s.whatsapp.net"
	for index := 1; index <= InboundSpamDuplicateBlockAt; index++ {
		decision, err := db.EvaluateInboundSpam("b_spam", contactID, "  SAME   message ", "text")
		if err != nil {
			t.Fatalf("duplicate %d: %v", index, err)
		}
		switch {
		case index == 1 && decision.Status != InboundSpamAllowed:
			t.Fatalf("first duplicate status = %s", decision.Status)
		case index > 1 && index < InboundSpamDuplicateBlockAt && decision.Status != InboundSpamDuplicateIgnored:
			t.Fatalf("duplicate %d status = %s", index, decision.Status)
		case index == InboundSpamDuplicateBlockAt && decision.Status != InboundSpamBlockedTemp:
			t.Fatalf("blocking duplicate status = %s", decision.Status)
		}
		if index == InboundSpamDuplicateBlockAt && !strings.Contains(decision.Reason, "trùng lặp") {
			t.Fatalf("block reason = %q", decision.Reason)
		}
	}
}

func TestInboundSpamGibberishBurstIsBlocked(t *testing.T) {
	db := newSpamTestDB(t)
	contactID := "628333@s.whatsapp.net"
	spam := []string{"ăkfk", "awdld", "222dasd", "wasd", "222131"}
	for index, body := range spam {
		decision, err := db.EvaluateInboundSpam("b_spam", contactID, body, "text")
		if err != nil {
			t.Fatalf("gibberish %d: %v", index, err)
		}
		if index < len(spam)-1 && decision.Status != InboundSpamAllowed {
			t.Fatalf("gibberish %d status = %s", index, decision.Status)
		}
		if index == len(spam)-1 {
			if decision.Status != InboundSpamBlockedTemp || !decision.NewBlock {
				t.Fatalf("gibberish block = %#v", decision)
			}
			if !strings.Contains(decision.Reason, "linh tinh") {
				t.Fatalf("block reason = %q", decision.Reason)
			}
		}
	}
}

func TestInboundSpamGibberishAllowsNormalChat(t *testing.T) {
	db := newSpamTestDB(t)
	contactID := "628444@s.whatsapp.net"
	normal := []string{
		"không", "khách", "shop ơi", "giá bao nhiêu", "được", "người", "nghỉ",
		"hello", "thanks", "ok bạn", "mình cần hỗ trợ", "0912345678",
	}
	for index, body := range normal {
		decision, err := db.EvaluateInboundSpam("b_spam", contactID, body, "text")
		if err != nil {
			t.Fatalf("normal %d: %v", index, err)
		}
		if decision.Status != InboundSpamAllowed {
			t.Fatalf("normal %d (%q) status = %s", index, body, decision.Status)
		}
	}
}

func TestIsGibberishMessage(t *testing.T) {
	gibberish := []string{"ăkfk", "awdld", "222dasd", "wasd", "222131", "sikbidi awdld"}
	for _, body := range gibberish {
		if !isGibberishMessage(normalizeSpamText(body)) {
			t.Fatalf("expected gibberish: %q", body)
		}
	}
	normal := []string{
		"không", "khách", "shop ơi", "giá bao nhiêu", "được", "người",
		"hello", "thanks", "mình cần hỗ trợ", "shop",
		"cho mình xin bảng giá với số lượng 20 cái",
	}
	for _, body := range normal {
		if isGibberishMessage(normalizeSpamText(body)) {
			t.Fatalf("expected normal: %q", body)
		}
	}
}
