// Package ratelimit provides bounded, fixed-window counters for abuse control.
// Counters are O(1) per request and memory is capped so an attacker spraying
// many keys cannot exhaust the process.
package ratelimit

import (
	"sync"
	"time"
)

// MaxTrackedKeys caps how many distinct keys a single Window remembers. Beyond
// this the oldest live entries are evicted; memory stays bounded.
const MaxTrackedKeys = 50_000

type counter struct {
	start int64 // unix nanoseconds when the current window began
	count int32
}

// Window is a fixed-window counter keyed by an arbitrary string.
type Window struct {
	mu     sync.Mutex
	window int64
	max    int32
	m      map[string]*counter
}

// NewWindow returns a Window allowing at most max hits per window.
func NewWindow(window time.Duration, max int) *Window {
	return &Window{window: int64(window), max: int32(max), m: map[string]*counter{}}
}

// Allow records one hit. It returns false and the time left in the window when
// the key is already at the limit.
func (l *Window) Allow(key string) (bool, time.Duration) {
	now := time.Now().UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()

	c := l.m[key]
	if c == nil {
		if len(l.m) >= MaxTrackedKeys {
			l.evictLocked(now)
		}
		c = &counter{start: now}
		l.m[key] = c
	}
	if now-c.start >= l.window {
		c.start, c.count = now, 0
	}
	if c.count >= l.max {
		retry := time.Duration(c.start + l.window - now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	c.count++
	return true, 0
}

// Over reports whether the key is at the limit without recording a hit.
func (l *Window) Over(key string) bool {
	now := time.Now().UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.m[key]
	if c == nil || now-c.start >= l.window {
		return false
	}
	return c.count >= l.max
}

// Clear forgets a key entirely.
func (l *Window) Clear(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// Len reports the number of tracked keys (mainly for tests).
func (l *Window) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}

// evictLocked drops expired keys first; if the map is still full it drops a
// slice of live keys. Called only at the cap, so the scan is rare.
func (l *Window) evictLocked(now int64) {
	for k, c := range l.m {
		if now-c.start >= l.window {
			delete(l.m, k)
		}
	}
	for k := range l.m {
		if len(l.m) < MaxTrackedKeys*9/10 {
			break
		}
		delete(l.m, k)
	}
}
