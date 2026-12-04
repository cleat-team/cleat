package main

// cleat#4553, slice 4: `wait` on GET /api/workflows/changes, and the waiter cap, driven through the real route table with a
// concurrency-safe store double.
//
// No database here: the double scripts the page, so these tests pin the HTTP behaviour (when a wait answers, what the bound
// answers, the cap, the slot's roads, the validation) and not the store's read. The four tests that need a real read are in
// the_change_feed_wait_answers_on_a_real_database_test.go.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// feedWaitStore is the concurrency-safe double for the wait tests. feedStore (the slice-2 route harness) is single-goroutine
// by assumption: it appends to reads and reads its readFn with no lock, and `test-go commands` runs this package with -race
// (ci.yml:3635/3648). The wait tests park poll goroutines and flip the page from the test goroutine, so this double keeps its
// own state behind one mutex and never touches the embedded feedStore's reads slice or readFn.
//
// The empty page's `next` is DELIBERATELY different from the cursor the tests start from (XID 8 against a start of XID 7):
// that is what lets a test tell "every poll re-read the original cursor" from "a poll advanced to the page's next".
type feedWaitStore struct {
	*feedStore // embeds *mockStore: the promise and state-version routes work against it too
	mu         sync.Mutex
	flipped    bool
	row        engine.ChangeFeedPage
	reads      []engine.ChangeFeedRead // this double's OWN recorder, behind the mutex
	calls      int                     // ReadChanges invocations, behind the mutex
}

func (f *feedWaitStore) ReadChanges(_ context.Context, req engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, req)
	f.calls++
	if f.flipped {
		return f.row, nil
	}
	return engine.ChangeFeedPage{Next: engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 8}}}, nil
}

func (f *feedWaitStore) flipTo(p engine.ChangeFeedPage) {
	f.mu.Lock()
	f.flipped = true
	f.row = p
	f.mu.Unlock()
}

func (f *feedWaitStore) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *feedWaitStore) recordedReads() []engine.ChangeFeedRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]engine.ChangeFeedRead(nil), f.reads...)
}

func publicFeedWaitStore() *feedWaitStore {
	return &feedWaitStore{feedStore: publicFeedStore()}
}

// fixedStoreFactory hands the same store to every tenant and records nothing. fakeStoreFactory (tenant_isolation_test.go)
// appends to an unlocked slice in OpenStore, which races when two parked requests share one factory -- and these tests
// park requests, under the -race leg of `test-go commands` (ci.yml:3635/3648). A wait test that parks uses this instead.
type fixedStoreFactory struct{ st engine.WorkflowStore }

func (f fixedStoreFactory) OpenStore(context.Context, string, ...string) (engine.WorkflowStore, io.Closer, error) {
	return f.st, nopCloser{}, nil
}
func (f fixedStoreFactory) DriverName() string      { return "fake" }
func (f fixedStoreFactory) Dialect() engine.Dialect { return engine.DialectPostgres }

// newFeedWaitAPI is newFeedAPI with the race-free factory, for any test that parks a request.
func newFeedWaitAPI(st *feedWaitStore) *apiServer {
	return &apiServer{store: st, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20, factory: fixedStoreFactory{st: st}}
}

// getChangesRec is getChanges with the recorder, for an assertion on a response header (the 429's Retry-After).
func getChangesRec(t *testing.T, api *apiServer, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := registerRoutes(http.NewServeMux(), api)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	ctx := auth.WithTenantID(req.Context(), exposureTestTenant)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// startFeedWait runs a waiting GET /api/workflows/changes in a goroutine; the returned func cancels it and waits for it to
// return, and is safe to call on every exit path.
func startFeedWait(t *testing.T, api *apiServer, target string) (done chan *httptest.ResponseRecorder, stop func()) {
	t.Helper()
	mux := registerRoutes(http.NewServeMux(), api)
	ctx, cancel := context.WithCancel(context.Background())
	ctx = auth.WithTenantID(ctx, exposureTestTenant)
	done = make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		done <- rec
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

// waitForChangeFeedWaiters spins on the counter with a deadline; it never sleeps to "let it settle".
func waitForChangeFeedWaiters(t *testing.T, api *apiServer, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := api.changeFeedWaiters.Load(); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d parked change feed waits, there were %d after 5s", want, api.changeFeedWaiters.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForFeedReads spins until the double has been read at least n times, with a deadline; it never sleeps to "let it settle".
// The commit half uses it to require at least one EMPTY poll before the row arrives, which is the state a cursor-advancing
// mutant corrupts: the row is planted only after an empty poll has happened, so the mutant's advance is guaranteed to run.
func waitForFeedReads(t *testing.T, fw *feedWaitStore, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := fw.readCount(); got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d reads of the store, there were %d after 5s", n, fw.readCount())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// feedCursor is the cursor the tests start a wait from. Its XID (7) differs from the double's empty-page next (8) on purpose.
func feedCursor(t *testing.T) string {
	t.Helper()
	return encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 7}}, exposureTestTenant.String(), "wfd")
}

func feedDetail(t *testing.T, body string) string {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("the body %q is not a JSON object: %v", body, err)
	}
	return got["detail"]
}

// TestAChangeFeedWaitAnswersAsSoonAsAChangeCommits is test (a)'s commit half. The waiter parks on an empty page, the row
// arrives only after the park is confirmed, and the answer carries it.
//
// It also asserts the property that no poll may advance its cursor: every poll's After must equal the first read's After.
// That, and not "the row came back", is what a cursor-advancing mutant breaks -- a double that ignores After returns the row
// whatever the cursor says, so only the recorded requests can catch it.
func TestAChangeFeedWaitAnswersAsSoonAsAChangeCommits(t *testing.T) {
	fw := publicFeedWaitStore()
	api := newFeedWaitAPI(fw)
	done, stop := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
	defer stop()
	waitForChangeFeedWaiters(t, api, 1) // the first read has happened and found nothing
	waitForFeedReads(t, fw, 2)          // and at least one empty poll has run, so a cursor advance would have happened here

	fw.flipTo(engine.ChangeFeedPage{
		Rows: []engine.ChangeFeedRow{{RunID: "r-late", ChangeSeq: 9, Kind: "created", ChangedAt: time.Now()}},
		Next: engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 20, Seq: 1}},
	})

	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("the wait answered %d %s, want 200 with the row", rec.Code, rec.Body.String())
		}
		var body struct {
			Changes []struct {
				RunID string `json:"run_id"`
			} `json:"changes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Changes) != 1 || body.Changes[0].RunID != "r-late" {
			t.Fatalf("the wait answered %s, want one change for r-late", rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("the wait did not answer within 2s of a change (r-late) committing; it was still waiting for a row")
	}

	reads := fw.recordedReads()
	if len(reads) < 2 {
		t.Fatalf("the store was read %d times, want at least the first read and one poll", len(reads))
	}
	for i, rd := range reads {
		if rd.After == nil || reads[0].After == nil || *rd.After != *reads[0].After {
			t.Fatalf("read %d carried cursor %+v, want every poll to re-read the original cursor %+v (a poll that advances its cursor can skip a change)",
				i, rd.After, reads[0].After)
		}
	}
}

// TestAChangeFeedWaitWithNoChangeAnswersTheEmptyPageAtTheBound is test (a)'s bound half: 200 with an empty page, the last
// read's `next`, and two independent discriminators against an answer at the first poll.
func TestAChangeFeedWaitWithNoChangeAnswersTheEmptyPageAtTheBound(t *testing.T) {
	fw := publicFeedWaitStore()
	api := newFeedWaitAPI(fw)
	start := time.Now()
	code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=200")
	took := time.Since(start)
	if code != http.StatusOK {
		t.Fatalf("%d %s, want 200 with an empty page", code, body)
	}
	var page struct {
		Changes []json.RawMessage `json:"changes"`
		Next    string            `json:"next"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("%s (%v)", body, err)
	}
	if len(page.Changes) != 0 {
		t.Errorf("the bound answer carried %d changes, want an empty page", len(page.Changes))
	}
	if took < 150*time.Millisecond {
		t.Errorf("answered after %v, want no earlier than the bound (~200ms): a first-poll answer is the mutant", took)
	}
	if got := fw.readCount(); got < 2 {
		t.Errorf("the store was read %d times, want the first read plus at least one poll: an answer at the first read is 1", got)
	}
	got, err := decodeChangeFeedCursor(page.Next, exposureTestTenant.String(), "wfd")
	want := engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 8}}
	if err != nil || got != want {
		t.Errorf("next decodes to %+v (%v), want exactly the cursor the last read issued %+v", got, err, want)
	}
	for i, rd := range fw.recordedReads() {
		if rd.After == nil || *rd.After != (engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 7}}) {
			t.Fatalf("read %d carried cursor %+v, want the original cursor on every poll", i, rd.After)
		}
	}
}

// TestTheChangeFeedWaitCapIsItsOwn is test (d): the cap, the freed slot, and that a slot is taken only by a request that will
// hold. Each sub-test has its own apiServer, because the counter is the point and sub-tests must not inherit each other's state.
func TestTheChangeFeedWaitCapIsItsOwn(t *testing.T) {
	t.Run("third feed wait over a cap of 2 is 429", func(t *testing.T) {
		fw := publicFeedWaitStore()
		api := newFeedWaitAPI(fw)
		api.changeFeedWaiterCap = 2
		var stops []func()
		defer func() {
			for _, s := range stops {
				s()
			}
		}()
		var dones []chan *httptest.ResponseRecorder
		for i := 0; i < 2; i++ {
			done, stop := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
			dones = append(dones, done)
			stops = append(stops, stop)
		}
		waitForChangeFeedWaiters(t, api, 2)

		start := time.Now()
		rec := getChangesRec(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		if rec.Code != http.StatusTooManyRequests || feedDetail(t, rec.Body.String()) != "change_feed_waiters_exceeded" {
			t.Errorf("the third wait answered %d %s, want 429 with detail change_feed_waiters_exceeded", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Retry-After"); got != "1" {
			t.Errorf("the 429 carried Retry-After %q, want \"1\": a refused waiter has to be told how long to wait", got)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("the 429 took %v: the cap must answer at once, not hold", elapsed)
		}

		fw.flipTo(engine.ChangeFeedPage{
			Rows: []engine.ChangeFeedRow{{RunID: "r-cap", ChangeSeq: 1, Kind: "created", ChangedAt: time.Now()}},
			Next: engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 20, Seq: 1}},
		})
		for i, done := range dones {
			select {
			case rec := <-done:
				if rec.Code != http.StatusOK || !jsonHasRun(t, rec.Body.Bytes(), "r-cap") {
					t.Errorf("parked waiter %d answered %d %s, want 200 with r-cap: the first N must all be served", i, rec.Code, rec.Body.String())
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("parked waiter %d was not served within 2s of a change arriving", i)
			}
		}
	})

	t.Run("a waiter whose client leaves frees its slot", func(t *testing.T) {
		fw := publicFeedWaitStore()
		api := newFeedWaitAPI(fw)
		api.changeFeedWaiterCap = 2
		var stops []func()
		defer func() {
			for _, s := range stops {
				s()
			}
		}()
		for i := 0; i < 2; i++ {
			_, stop := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
			stops = append(stops, stop)
		}
		waitForChangeFeedWaiters(t, api, 2)

		stops[0]() // the client leaves: the handler returns and its deferred release runs
		waitForChangeFeedWaiters(t, api, 1)

		done, stop := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		stops = append(stops, stop)
		waitForChangeFeedWaiters(t, api, 2) // admitted and parked, not a 429
		select {
		case rec := <-done:
			t.Fatalf("the request admitted into the freed slot answered %d %s, want it parked", rec.Code, rec.Body.String())
		case <-time.After(150 * time.Millisecond):
		}
	})

	t.Run("the slot is taken only after the first read finds nothing", func(t *testing.T) {
		fw := publicFeedWaitStore()
		api := newFeedWaitAPI(fw)
		api.changeFeedWaiterCap = 2
		var stops []func()
		defer func() {
			for _, s := range stops {
				s()
			}
		}()
		for i := 0; i < 2; i++ {
			_, stop := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
			stops = append(stops, stop)
		}
		waitForChangeFeedWaiters(t, api, 2)

		// wait=0 reads once and answers at once, taking no slot.
		if code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=0"); code != http.StatusOK {
			t.Errorf("wait=0 answered %d %s, want 200: an immediate read takes no slot", code, body)
		}
		// after=latest never waits, so a full cap does not refuse it.
		if code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest&wait=30000"); code != http.StatusOK {
			t.Errorf("after=latest&wait=30000 answered %d %s, want 200 at once: latest never waits and takes no slot", code, body)
		}
		if got := api.changeFeedWaiters.Load(); got != 2 {
			t.Errorf("the counter is %d after two no-slot answers, want 2 (unchanged)", got)
		}
	})
}

// jsonHasRun reports whether the `changes` array names runID.
func jsonHasRun(t *testing.T, body []byte, runID string) bool {
	t.Helper()
	var page struct {
		Changes []struct {
			RunID string `json:"run_id"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return false
	}
	for _, c := range page.Changes {
		if c.RunID == runID {
			return true
		}
	}
	return false
}

// TestABadChangeFeedWaitIs400AndLatestNeverWaits is test (f)'s validation half, on the plain feedStore with no parked case:
// a park would append to feedStore.reads from a poll goroutine and race the read-count assertions.
func TestABadChangeFeedWaitIs400AndLatestNeverWaits(t *testing.T) {
	fs := publicFeedStore()
	api := newFeedAPI(fs)
	for _, bad := range []string{"abc", "-1", "30001", "10s", "", "99999999999999", "1.5"} {
		code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest&wait="+bad)
		if code != http.StatusBadRequest || !jsonHasString(t, body, "0 to 30000") {
			t.Errorf("wait=%q answered %d %s, want 400 naming the range 0 to 30000", bad, code, body)
		}
	}
	if len(fs.reads) != 0 || api.changeFeedWaiters.Load() != 0 {
		t.Errorf("a refused wait reached the store %d times and parked %d", len(fs.reads), api.changeFeedWaiters.Load())
	}

	fs.reads = nil
	start := time.Now()
	code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest&wait=5000")
	if code != http.StatusOK || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("after=latest&wait=5000 answered %d after %v %s, want an immediate 200", code, time.Since(start), body)
	}
	if len(fs.reads) != 1 || fs.reads[0].Latest != true || fs.reads[0].After != nil {
		t.Errorf("the store saw %+v, want exactly one Latest read with no cursor", fs.reads)
	}
	if got := api.changeFeedWaiters.Load(); got != 0 {
		t.Errorf("after=latest took a slot: the counter is %d, want 0", got)
	}
}

func jsonHasString(t *testing.T, body, want string) bool {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return false
	}
	for _, v := range got {
		if strings.Contains(v, want) {
			return true
		}
	}
	return false
}

// TestAChangeFeedWaitTakesNoPromiseOrStateVersionSlot is (f)'s isolation half: a parked feed wait must not count against
// the promise or the state-version cap, nor they against it.
//
// The embedded mockStore is wired BEFORE parking: storeServing sets neither listPromisesFn nor readQueryStateVersionFn, so
// the promise route would 404 from findPromise and the state route 404 from awaitStateVersion -- neither parks, and a
// never-parking fixture proves nothing.
func TestAChangeFeedWaitTakesNoPromiseOrStateVersionSlot(t *testing.T) {
	newAPI := func(t *testing.T) (*apiServer, *feedWaitStore) {
		t.Helper()
		fw := publicFeedWaitStore()
		pendingPromise := engine.PromiseInfo{PromiseID: "p-1", PromiseName: "update:x", Status: "pending"}
		fw.listPromisesFn = func(context.Context, string) ([]engine.PromiseInfo, error) {
			return []engine.PromiseInfo{pendingPromise}, nil
		}
		fw.getPromiseFn = func(context.Context, string, string) (string, string, string, error) {
			return "pending", "", "", nil
		}
		fw.readQueryStateVersionFn = func(context.Context, string) (engine.QueryStateVersionInfo, bool, error) {
			// found, below the version asked for, and a status Unreachable() says is not settled (READ: engine/query_state_version.go Unreachable is isSettledStatus).
			return engine.QueryStateVersionInfo{Version: 1, Status: "running"}, true, nil
		}
		api := newFeedWaitAPI(fw)
		api.changeFeedWaiterCap, api.promiseWaiterCap, api.stateVersionWaiterCap = 1, 1, 1
		return api, fw
	}

	t.Run("a parked feed wait does not fill the promise cap", func(t *testing.T) {
		api, _ := newAPI(t)
		_, stopFeed := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		defer stopFeed()
		waitForChangeFeedWaiters(t, api, 1)
		doneP, stopP := startWait(t, api, "/api/workflows/wf-1/promises/p-1?wait=30000")
		defer stopP()
		assertParked(t, "promise", doneP)
		waitForWaiters(t, api, "promise", 1)
	})
	t.Run("a parked promise wait does not fill the feed cap", func(t *testing.T) {
		api, _ := newAPI(t)
		_, stopP := startWait(t, api, "/api/workflows/wf-1/promises/p-1?wait=30000")
		defer stopP()
		waitForWaiters(t, api, "promise", 1)
		doneFeed, stopFeed := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		defer stopFeed()
		select {
		case rec := <-doneFeed:
			t.Fatalf("the feed wait answered %d %s, want it admitted and parked (its own counter)", rec.Code, rec.Body.String())
		case <-time.After(150 * time.Millisecond):
		}
		waitForChangeFeedWaiters(t, api, 1)
	})
	t.Run("a parked feed wait does not fill the version cap", func(t *testing.T) {
		api, _ := newAPI(t)
		_, stopFeed := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		defer stopFeed()
		waitForChangeFeedWaiters(t, api, 1)
		doneV, stopV := startWait(t, api, "/api/workflows/wf-1?min_state_version=5&wait_ms=30000")
		defer stopV()
		assertParked(t, "version", doneV)
		waitForWaiters(t, api, "version", 1)
	})
	t.Run("a parked version wait does not fill the feed cap", func(t *testing.T) {
		api, _ := newAPI(t)
		_, stopV := startWait(t, api, "/api/workflows/wf-1?min_state_version=5&wait_ms=30000")
		defer stopV()
		waitForWaiters(t, api, "version", 1)
		doneFeed, stopFeed := startFeedWait(t, api, "/api/workflows/changes?def_name=wfd&after="+feedCursor(t)+"&wait=30000")
		defer stopFeed()
		select {
		case rec := <-doneFeed:
			t.Fatalf("the feed wait answered %d %s, want it admitted and parked (its own counter)", rec.Code, rec.Body.String())
		case <-time.After(150 * time.Millisecond):
		}
		waitForChangeFeedWaiters(t, api, 1)
	})
}
