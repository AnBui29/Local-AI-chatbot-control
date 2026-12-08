package api

import (
	"sync"
)

// lifecycleGate keeps one lifecycle command per bot in flight. It is an
// idempotency lock, not an anti-spam policy: global behavior scoring lives in
// behavior.Tracker.
type lifecycleGate struct {
	mu   sync.Mutex
	busy map[string]bool
}

func newLifecycleGate() *lifecycleGate {
	return &lifecycleGate{busy: map[string]bool{}}
}

func (g *lifecycleGate) tryAcquire(botID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[botID] {
		return false
	}
	g.busy[botID] = true
	return true
}

func (g *lifecycleGate) release(botID string) {
	g.mu.Lock()
	delete(g.busy, botID)
	g.mu.Unlock()
}
