package features

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"testing"
)

type goldenPlan struct {
	PluginCount   int                      `json:"plugin_count"`
	Codes         []string                 `json:"codes"`
	Hooks         map[string][]PlanBinding `json:"hooks"`
	SegmentHashes map[string]string        `json:"segment_hashes"`
}

func loadGoldenPlan(t *testing.T) goldenPlan {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "shared", "features", "golden_plan.json"))
	if err != nil {
		if os.IsNotExist(err) {
			// The golden plan was produced by the retired Python implementation
			// and is not part of this checkout; there is nothing to compare.
			t.Skip("shared/features/golden_plan.json is not present")
		}
		t.Fatal(err)
	}
	var golden goldenPlan
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	return golden
}

func TestManifestCodesAndBindingsMatchGolden(t *testing.T) {
	manifests := loadContractManifests(t)
	golden := loadGoldenPlan(t)
	if len(manifests) != golden.PluginCount {
		t.Fatalf("plugins = %d, golden = %d", len(manifests), golden.PluginCount)
	}
	codes := make([]string, 0, len(manifests))
	seenBinding := map[string]string{}
	bindingCount := 0
	for _, manifest := range manifests {
		codes = append(codes, manifest.Code)
		for _, binding := range manifest.Bindings {
			bindingCount++
			if previous, exists := seenBinding[binding.ID]; exists {
				t.Fatalf("binding %s owned by %s and %s", binding.ID, previous, manifest.Code)
			}
			seenBinding[binding.ID] = manifest.Code
		}
	}
	sort.Strings(codes)
	if !reflect.DeepEqual(codes, golden.Codes) {
		t.Fatalf("codes = %#v", codes)
	}
	total := 0
	for _, plan := range golden.Hooks {
		total += len(plan)
	}
	if bindingCount != total {
		t.Fatalf("bindings = %d, golden = %d", bindingCount, total)
	}
}

func TestExecutionPlanMatchesGoldenAndSegmentHash(t *testing.T) {
	manifests := loadContractManifests(t)
	golden := loadGoldenPlan(t)
	for hook, want := range golden.Hooks {
		got := ExecutionPlan(manifests, hook)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s plan = %#v, want %#v", hook, got, want)
		}
		if hash := SegmentHash(got); hash != golden.SegmentHashes[hook] {
			t.Fatalf("%s segment hash = %s, want %s", hook, hash, golden.SegmentHashes[hook])
		}
	}
}

func TestPlanDiffOnlyAddedBinding(t *testing.T) {
	manifests := loadContractManifests(t)
	before := ExecutionPlan(manifests, "ai.post_reply")
	beforeHash := PlanHash(before)

	// Priority 5 ties product_pitch; code "aaa_synthetic" must sort first.
	synthetic := Manifest{
		Code: "aaa_synthetic", APIVersion: 1, ConfigVersion: 1,
		Bindings: []BindingSpec{{
			ID: "aaa_synthetic.ai.post_reply", Runtime: "ai", Hook: "ai.post_reply",
			Priority: 5, TimeoutMS: 200, FailurePolicy: "continue",
		}},
	}
	extended := append(append([]Manifest{}, manifests...), synthetic)
	after := ExecutionPlan(extended, "ai.post_reply")
	if len(after) != len(before)+1 {
		t.Fatalf("plan length = %d, want %d", len(after), len(before)+1)
	}
	if after[0].Code != "aaa_synthetic" && after[1].Code != "aaa_synthetic" {
		t.Fatalf("tie didn't order by code: %#v", planCodes(after))
	}
	if PlanHash(after) == beforeHash {
		t.Fatal("plan hash did not change after adding a binding")
	}
	if SegmentHash(after) == SegmentHash(before) {
		t.Fatal("segment hash did not change after adding a binding")
	}
}

func TestPythonInboundHandlerSetMatchesManifest(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "apps", "ai_service", "handlers.py"))
	if err != nil {
		if os.IsNotExist(err) {
			// The Python AI service was removed by the strangler migration, so
			// the cross-language parity check has no source to parse.
			t.Skip("apps/ai_service/handlers.py is not present")
		}
		t.Fatal(err)
	}
	setRE := regexp.MustCompile(`(?s)INBOUND_PLUGIN_CODES\s*=\s*\{(.*?)\}`)
	match := setRE.FindSubmatch(raw)
	if len(match) != 2 {
		t.Fatal("INBOUND_PLUGIN_CODES not found in handlers.py")
	}
	codeRE := regexp.MustCompile(`"([a-z_]+)"`)
	var pythonCodes []string
	for _, code := range codeRE.FindAllSubmatch(match[1], -1) {
		pythonCodes = append(pythonCodes, string(code[1]))
	}
	sort.Strings(pythonCodes)

	golden := loadGoldenPlan(t)
	var manifestCodes []string
	for _, binding := range golden.Hooks["inbound.pre_ai"] {
		if binding.Runtime == "ai" {
			manifestCodes = append(manifestCodes, binding.Code)
		}
	}
	sort.Strings(manifestCodes)
	if !reflect.DeepEqual(pythonCodes, manifestCodes) {
		t.Fatalf("Python inbound handlers = %v, manifest ai bindings = %v", pythonCodes, manifestCodes)
	}
}

func TestEveryManifestHasPhase0ContractFields(t *testing.T) {
	for _, manifest := range loadContractManifests(t) {
		if manifest.Idempotent == nil {
			t.Fatalf("%s: idempotent is missing", manifest.Code)
		}
		if manifest.Platforms == nil {
			t.Fatalf("%s: platforms is missing", manifest.Code)
		}
		if manifest.SideEffects == nil {
			t.Fatalf("%s: side_effects is missing", manifest.Code)
		}
		if err := manifest.Validate(); err != nil {
			t.Fatalf("%s: %v", manifest.Code, err)
		}
	}
}
