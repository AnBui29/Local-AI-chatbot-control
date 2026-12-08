// Package platform holds platform-independent chat identifiers.
package platform

import "strings"

var WhatsAppSystemContacts = map[string]bool{
	"0@c.us":           true,
	"status@broadcast": true,
}

// IsSystemContact reports whether a chat id cannot receive normal replies.
func IsSystemContact(platform, contactID string) bool {
	value := strings.ToLower(strings.TrimSpace(contactID))
	if value == "" {
		return true
	}
	if platform != "whatsapp" {
		return false
	}
	return WhatsAppSystemContacts[value] ||
		strings.HasSuffix(value, "@broadcast") ||
		strings.HasSuffix(value, "@newsletter")
}
