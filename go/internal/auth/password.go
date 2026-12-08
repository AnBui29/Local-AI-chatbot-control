// Package auth implements PBKDF2 passwords, signed sessions and login limits.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

const (
	PBKDF2Iterations  = 600000
	PasswordMinLength = 8
	PasswordMaxLength = 128
	DisplayNameMin    = 1
	DisplayNameMax    = 80
	usernamePattern   = `^[a-z0-9]{3,24}$`
)

// HashPassword produces pbkdf2_sha256$<iterations>$<salt>$<hash>.
func HashPassword(password string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	derived := pbkdf2SHA256([]byte(password), salt, PBKDF2Iterations, 32)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", PBKDF2Iterations,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(derived))
}

// VerifyPassword checks a stored PBKDF2 hash.
func VerifyPassword(password, stored string) bool {
	parts := strings.SplitN(stored, "$", 4)
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	if err != nil || rounds <= 0 {
		return false
	}
	size := len(expected)
	if size == 0 {
		size = 32
	}
	candidate := pbkdf2SHA256([]byte(password), salt, rounds, size)
	return subtle.ConstantTimeCompare(candidate, expected) == 1
}

// DummyVerify spends the same work for unknown usernames.
func DummyVerify(password string) {
	// A stable dummy hash is cheaper to build than a fresh salt; the cost is
	// dominated by the PBKDF2 rounds either way.
	VerifyPassword(password, dummyHash)
}

var dummyHash = HashPassword("control-plane-dummy-password")
