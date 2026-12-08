// Package queue implements the five fixed in-process queues.
package queue

import (
	"container/heap"
	"sync"
	"time"

	"botcontrolplane/internal/jsonx"
)

const (
	InboundZalo      = "inbound:zalo"
	InboundMessenger = "inbound:messenger"
	InboundWhatsApp  = "inbound:whatsapp"
	AIReply          = "ai:reply"
	OutboundSend     = "outbound:send"
)

var Names = []string{InboundZalo, InboundMessenger, InboundWhatsApp, AIReply, OutboundSend}

var DepthThresholds = map[string][2]int{
	InboundZalo:      {200, 1000},
	InboundMessenger: {200, 1000},
	InboundWhatsApp:  {200, 1000},
	AIReply:          {100, 500},
	OutboundSend:     {100, 500},
}

// Job mirrors the Python queue job shape.
type Job struct {
	JobID          string         `json:"job_id"`
	MessageID      string         `json:"message_id"`
	ConversationID string         `json:"conversation_id"`
	BotID          string         `json:"bot_id"`
	ContactID      string         `json:"contact_id"`
	Queue          string         `json:"queue"`
	EnqueuedAt     float64        `json:"enqueued_at"`
	Attempt        int            `json:"attempt"`
	DelayedUntil   *float64       `json:"delayed_until,omitempty"`
	Payload        map[string]any `json:"payload,omitempty"`
}

type delayedItem struct {
	at    float64
	order int
	job   *Job
}

type delayedHeap []*delayedItem

func (h delayedHeap) Len() int           { return len(h) }
func (h delayedHeap) Less(i, j int) bool { return h[i].at < h[j].at }
func (h delayedHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *delayedHeap) Push(x any)        { *h = append(*h, x.(*delayedItem)) }
func (h *delayedHeap) Pop() any {
	old := *h
	item := old[len(old)-1]
	*h = old[:len(old)-1]
	return item
}

// Queue is a mutex-protected set of FIFO queues with delayed jobs.
type Queue struct {
	mu            sync.Mutex
	queues        map[string][]*Job
	delayed       delayedHeap
	counter       int
	onDepthChange func(queue string, depth, threshold int)
	depthState    map[string]string
	wake          chan struct{}
}

func New(onDepthChange func(queue string, depth, threshold int)) *Queue {
	q := &Queue{
		queues:        map[string][]*Job{},
		onDepthChange: onDepthChange,
		depthState:    map[string]string{},
		wake:          make(chan struct{}, 1),
	}
	for _, name := range Names {
		q.queues[name] = []*Job{}
		q.depthState[name] = "info"
	}
	heap.Init(&q.delayed)
	return q
}

func (q *Queue) Put(job *Job) {
	if job.JobID == "" {
		job.JobID = jsonx.NewID("j")
	}
	if job.Attempt == 0 {
		job.Attempt = 1
	}
	if job.EnqueuedAt == 0 {
		job.EnqueuedAt = float64(time.Now().UnixNano()) / 1e9
	}
	q.mu.Lock()
	q.queues[job.Queue] = append(q.queues[job.Queue], job)
	depth := len(q.queues[job.Queue])
	q.mu.Unlock()
	q.signal()
	q.checkDepth(job.Queue, depth)
}

// signal wakes one blocked consumer without ever blocking the producer.
func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue) PutDelayed(job *Job, delaySeconds float64) {
	if delaySeconds < 0 {
		delaySeconds = 0
	}
	if job.JobID == "" {
		job.JobID = jsonx.NewID("j")
	}
	if job.Attempt == 0 {
		job.Attempt = 1
	}
	at := float64(time.Now().UnixNano())/1e9 + delaySeconds
	job.DelayedUntil = &at
	q.mu.Lock()
	q.counter++
	heap.Push(&q.delayed, &delayedItem{at: at, order: q.counter, job: job})
	q.mu.Unlock()
	q.signal()
}

func (q *Queue) promoteDelayed() {
	now := float64(time.Now().UnixNano()) / 1e9
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.delayed.Len() > 0 && q.delayed[0].at <= now {
		item := heap.Pop(&q.delayed).(*delayedItem)
		q.queues[item.job.Queue] = append(q.queues[item.job.Queue], item.job)
	}
}

// Get blocks up to timeout for a job on one queue.
func (q *Queue) Get(name string, timeout time.Duration) *Job {
	deadline := time.Now().Add(timeout)
	for {
		q.promoteDelayed()
		q.mu.Lock()
		var job *Job
		if len(q.queues[name]) > 0 {
			job = q.queues[name][0]
			q.queues[name] = q.queues[name][1:]
		}
		depth := len(q.queues[name])
		q.mu.Unlock()
		if job != nil {
			q.checkDepth(name, depth)
			return job
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		// Wait for a producer instead of polling every 20ms; the short cap still
		// promotes delayed jobs on time.
		if remaining > 250*time.Millisecond {
			remaining = 250 * time.Millisecond
		}
		timer := time.NewTimer(remaining)
		select {
		case <-q.wake:
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}
}

func (q *Queue) Depth(name string) int {
	q.promoteDelayed()
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queues[name])
}

func (q *Queue) TotalDepth() map[string]int {
	out := map[string]int{}
	for _, name := range Names {
		out[name] = q.Depth(name)
	}
	return out
}

func (q *Queue) checkDepth(name string, depth int) {
	thresholds, ok := DepthThresholds[name]
	if !ok {
		thresholds = [2]int{100, 500}
	}
	state := "info"
	if depth >= thresholds[1] {
		state = "critical"
	} else if depth >= thresholds[0] {
		state = "warning"
	}
	q.mu.Lock()
	previous := q.depthState[name]
	if state == previous {
		q.mu.Unlock()
		return
	}
	q.depthState[name] = state
	q.mu.Unlock()
	if q.onDepthChange != nil {
		threshold := thresholds[0]
		if state == "critical" {
			threshold = thresholds[1]
		}
		q.onDepthChange(name, depth, threshold)
	}
}
