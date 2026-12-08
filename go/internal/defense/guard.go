package defense

import "sync/atomic"

// Semaphore is a non-blocking concurrency limiter. TryAcquire never waits: when
// the pool is full the caller must shed load (503) instead of queueing.
type Semaphore struct{ ch chan struct{} }

// NewSemaphore returns a Semaphore with capacity n.
func NewSemaphore(n int) *Semaphore { return &Semaphore{ch: make(chan struct{}, n)} }

// TryAcquire takes one slot and reports success.
func (s *Semaphore) TryAcquire() bool {
	select {
	case s.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release returns one slot.
func (s *Semaphore) Release() { <-s.ch }

// Inflight reports how many slots are held.
func (s *Semaphore) Inflight() int { return len(s.ch) }

// Stats are monotonically increasing counters the /api/metrics endpoint reports.
type Stats struct {
	Requests       atomic.Int64
	RejectedIP     atomic.Int64
	RejectedGlobal atomic.Int64
}
