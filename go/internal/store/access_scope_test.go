package store

import "testing"

func TestHasBotGrantScopeMatchesWholeTokens(t *testing.T) {
	db := newStoreTestDB(t)
	if _, err := db.CreateAccessGrantWithExpiry("g1", "b1", "viewer", "u2",
		[]string{"view_conversations", "send_messages"}, "", ""); err != nil {
		t.Fatal(err)
	}

	for _, scope := range []string{"view_conversations", "send_messages"} {
		ok, err := db.HasBotGrantScope("u2", "viewer", "b1", scope)
		if err != nil || !ok {
			t.Fatalf("scope %q = %v, %v", scope, ok, err)
		}
	}
	for _, scope := range []string{"manage_bot", "manage_ai", "view", "send"} {
		ok, err := db.HasBotGrantScope("u2", "viewer", "b1", scope)
		if err != nil || ok {
			t.Fatalf("scope %q = %v, %v; want false", scope, ok, err)
		}
	}

	if err := db.RevokeAccessGrant("g1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.HasBotGrantScope("u2", "viewer", "b1", "view_conversations"); err != nil || ok {
		t.Fatalf("revoked grant = %v, %v; want false", ok, err)
	}
}
