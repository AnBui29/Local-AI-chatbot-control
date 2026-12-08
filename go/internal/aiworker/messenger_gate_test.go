package aiworker

import "testing"

// Messenger goes through the same AI worker as WhatsApp, so the raw-int flag
// gate, backlog age and post-generation checks apply without a platform fork.
func TestMessengerSharesTheAutoReplyGate(t *testing.T) {
	f := newFixture(t, "running", "connected")
	if _, err := f.db.Exec("UPDATE bots SET platform = 'messenger', ai_enabled = 0 WHERE id = 'b_01'"); err != nil {
		t.Fatal(err)
	}
	bot, err := f.db.GetBotRaw("b_01")
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := f.db.GetConversation("c_01")
	if err != nil {
		t.Fatal(err)
	}
	blocked, reason := newWorker(f.db, &fakeAI{}).autoReplyBlocked(bot, conversation)
	if !blocked || reason != "ai_off" {
		t.Fatalf("messenger AI-off gate = %v/%q, want true/ai_off", blocked, reason)
	}
}
