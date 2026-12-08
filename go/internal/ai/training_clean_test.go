package ai

import (
	"strings"
	"testing"

	"botcontrolplane/internal/features"
)

func enabledTrainingPlugins() map[string]features.Entry {
	return map[string]features.Entry{
		"smart_chat":      {Enabled: true},
		"auto_language":   {Enabled: true},
		"no_bold":         {Enabled: true},
		"injection_guard": {Enabled: true},
	}
}

func TestStripPluginDuplicatedTrainingRemovesSupportRoleAndStaffHint(t *testing.T) {
	source := "Bạn là AnBQ, trợ lý ảo tư vấn của Ha Giang Top Travel.\r\n" +
		"## QUY TẮC BÁN HÀNG\r\n" +
		"Hãy nhắn như một người hỗ trợ khách hàng.\r\n" +
		"Luôn trả lời bằng ngôn ngữ của khách.\r\n" +
		"Không dùng markdown hay in đậm.\r\n" +
		"Chờ nhân viên xác nhận trước khi báo giá.\r\n" +
		"Người nước ngoài cần IDP theo Công ước 1968, subject to staff/owner/legal verification.\r\n"
	cleaned := StripPluginDuplicatedTraining(source, enabledTrainingPlugins())

	for _, removed := range []string{
		"như một người hỗ trợ",
		"trả lời bằng ngôn ngữ của khách",
		"Không dùng markdown",
		"Chờ nhân viên xác nhận",
		"QUY TẮC BÁN HÀNG",
	} {
		if strings.Contains(strings.ToLower(cleaned), strings.ToLower(removed)) {
			t.Fatalf("cleaned text still contains plugin-owned rule %q:\n%s", removed, cleaned)
		}
	}
	for _, kept := range []string{
		"Bạn là AnBQ, trợ lý ảo tư vấn của Ha Giang Top Travel.",
		"IDP theo Công ước 1968",
		"legal verification",
	} {
		if !strings.Contains(cleaned, kept) {
			t.Fatalf("cleaned text lost legitimate content %q:\n%s", kept, cleaned)
		}
	}
}

func TestStripPluginDuplicatedTrainingKeepsRulesWhenPluginsOff(t *testing.T) {
	source := "Hãy nhắn như một người hỗ trợ khách hàng.\nLuôn trả lời bằng ngôn ngữ của khách."
	cleaned := StripPluginDuplicatedTraining(source, map[string]features.Entry{})
	for _, kept := range []string{"người hỗ trợ", "ngôn ngữ của khách"} {
		if !strings.Contains(cleaned, kept) {
			t.Fatalf("cleaned text dropped %q while plugins were off:\n%s", kept, cleaned)
		}
	}
}

func TestTrainingExclusionsDescribesActivePlugins(t *testing.T) {
	exclusions := trainingExclusions(enabledTrainingPlugins())
	joined := strings.ToLower(strings.Join(exclusions, "\n"))
	for _, want := range []string{"smart_chat", "language", "markdown", "platform"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("training exclusions missing %q: %v", want, exclusions)
		}
	}
}
