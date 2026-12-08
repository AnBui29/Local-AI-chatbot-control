package api

import "testing"

func TestParseSubPermissionsContacts(t *testing.T) {
	perms := parseSubPermissions(`{"scope":"selected","bot_ids":["b1"],` +
		`"conversation_scope":"selected","contacts":[` +
		`{"bot_id":"b1","contact_id":"c1","can_send":true},` +
		`{"bot_id":"b1","contact_id":"c1","can_send":false},` +
		`{"bot_id":"","contact_id":"c2"}]}`)
	if perms.ConversationScope != "selected" {
		t.Fatalf("conversation scope = %q, want selected", perms.ConversationScope)
	}
	if len(perms.Contacts) != 1 || perms.Contacts[0].ContactID != "c1" || !perms.Contacts[0].CanSend {
		t.Fatalf("contacts = %#v, want deduped c1 can_send", perms.Contacts)
	}

	legacy := parseSubPermissions(`{"scope":"all"}`)
	if legacy.ConversationScope != "all" || legacy.Contacts != nil {
		t.Fatalf("legacy permissions = %#v, want all conversations", legacy)
	}

	unknown := parseSubPermissions(`{"conversation_scope":"weird","contacts":[{"bot_id":"b1","contact_id":"c1"}]}`)
	if unknown.ConversationScope != "all" || unknown.Contacts != nil {
		t.Fatalf("unknown scope = %#v, want all with no contacts", unknown)
	}
}

func TestParseSubPermissionsDefaults(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantScope string
		wantBots  int
		wantSend  bool
	}{
		{"empty defaults to selected", "", "selected", 0, false},
		{"all scope", `{"scope":"all","can_send":true}`, "all", 0, true},
		{"unknown scope falls back", `{"scope":"weird","bot_ids":["b1","b1","b2"]}`, "selected", 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			perms := parseSubPermissions(tc.raw)
			if perms.Scope != tc.wantScope || len(perms.BotIDs) != tc.wantBots || perms.CanSend != tc.wantSend {
				t.Fatalf("parseSubPermissions(%q) = %#v", tc.raw, perms)
			}
		})
	}
}
