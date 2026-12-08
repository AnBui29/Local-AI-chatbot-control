package features

import (
	"strings"
	"testing"
)

func TestPromptDirectivesLanguageLock(t *testing.T) {
	resolved := map[string]Entry{
		"language_lock": {Enabled: true, Config: map[string]any{"language": "en"}},
	}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 || !strings.Contains(directives[0], "English") {
		t.Fatalf("language_lock directive = %v", directives)
	}
}

func TestPromptDirectivesLanguageLockSkippedWhenAutoLanguageOn(t *testing.T) {
	resolved := map[string]Entry{
		"language_lock": {Enabled: true, Config: map[string]any{"language": "en"}},
		"auto_language": {Enabled: true},
	}
	for _, directive := range PromptDirectives(resolved) {
		if strings.HasPrefix(directive, "LANGUAGE RULE: Chỉ trả lời bằng") {
			t.Fatalf("language_lock must be skipped when auto_language is on: %q", directive)
		}
	}
}

func TestPromptDirectivesInjectionGuardUsesConfiguredVietnameseRefusal(t *testing.T) {
	resolved := map[string]Entry{
		"injection_guard": {Enabled: true, Config: map[string]any{
			"warn_message": "Dạ em chỉ hỗ trợ tour thôi ạ.",
		}},
	}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 {
		t.Fatalf("injection_guard directive = %v", directives)
	}
	for _, want := range []string{"giữ nguyên tiếng Việt", "Dạ em chỉ hỗ trợ tour thôi ạ."} {
		if !strings.Contains(directives[0], want) {
			t.Fatalf("injection_guard directive missing %q: %v", want, directives)
		}
	}
}

func TestPromptDirectivesSmartChatPlaybook(t *testing.T) {
	resolved := map[string]Entry{
		"smart_chat": {Enabled: true, Config: map[string]any{"playbook": "Kịch bản riêng"}},
	}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 || !strings.Contains(directives[0], "Kịch bản riêng") {
		t.Fatalf("smart_chat directive = %v", directives)
	}
	for _, want := range []string{SalesStanceDirective, "đề xuất bước giữ chỗ/tạo đơn"} {
		if !strings.Contains(directives[0], want) {
			t.Fatalf("smart_chat directive missing %q: %v", want, directives)
		}
	}
	if strings.Contains(directives[0], "Không tự chốt cứng, không cam kết khi chưa có xác nhận") {
		t.Fatalf("smart_chat still contains the old refusal rule: %v", directives)
	}
}

func TestPromptDirectivesDefaultPlaybookIsSalesClosing(t *testing.T) {
	resolved := map[string]Entry{"smart_chat": {Enabled: true, Config: map[string]any{}}}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 {
		t.Fatalf("default playbook directive = %v", directives)
	}
	for _, want := range []string{
		"Giữ vai trò người bán hàng và chốt dần",
		"em sẽ kiểm tra và xác nhận lại với anh/chị",
		"Không kết thúc bằng",
	} {
		if !strings.Contains(directives[0], want) {
			t.Fatalf("default playbook missing %q: %v", want, directives)
		}
	}
}

func TestPromptDirectivesDefaultPlaybook(t *testing.T) {
	resolved := map[string]Entry{"smart_chat": {Enabled: true, Config: map[string]any{}}}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 || !strings.Contains(directives[0], DefaultPlaybook) {
		t.Fatalf("default playbook directive = %v", directives)
	}
}

func TestPromptDirectivesCurrency(t *testing.T) {
	resolved := map[string]Entry{
		"currency_convert": {Enabled: true, Config: map[string]any{"usd_to_vnd": float64(25000)}},
	}
	directives := PromptDirectives(resolved)
	if len(directives) != 1 || !strings.Contains(directives[0], "25.000 VND") {
		t.Fatalf("currency directive = %v", directives)
	}
}

func TestPromptDirectivesEmpty(t *testing.T) {
	if got := PromptDirectives(nil); got != nil {
		t.Fatalf("nil resolved = %v", got)
	}
	if got := PromptDirectives(map[string]Entry{}); got != nil {
		t.Fatalf("empty resolved = %v", got)
	}
}
