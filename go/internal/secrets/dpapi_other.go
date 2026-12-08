//go:build !windows

package secrets

import (
	"encoding/base64"
	"errors"
	"strings"
)

func isWindows() bool { return false }

func Protect(value string) (string, error) {
	return ProtectPlain(value), nil
}

func Unprotect(encoded string) (string, error) {
	if strings.HasPrefix(encoded, "plain:") {
		raw, err := base64.StdEncoding.DecodeString(encoded[6:])
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	return "", errors.New("DPAPI is only available on Windows")
}
