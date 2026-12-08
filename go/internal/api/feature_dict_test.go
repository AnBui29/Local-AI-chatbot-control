package api

import (
	"testing"

	"botcontrolplane/internal/features"
)

func TestFeatureDictPublishesDescriptionsForAllPlugins(t *testing.T) {
	paid := featureDict(features.Manifest{
		Code: "smart_chat", Name: "Smart chat", Kind: "ai",
		Description: "Giải thích cho plugin trả token",
	})
	if got := asString(paid["description"]); got != "Giải thích cho plugin trả token" {
		t.Fatalf("paid description = %q", got)
	}
	free := featureDict(features.Manifest{
		Code: "message_coalesce", Name: "Gộp tin", Kind: "code",
		Description: "Giải thích nội bộ",
	})
	if got := asString(free["description"]); got != "Giải thích nội bộ" {
		t.Fatalf("free description = %q, want the manifest description", got)
	}
}
