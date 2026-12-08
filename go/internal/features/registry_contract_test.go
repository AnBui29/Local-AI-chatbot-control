package features

import (
	"path/filepath"
	"reflect"
	"testing"
)

func loadContractManifests(t *testing.T) []Manifest {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	manifests := New(root).Load()
	if len(manifests) != 30 {
		t.Fatalf("loaded %d manifests, want 30", len(manifests))
	}
	if err := ValidateAll(manifests); err != nil {
		t.Fatalf("manifest contract: %v", err)
	}
	return manifests
}

func planCodes(plan []PlanBinding) []string {
	out := make([]string, 0, len(plan))
	for _, binding := range plan {
		out = append(out, binding.Code)
	}
	return out
}

func TestManifestBindingsHaveOneOwnerPerHook(t *testing.T) {
	manifests := loadContractManifests(t)
	for _, manifest := range manifests {
		owners := map[string]int{}
		for _, binding := range manifest.Bindings {
			owners[binding.Hook]++
		}
		for hook, count := range owners {
			if count != 1 {
				t.Fatalf("%s hook %s has %d owners", manifest.Code, hook, count)
			}
		}
	}
}

func TestGlobalHookOrderMatchesMasterPlan(t *testing.T) {
	manifests := loadContractManifests(t)
	cases := map[string][]string{
		"inbound.pre_ai":    {"group_mention", "injection_guard", "profanity_filter", "ai_auto_off", "message_coalesce"},
		"ai.pre_prompt":     {"language_choice", "ai_concurrency", "injection_guard", "language_lock", "no_bold", "customer_addressing", "auto_language", "image_reader", "smart_chat", "currency_convert", "web_search"},
		"ai.post_reply":     {"product_pitch", "repeat_guard", "no_bold", "multi_send", "send_image", "chat_summary"},
		"timer.tick":        {"schedule_power", "followup", "lead_insight", "auto_label", "escalation_guard"},
		"outbound.pre_send": {"typing_delay", "zalo_quote_reply"},
		"outbound.failed":   {"retry_failed"},
	}
	for hook, want := range cases {
		got := planCodes(ExecutionPlan(manifests, hook))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s order = %#v, want %#v", hook, got, want)
		}
	}
}

func TestSegmentHashMatchesPythonVector(t *testing.T) {
	hash := SegmentHash([]PlanBinding{{
		BindingID: "a", Code: "x", Runtime: "ai", Hook: "inbound.pre_ai",
		Priority: 10, TimeoutMS: 2000, FailurePolicy: "continue",
	}})
	const want = "88f311e520bdee9ab3ceb6c3bf9c0b1de03866c564d7c6bcdaacf0660bcbb177"
	if hash != want {
		t.Fatalf("segment hash = %s", hash)
	}
}

func TestPlanHashIsStableAcrossRepeatedPlans(t *testing.T) {
	manifests := loadContractManifests(t)
	plan := ExecutionPlan(manifests, "ai.post_reply")
	want := PlanHash(plan)
	t.Logf("ai.post_reply plan hash %s", want)
	for index := 0; index < 100; index++ {
		got := PlanHash(ExecutionPlan(manifests, "ai.post_reply"))
		if got != want {
			t.Fatalf("plan hash changed at iteration %d: %s != %s", index, got, want)
		}
	}
}

func TestManifestValidationRejectsUnknownHookAndDuplicateOwner(t *testing.T) {
	valid := Manifest{
		Code: "x", APIVersion: 1, ConfigVersion: 1,
		Bindings: []BindingSpec{{ID: "x.h", Runtime: "go", Hook: "inbound.pre_ai",
			Priority: 1, TimeoutMS: 200, FailurePolicy: "continue"}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	badHook := valid
	badHook.Bindings = []BindingSpec{{ID: "x.h", Runtime: "go", Hook: "nope",
		Priority: 1, TimeoutMS: 200, FailurePolicy: "continue"}}
	if err := badHook.Validate(); err == nil {
		t.Fatal("unknown hook was accepted")
	}
	duplicate := valid
	duplicate.Bindings = append(duplicate.Bindings, duplicate.Bindings[0])
	if err := duplicate.Validate(); err == nil {
		t.Fatal("duplicate hook owner was accepted")
	}
}
