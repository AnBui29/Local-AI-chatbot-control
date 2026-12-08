package webhooks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"botcontrolplane/internal/store"
)

const messengerAppSecret = "shared-app-secret"

func configureMessengerApp(t *testing.T, f messengerFixture) {
	t.Helper()
	if err := f.db.SaveFacebookAppSettings(store.FacebookAppSettings{
		AppID: "1234567890", VerifyToken: "app-verify-token",
	}); err != nil {
		t.Fatalf("SaveFacebookAppSettings: %v", err)
	}
	if err := f.service.Secrets.SetFacebookAppSecret(messengerAppSecret); err != nil {
		t.Fatalf("SetFacebookAppSecret: %v", err)
	}
	if err := f.db.UpsertMessengerPage("page-id", "b_messenger_01", messengerInstance, "Page"); err != nil {
		t.Fatalf("UpsertMessengerPage: %v", err)
	}
}

func TestMessengerAppWebhookRoutesByPage(t *testing.T) {
	f := newMessengerFixture(t)
	configureMessengerApp(t, f)

	raw, err := json.Marshal(messengerEntry(messengerMessage("mid-app-1", "hello", false)))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(messengerAppSecret))
	mac.Write(raw)
	headers := map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}

	result, apiErr := f.service.HandleMessengerApp(headers, raw)
	if apiErr != nil {
		t.Fatalf("HandleMessengerApp: %v", apiErr)
	}
	if result["messages"] != 1 {
		t.Fatalf("messages = %v, want 1 (result %v)", result["messages"], result)
	}
	conversation, err := f.db.GetConversationByContact("b_messenger_01", messengerPSID)
	if err != nil || conversation == nil {
		t.Fatalf("conversation not created: %v", err)
	}
}

func TestMessengerAppWebhookRejectsBadSignature(t *testing.T) {
	f := newMessengerFixture(t)
	configureMessengerApp(t, f)

	raw, _ := json.Marshal(messengerEntry(messengerMessage("mid-app-2", "hello", false)))
	headers := map[string]string{"X-Hub-Signature-256": "sha256=deadbeef"}
	if _, apiErr := f.service.HandleMessengerApp(headers, raw); apiErr == nil {
		t.Fatal("expected a signature error")
	}
}

func TestVerifyMessengerAppUsesSharedToken(t *testing.T) {
	f := newMessengerFixture(t)
	configureMessengerApp(t, f)

	challenge, ok := f.service.VerifyMessengerApp(map[string]string{
		"hub.mode":         "subscribe",
		"hub.verify_token": "app-verify-token",
		"hub.challenge":    "challenge-123",
	})
	if !ok || challenge != "challenge-123" {
		t.Fatalf("verify = %q/%v", challenge, ok)
	}
	if _, ok := f.service.VerifyMessengerApp(map[string]string{
		"hub.mode":         "subscribe",
		"hub.verify_token": "wrong",
		"hub.challenge":    "x",
	}); ok {
		t.Fatal("wrong verify token was accepted")
	}
}
