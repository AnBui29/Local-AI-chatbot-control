package queue

import (
	"testing"
	"time"
)

func TestGetWakesOnPut(t *testing.T) {
	q := New(nil)
	result := make(chan *Job, 1)
	go func() {
		result <- q.Get(OutboundSend, 2*time.Second)
	}()
	time.Sleep(50 * time.Millisecond)
	q.Put(&Job{JobID: "j1", Queue: OutboundSend})
	select {
	case job := <-result:
		if job == nil || job.JobID != "j1" {
			t.Fatalf("job = %+v, want j1", job)
		}
	case <-time.After(time.Second):
		t.Fatal("Get did not wake up after Put")
	}
}

func TestGetWaitsForDelayedJob(t *testing.T) {
	q := New(nil)
	start := time.Now()
	q.PutDelayed(&Job{JobID: "j2", Queue: OutboundSend}, 0.2)
	job := q.Get(OutboundSend, 2*time.Second)
	if job == nil || job.JobID != "j2" {
		t.Fatalf("job = %+v, want j2", job)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("delayed job returned after %s, want >= ~200ms", elapsed)
	}
}

func TestGetTimesOut(t *testing.T) {
	q := New(nil)
	start := time.Now()
	if job := q.Get(OutboundSend, 100*time.Millisecond); job != nil {
		t.Fatalf("job = %+v, want nil on timeout", job)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Get took %s, want ~100ms", elapsed)
	}
}
