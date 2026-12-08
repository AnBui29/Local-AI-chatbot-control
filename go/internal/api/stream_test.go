package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/store"
)

func readStream(t *testing.T, app *App, target string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
	done := make(chan struct{})
	go func() {
		_ = app.streamEvents(c)
		close(done)
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream handler did not stop after context cancel")
	}
	return rec.Body.String()
}

func TestStreamRejectsInvalidAndAheadCursors(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	bot := "b1"
	app.Hub.Publish("message.received", &bot, "info", map[string]any{"n": 1})

	for _, testCase := range []struct {
		target string
		code   string
	}{
		{"/api/events/stream?last_event_id=abc", "VALIDATION_CURSOR_INVALID"},
		{"/api/events/stream?last_event_id=-1", "VALIDATION_CURSOR_INVALID"},
		{"/api/events/stream?last_event_id=99", "CURSOR_AHEAD"},
	} {
		req := httptest.NewRequest(http.MethodGet, testCase.target, nil)
		rec := httptest.NewRecorder()
		c := &Ctx{App: app, W: rec, R: req, User: store.Row{"id": "u1", "role": "admin"}}
		apiErr := app.streamEvents(c)
		if apiErr == nil || apiErr.Spec.Code != testCase.code {
			t.Fatalf("%s: error = %#v", testCase.target, apiErr)
		}
		if rec.Code != http.StatusOK && rec.Body.Len() != 0 {
			t.Fatalf("%s: wrote a body before the error: %q", testCase.target, rec.Body.String())
		}
	}
}

func TestStreamFreshConnectionDoesNotReplayOldNotifications(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	bot := "b1"
	app.Hub.Publish("system.recovered", &bot, "info", map[string]any{"affected_bots": 1})

	body := readStream(t, app, "/api/events/stream")
	if !strings.Contains(body, "event: ready") {
		t.Fatalf("missing ready frame: %q", body)
	}
	if strings.Contains(body, "system.recovered") {
		t.Fatalf("fresh stream replayed old notification: %q", body)
	}
}

func TestStreamWithCursorReplaysRetainedEvent(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	bot := "b1"
	app.Hub.Publish("message.received", &bot, "info", map[string]any{"n": 1})

	body := readStream(t, app, "/api/events/stream?last_event_id=0")
	if strings.Contains(body, "cursor_gap") {
		t.Fatalf("unexpected gap: %q", body)
	}
	if !strings.Contains(body, `"event":"message.received"`) {
		t.Fatalf("cursor stream did not replay event: %q", body)
	}
}

func TestStreamCursorBeforeOldestRetainedReportsGap(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	for index := 0; index < 210; index++ {
		app.Hub.Publish("system.load", nil, "info", map[string]any{"n": index})
	}

	body := readStream(t, app, "/api/events/stream?last_event_id=1")
	if !strings.Contains(body, "event: cursor_gap") {
		t.Fatalf("missing cursor_gap: %q", body)
	}
	if strings.Contains(body, "event: ready") {
		t.Fatalf("gap stream sent ready instead of snapshot signal: %q", body)
	}
}

func TestStreamCursorBeforePrunedRetentionReportsGap(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	app.Hub.EnableJournal(app.DB)
	for index := 0; index < 12; index++ {
		app.Hub.Publish("system.load", nil, "info", map[string]any{"n": index})
	}
	if _, err := app.DB.PruneRealtimeEvents(0, 7); err != nil {
		t.Fatal(err)
	}

	body := readStream(t, app, "/api/events/stream?last_event_id=1")
	if !strings.Contains(body, "event: cursor_gap") {
		t.Fatalf("missing cursor_gap after prune: %q", body)
	}
	if !strings.Contains(body, `"oldest_event_id": 6`) {
		t.Fatalf("wrong oldest_event_id after prune: %q", body)
	}
}

func TestStreamAccepts100ConcurrentSockets(t *testing.T) {
	const streams = 100
	app, _, _ := newPluginTestApp(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{App: app, W: w, R: r, User: store.Row{"id": "u1", "role": "admin"}}
		_ = app.streamEvents(c)
	}))
	defer server.Close()

	client := &http.Client{Timeout: 15 * time.Second}
	errs := make(chan string, streams)
	var wg sync.WaitGroup
	started := time.Now()
	for index := 0; index < streams; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get(server.URL + "/api/events/stream")
			if err != nil {
				errs <- err.Error()
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- "status=" + resp.Status
				return
			}
			reader := bufio.NewReader(resp.Body)
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					errs <- "read ready: " + err.Error()
					return
				}
				if strings.Contains(line, "event: ready") {
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for message := range errs {
		t.Error(message)
	}
	elapsed := time.Since(started)
	if elapsed > 15*time.Second {
		t.Fatalf("opening %d SSE sockets took %s", streams, elapsed)
	}
	t.Logf("opened %d concurrent SSE sockets in %s", streams, elapsed)
}

// TestStreamCapsTotalConcurrentSockets verifies the global stream cap: up to
// realtime.MaxStreamsTotal sockets are accepted and the next one is refused
// with 429 (SSE_TOO_MANY_STREAMS). A simultaneous dial burst overflows the
// Windows listener backlog, so the test opens sockets one at a time.
func TestStreamCapsTotalConcurrentSockets(t *testing.T) {
	app, _, _ := newPluginTestApp(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{App: app, W: w, R: r, User: store.Row{"id": "u1", "role": "admin"}}
		if apiErr := app.streamEvents(c); apiErr != nil {
			writeError(w, apiErr)
		}
	}))
	defer server.Close()

	client := &http.Client{Timeout: 30 * time.Second}
	responses := make([]*http.Response, 0, realtime.MaxStreamsTotal)
	started := time.Now()
	for index := 0; index < realtime.MaxStreamsTotal; index++ {
		resp, err := client.Get(server.URL + "/api/events/stream")
		if err != nil {
			t.Fatalf("socket %d: %v", index, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("socket %d: status=%s", index, resp.Status)
		}
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				resp.Body.Close()
				t.Fatalf("socket %d read ready: %v", index, err)
			}
			if strings.Contains(line, "event: ready") {
				break
			}
		}
		responses = append(responses, resp)
		// Let the accept loop drain its backlog between dials.
		time.Sleep(500 * time.Microsecond)
	}

	// One more socket is over the global cap and must be refused.
	overflow, err := client.Get(server.URL + "/api/events/stream")
	if err != nil {
		t.Fatalf("overflow socket: %v", err)
	}
	overflow.Body.Close()
	if overflow.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("overflow status = %d, want 429", overflow.StatusCode)
	}

	for _, resp := range responses {
		resp.Body.Close()
	}
	elapsed := time.Since(started)
	if elapsed > 30*time.Second {
		t.Fatalf("opening %d SSE sockets took %s", realtime.MaxStreamsTotal, elapsed)
	}
	t.Logf("opened %d concurrent SSE sockets in %s; overflow refused with 429", realtime.MaxStreamsTotal, elapsed)
}
