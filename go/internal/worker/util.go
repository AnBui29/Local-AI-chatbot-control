package worker

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// nowSeconds returns epoch seconds, matching Python time.time().
func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// truthy reproduces Python truthiness for decoded JSON values.
func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

// pyStr approximates Python's str() for the JSON value kinds the worker sees.
func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return strconv.FormatFloat(typed, 'g', -1, 64)
		}
		if typed == math.Trunc(typed) && math.Abs(typed) < 1e16 {
			return strconv.FormatFloat(typed, 'f', 1, 64)
		}
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// pyStrOr is str(value or "").
func pyStrOr(value any) string {
	if !truthy(value) {
		return ""
	}
	return pyStr(value)
}

// pyStrOrFallback is str(value or fallback).
func pyStrOrFallback(value any, fallback string) string {
	if !truthy(value) {
		return fallback
	}
	return pyStr(value)
}

// pyInt is int(value) for the payload fields the worker accepts; ok is false
// when Python would have raised TypeError or ValueError.
func pyInt(value any) (int, bool) {
	switch typed := value.(type) {
	case nil, bool:
		// Python's int(None) raises, but the caller only ever passes the
		// result of ``payload.get("typing_ms") or 0``, where None became 0.
		return 0, true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return int(typed), true
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, false
		}
		return parsed, true
	case int:
		return typed, true
	default:
		return 0, false
	}
}

// quotePython mirrors urllib.parse.quote(value, safe=safe): unreserved
// characters and the safe set stay literal, everything else becomes %XX of the
// UTF-8 byte, which is what the WPPConnect token endpoint expects.
func quotePython(value, safe string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		if isUnreserved(char) || strings.IndexByte(safe, char) >= 0 {
			builder.WriteByte(char)
			continue
		}
		builder.WriteString(fmt.Sprintf("%%%02X", char))
	}
	return builder.String()
}

func isUnreserved(char byte) bool {
	switch {
	case char >= 'a' && char <= 'z':
		return true
	case char >= 'A' && char <= 'Z':
		return true
	case char >= '0' && char <= '9':
		return true
	}
	return char == '_' || char == '.' || char == '-' || char == '~'
}

// envOr is os.environ.get(name, fallback): an empty value is still a value.
func envOr(name, fallback string) string {
	if value, present := os.LookupEnv(name); present {
		return value
	}
	return fallback
}

// envChain returns the first environment variable that is *set*, even when its
// value is empty. It mirrors the nested os.environ.get(...) lookups Python uses
// for WPPCONNECT_BOT_KEY.
func envChain(names ...string) string {
	for _, name := range names {
		if value, present := os.LookupEnv(name); present {
			return value
		}
	}
	return ""
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

func strPtr(value string) *string { return &value }

func floatPtr(value float64) *float64 { return &value }

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
