// Package outbox replays durable job hints written next to messages. The
// in-process queue stays the low-latency path; outbox recovery closes the
// crash window between a database commit and queue consumption.
package outbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/store"
)

// Dispatcher polls the outbox and re-enqueues pending jobs.
type Dispatcher struct {
	DB       *store.DB
	Queue    *queue.Queue
	Logger   *slog.Logger
	Handler  func(topic string, payload []byte) error
	Interval time.Duration
	stop     chan struct{}
	done     chan struct{}
	started  bool
}

// New creates a dispatcher; call Start to run it.
func New(db *store.DB, q *queue.Queue, logger *slog.Logger) *Dispatcher {
	return &Dispatcher{DB: db, Queue: q, Logger: logger, Interval: time.Second,
		stop: make(chan struct{}), done: make(chan struct{})}
}

// Start launches the polling loop until Stop or ctx cancellation.
func (d *Dispatcher) Start(ctx context.Context) {
	d.started = true
	go func() {
		defer close(d.done)
		ticker := time.NewTicker(d.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-d.stop:
				return
			case <-ticker.C:
				if count, err := d.RunOnce(); err != nil && d.Logger != nil {
					d.Logger.Warn("outbox.replay_failed", "error", err.Error())
				} else if count > 0 && d.Logger != nil {
					d.Logger.Info("outbox.replayed", "count", count)
				}
			}
		}
	}()
}

// Stop terminates the polling loop.
func (d *Dispatcher) Stop() {
	select {
	case <-d.stop:
	default:
		close(d.stop)
	}
	if d.started {
		<-d.done
	}
}

// RunOnce claims and enqueues one batch. It is exported so tests and the boot
// sequence can drain immediately after a crash.
func (d *Dispatcher) RunOnce() (int, error) {
	if d.DB == nil || d.Queue == nil {
		return 0, nil
	}
	if err := d.DB.OutboxReleaseExpired(); err != nil {
		return 0, err
	}
	rows, err := d.DB.OutboxClaim(50, 60*time.Second)
	if err != nil {
		return 0, err
	}
	replayed := 0
	for _, row := range rows {
		id := asString(row["id"])
		topic := asString(row["topic"])
		payload := []byte(asString(row["payload_json"]))
		if topic != "ai.reply" {
			if d.Handler == nil {
				_ = d.DB.OutboxRetry(id, time.Now().UTC().Add(5*time.Second))
				continue
			}
			if err := d.Handler(topic, payload); err != nil {
				if d.Logger != nil {
					d.Logger.Warn("outbox.handler_failed", "topic", topic, "outbox_id", id, "error", err.Error())
				}
				_ = d.DB.OutboxRetry(id, time.Now().UTC().Add(5*time.Second))
				continue
			}
			if err := d.DB.OutboxDone(id); err != nil {
				return replayed, err
			}
			replayed++
			continue
		}
		var job queue.Job
		if err := json.Unmarshal(payload, &job); err != nil {
			// A poisoned row must not block the queue forever.
			_ = d.DB.OutboxDone(id)
			continue
		}
		if job.Queue == "" {
			job.Queue = queue.AIReply
		}
		d.Queue.Put(&job)
		// AI jobs acknowledge the row themselves at the end of handle(); the
		// lease is the crash detector. Other topics run their handler above.
		replayed++
	}
	return replayed, nil
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}
