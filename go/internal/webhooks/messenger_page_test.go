package webhooks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeMessengerPageID(t *testing.T, root, pageID string) {
	t.Helper()
	dir := filepath.Join(root, "data", "bots", messengerInstance, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	raw, err := json.Marshal(map[string]any{"page_id": pageID})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "messenger-graph.json"), raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestMessengerWebhookIgnoresOtherPage(t *testing.T) {
	fixture := newMessengerFixture(t)
	writeMessengerPageID(t, fixture.root, "configured-page")

	// messengerEntry stamps entry.id = "page-id", i.e. a different Page than the
	// one this bot is bound to.
	result := fixture.deliver(t, messengerEntry(messengerMessage("mid-other-page", "hello", false)))
	if result["status"] != "ignored" || result["reason"] != "page_mismatch" {
		t.Fatalf("result = %v, want ignored/page_mismatch", result)
	}
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil {
		t.Fatalf("GetConversationByContact: %v", err)
	}
	if conversation != nil {
		t.Fatalf("stored a conversation from another Page: %v", conversation)
	}
}

func TestMessengerWebhookAcceptsConfiguredPage(t *testing.T) {
	fixture := newMessengerFixture(t)
	writeMessengerPageID(t, fixture.root, "page-id")

	result := fixture.deliver(t, messengerEntry(messengerMessage("mid-same-page", "hello", false)))
	if result["messages"] != 1 {
		t.Fatalf("messages = %v, want 1 (result %v)", result["messages"], result)
	}
	conversation, err := fixture.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation not created: %v", err)
	}
}
