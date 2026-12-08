package api

import (
	"strings"
	"testing"
)

func TestMessengerGraphErrorExplainsDeletedApp(t *testing.T) {
	message := messengerGraphError(map[string]any{"error": map[string]any{
		"message": "Error validating application. Application has been deleted.",
		"type":    "OAuthException",
		"code":    float64(190),
	}}, 400)

	if !strings.Contains(message, "đã bị xóa") {
		t.Fatalf("message = %q, want a deleted-app explanation", message)
	}
	if !strings.Contains(message, "code=190") {
		t.Fatalf("message = %q, want the Graph code for triage", message)
	}
}

func TestMessengerGraphErrorExplainsRecipientMismatch(t *testing.T) {
	message := messengerGraphError(map[string]any{"error": map[string]any{
		"message": "(#100) Không tìm thấy người dùng phù hợp",
		"code":    float64(100),
	}}, 400)

	if !strings.Contains(message, "Page không khớp") {
		t.Fatalf("message = %q, want a Page/token mismatch explanation", message)
	}
}
