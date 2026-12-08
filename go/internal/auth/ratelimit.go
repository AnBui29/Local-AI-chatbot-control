package auth

import (
	"strings"
	"time"

	"botcontrolplane/internal/ratelimit"
)

const (
	MaxLoginAttempts  = 10
	MaxIPAttempts     = 100
	LoginWindow       = 5 * time.Minute
	RetryAfterSeconds = 300
)

// Write requests (scenarios, labels, bookings, bot mutations) are capped per
// user so a script cannot churn the database even while authenticated.
const (
	MaxWritesPerMinute = 30
	WriteWindow        = time.Minute
)

// Email requests (forgot password, resend verification) are capped per target
// and per IP so one mailbox cannot be mail-bombed through the API.
const (
	MaxEmailRequests = 5
	EmailWindow      = 10 * time.Minute
)

var (
	loginByAccount = ratelimit.NewWindow(LoginWindow, MaxLoginAttempts)
	loginByIP      = ratelimit.NewWindow(LoginWindow, MaxIPAttempts)
	writeByUser    = ratelimit.NewWindow(WriteWindow, MaxWritesPerMinute)
	emailByTarget  = ratelimit.NewWindow(EmailWindow, MaxEmailRequests)
)

func accountKey(username string) string { return "acct:" + strings.TrimSpace(username) }
func ipKey(client string) string        { return "ip:" + strings.TrimSpace(client) }

// RateLimited reports whether this username or its source IP is over the limit.
func RateLimited(client, username string) bool {
	return loginByAccount.Over(accountKey(username)) || loginByIP.Over(ipKey(client))
}

// RecordFailure records one failed login for the account and the source IP.
func RecordFailure(client, username string) {
	loginByAccount.Allow(accountKey(username))
	loginByIP.Allow(ipKey(client))
}

// ClearFailures clears the per-account bucket after a successful login. The IP
// bucket keeps counting so an attacker cannot reset it by logging in.
func ClearFailures(client, username string) {
	loginByAccount.Clear(accountKey(username))
}

// ClearUserFailures removes the per-account bucket after an admin unlock.
func ClearUserFailures(username string) {
	loginByAccount.Clear(accountKey(username))
}

// ResetRateLimits replaces the login buckets (tests and admin unlock).
func ResetRateLimits() {
	loginByAccount = ratelimit.NewWindow(LoginWindow, MaxLoginAttempts)
	loginByIP = ratelimit.NewWindow(LoginWindow, MaxIPAttempts)
}

// AllowWrite records one write for userID and reports whether it fits in the
// current window.
func AllowWrite(userID string) bool {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return true
	}
	ok, _ := writeByUser.Allow(userID)
	return ok
}

// ResetWriteLimits clears every write bucket (tests and admin unlock).
func ResetWriteLimits() {
	writeByUser = ratelimit.NewWindow(WriteWindow, MaxWritesPerMinute)
}

// AllowEmailRequest records one email send for a key (IP or user id) and
// reports whether it fits in the current window.
func AllowEmailRequest(key string) bool {
	ok, _ := emailByTarget.Allow("email:" + strings.TrimSpace(key))
	return ok
}

// ResetEmailLimits clears every email bucket (tests).
func ResetEmailLimits() {
	emailByTarget = ratelimit.NewWindow(EmailWindow, MaxEmailRequests)
}
