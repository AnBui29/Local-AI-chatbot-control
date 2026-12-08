package features

import (
	"strings"
	"testing"
)

const repeatSample = "Bên em có tour Hà Giang 3 ngày 2 đêm giá 2.500.000 VND."

func TestRepeatSimilarity(t *testing.T) {
	a := "Bên em có tour Hà Giang 3 ngày 2 đêm giá 2.500.000 VND"
	b := "Bên em có tour Hà Giang 3 ngày 2 đêm giá 2.500.000 VND"
	if got := RepeatSimilarity(a, b); got < 0.99 {
		t.Fatalf("identical similarity = %v", got)
	}
	c := "Xe máy Honda Wave giá 180.000 VND một ngày"
	if got := RepeatSimilarity(a, c); got > 0.3 {
		t.Fatalf("unrelated similarity = %v", got)
	}
}

func TestRepeatAddVariationAppend(t *testing.T) {
	varied := RepeatAddVariation(repeatSample, []string{repeatSample}, 0.85, RepeatActionAppend)
	if varied == repeatSample {
		t.Fatal("expected a variation, got identical")
	}
	if !strings.HasPrefix(varied, repeatSample) {
		t.Fatalf("append must keep the original opening: %q", varied)
	}
	if !strings.Contains(varied, "Anh/chị") {
		t.Fatalf("append must add a trailing sentence: %q", varied)
	}
}

func TestRepeatAddVariationPrefix(t *testing.T) {
	varied := RepeatAddVariation(repeatSample, []string{repeatSample}, 0.85, RepeatActionPrefix)
	if varied == repeatSample {
		t.Fatal("expected a variation, got identical")
	}
	if !strings.HasSuffix(varied, repeatSample) {
		t.Fatalf("prefix must keep the original text at the end: %q", varied)
	}
	if !strings.HasPrefix(varied, "Dạ ") {
		t.Fatalf("prefix must add an opening: %q", varied)
	}
}

func TestRepeatAddVariationDefaultActionIsAppend(t *testing.T) {
	varied := RepeatAddVariation(repeatSample, []string{repeatSample}, 0.85, "")
	if !strings.HasPrefix(varied, repeatSample) || !strings.Contains(varied, "Anh/chị") {
		t.Fatalf("empty action should behave like append: %q", varied)
	}
}

func TestRepeatAddVariationNoRepeat(t *testing.T) {
	reply := "Dạ em chào anh ạ"
	recent := []string{"Bên em có tour Hà Giang 3 ngày 2 đêm"}
	for _, action := range []string{RepeatActionAppend, RepeatActionPrefix} {
		if got := RepeatAddVariation(reply, recent, 0.85, action); got != reply {
			t.Fatalf("action %q changed an unrelated reply: %q", action, got)
		}
	}
}

func TestEnsureSentenceEnd(t *testing.T) {
	cases := map[string]string{
		"Dạ vâng":   "Dạ vâng.",
		"Dạ vâng.":  "Dạ vâng.",
		"Ổn không?": "Ổn không?",
		"":          "",
	}
	for input, want := range cases {
		if got := ensureSentenceEnd(input); got != want {
			t.Fatalf("ensureSentenceEnd(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRepeatGuardActionManifest(t *testing.T) {
	registry := New("../../..")
	resolved := registry.ResolveForBot("{}")
	entry, ok := resolved["repeat_guard"]
	if !ok {
		t.Fatal("repeat_guard manifest missing")
	}
	if got := entry.Config["action"]; got != RepeatActionAppend {
		t.Fatalf("default action = %v, want %q", got, RepeatActionAppend)
	}

	manifest, ok := registry.Get("repeat_guard")
	if !ok {
		t.Fatal("repeat_guard manifest missing")
	}
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{"action": RepeatActionPrefix})
	if len(invalid) != 0 || clean["action"] != RepeatActionPrefix {
		t.Fatalf("prefix rejected: clean=%v invalid=%v", clean, invalid)
	}
	if _, invalid := registry.ValidateConfig(manifest, map[string]any{"action": "garbage"}); len(invalid) != 1 {
		t.Fatalf("garbage action not rejected: invalid=%v", invalid)
	}
}
