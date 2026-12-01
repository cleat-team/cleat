package main

// cleat#4552. `min_state_version=<n>` makes a read of a run wait until the run's published state is at least that new. What each case below pins, and the wrong version that fails it:
//
//   - reached at once: no waiting, one read of the version, and the state is read AFTER it (a version read after the state could be newer than the state it is reported beside);
//   - reached while waiting: answers as soon as the version is, not at the bound;
//   - not reached in time: 409 state_version_not_reached, carrying the version the run is at;
//   - the run is settled and below n: 409 state_version_unreachable AT ONCE, never after the bound; but a run still in its defer phase ("terminating") can still write, so it waits;
//   - no such run: 404; bad numbers: 400; wait_ms=0 reads once;
//   - too many waiters: 429 with Retry-After, and the slot comes back when a waiter leaves, by any road (answered, timed out, client gone).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// versionScript answers ReadQueryStateVersion from a script: call i gets steps[min(i, len-1)], and the calls are counted and ordered with the other store reads.
type versionScript struct {
	mu     sync.Mutex
	steps  []engine.QueryStateVersionInfo
	calls  int
	events []string
}

func (v *versionScript) read(_ context.Context, _ string) (engine.QueryStateVersionInfo, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	i := v.calls
	if i >= len(v.steps) {
		i = len(v.steps) - 1
	}
	v.calls++
	v.events = append(v.events, "version")
	return v.steps[i], true, nil
}

func (v *versionScript) note(e string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.events = append(v.events, e)
}

func (v *versionScript) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.calls
}

func running(version int64) engine.QueryStateVersionInfo {
	return engine.QueryStateVersionInfo{Version: version, Status: "running"}
}

// queryServer is an apiServer over a store whose ListQueryState and ReadQueryStateVersion are scripted.
func queryServer(sc *versionScript) *apiServer {
	ms := existingWorkflow(&mockStore{})
	ms.readQueryStateVersionFn = sc.read
	ms.listQueryStateFn = func(context.Context, string) (map[string]string, error) {
		sc.note("state")
		return map[string]string{"status": "in_review"}, nil
	}
	ms.getQueryStateFn = func(context.Context, string, string) (string, error) {
		sc.note("state")
		return "in_review", nil
	}
	return newTestAPIServer(ms)
}

func doQuery(api *apiServer, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	api.handleGetQueryState(rec, httptest.NewRequest(http.MethodGet, target, nil), "wf-1")
	return rec
}

func detailOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the body is not a JSON object: %v: %s", err, rec.Body.String())
	}
	d, _ := out["detail"].(string)
	return d
}

func TestAReadThatAsksForAVersionTheRunAlreadyHasAnswersAtOnceAndReadsTheStateAfterTheVersion(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(5)}}
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=3&wait_ms=5000")
	if rec.Code != 200 {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		State        map[string]string `json:"state"`
		StateVersion int64             `json:"state_version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.StateVersion != 5 || out.State["status"] != "in_review" {
		t.Errorf("body %s, want state_version 5 and the published state", rec.Body.String())
	}
	if got := rec.Header().Get("X-State-Version"); got != "5" {
		t.Errorf("X-State-Version = %q, want 5", got)
	}
	// The version is read BEFORE the state it is reported beside, and not read twice.
	if got := strings.Join(sc.events, ","); got != "version,state" {
		t.Errorf("store reads happened in the order %q, want version then state: a version read after the state can be newer than the state beside it", got)
	}
}

func TestAReadWithNoMinStateVersionReportsTheVersionBeforeTheStateAndDoesNotWait(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(2)}}
	start := time.Now()
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?key=status")
	if rec.Code != 200 || rec.Header().Get("X-State-Version") != "2" {
		t.Fatalf("answered %d with X-State-Version %q, want 200 and 2: %s", rec.Code, rec.Header().Get("X-State-Version"), rec.Body.String())
	}
	if got := strings.Join(sc.events, ","); got != "version,state" {
		t.Errorf("store reads happened in the order %q, want version then state", got)
	}
	if time.Since(start) > time.Second {
		t.Errorf("a read that asked for no version took %v", time.Since(start))
	}
}

func TestAWaitAnswersWhenTheVersionIsReachedNotWhenTheBoundPasses(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1), running(1), running(1), running(3)}}
	start := time.Now()
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=3&wait_ms=20000")
	took := time.Since(start)
	if rec.Code != 200 {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-State-Version") != "3" {
		t.Errorf("X-State-Version = %q, want 3", rec.Header().Get("X-State-Version"))
	}
	if took > 2*time.Second {
		t.Errorf("the wait took %v with a 20s bound: it must return when the version is reached, not when the bound passes", took)
	}
	if sc.count() != 4 {
		t.Errorf("the version was read %d times, want 4 (the immediate read and three polls)", sc.count())
	}
}

func TestAWaitThatEndsBelowTheVersionIs409NotReachedAndSaysWhereTheRunIs(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1)}}
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=9&wait_ms=80")
	if rec.Code != 409 || detailOf(t, rec) != "state_version_not_reached" {
		t.Fatalf("answered %d detail %q, want 409 state_version_not_reached: %s", rec.Code, detailOf(t, rec), rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["state_version"] != float64(1) {
		t.Errorf("the refusal carries state_version %v, want 1 (where the run is)", out["state_version"])
	}
}

func TestARunThatIsSettledBelowTheVersionIs409UnreachableAtOnce(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{{Version: 1, Status: "done"}}}
	start := time.Now()
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=2&wait_ms=30000")
	if rec.Code != 409 || detailOf(t, rec) != "state_version_unreachable" {
		t.Fatalf("answered %d detail %q, want 409 state_version_unreachable: %s", rec.Code, detailOf(t, rec), rec.Body.String())
	}
	if time.Since(start) > time.Second || sc.count() != 1 {
		t.Errorf("took %v and read %d times: a settled run below n must be refused at once, after one read", time.Since(start), sc.count())
	}
}

func TestARunThatSettlesDuringTheWaitIsRefusedAsUnreachableNotLeftToTimeOut(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1), running(1), {Version: 1, Status: "failed"}}}
	start := time.Now()
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=2&wait_ms=30000")
	if rec.Code != 409 || detailOf(t, rec) != "state_version_unreachable" {
		t.Fatalf("answered %d detail %q, want 409 state_version_unreachable: %s", rec.Code, detailOf(t, rec), rec.Body.String())
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v: it waited out the bound on a run that had already finished", time.Since(start))
	}
}

func TestARunInItsDeferPhaseCanStillWriteSoItIsWaitedOn(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{{Version: 1, Status: "terminating"}, {Version: 2, Status: "terminating"}}}
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=2&wait_ms=5000")
	if rec.Code != 200 {
		t.Fatalf("answered %d, want 200: a run that is terminating still runs its defers, and the final write of its state follows: %s", rec.Code, rec.Body.String())
	}
}

func TestAnUnknownRunOrABadNumberIsRefusedBeforeAnyWait(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1)}}
	api := queryServer(sc)
	for _, c := range []struct {
		name, query string
		want        int
	}{
		{"not a number", "min_state_version=abc", 400},
		{"negative", "min_state_version=-1", 400},
		{"wait_ms not a number", "min_state_version=1&wait_ms=soon", 400},
		{"wait_ms over the maximum", "min_state_version=2&wait_ms=30001", 400},
		{"wait_ms negative", "min_state_version=2&wait_ms=-5", 400},
	} {
		before := sc.count()
		rec := doQuery(api, "/api/workflows/wf-1/query?"+c.query)
		if rec.Code != c.want {
			t.Errorf("%s: answered %d, want %d: %s", c.name, rec.Code, c.want, rec.Body.String())
		}
		if sc.count() != before {
			t.Errorf("%s: the store was read for a request that was refused as malformed", c.name)
		}
	}

	ms := existingWorkflow(&mockStore{})
	ms.readQueryStateVersionFn = func(context.Context, string) (engine.QueryStateVersionInfo, bool, error) {
		return engine.QueryStateVersionInfo{}, false, nil
	}
	rec := doQuery(newTestAPIServer(ms), "/api/workflows/wf-1/query?min_state_version=1")
	if rec.Code != 404 {
		t.Errorf("a version asked of a run that is not there answered %d, want 404: %s", rec.Code, rec.Body.String())
	}
}

func TestAWaitOfZeroMillisecondsReadsOnceAndDoesNotWait(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1)}}
	start := time.Now()
	rec := doQuery(queryServer(sc), "/api/workflows/wf-1/query?min_state_version=2&wait_ms=0")
	if rec.Code != 409 || detailOf(t, rec) != "state_version_not_reached" {
		t.Fatalf("answered %d detail %q, want 409 state_version_not_reached", rec.Code, detailOf(t, rec))
	}
	if sc.count() != 1 || time.Since(start) > 500*time.Millisecond {
		t.Errorf("read %d times in %v, want one read and no wait", sc.count(), time.Since(start))
	}
}

func TestTheRunReadAndTheSingleKeyReadHonourTheSameWait(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(1)}}
	api := queryServer(sc)
	rec := httptest.NewRecorder()
	api.handleGetWorkflow(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1?min_state_version=4&wait_ms=60", nil), "wf-1")
	if rec.Code != 409 || detailOf(t, rec) != "state_version_not_reached" {
		t.Errorf("GET /api/workflows/:id answered %d detail %q, want 409 state_version_not_reached", rec.Code, detailOf(t, rec))
	}
	rec = httptest.NewRecorder()
	api.handleGetWorkflow(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1?key=status&min_state_version=4&wait_ms=60", nil), "wf-1")
	if rec.Code != 409 {
		t.Errorf("GET /api/workflows/:id?key= answered %d, want 409", rec.Code)
	}

	sc2 := &versionScript{steps: []engine.QueryStateVersionInfo{running(6)}}
	rec = httptest.NewRecorder()
	queryServer(sc2).handleGetWorkflow(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1?key=status&min_state_version=4", nil), "wf-1")
	if rec.Code != 200 || rec.Header().Get("X-State-Version") != "6" {
		t.Errorf("a reached single-key read answered %d with X-State-Version %q, want 200 and 6: %s", rec.Code, rec.Header().Get("X-State-Version"), rec.Body.String())
	}
}

func TestTheWorkflowBodyCarriesTheStateVersionTheStoreReturned(t *testing.T) {
	v := int64(4)
	ms := &mockStore{}
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, DefName: "wf", DefVersion: 1, Status: "running", StateVersion: &v}, nil
	}
	rec := httptest.NewRecorder()
	newTestAPIServer(ms).handleGetWorkflow(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1", nil), "wf-1")
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["state_version"] != float64(4) {
		t.Errorf("the run's body has state_version %v, want 4: %s", out["state_version"], rec.Body.String())
	}
	// A run that carries no version (a listing that did not ask for state) says nothing, rather than 0.
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, DefName: "wf", DefVersion: 1, Status: "running"}, nil
	}
	rec = httptest.NewRecorder()
	newTestAPIServer(ms).handleGetWorkflow(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1", nil), "wf-1")
	if strings.Contains(rec.Body.String(), "state_version") {
		t.Errorf("a run with no version reports one anyway: %s", rec.Body.String())
	}
}

// ---- the waiter cap ----

// parkedStore holds every ReadQueryStateVersion after the first until released, so waiters stay parked while the test counts them.
type parkedStore struct {
	release chan struct{}
	reads   atomic.Int64
}

func (p *parkedStore) read(ctx context.Context, _ string) (engine.QueryStateVersionInfo, bool, error) {
	p.reads.Add(1)
	select {
	case <-p.release:
		return running(9), true, nil
	default:
		return running(0), true, nil // below the version asked for, so the request goes on to wait
	}
}

func TestTooManyWaitersAreRefusedWith429AndTheSlotComesBackWhenAWaiterLeaves(t *testing.T) {
	p := &parkedStore{release: make(chan struct{})}
	ms := existingWorkflow(&mockStore{})
	ms.readQueryStateVersionFn = p.read
	api := newTestAPIServer(ms)
	api.stateVersionWaiterCap = 2

	var wg sync.WaitGroup
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- doQuery(api, "/api/workflows/wf-1/query?min_state_version=5&wait_ms=30000").Code
		}()
	}
	waitForCond(t, 5*time.Second, func() bool { return api.stateVersionWaiters.Load() == 2 })

	rec := doQuery(api, "/api/workflows/wf-1/query?min_state_version=5&wait_ms=30000")
	if rec.Code != 429 || detailOf(t, rec) != "state_version_waiters_exceeded" {
		t.Fatalf("the third waiter answered %d detail %q, want 429 state_version_waiters_exceeded: %s", rec.Code, detailOf(t, rec), rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 carries no Retry-After")
	}
	if got := api.stateVersionWaiters.Load(); got != 2 {
		t.Errorf("the refused request changed the waiter count to %d, want it left at 2", got)
	}

	close(p.release)
	wg.Wait()
	close(results)
	for code := range results {
		if code != 200 {
			t.Errorf("a parked waiter answered %d after the version was reached, want 200", code)
		}
	}
	if got := api.stateVersionWaiters.Load(); got != 0 {
		t.Errorf("after every waiter left the count is %d, want 0: a slot leaked", got)
	}
}

func TestAWaiterWhoseClientGoesAwayFreesItsSlotAndWritesNothing(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(0)}}
	api := queryServer(sc)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/query?min_state_version=5&wait_ms=30000", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); api.handleGetQueryState(rec, req, "wf-1") }()
	waitForCond(t, 5*time.Second, func() bool { return api.stateVersionWaiters.Load() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not return after its client went away")
	}
	if got := api.stateVersionWaiters.Load(); got != 0 {
		t.Errorf("the waiter count is %d after the client left, want 0", got)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("the handler wrote %q to a client that was gone", rec.Body.String())
	}
}

func TestATimedOutWaiterFreesItsSlot(t *testing.T) {
	sc := &versionScript{steps: []engine.QueryStateVersionInfo{running(0)}}
	api := queryServer(sc)
	_ = doQuery(api, "/api/workflows/wf-1/query?min_state_version=5&wait_ms=60")
	if got := api.stateVersionWaiters.Load(); got != 0 {
		t.Errorf("the waiter count is %d after a wait timed out, want 0", got)
	}
}
