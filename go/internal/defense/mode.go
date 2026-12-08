// Package defense holds the runtime "under attack" switch and load guards used
// by the HTTP surface to shed load without a restart.
package defense

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// Mode is the runtime defense-mode switch, backed by a flag file so an operator
// can toggle it from a shell even while the API is saturated.
type Mode struct {
	path  string
	on    atomic.Bool
	until atomic.Int64 // unix seconds; 0 = no expiry
}

// New loads the current flag-file state.
func New(path string) *Mode {
	m := &Mode{path: path}
	m.reload()
	return m
}

// Active reports whether defense mode is on right now.
func (m *Mode) Active() bool {
	if !m.on.Load() {
		return false
	}
	if until := m.until.Load(); until > 0 && time.Now().Unix() > until {
		m.on.Store(false)
		m.until.Store(0)
		return false
	}
	return true
}

// Watch reloads the flag file every few seconds.
func (m *Mode) Watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.reload()
		}
	}
}

// reload parses: "normal" | "attack" | "attack <RFC3339 expiry>".
func (m *Mode) reload() {
	raw, err := os.ReadFile(m.path)
	if err != nil {
		m.on.Store(false)
		m.until.Store(0)
		return
	}
	fields := strings.Fields(strings.TrimSpace(string(raw)))
	if len(fields) == 0 || fields[0] != "attack" {
		m.on.Store(false)
		m.until.Store(0)
		return
	}
	m.on.Store(true)
	m.until.Store(0)
	if len(fields) > 1 {
		if ts, err := time.Parse(time.RFC3339, fields[1]); err == nil {
			m.until.Store(ts.Unix())
		}
	}
}

// Set writes the flag file and reloads immediately.
func (m *Mode) Set(on bool, ttl time.Duration) error {
	value := "normal"
	if on {
		value = "attack"
		if ttl > 0 {
			value += " " + time.Now().Add(ttl).UTC().Format(time.RFC3339)
		}
	}
	if err := os.WriteFile(m.path, []byte(value+"\n"), 0o644); err != nil {
		return err
	}
	m.reload()
	return nil
}

// Snapshot is what /api/metrics exposes.
func (m *Mode) Snapshot() map[string]any {
	return map[string]any{
		"active":     m.Active(),
		"expires_at": m.until.Load(),
	}
}
