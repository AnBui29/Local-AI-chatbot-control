package aiworker

import (
	"sync"
	"time"
)

// aiTurnLockTTL mirrors the legacy Python AI_CONTACT_LOCK_TTL_SECONDS. It is
// longer than the AI deadline so a worker crash releases the turn through TTL
// instead of blocking the conversation forever.
const aiTurnLockTTL = 180 * time.Second

// turnLocks is the per-conversation single-flight guard for AI calls. It keeps
// duplicate queue deliveries and outbox replays from asking the provider twice
// for the same batch.
type turnLocks struct {
	mu   sync.Mutex
	held map[string]time.Time
}

func newTurnLocks() *turnLocks {
	return &turnLocks{held: map[string]time.Time{}}
}

// acquire returns (wait, true) when the caller owns the turn. When another job
// owns it, wait is the remaining lease and the caller must re-queue.
func (l *turnLocks) acquire(key string) (time.Duration, bool) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if until, ok := l.held[key]; ok && until.After(now) {
		return until.Sub(now), false
	}
	l.held[key] = now.Add(aiTurnLockTTL)
	return 0, true
}

func (l *turnLocks) release(key string) {
	l.mu.Lock()
	delete(l.held, key)
	l.mu.Unlock()
}

func aiTurnKey(botID, conversationID string) string {
	return botID + "\x00" + conversationID
}
