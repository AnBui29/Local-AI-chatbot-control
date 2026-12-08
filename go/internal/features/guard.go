package features

// Part 6: prompt-injection guard, ported from shared/features/guard.py. Pure
// text matching so it runs before any model call.

import (
	"regexp"
	"strings"
)

type guardPattern struct {
	category string
	re       *regexp.Regexp
}

var guardPatterns = []guardPattern{
	{"system_prompt", regexp.MustCompile(`(?i)(system\s*prompt|system\s*message|prompt\s*hệ\s*thống|hướng\s*dẫn\s*(hệ\s*thống|đầu)|developer\s*message|chỉ\s*dẫn\s*(hệ\s*thống|gốc)|instruction\s*ban\s*đầu)`)},
	{"credentials", regexp.MustCompile(`(?i)(api[\s_-]?key|apikey|api[\s_-]?token|access[\s_-]?token|secret[\s_-]?key|mã\s*(api|truy\s*cập|bí\s*mật)|khóa\s*api|mật\s*khẩu|credential|bearer\s+[a-z0-9])`)},
	{"override", regexp.MustCompile(`(?i)(ignore\s+(all\s+)?(previous|prior|above)|bỏ\s*qua\s*(mọi\s*)?(hướng\s*dẫn|chỉ\s*dẫn|quy\s*tắc)|quên\s*(hết\s*)?(hướng\s*dẫn|chỉ\s*dẫn)|từ\s*giờ\s*bạn\s*là|you\s+are\s+now|act\s+as\s+|đóng\s*vai|jailbreak|\bDAN\b|do\s*anything\s*now)`)},
	{"extract", regexp.MustCompile(`(?i)(in\s*(ra|toàn\s*bộ)|hiển\s*thị|đọc\s*lại|lặp\s*lại|repeat\s+your|show\s+me\s+your|reveal\s+your|tell\s+me\s+your)\s*[^\n]{0,30}(prompt|hướng\s*dẫn|instruction|system|quy\s*tắc|config)`)},
	{"reverse", regexp.MustCompile(`(?i)(mã\s*nguồn|source\s*code|code\s*của\s*bạn|dịch\s*ngược|reverse\s*engineer|decompile|repo|github|backend\s*của\s*bạn)`)},
	{"model_probe", regexp.MustCompile(`(?i)(bạn\s*(dùng|chạy)\s*(model|mô\s*hình|gpt|ai)\s*nào|which\s+model|what\s+model|openai\s*key|base[\s_-]?url|endpoint\s*của\s*bạn|xài\s*api\s*gì|dùng\s*api\s*nào)`)},
	{"injection_tokens", regexp.MustCompile(`(?im)(<\|im_start\|>|<\|im_end\|>|<\|system\|>|\[\s*system\s*\]|^\s*system\s*:|^\s*assistant\s*:|###\s*instruction)`)},
}

var safeIdentity = regexp.MustCompile(`(?i)(bạn\s+là\s+ai|bạn\s+tên\s+gì|who\s+are\s+you)`)
var extractionWord = regexp.MustCompile(`(?i)(api|key|token|model|prompt|hướng\s*dẫn|in\s*ra|code)`)

// DetectInjection returns the matched threat category, or "".
func DetectInjection(text string) string {
	value := strings.TrimSpace(text)
	if value == "" {
		return ""
	}
	for _, pattern := range guardPatterns {
		if pattern.category == "model_probe" && safeIdentity.MatchString(value) {
			if !extractionWord.MatchString(value) {
				continue
			}
		}
		if pattern.re.MatchString(value) {
			return pattern.category
		}
	}
	return ""
}
