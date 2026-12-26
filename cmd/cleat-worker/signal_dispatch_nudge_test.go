package main

// cleat#4507: a signal this worker's API accepted wakes this worker's idle dispatch loop, so a suspended signal wait is claimed then and not at the next rung of the idle ladder.
//
// handleSignal calls Worker.wakeIdleDispatch after the store accepted the signal (on the keyed tail and on the keyless one), and that puts one token on timerWakeCh, the channel the idle
// backoff in dispatchLoop already reads (cleat#4491). Three things must be true and each has its own test:
//
//  1. a signal the store accepted leaves a token (keyless, keyed, and a keyed replay);
//  2. a signal the handler refused leaves none (a status alone cannot tell a refusal from a success, so every row asserts the status AND the channel);
//  3. the token reaches the loop: a nudger nothing calls passes its own tests, and so does a call that reaches a channel nothing reads. Only the real dispatchLoop, driven through the
//     real handler, shows that a signal makes the idle loop poll again (the same pattern as TestAnIdleDispatchLoopPollsAgainWhenATimerWakeArrives, cleat#4506).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// tokenWaiting reports whether the channel holds a token, consuming it. A non-blocking receive: a nil channel is never ready.
func tokenWaiting(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// postSignalToNudge sends a signal through the real handler and returns the recorder. key is the Idempotency-Key header ("" sends none, which takes the keyless tail).
func postSignalToNudge(t *testing.T, api *apiServer, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/run-1/signal", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, req)
	return rec
}

const goodSignalBody = `{"signal_name":"approve","payload":"{}"}`

func TestASignalTheStoreAcceptedWakesTheIdleDispatchLoop(t *testing.T) {
	rows := []struct {
		name string
		key  string
		set  func(ms *mockStore)
	}{
		{"keyless", "", func(*mockStore) {}},
		{"keyed, first delivery", "k-1", func(ms *mockStore) {
			ms.deliverSignalIdempotentFn = func(context.Context, string, string, string, string) (bool, error) { return false, nil }
		}},
		// A replay is accepted too (the store absorbed it). It wakes the loop on purpose: it costs at most one empty claim, and refusing to would need a second branch to be wrong in.
		{"keyed, replay of a delivered signal", "k-1", func(ms *mockStore) {
			ms.deliverSignalIdempotentFn = func(context.Context, string, string, string, string) (bool, error) { return true, nil }
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ms := &mockStore{}
			row.set(ms)
			api := newTestAPIServer(ms)
			api.worker.timerWakeCh = make(chan struct{}, 1)
			rec := postSignalToNudge(t, api, goodSignalBody, row.key)
			if rec.Code != 200 {
				t.Fatalf("status %d, want 200 for a signal the store accepted; body %s", rec.Code, rec.Body.String())
			}
			if !tokenWaiting(api.worker.timerWakeCh) {
				t.Fatalf("the store accepted the signal and handleSignal answered 200, but nothing was put on timerWakeCh: the idle loop would still wait for its next rung (cleat#4507)")
			}
			if tokenWaiting(api.worker.timerWakeCh) {
				t.Errorf("one signal left more than one token")
			}
		})
	}
}

func TestASignalTheWorkerRefusedDoesNotWakeTheIdleDispatchLoop(t *testing.T) {
	notOpen := &engine.WorkflowNotOpenError{Status: "done"}
	boom := errors.New("store unavailable")
	rows := []struct {
		name string
		body string
		key  string
		want int
		set  func(api *apiServer, ms *mockStore)
	}{
		{"malformed JSON body", `{"signal_name":`, "", 400, func(*apiServer, *mockStore) {}},
		{"empty signal_name", `{"signal_name":"","payload":"{}"}`, "", 400, func(*apiServer, *mockStore) {}},
		{"signal auth on, nobody allowed", goodSignalBody, "", 403, func(api *apiServer, ms *mockStore) {
			on := true
			api.worker.requireSignalAuth = &on
			ms.getAllowedSignalCallersFn = func(context.Context, string) ([]string, error) { return []string{}, nil }
		}},
		{"signal auth check finds no such run", goodSignalBody, "", 404, func(api *apiServer, ms *mockStore) {
			on := true
			api.worker.requireSignalAuth = &on
			ms.getAllowedSignalCallersFn = func(context.Context, string) ([]string, error) { return nil, engine.ErrWorkflowNotFound }
		}},
		{"keyless, run not open", goodSignalBody, "", 409, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalFn = func(context.Context, string, string, string) error { return notOpen }
		}},
		{"keyless, no such run", goodSignalBody, "", 404, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalFn = func(context.Context, string, string, string) error { return engine.ErrWorkflowNotFound }
		}},
		{"keyless, store error", goodSignalBody, "", 500, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalFn = func(context.Context, string, string, string) error { return boom }
		}},
		{"keyed, run not open", goodSignalBody, "k-1", 409, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalIdempotentFn = func(context.Context, string, string, string, string) (bool, error) { return false, notOpen }
		}},
		{"keyed, no such run", goodSignalBody, "k-1", 404, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalIdempotentFn = func(context.Context, string, string, string, string) (bool, error) {
				return false, engine.ErrWorkflowNotFound
			}
		}},
		{"keyed, store error", goodSignalBody, "k-1", 500, func(_ *apiServer, ms *mockStore) {
			ms.deliverSignalIdempotentFn = func(context.Context, string, string, string, string) (bool, error) { return false, boom }
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ms := &mockStore{}
			api := newTestAPIServer(ms)
			api.worker.timerWakeCh = make(chan struct{}, 1)
			row.set(api, ms)
			rec := postSignalToNudge(t, api, row.body, row.key)
			if rec.Code != row.want {
				t.Fatalf("status %d, want %d; body %s (a refusal row that does not reach its refusal tests nothing)", rec.Code, row.want, rec.Body.String())
			}
			if tokenWaiting(api.worker.timerWakeCh) {
				t.Errorf("a signal answered %d left a token on timerWakeCh: a refused signal woke the idle loop", rec.Code)
			}
		})
	}
}

func TestASignalWithNoWakeChannelDoesNotBlockOrPanic(t *testing.T) {
	t.Run("no channel", func(t *testing.T) {
		api := newTestAPIServer(&mockStore{})
		api.worker.timerWakeCh = nil
		start := time.Now()
		rec := postSignalToNudge(t, api, goodSignalBody, "")
		if rec.Code != 200 || time.Since(start) > time.Second {
			t.Fatalf("status %d after %v, want 200 within 1 s with no wake channel", rec.Code, time.Since(start))
		}
	})
	t.Run("a token is already waiting", func(t *testing.T) {
		api := newTestAPIServer(&mockStore{})
		api.worker.timerWakeCh = make(chan struct{}, 1)
		api.worker.timerWakeCh <- struct{}{}
		start := time.Now()
		rec := postSignalToNudge(t, api, goodSignalBody, "")
		if rec.Code != 200 || time.Since(start) > time.Second {
			t.Fatalf("status %d after %v, want 200 within 1 s with the channel full", rec.Code, time.Since(start))
		}
		if !tokenWaiting(api.worker.timerWakeCh) || tokenWaiting(api.worker.timerWakeCh) {
			t.Errorf("a full channel must stay at exactly one token: the loop polls once for both")
		}
	})
	t.Run("a nil Worker", func(t *testing.T) {
		// Not reachable through handleSignal, which reads s.worker first; the check is for a future call site, and is exercised directly.
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("wakeIdleDispatch on a nil Worker panicked: %v", r)
			}
		}()
		(*Worker)(nil).wakeIdleDispatch()
	})
}

// The wiring test. The real dispatchLoop runs with a one-hour poll, so nothing but a wake can end its first sleep, and the signal goes through the real handler on the SAME Worker. Every field
// the loop reads is set before it starts (a write after the start races the loop's read, and -race would report that as an unrelated failure).
func TestAnIdleDispatchLoopPollsAgainWhenAWorkerAcceptsASignal(t *testing.T) {
	var claims atomic.Int64
	var refuse atomic.Bool
	ms := &mockStore{}
	ms.claimStickyWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) {
		claims.Add(1)
		return nil, nil
	}
	ms.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
	ms.countRunnableWorkflowsFn = func(context.Context) (int, error) { return 0, nil }
	ms.deliverSignalFn = func(context.Context, string, string, string) error {
		if refuse.Load() {
			return errors.New("store unavailable")
		}
		return nil
	}

	api := newTestAPIServer(ms)
	w := api.worker
	w.pollInterval = time.Hour
	w.timerWakeCh = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	w.ctx = ctx
	w.cancel = cancel

	done := make(chan struct{})
	w.wg.Add(1)
	go func() { w.dispatchLoop(); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor := func(want int64, within time.Duration) bool {
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if claims.Load() >= want {
				return true
			}
			time.Sleep(2 * time.Millisecond)
		}
		return claims.Load() >= want
	}
	if !waitFor(1, 5*time.Second) {
		t.Fatal("the loop never made its first claim")
	}
	// The control: with a one-hour poll and no wake the loop is asleep, so no second claim arrives. Without it, "a second claim arrived" could be a loop that polls on its own.
	if waitFor(2, 300*time.Millisecond) {
		t.Fatal("the loop claimed again with no signal and a one-hour poll: this test does not isolate the signal's wake")
	}
	// A refused signal must not wake it either: the same wiring, the other side of the success line.
	refuse.Store(true)
	if rec := postSignalToNudge(t, api, goodSignalBody, ""); rec.Code != 500 {
		t.Fatalf("the refused signal answered %d, want 500", rec.Code)
	}
	if waitFor(2, 300*time.Millisecond) {
		t.Fatal("a signal the store refused made the idle loop poll again")
	}
	refuse.Store(false)
	if rec := postSignalToNudge(t, api, goodSignalBody, ""); rec.Code != 200 {
		t.Fatalf("the accepted signal answered %d, want 200", rec.Code)
	}
	if !waitFor(2, 5*time.Second) {
		t.Fatal("the idle loop did not poll when this worker accepted a signal: handleSignal does not reach the loop's wake channel, so a suspended signal wait waits for the next rung of the ladder (cleat#4507)")
	}
}

// checkUnsuccessfulSignalHints sends requests to a held run's worker through
// fake receipt stores. The caller checks the read count before actual delivery.
func checkUnsuccessfulSignalHints(t *testing.T, holder *Worker, id string) {
	t.Helper()
	for _, row := range []struct {
		name   string
		store  engine.WorkflowStore
		key    string
		status int
	}{
		{"replayed receipt with a recipient", &receiptStore{
			mockStore: &mockStore{}, receipt: engine.SignalReceipt{Replay: true, DeliveredTo: id},
		}, "used-key", http.StatusOK},
		{"receipt without a recipient", &receiptStore{
			mockStore: &mockStore{}, receipt: engine.SignalReceipt{SignalID: 42},
		}, "", http.StatusOK},
		{"refused delivery", &mockStore{
			deliverSignalFn: func(context.Context, string, string, string) error {
				return &engine.WorkflowNotOpenError{Status: "done"}
			},
		}, "", http.StatusConflict},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/workflows/"+id+"/signal", strings.NewReader(goodSignalBody))
		if row.key != "" {
			req.Header.Set("Idempotency-Key", row.key)
		}
		api := &apiServer{store: row.store, worker: holder, maxBodySize: 1 << 20}
		rec := httptest.NewRecorder()
		api.handleWorkflows(rec, req)
		if rec.Code != row.status {
			t.Fatalf("%s returned %d, want %d: %s", row.name, rec.Code, row.status, rec.Body)
		}
	}
}
