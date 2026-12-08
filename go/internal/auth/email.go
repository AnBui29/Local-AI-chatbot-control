package auth

import (
	"regexp"
	"strings"
)

var emailRE = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func NormalizeEmail(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func ValidEmail(value string) bool {
	if len(value) > 254 {
		return false
	}
	return emailRE.MatchString(value)
}
