// Package jsonx holds the wire-format helpers shared by the Go Control Plane.
package jsonx

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// TimeFormat is the Python-compatible UTC representation. Never use "Z".
const TimeFormat = "2006-01-02T15:04:05+00:00"

// Now returns the current time in the exact format Python writes.
func Now() string { return time.Now().UTC().Format(TimeFormat) }

// ParseTime accepts both +00:00 and Z representations.
func ParseTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{TimeFormat, time.RFC3339, "2006-01-02T15:04:05.999999+00:00"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// NewID mirrors Python new_id: prefix + 16 lowercase hex characters.
func NewID(prefix string) string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return prefix + "_" + hex.EncodeToString(buf)
}

// Hex returns n random bytes as lowercase hex.
func Hex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

// RandomURLToken returns a URL-safe random token with n bytes of entropy.
func RandomURLToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return b64url(buf)
}

func b64url(raw []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out bytes.Buffer
	for i := 0; i < len(raw); i += 3 {
		var chunk [3]byte
		n := len(raw) - i
		if n > 3 {
			n = 3
		}
		copy(chunk[:], raw[i:i+n])
		out.WriteByte(alphabet[chunk[0]>>2])
		out.WriteByte(alphabet[((chunk[0]&0x03)<<4)|(chunk[1]>>4)])
		if n > 1 {
			out.WriteByte(alphabet[((chunk[1]&0x0F)<<2)|(chunk[2]>>6)])
		}
		if n > 2 {
			out.WriteByte(alphabet[chunk[2]&0x3F])
		}
	}
	return out.String()
}

// CompactNoEscape encodes JSON the same way Python canonicalises webhook
// payloads: UTF-8, compact separators, no HTML escaping and no trailing
// newline.
func CompactNoEscape(payload any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

// Marshal is json.Marshal without HTML escaping.
func Marshal(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

// AsString converts a database value to a string.
func AsString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	case int64:
		return fmt.Sprintf("%d", typed)
	case float64:
		return fmt.Sprintf("%v", typed)
	default:
		return fmt.Sprintf("%v", typed)
	}
}
