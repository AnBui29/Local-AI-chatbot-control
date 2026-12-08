package realtime

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestFanoutLoad100And1000Users is the local T24 baseline for the in-memory
// fanout only. It does not open SSE sockets or measure browser/network latency;
// it proves that 100 and 1.000 subscribers each receive every frame without a
// slow drop at the documented 20 events/s burst.
func TestFanoutLoad100And1000Users(t *testing.T) {
	for _, users := range []int{100, 1000} {
		t.Run(fmt.Sprintf("%d_users", users), func(t *testing.T) {
			const events = 20
			hub := NewHub(nil)
			subs := make([]*Subscriber, 0, users)
			for index := 0; index < users; index++ {
				subs = append(subs, hub.Subscribe(fmt.Sprintf("u%d", index), false))
			}

			started := time.Now()
			for index := 0; index < events; index++ {
				hub.Publish("system.load", nil, "info", map[string]any{"n": index})
			}
			publishElapsed := time.Since(started)

			var wg sync.WaitGroup
			errs := make(chan string, users)
			for _, sub := range subs {
				wg.Add(1)
				go func(sub *Subscriber) {
					defer wg.Done()
					last := 0
					for index := 0; index < events; index++ {
						select {
						case msg := <-sub.Events():
							if msg.ID <= last {
								errs <- fmt.Sprintf("non-monotonic id %d after %d", msg.ID, last)
								return
							}
							last = msg.ID
						case <-time.After(5 * time.Second):
							errs <- "timed out waiting for an event"
							return
						}
					}
				}(sub)
			}
			wg.Wait()
			close(errs)
			for message := range errs {
				t.Error(message)
			}
			if drops := hub.SlowDrops(); drops != 0 {
				t.Fatalf("slow drops = %d, want 0", drops)
			}
			if publishElapsed > 2*time.Second {
				t.Fatalf("fanout to %d users took %s", users, publishElapsed)
			}
			t.Logf("users=%d events=%d publish=%s total=%s", users, events,
				publishElapsed, time.Since(started))
			for _, sub := range subs {
				sub.Close()
			}
		})
	}
}
