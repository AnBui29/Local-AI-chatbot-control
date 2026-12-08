package store

import "testing"

func TestSetBotPluginVersionedCASStampsConfigVersion(t *testing.T) {
	db := newIntakeBot(t)
	_, _, _, err := db.SetBotPluginVersionedCAS("b1", "web_search", nil,
		map[string]any{"api_key": "one"}, nil, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.GetBotPlugins("b1")
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := stored["web_search"].(map[string]any)
	if got := asInt(entry["config_version"]); got != 3 {
		t.Fatalf("config_version = %d", got)
	}
}

func TestSetBotPluginCASRejectsStaleRevision(t *testing.T) {
	db := newIntakeBot(t)
	state, revision, conflict, err := db.SetBotPluginCAS("b1", "web_search", nil,
		map[string]any{"api_key": "one"}, nil, 0)
	if err != nil || conflict || revision != 1 {
		t.Fatalf("first CAS = state=%#v rev=%d conflict=%v err=%v", state, revision, conflict, err)
	}
	_, staleRevision, conflict, err := db.SetBotPluginCAS("b1", "web_search", nil,
		map[string]any{"api_key": "two"}, nil, 0)
	if err != nil || !conflict || staleRevision != 1 {
		t.Fatalf("stale CAS = rev=%d conflict=%v err=%v", staleRevision, conflict, err)
	}
	stored, err := db.GetBotPlugins("b1")
	if err != nil {
		t.Fatal(err)
	}
	if got := stored["web_search"].(map[string]any)["config"].(map[string]any)["api_key"]; got != "one" {
		t.Fatalf("stale write changed config: %v", got)
	}
	_, revision, conflict, err = db.SetBotPluginCAS("b1", "web_search", nil,
		map[string]any{"api_key": "three"}, nil, 1)
	if err != nil || conflict || revision != 2 {
		t.Fatalf("current CAS = rev=%d conflict=%v err=%v", revision, conflict, err)
	}
}
