package api

import (
	"strings"
	"time"

	"botcontrolplane/internal/ratelimit"
)

// requestLimits buckets per-IP request budgets by path class. Defense mode uses
// separate, tighter windows so toggling it off returns to the full budget
// immediately without resetting any counter.
type requestLimits struct {
	auth, api, page          *ratelimit.Window
	authAtk, apiAtk, pageAtk *ratelimit.Window
	loginIP, loginTotal      *ratelimit.Window
}

func newRequestLimits() *requestLimits {
	return &requestLimits{
		auth: ratelimit.NewWindow(time.Minute, 10),
		api:  ratelimit.NewWindow(time.Minute, 300),
		page: ratelimit.NewWindow(time.Minute, 600),

		authAtk:    ratelimit.NewWindow(time.Minute, 2),
		apiAtk:     ratelimit.NewWindow(time.Minute, 75),
		pageAtk:    ratelimit.NewWindow(time.Minute, 150),
		loginIP:    ratelimit.NewWindow(time.Minute, 20),
		loginTotal: ratelimit.NewWindow(time.Minute, 120),
	}
}

func (l *requestLimits) bucket(path string, attack bool) *ratelimit.Window {
	switch {
	case path == "/api/auth/login":
		return l.loginIP
	case path == "/api/auth/session":
		// The read-only bootstrap endpoint is called on every page load. The
		// login bucket (10/min) must not turn a reload into a 429; it still
		// shares the normal per-IP API budget.
		if attack {
			return l.apiAtk
		}
		return l.api
	case strings.HasPrefix(path, "/api/auth/"):
		if attack {
			return l.authAtk
		}
		return l.auth
	case strings.HasPrefix(path, "/api/"):
		if attack {
			return l.apiAtk
		}
		return l.api
	default:
		if attack {
			return l.pageAtk
		}
		return l.page
	}
}

// AllowRequest records one hit for the source IP and reports whether it fits
// in the current window. The returned duration is the time left until the
// window opens again.
func (l *requestLimits) AllowRequest(ip, path string, attack bool) (bool, time.Duration) {
	allowed, retry := l.bucket(path, attack).Allow(ip)
	if allowed && path == "/api/auth/login" {
		return l.loginTotal.Allow("login")
	}
	return allowed, retry
}
