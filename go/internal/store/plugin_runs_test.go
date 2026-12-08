package store

import (
	"testing"
	"time"
)

func TestClaimPluginRunIsUniqueAndCompletesOnce(t *testing.T) {
	db := newIntakeBot(t)
	params := PluginRunParams{
		RunKey: "guard:b1:c1:m1:profanity", BotID: "b1", ConversationID: "c1",
		SourceKey: "m1", Plugin: "profanity", BindingID: "profanity.inbound",
		Hook: "inbound.pre_ai", ConfigVersion: 1, ConfigRevision: 2, PlanHash: "hash",
		LeaseToken: "lease-1", Fence: 1,
	}
	row, created, err := db.ClaimPluginRun(params)
	if err != nil || !created || asString(row["status"]) != PluginRunClaimed {
		t.Fatalf("claim = %#v/%v/%v", row, created, err)
	}
	replay, created, err := db.ClaimPluginRun(params)
	if err != nil || created || asString(replay["run_key"]) != params.RunKey {
		t.Fatalf("replay = %#v/%v/%v", replay, created, err)
	}
	ok, err := db.CompletePluginRun(params.RunKey, PluginRunBlocked,
		map[string]any{"reason": "profanity"}, "", "lease-1", 1)
	if err != nil || !ok {
		t.Fatalf("complete = %v/%v", ok, err)
	}
	row, err = db.GetPluginRun(params.RunKey)
	if err != nil || asString(row["status"]) != PluginRunBlocked || asString(row["finished_at_ms"]) == "" {
		t.Fatalf("terminal row = %#v/%v", row, err)
	}
	ok, err = db.CompletePluginRun(params.RunKey, PluginRunSucceeded, nil, "", "lease-1", 1)
	if err != nil || ok {
		t.Fatalf("terminal overwrite = %v/%v", ok, err)
	}
}

func TestReclaimPluginRunOnlyTakesExpiredLease(t *testing.T) {
	db := newIntakeBot(t)
	params := PluginRunParams{RunKey: "run-lease", BotID: "b1", SourceKey: "m1",
		Plugin: "p", BindingID: "p.b", Hook: "inbound.pre_ai", LeaseToken: "old", Fence: 1,
		LeaseUntilMS: nowMS() + 60000}
	if _, created, err := db.ClaimPluginRun(params); err != nil || !created {
		t.Fatalf("claim = %v/%v", created, err)
	}
	if ok, err := db.ReclaimPluginRun("run-lease", "new", 2, nowMS()+60000); err != nil || ok {
		t.Fatalf("future lease reclaimed = %v/%v", ok, err)
	}
	if _, err := db.Exec("UPDATE plugin_runs SET lease_until_ms = 1 WHERE run_key = 'run-lease'"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ReclaimPluginRun("run-lease", "new", 2, nowMS()+60000); err != nil || !ok {
		t.Fatalf("expired lease = %v/%v", ok, err)
	}
	row, err := db.GetPluginRun("run-lease")
	if err != nil || asString(row["lease_token"]) != "new" || asInt(row["fence"]) != 2 {
		t.Fatalf("row = %#v/%v", row, err)
	}
}

func nowMS() int64 { return time.Now().UTC().UnixMilli() }
