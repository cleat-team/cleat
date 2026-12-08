package main

// cleat#4513. GET /api/workflows/:id/promises/:promiseId[?wait=<ms>] reads one promise and, with wait, holds the request until the promise settles. What each test pins, and the wrong
// code that fails it:
//
//   - the read: a settled, a rejected and a pending promise come back with the list's shape; a promise of another run, or none, is a 404 and does not wait (a read that took the
//     missing-reads-as-pending answer of GetPromise would say 200 pending, and hold);
//   - the wait answers when the promise settles, not at the bound; and at the bound, with the promise still pending, it answers 200 pending (not a 409);
//   - a bad wait is a 400, and wait=0 does not hold;
//   - the cap is its own counter (neither kind of wait starves the other), and the slot comes back by every road;
//   - a client that leaves ends the wait;
//   - a pending promise on a settled run is answered after a short grace, with the run's status, and a run in its defer phase ("terminating") is waited on (READ: engine/query_state_version.go Unreachable);
//   - the new route shadows neither the list nor resolve/reject.
//
// No database: the store is a mockStore whose promise and run reads are scripted.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// promiseScript holds promises keyed (run, promise), as the real store's WHERE workflow_id = $1 AND promise_id = $2, and each run's status.
type promiseScript struct {
	mu       sync.Mutex
	promises map[[2]string]engine.PromiseInfo
	status   map[string]string // run -> status; absent means "running"
}

func newPromiseScript() *promiseScript {
	return &promiseScript{promises: map[[2]string]engine.PromiseInfo{}, status: map[string]string{}}
}

func (p *promiseScript) put(run string, info engine.PromiseInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.promises[[2]string{run, info.PromiseID}] = info
}

func (p *promiseScript) setRunStatus(run, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status[run] = status
}

func (p *promiseScript) settleAfter(d time.Duration, run, promiseID, status, result, errMsg string) *time.Timer {
	return time.AfterFunc(d, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		info := p.promises[[2]string{run, promiseID}]
		info.Status, info.Result, info.ErrorMsg = status, result, errMsg
		p.promises[[2]string{run, promiseID}] = info
	})
}

// server is an apiServer over the script. Runs wf-1 and wf-2 exist; the version reader answers every run as running unless the script says otherwise (an unscripted mockStore
// answers "no such run", which the wait would turn into a 404 at its first wake).
func (p *promiseScript) server() (*apiServer, *mockStore) {
	ms := existingWorkflow(&mockStore{})
	ms.listPromisesFn = func(_ context.Context, run string) ([]engine.PromiseInfo, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		var out []engine.PromiseInfo
		for k, v := range p.promises {
			if k[0] == run {
				out = append(out, v)
			}
		}
		return out, nil
	}
	ms.getPromiseFn = func(_ context.Context, run, pid string) (string, string, string, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		v, ok := p.promises[[2]string{run, pid}]
		if !ok {
			return "pending", "", "", nil // READ: engine/store_promises.go GetPromise does this for a row that does not exist
		}
		return v.Status, v.Result, v.ErrorMsg, nil
	}
	ms.readQueryStateVersionFn = func(_ context.Context, run string) (engine.QueryStateVersionInfo, bool, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		st := p.status[run]
		if st == "" {
			st = "running"
		}
		return engine.QueryStateVersionInfo{Status: st}, true, nil
	}
	return newTestAPIServer(ms), ms
}

func pending(id string) engine.PromiseInfo {
	return engine.PromiseInfo{PromiseID: id, PromiseName: "update:x", Status: "pending"}
}

func getPromiseCtx(ctx context.Context, api *apiServer, method, target string, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(ctx)
	api.handleWorkflows(rec, req)
	return rec
}

func getPromise(api *apiServer, target string) *httptest.ResponseRecorder {
	return getPromiseCtx(context.Background(), api, http.MethodGet, target, "")
}

// startWait runs a waiting GET in a goroutine; the returned func cancels it and waits for it to return, and is safe to call on every exit path.
func startWait(t *testing.T, api *apiServer, target string) (done chan *httptest.ResponseRecorder, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- getPromiseCtx(ctx, api, http.MethodGet, target, "")
	}()
	return done, func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Errorf("the wait on %s did not return within 5s of its context being cancelled", target)
		}
	}
}

func waitForWaiters(t *testing.T, api *apiServer, kind string, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got int64
		if kind == "promise" {
			got = api.promiseWaiters.Load()
		} else {
			got = api.stateVersionWaiters.Load()
		}
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d parked %s waits, there were %d after 5s", want, kind, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// assertParked fails when a wait that was meant to be holding has been answered: a 429 is answered at once, so a short look is enough to tell a parked wait from a refused one.
func assertParked(t *testing.T, kind string, done chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case rec := <-done:
		t.Fatalf("the %s wait that should be parked was answered %d %s", kind, rec.Code, rec.Body.String())
	case <-time.After(150 * time.Millisecond):
	}
}

func decodePromise(t *testing.T, rec *httptest.ResponseRecorder) engine.PromiseInfo {
	t.Helper()
	var p engine.PromiseInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("the body is not one PromiseInfo: %v: %s", err, rec.Body.String())
	}
	return p
}

func TestAPromiseIsReadAloneWithTheListsShape(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", engine.PromiseInfo{PromiseID: "p-ok", PromiseName: "update:a", Status: "resolved", Result: `"yes"`})
	sc.put("wf-1", engine.PromiseInfo{PromiseID: "p-no", PromiseName: "update:b", Status: "rejected", ErrorMsg: "handler said no"})
	sc.put("wf-1", pending("p-wait"))
	api, _ := sc.server()
	for _, want := range []engine.PromiseInfo{
		{PromiseID: "p-ok", PromiseName: "update:a", Status: "resolved", Result: `"yes"`},
		{PromiseID: "p-no", PromiseName: "update:b", Status: "rejected", ErrorMsg: "handler said no"},
		pending("p-wait"),
	} {
		rec := getPromise(api, "/api/workflows/wf-1/promises/"+want.PromiseID)
		if rec.Code != 200 {
			t.Fatalf("%s: answered %d, want 200: %s", want.PromiseID, rec.Code, rec.Body.String())
		}
		if got := decodePromise(t, rec); got != want {
			t.Errorf("%s: body %+v, want %+v (the list's element)", want.PromiseID, got, want)
		}
	}
	// A pending answer says what the run is doing; a settled one needs no such header.
	if rec := getPromise(api, "/api/workflows/wf-1/promises/p-wait"); rec.Header().Get("X-Run-Status") != "running" {
		t.Errorf("a pending read carried X-Run-Status %q, want running", rec.Header().Get("X-Run-Status"))
	}
	if rec := getPromise(api, "/api/workflows/wf-1/promises/p-ok"); rec.Header().Get("X-Run-Status") != "" {
		t.Errorf("a settled read carried X-Run-Status %q, want none", rec.Header().Get("X-Run-Status"))
	}
	// wait=0 never holds, and still says what the run is doing.
	sc.setRunStatus("wf-1", "done")
	start := time.Now()
	rec := getPromise(api, "/api/workflows/wf-1/promises/p-wait?wait=0")
	if rec.Code != 200 || decodePromise(t, rec).Status != "pending" || rec.Header().Get("X-Run-Status") != "done" || time.Since(start) > 500*time.Millisecond {
		t.Errorf("wait=0 on a pending promise of a done run: %d %s X-Run-Status=%q after %v, want an immediate 200 pending with done", rec.Code, rec.Body.String(), rec.Header().Get("X-Run-Status"), time.Since(start))
	}
}

func TestAPromiseOfAnotherRunOrNoPromiseIs404AndDoesNotWait(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, _ := sc.server()
	// wf-2 is a run that exists and holds no p-1: the same id string under another run.
	for _, target := range []string{
		"/api/workflows/wf-2/promises/p-1",
		"/api/workflows/wf-1/promises/nope",
		"/api/workflows/wf-1/promises/nope?wait=5000",
		"/api/workflows/wf-2/promises/p-1?wait=5000",
	} {
		start := time.Now()
		rec := getPromise(api, target)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such promise for this workflow") {
			t.Errorf("%s answered %d %s, want 404 no such promise for this workflow", target, rec.Code, rec.Body.String())
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s took %v: a promise that does not exist must be refused at once, not waited on", target, took)
		}
	}
}

func TestAWaitAnswersWhenThePromiseSettlesNotAtTheBound(t *testing.T) {
	for _, tc := range []struct{ name, status, result, errMsg string }{
		{"resolved", "resolved", `"done it"`, ""},
		{"rejected", "rejected", "", "the handler refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := newPromiseScript()
			sc.put("wf-1", pending("p-1"))
			api, _ := sc.server()
			timer := sc.settleAfter(300*time.Millisecond, "wf-1", "p-1", tc.status, tc.result, tc.errMsg)
			defer timer.Stop()
			start := time.Now()
			rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=5000")
			took := time.Since(start)
			if rec.Code != 200 {
				t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if got := decodePromise(t, rec); got.Status != tc.status || got.Result != tc.result || got.ErrorMsg != tc.errMsg {
				t.Errorf("body %+v, want status %s result %q error_msg %q", got, tc.status, tc.result, tc.errMsg)
			}
			if took < 250*time.Millisecond || took > 2*time.Second {
				t.Errorf("answered after %v, want about 300ms (settled at 300ms, polled at most every 100ms), far from the 5s bound", took)
			}
		})
	}
}

func TestAPromiseStillPendingAtTheBoundIsAnswered200Pending(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, _ := sc.server()
	start := time.Now()
	rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=1000")
	took := time.Since(start)
	if rec.Code != 200 || decodePromise(t, rec).Status != "pending" {
		t.Fatalf("answered %d %s, want 200 with status pending (pending is a state, not a failure)", rec.Code, rec.Body.String())
	}
	if took < time.Second || took >= 1600*time.Millisecond {
		t.Errorf("answered after %v, want in [1000ms, 1600ms): not before the bound, and not long after it (a doubled bound answers at about 2000ms)", took)
	}
}

func TestABadWaitIs400AndZeroDoesNotHold(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, _ := sc.server()
	for _, bad := range []string{"abc", "-1", "30001", "10s", "", "99999999999999", "1.5"} {
		rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait="+bad)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "0 to 30000") {
			t.Errorf("wait=%q answered %d %s, want 400 naming the range 0 to 30000", bad, rec.Code, rec.Body.String())
		}
	}
	for _, ok := range []string{"", "?wait=0"} {
		start := time.Now()
		rec := getPromise(api, "/api/workflows/wf-1/promises/p-1"+ok)
		if rec.Code != 200 || time.Since(start) > 500*time.Millisecond {
			t.Errorf("%q answered %d after %v, want an immediate 200", ok, rec.Code, time.Since(start))
		}
	}
}

func TestThePromiseWaitCapIsItsOwn(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, ms := sc.server()
	var vmu sync.Mutex
	version := int64(0)
	base := ms.readQueryStateVersionFn
	ms.readQueryStateVersionFn = func(ctx context.Context, run string) (engine.QueryStateVersionInfo, bool, error) {
		vmu.Lock()
		defer vmu.Unlock()
		info, found, err := base(ctx, run)
		info.Version = version
		return info, found, err
	}

	t.Run("third promise wait over a cap of 2 is 429", func(t *testing.T) {
		api.promiseWaiterCap = 2
		var stops []func()
		defer func() {
			for _, s := range stops {
				s()
			}
		}()
		for i := 0; i < 2; i++ {
			_, stop := startWait(t, api, "/api/workflows/wf-1/promises/p-1?wait=30000")
			stops = append(stops, stop)
		}
		waitForWaiters(t, api, "promise", 2)
		rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=30000")
		if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" || detailOf(t, rec) != "promise_waiters_exceeded" {
			t.Errorf("the third wait answered %d Retry-After %q %s, want 429, 1, promise_waiters_exceeded", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
		}
	})

	// With both caps at 1, a parked wait of one kind must not count against the other kind. The mutant that points both counters at one makes the second wait read 2 > 1.
	t.Run("a parked version wait does not fill the promise cap", func(t *testing.T) {
		api.promiseWaiterCap, api.stateVersionWaiterCap = 1, 1
		_, stopV := startWait(t, api, "/api/workflows/wf-1?min_state_version=5&wait_ms=30000")
		defer stopV()
		waitForWaiters(t, api, "version", 1)
		doneP, stopP := startWait(t, api, "/api/workflows/wf-1/promises/p-1?wait=30000")
		defer stopP()
		assertParked(t, "promise", doneP)
		waitForWaiters(t, api, "promise", 1)
	})
	t.Run("a parked promise wait does not fill the version cap", func(t *testing.T) {
		api.promiseWaiterCap, api.stateVersionWaiterCap = 1, 1
		_, stopP := startWait(t, api, "/api/workflows/wf-1/promises/p-1?wait=30000")
		defer stopP()
		waitForWaiters(t, api, "promise", 1)
		doneV, stopV := startWait(t, api, "/api/workflows/wf-1?min_state_version=5&wait_ms=30000")
		defer stopV()
		assertParked(t, "version", doneV)
		waitForWaiters(t, api, "version", 1)
	})
}

func TestAPromiseWaitSlotIsReturnedByEveryRoad(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, _ := sc.server()
	api.promiseWaiterCap = 1
	assertFree := func(road string) {
		t.Helper()
		if got := api.promiseWaiters.Load(); got != 0 {
			t.Fatalf("after a wait ended by %s the counter is %d, want 0", road, got)
		}
	}
	// By settling.
	timer := sc.settleAfter(100*time.Millisecond, "wf-1", "p-1", "resolved", `"x"`, "")
	if rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=5000"); rec.Code != 200 || decodePromise(t, rec).Status != "resolved" {
		t.Fatalf("settling road answered %d %s", rec.Code, rec.Body.String())
	}
	timer.Stop()
	assertFree("settling")
	// By the bound.
	sc.put("wf-1", pending("p-2"))
	if rec := getPromise(api, "/api/workflows/wf-1/promises/p-2?wait=100"); rec.Code != 200 || decodePromise(t, rec).Status != "pending" {
		t.Fatalf("bound road answered %d %s (a leaked slot answers 429)", rec.Code, rec.Body.String())
	}
	assertFree("the bound")
	// By the client leaving.
	_, stop := startWait(t, api, "/api/workflows/wf-1/promises/p-2?wait=30000")
	waitForWaiters(t, api, "promise", 1)
	stop()
	assertFree("the client leaving")
	// And a new wait is accepted.
	if rec := getPromise(api, "/api/workflows/wf-1/promises/p-2?wait=100"); rec.Code != 200 {
		t.Errorf("a wait after all three answered %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func TestAPromiseWaitEndsWhenTheClientLeaves(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, _ := sc.server()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/promises/p-1?wait=5000", nil).WithContext(ctx))
	}()
	waitForWaiters(t, api, "promise", 1)
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("the handler was still holding 1s after the client left; it must end at once, not at the 5s bound")
	}
	if rec.Body.Len() != 0 {
		t.Errorf("the handler wrote %q to a client that had gone", rec.Body.String())
	}
	if got := api.promiseWaiters.Load(); got != 0 {
		t.Errorf("the counter is %d after the client left, want 0", got)
	}
}

func TestAPendingPromiseOnASettledRunIsAnsweredAfterTheGrace(t *testing.T) {
	t.Run("done", func(t *testing.T) {
		sc := newPromiseScript()
		sc.put("wf-1", pending("p-1"))
		sc.setRunStatus("wf-1", "done")
		api, _ := sc.server()
		start := time.Now()
		rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=5000")
		took := time.Since(start)
		if rec.Code != 200 || decodePromise(t, rec).Status != "pending" || rec.Header().Get("X-Run-Status") != "done" {
			t.Fatalf("answered %d %s X-Run-Status %q, want 200 pending with done", rec.Code, rec.Body.String(), rec.Header().Get("X-Run-Status"))
		}
		if took < time.Second || took >= 2*time.Second {
			t.Errorf("answered after %v, want in [1s, 2s): the grace after the run is first seen settled, not the 5s bound and not at the first wake", took)
		}
	})
	t.Run("terminating", func(t *testing.T) {
		sc := newPromiseScript()
		sc.put("wf-1", pending("p-1"))
		sc.setRunStatus("wf-1", "terminating")
		api, _ := sc.server()
		start := time.Now()
		rec := getPromise(api, "/api/workflows/wf-1/promises/p-1?wait=2500")
		took := time.Since(start)
		if rec.Code != 200 || rec.Header().Get("X-Run-Status") != "terminating" {
			t.Fatalf("answered %d %s X-Run-Status %q, want 200 with terminating", rec.Code, rec.Body.String(), rec.Header().Get("X-Run-Status"))
		}
		if took < 2500*time.Millisecond || took >= 4*time.Second {
			t.Errorf("answered after %v, want the 2500ms bound: a run in its defer phase can still settle the promise, so it is waited on", took)
		}
	})
}

func TestTheSinglePromiseRouteShadowsNeitherTheListNorResolveOrReject(t *testing.T) {
	sc := newPromiseScript()
	sc.put("wf-1", pending("p-1"))
	api, ms := sc.server()
	var mu sync.Mutex
	var calls []string
	ms.resolvePromiseFn = func(_ context.Context, pid, result string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, "resolve:"+pid+":"+result)
		return nil
	}
	ms.rejectPromiseFn = func(_ context.Context, pid, msg string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, "reject:"+pid+":"+msg)
		return nil
	}
	if rec := getPromise(api, "/api/workflows/wf-1/promises"); rec.Code != 200 || !strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "[") {
		t.Errorf("the list answered %d %s, want a JSON array", rec.Code, rec.Body.String())
	}
	if rec := getPromiseCtx(context.Background(), api, http.MethodPost, "/api/workflows/wf-1/promises/p-1/resolve", `{"result":"ok"}`); rec.Code != 200 {
		t.Errorf("resolve answered %d %s", rec.Code, rec.Body.String())
	}
	if rec := getPromiseCtx(context.Background(), api, http.MethodPost, "/api/workflows/wf-1/promises/p-1/reject", `{"reason":"no"}`); rec.Code != 200 {
		t.Errorf("reject answered %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	got := strings.Join(calls, ",")
	mu.Unlock()
	if got != "resolve:p-1:ok,reject:p-1:no" {
		t.Errorf("the store saw %q, want resolve and reject to reach their handlers", got)
	}
	if rec := getPromiseCtx(context.Background(), api, http.MethodPost, "/api/workflows/wf-1/promises/p-1", `{}`); rec.Code != 404 || !strings.Contains(rec.Body.String(), "not found") {
		t.Errorf("POST to the single-promise path answered %d %s, want the 404 it always answered", rec.Code, rec.Body.String())
	}
}
