package api

import (
	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
)

// passwordValidationError enforces the shared password policy and returns the
// machine-readable reason so the UI can explain what to change.
func passwordValidationError(username, password string) *apierr.Error {
	if reason := auth.PasswordProblem(username, password); reason != "" {
		return apierr.Raise("PASSWORD_INVALID", map[string]any{"reason": reason})
	}
	return nil
}
