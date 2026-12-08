package botmanager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestEnsureRunningChecksHealthInParallel covers TS-N4: EnsureRunning used to
// take startMu before the health check, so every bot start waited for the
// previous one even when GOWA was already up. The barrier below only completes
// when all callers are inside the health check at the same time.
func TestEnsureRunningChecksHealthInParallel(t *testing.T) {
	var inflight int32
	var peak int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&inflight, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if current <= old || atomic.CompareAndSwapInt32(&peak, old, current) {
				break
			}
		}
		<-release
		atomic.AddInt32(&inflight, -1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	gowa := &GOWAServer{baseURL: server.URL, client: &http.Client{Timeout: 5 * time.Second}}

	const callers = 8
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for index := 0; index < callers; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !gowa.EnsureRunning(0) {
				errs <- fmt.Errorf("EnsureRunning returned false while /health is healthy")
			}
		}()
	}

	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&peak) < callers && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := atomic.LoadInt32(&peak); got < callers {
		t.Fatalf("max concurrent health checks = %d, want %d: starts are serialized by startMu", got, callers)
	}
}
