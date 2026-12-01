//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
)

// cleat#4546. An update's promise settled in the middle of a segment while the query state its handler published was stored only when the segment ended, so a caller that
// read the run the moment its promise resolved read the PREVIOUS state. Measured on a real worker (PostgreSQL, 2026-11-30): with two updates handled in one wake, 10 of 10
// reads right after the first promise resolved returned the old state, and it appeared 168 to 298 ms later; with one update, 6 of 10.
//
// complete_update now publishes the session's query state (the fenced, segment-preserving write a held run uses) BEFORE it records the outcome and settles the promise. What is
// asserted, each case written so that the obvious wrong version fails it:
//
//   - ORDER: a log shared by the publisher and the store shows the state written before the promise settled, for each update, and the state is the one that handler set;
//   - an update that changes no state does not write, and a rejected update still publishes what its handler set before it refused;
//   - a publish that fails with a transient error is retried and the update still resolves; one that fails for good FAILS the update, with a reason that says the outcome could not
//     be stored and that the published state is still the previous one, and the HISTORY records the same failure (so a replay and the promise agree);
//   - a lost claim settles nothing, records nothing, and stops the execution: the new owner replays the request;
//   - an engine with no publisher (a library user) behaves as before: the promise resolves, nothing is written, and the state is stored at the segment's end.

// orderedUpdateStore is a failingUpdateStore that also writes its settlements to a log shared with the publisher, so the test can read the ORDER of the two.
type orderedUpdateStore struct {
	*failingUpdateStore
	log *eventLog
}

type eventLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *eventLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, fmt.Sprintf(format, args...))
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

func (o orderedUpdateStore) ResolvePromise(ctx context.Context, id, value string) error {
	o.log.add("resolve %s", id)
	return o.failingUpdateStore.ResolvePromise(ctx, id, value)
}

func (o orderedUpdateStore) RejectPromise(ctx context.Context, id, msg string) error {
	o.log.add("reject %s", id)
	return o.failingUpdateStore.RejectPromise(ctx, id, msg)
}

type updateStateRun struct {
	log      *eventLog
	store    *failingUpdateStore
	runs     int
	queryNow map[string]string // the query state the execution returned at its end
	history  []EventRecord
	susp     *SuspendResult
}

// runUpdateState runs the updatestate guest with one pending request per name, in order (request i has promise "prom-i"), with the given publisher (nil: none installed).
func runUpdateState(t *testing.T, names []string, publisher func(log *eventLog, state map[string]string) error) updateStateRun {
	t.Helper()
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "updatestate"))
	if err != nil {
		t.Fatalf("read wasm: %v", err)
	}
	log := &eventLog{}
	store := &failingUpdateStore{maxPolls: 50}
	for i, n := range names {
		store.pending = append(store.pending, UpdateRequestInfo{
			RequestID: fmt.Sprintf("req-%d", i), UpdateName: n, Payload: `{}`, PromiseID: fmt.Sprintf("prom-%d", i), Status: "pending"})
	}
	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	opts := []EngineOption{WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-4546"), WithUpdateStore(orderedUpdateStore{store, log})}
	if publisher != nil {
		opts = append(opts, WithQueryStatePublisher(func(_ context.Context, state map[string]string) error { return publisher(log, state) }))
	}
	eng := NewEngine(rt, &mockCaller{}, opts...)
	result, hist, susp, _, qs, err := eng.Execute(ctx, wasmBytes, "UpdateState", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	out := updateStateRun{log: log, store: store, queryNow: qs, history: hist, susp: susp}
	if susp == nil {
		var r struct {
			Runs int `json:"runs"`
		}
		if err := json.Unmarshal([]byte(result), &r); err != nil {
			t.Fatalf("the guest's result %q is not {\"runs\":N}: %v", result, err)
		}
		out.runs = r.Runs
	}
	store.mu.Lock()
	polls := store.polls
	store.mu.Unlock()
	if polls >= 50 {
		t.Fatalf("the store was polled %d times: the dispatch loop did not end", polls)
	}
	return out
}

// recordingPublisher logs every state it is given as `publish v=<value>` and accepts it.
func recordingPublisher(log *eventLog, state map[string]string) error {
	log.add("publish v=%s", state["v"])
	return nil
}

func TestAnUpdatesStateIsStoredBeforeItsPromiseSettles(t *testing.T) {
	r := runUpdateState(t, []string{"first", "second"}, recordingPublisher)
	want := []string{`publish v="1"`, "resolve prom-0", `publish v="2"`, "resolve prom-1"}
	if got := r.log.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("order of state writes and settlements:\n got  %q\n want %q\nA settlement before its state write is the cleat#4546 window: a caller who sees the promise settle can read the previous state.", got, want)
	}
	if r.runs != 2 {
		t.Errorf("the handlers ran %d times for two requests; want 2", r.runs)
	}
}

func TestAnUpdateThatChangesNoStateWritesNoState(t *testing.T) {
	// "first" publishes v=1; "noop" changes nothing and so costs no write; "second" publishes v=2.
	r := runUpdateState(t, []string{"first", "noop", "second"}, recordingPublisher)
	want := []string{`publish v="1"`, "resolve prom-0", "resolve prom-1", `publish v="2"`, "resolve prom-2"}
	if got := r.log.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q\nthe update that set no state must settle without a write of its own", got, want)
	}
}

func TestARejectedUpdateStillPublishesWhatItsHandlerSetBeforeItRefused(t *testing.T) {
	r := runUpdateState(t, []string{"fail"}, recordingPublisher)
	want := []string{`publish v="3"`, "reject prom-0"}
	if got := r.log.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if msg := r.store.rejected["prom-0"]; msg != "the handler refused" {
		t.Errorf("the promise was rejected with %q; want the handler's own error", msg)
	}
}

func TestATransientPublishFailureIsRetriedAndTheUpdateStillResolves(t *testing.T) {
	old := updateOutcomeBackoff
	updateOutcomeBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { updateOutcomeBackoff = old }()
	attempts := 0
	r := runUpdateState(t, []string{"first"}, func(log *eventLog, state map[string]string) error {
		attempts++
		if attempts == 1 {
			log.add("publish failed (deadlock)")
			return &pq.Error{Code: "40P01", Message: "deadlock detected"}
		}
		return recordingPublisher(log, state)
	})
	want := []string{"publish failed (deadlock)", `publish v="1"`, "resolve prom-0"}
	if got := r.log.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if r.runs != 1 {
		t.Errorf("the handler ran %d times; a store error must be retried on the write, never on the handler", r.runs)
	}
}

func TestAPublishThatFailsForGoodFailsTheUpdateAndSaysWhy(t *testing.T) {
	r := runUpdateState(t, []string{"first"}, func(log *eventLog, state map[string]string) error {
		log.add("publish refused")
		return errors.New("disk full")
	})
	if want := []string{"publish refused", "reject prom-0"}; !reflect.DeepEqual(r.log.all(), want) {
		t.Fatalf("got %q\nwant %q: the promise must be rejected, not resolved over a state that was not stored", r.log.all(), want)
	}
	msg := r.store.rejected["prom-0"]
	for _, want := range []string{"the update ran but its outcome could not be stored", "published query state could not be updated and is still the previous one", "disk full"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the rejection %q lacks %q", msg, want)
		}
	}
	if r.runs != 1 {
		t.Errorf("the handler ran %d times; want 1", r.runs)
	}
	if len(r.store.completes) != 1 || r.store.completes[0].Result != "" || r.store.completes[0].ErrMsg != msg {
		t.Errorf("the request row was completed as %+v; want the same failure as the promise", r.store.completes)
	}
	// The history records the failure that was settled, so a replay and the caller agree on what happened.
	var rec *EventRecord
	for i := range r.history {
		if r.history[i].EventType == EventTypeUpdateCompleted {
			rec = &r.history[i]
		}
	}
	if rec == nil || rec.UpdateError != msg || rec.UpdateResponse != "" {
		t.Errorf("the recorded update_completed is %+v; want the same failure and no result", rec)
	}
	// The handler's state is not lost: the segment's own write still has it.
	if r.queryNow["v"] != `"1"` {
		t.Errorf("the state returned at the segment's end is %v; want the handler's v=\"1\" kept for that write", r.queryNow)
	}
}

func TestALostClaimWhilePublishingSettlesNothingAndStopsTheExecution(t *testing.T) {
	r := runUpdateState(t, []string{"first", "second"}, func(log *eventLog, state map[string]string) error {
		log.add("publish fenced")
		return ErrFenceLost
	})
	if got := r.log.all(); !reflect.DeepEqual(got, []string{"publish fenced"}) {
		t.Errorf("log %q; want one refused publish and nothing settled (no second publish: the execution stops)", got)
	}
	if len(r.store.completes) != 0 || len(r.store.resolved) != 0 || len(r.store.rejected) != 0 {
		t.Errorf("completes=%+v resolved=%v rejected=%v; want nothing written: the new owner replays the request", r.store.completes, r.store.resolved, r.store.rejected)
	}
	if len(r.store.pending) != 2 {
		t.Errorf("pending=%v; want both requests still pending", r.store.pending)
	}
	for _, e := range r.history {
		if e.EventType == EventTypeUpdateCompleted {
			t.Errorf("an update_completed was recorded (%+v) for an outcome nobody settled", e)
		}
	}
	if r.susp == nil {
		t.Error("the execution did not stop: a run whose claim moved must not go on to handle the next update")
	}
}

func TestAnEngineWithNoPublisherBehavesAsItAlwaysDid(t *testing.T) {
	r := runUpdateState(t, []string{"first", "second"}, nil)
	want := []string{"resolve prom-0", "resolve prom-1"}
	if got := r.log.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q: a library user with no publisher settles as before and writes no state mid-segment", got, want)
	}
	if r.queryNow["v"] != `"2"` {
		t.Errorf("the state stored at the segment's end is %v; want v=\"2\"", r.queryNow)
	}
}
