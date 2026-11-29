//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

// cleat#4611. An update handler that returned plain text (not a JSON document) made the host's write of the outcome fail on every dialect's result column, the host
// logged it and answered the guest "success", the request stayed pending, and the guest's dispatch loop polled it again, ran the handler again and so on: measured on
// release/v0.6.1 + PostgreSQL, about 88 handler runs a second, the caller's promise pending for the whole 400 s window. This is the engine half of the fix, on the real
// wasmtime backend with a store whose failures the test injects (the end-to-end run on PostgreSQL, MySQL and SQL Server is a separate test).
//
// WHAT IS ASSERTED, per case, and why it is read from the store rather than from the guest: the caller's view is the promise and the request row.
//
//   - a result that is not JSON fails the update with a message that names the rule, the same on every dialect, because it is decided BEFORE any store is asked;
//   - a store write that fails fails the update with the store's reason (the request completed with an error, the promise REJECTED), and the handler ran exactly once;
//   - a store that cannot take even that write leaves the request pending, and the loop STILL ends: poll_update does not offer a request this execution already completed.
//
// The handler count is the guest's own (`{"runs":N}`), read from the same execution.

// failingUpdateStore is a probe UpdateStore. Each failure hook, when set, decides whether that call fails; the store never hands out more than maxPolls deliveries so that a
// loop that does not end is reported by count and cannot hang the test.
type failingUpdateStore struct {
	mu       sync.Mutex
	pending  []UpdateRequestInfo
	polls    int
	maxPolls int

	completeErr func(result, errMsg string) error
	resolveErr  func(value string) error
	rejectErr   func(msg string) error

	completes []probeOutcome
	resolved  map[string]string
	rejected  map[string]string
}

type probeOutcome struct{ RequestID, Result, ErrMsg string }

func (s *failingUpdateStore) GetPendingUpdateRequests(context.Context, string) ([]UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.polls++
	if s.polls > s.maxPolls {
		return nil, nil
	}
	return append([]UpdateRequestInfo(nil), s.pending...), nil
}

func (s *failingUpdateStore) CompleteUpdateRequest(_ context.Context, _, requestID, result, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completes = append(s.completes, probeOutcome{requestID, result, errMsg})
	if s.completeErr != nil {
		if err := s.completeErr(result, errMsg); err != nil {
			return err
		}
	}
	kept := s.pending[:0]
	for _, p := range s.pending {
		if p.RequestID != requestID {
			kept = append(kept, p)
		}
	}
	s.pending = kept
	return nil
}

func (s *failingUpdateStore) ResolvePromise(_ context.Context, id, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resolveErr != nil {
		if err := s.resolveErr(value); err != nil {
			return err
		}
	}
	if s.resolved == nil {
		s.resolved = map[string]string{}
	}
	s.resolved[id] = value
	return nil
}

func (s *failingUpdateStore) RejectPromise(_ context.Context, id, msg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejectErr != nil {
		if err := s.rejectErr(msg); err != nil {
			return err
		}
	}
	if s.rejected == nil {
		s.rejected = map[string]string{}
	}
	s.rejected[id] = msg
	return nil
}

// notJSONColumn refuses what a JSON column refuses, as PostgreSQL's jsonb and the MySQL and SQL Server CHECK constraints do.
func notJSONColumn(result string) error {
	if result != "" && !json.Valid([]byte(result)) {
		return errors.New(`pq: invalid input syntax for type json (DETAIL: Token "` + result + `" is invalid.)`)
	}
	return nil
}

// runUpdateResults runs the updateresults guest once with one pending request for the named handler, and returns what the guest reported and the store.
func runUpdateResults(t *testing.T, handler string, mutate func(*failingUpdateStore)) (runs int, store *failingUpdateStore) {
	t.Helper()
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "updateresults"))
	if err != nil {
		t.Fatalf("read wasm: %v", err)
	}
	const maxPolls = 50
	store = &failingUpdateStore{
		maxPolls: maxPolls,
		pending:  []UpdateRequestInfo{{RequestID: "req-1", UpdateName: handler, Payload: `{}`, PromiseID: "prom-1", Status: "pending"}},
	}
	if mutate != nil {
		mutate(store)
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
	eng := NewEngine(rt, &mockCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-4611"), WithUpdateStore(store))
	result, _, susp, _, _, err := eng.Execute(ctx, wasmBytes, "UpdateResults", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if susp != nil {
		t.Fatalf("the guest suspended (%v); it dispatches once and returns", susp.Reason)
	}
	var out struct {
		Runs int `json:"runs"`
	}
	if err := json.Unmarshal([]byte(result), &out); err != nil {
		t.Fatalf("the guest's result %q is not {\"runs\":N}: %v", result, err)
	}
	store.mu.Lock()
	polls := store.polls
	store.mu.Unlock()
	if polls >= maxPolls {
		t.Fatalf("the store was polled %d times (cap %d): the dispatch loop did not end (handler runs reported: %d) -- the cleat#4611 shape", polls, maxPolls, out.Runs)
	}
	return out.Runs, store
}

func TestAHandlerResultThatIsNotJSONFailsTheUpdateWithAMessageNamingTheRule(t *testing.T) {
	runs, st := runUpdateResults(t, "plain", func(s *failingUpdateStore) {
		// The store behaves like the real ones: a non-JSON result is refused by the column, so only the host's own validation keeps it from being written.
		s.completeErr = func(result, _ string) error { return notJSONColumn(result) }
		s.resolveErr = notJSONColumn
	})
	if runs != 1 {
		t.Errorf("the handler ran %d times for one request; want exactly 1", runs)
	}
	if len(st.completes) != 1 {
		t.Fatalf("CompleteUpdateRequest called %d times (%+v); want exactly once", len(st.completes), st.completes)
	}
	c := st.completes[0]
	if c.Result != "" || !strings.Contains(c.ErrMsg, `an update handler's result must be a JSON document; got "done"`) {
		t.Errorf("the request was completed as %+v; want an empty result and the message naming the rule, quoting what it got", c)
	}
	if got := st.rejected["prom-1"]; got != c.ErrMsg {
		t.Errorf("the caller's promise was rejected with %q; want the same message as the request row, %q (resolved=%v)", got, c.ErrMsg, st.resolved)
	}
	if len(st.resolved) != 0 || len(st.pending) != 0 {
		t.Errorf("resolved=%v pending=%v; want nothing resolved and nothing pending", st.resolved, st.pending)
	}
}

func TestAnEmptyHandlerResultResolvesThePromiseWithNull(t *testing.T) {
	// An empty result is an outcome, not a missing one. A promise's result is a JSON column that cannot take "", so before cleat#4611 the caller's promise stayed pending forever while the
	// request row was completed. It now resolves, with the JSON text null.
	runs, st := runUpdateResults(t, "empty", func(s *failingUpdateStore) {
		s.resolveErr = notJSONColumn
		s.completeErr = func(result, _ string) error { return notJSONColumn(result) }
	})
	if runs != 1 || len(st.completes) != 1 || st.completes[0].Result != "" || st.completes[0].ErrMsg != "" {
		t.Fatalf("runs=%d completes=%+v; want one run and one clean completion with an empty result", runs, st.completes)
	}
	if st.resolved["prom-1"] != "null" || len(st.rejected) != 0 || len(st.pending) != 0 {
		t.Errorf("resolved=%v rejected=%v pending=%v; want the promise resolved with null", st.resolved, st.rejected, st.pending)
	}
}

func TestAHandlerResultThatIsJSONStillResolvesThePromise(t *testing.T) {
	runs, st := runUpdateResults(t, "json", func(s *failingUpdateStore) {
		s.completeErr = func(result, _ string) error { return notJSONColumn(result) }
		s.resolveErr = notJSONColumn
	})
	if runs != 1 || len(st.completes) != 1 || st.completes[0].Result != `{"ok":true}` || st.completes[0].ErrMsg != "" {
		t.Errorf("runs=%d completes=%+v; want one run and one clean completion of {\"ok\":true}", runs, st.completes)
	}
	if st.resolved["prom-1"] != `{"ok":true}` || len(st.rejected) != 0 || len(st.pending) != 0 {
		t.Errorf("resolved=%v rejected=%v pending=%v; want the promise resolved with the result", st.resolved, st.rejected, st.pending)
	}
}

func TestAStoreThatRefusesAnOutcomeFailsTheUpdateWithItsReasonAndTheHandlerRunsOnce(t *testing.T) {
	// A valid JSON result the store nevertheless cannot write (here: any non-empty result), so validation does not catch it and the store's own reason is what the caller sees.
	runs, st := runUpdateResults(t, "json", func(s *failingUpdateStore) {
		s.completeErr = func(result, _ string) error {
			if result != "" {
				return errors.New("deadlock detected")
			}
			return nil
		}
		s.resolveErr = func(string) error { return errors.New("deadlock detected") }
	})
	if runs != 1 {
		t.Errorf("the handler ran %d times for one request; want exactly 1", runs)
	}
	if len(st.completes) != 2 {
		t.Fatalf("CompleteUpdateRequest calls: %+v; want the refused outcome and then the failure", st.completes)
	}
	if f := st.completes[1]; f.Result != "" || !strings.Contains(f.ErrMsg, "the update ran but its outcome could not be stored: deadlock detected") {
		t.Errorf("the failure written to the request row was %+v; want the store's reason in it", f)
	}
	if msg := st.rejected["prom-1"]; !strings.Contains(msg, "deadlock detected") {
		t.Errorf("the caller's promise was rejected with %q; want the store's reason (resolved=%v)", msg, st.resolved)
	}
	if len(st.pending) != 0 {
		t.Errorf("%d request(s) still pending: %+v", len(st.pending), st.pending)
	}
}

func TestAStoreThatCannotTakeEvenTheFailureStillEndsTheDispatchLoop(t *testing.T) {
	// Every write fails, as with a store that is down but still answers reads. Nothing can settle the request; the guarantee left is that the loop ends and the handler ran once.
	runs, st := runUpdateResults(t, "json", func(s *failingUpdateStore) {
		down := errors.New("connection refused")
		s.completeErr = func(string, string) error { return down }
		s.resolveErr = func(string) error { return down }
		s.rejectErr = func(string) error { return down }
	})
	if runs != 1 {
		t.Errorf("the handler ran %d times for one request; want exactly 1 (runUpdateResults already failed the test if the loop did not end)", runs)
	}
	if len(st.pending) != 1 || len(st.resolved) != 0 || len(st.rejected) != 0 {
		t.Errorf("pending=%v resolved=%v rejected=%v; want the request left pending and nothing settled, which is the honest state of a store that is down", st.pending, st.resolved, st.rejected)
	}
}

func TestAHandlerThatReturnsAnErrorStillRejectsThePromiseWithIt(t *testing.T) {
	runs, st := runUpdateResults(t, "fail", nil)
	if runs != 1 || len(st.completes) != 1 || st.completes[0].ErrMsg != "the handler refused" {
		t.Errorf("runs=%d completes=%+v; want one run and the handler's own error recorded", runs, st.completes)
	}
	if st.rejected["prom-1"] != "the handler refused" {
		t.Errorf("rejected=%v; want the handler's error on the promise", st.rejected)
	}
}

// What the guest is told is decided in writeUpdateOutcome and is not visible from a guest that ignores it (Go, Java and Rust do; Python raises on a non-zero answer), so it is
// asserted on the function itself: 0 when the update was settled, whether as a result or as the failure of storing it, and a non-zero errCode only when even the failure could
// not be written.
func TestWhatTheGuestIsToldAfterAnOutcomeWriteFails(t *testing.T) {
	down := errors.New("connection refused")
	cases := []struct {
		name    string
		store   func(*failingUpdateStore)
		result  string
		wantErr bool
	}{
		{"the outcome is stored", func(*failingUpdateStore) {}, `{"ok":true}`, false},
		{"the outcome is refused and the failure is stored", func(s *failingUpdateStore) {
			s.completeErr = func(r, _ string) error {
				if r != "" {
					return errors.New("refused")
				}
				return nil
			}
			s.resolveErr = func(string) error { return errors.New("refused") }
		}, `{"ok":true}`, false},
		{"the promise cannot be resolved and cannot be rejected", func(s *failingUpdateStore) {
			s.resolveErr = func(string) error { return down }
			s.rejectErr = func(string) error { return down }
		}, `{"ok":true}`, true},
		{"the request row cannot be written at all", func(s *failingUpdateStore) {
			s.completeErr = func(string, string) error { return down }
		}, `{"ok":true}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &failingUpdateStore{maxPolls: 10}
			tc.store(st)
			s := &execSession{engine: &Engine{updateStore: st, workflowID: "wf"}}
			got := s.writeUpdateOutcome(context.Background(), "u", "req-1", "prom-1", tc.result, "")
			if tc.wantErr && got == 0 {
				t.Errorf("answered 0 (success) although the update could not be settled")
			}
			if !tc.wantErr && got != 0 {
				t.Errorf("answered %d although the update was settled", got)
			}
		})
	}
}

// A store that keeps failing does not turn the replay of a run into a spin (the question the fresh-only redelivery bound raises). The bound counts only completions made by THIS
// execution, so a replayed completion does not mark its request, and the poll at the replay's frontier finds the request still pending and offers it ONCE; that completion is
// fresh and marks it. So a permanently failing store costs one extra handler run per execution (per segment), never a loop. Each execution below is driven poll-by-poll until a poll
// finds nothing, and the deliveries are counted.
func TestAStoreThatKeepsFailingCostsOneDeliveryPerExecutionNotALoop(t *testing.T) {
	down := errors.New("connection refused")
	st := &failingUpdateStore{maxPolls: 1000, pending: []UpdateRequestInfo{{RequestID: "req-1", UpdateName: "claim", Payload: `{}`, PromiseID: "prom-1", Status: "pending"}}}
	st.completeErr = func(string, string) error { return down }
	st.resolveErr = func(string) error { return down }
	st.rejectErr = func(string) error { return down }

	// drive runs one execution: poll, and complete what is delivered, until a poll finds nothing. It returns the deliveries, and the session so its history can seed the next.
	drive := func(history []EventRecord) (int, *execSession) {
		e := NewEngine(nil, &mockCaller{}, WithUpdateStore(st), WithWorkflowID("wf-1"))
		s := &execSession{engine: e, history: history, isReplay: len(history) > 0}
		buf := make([]byte, 4096)
		ctx := ctxWithMem(context.Background(), buf)
		delivered := 0
		for i := 0; i < 20; i++ {
			d, found := decodeDelivery(t, ctx, buf, s.DurablePollUpdate(ctx, nil, 0, uint32(len(buf))))
			if !found {
				return delivered, s
			}
			delivered++
			s.DurableCompleteUpdate(ctx, nil, d.RequestID, `{"ok":true}`, "")
		}
		t.Fatalf("20 polls and the loop had not ended after %d deliveries: the spin", delivered)
		return 0, nil
	}

	received := func(h []EventRecord) int {
		n := 0
		for _, r := range h {
			if r.EventType == EventTypeUpdateReceived {
				n++
			}
		}
		return n
	}
	// A replayed delivery re-runs the guest's handler (replay re-executes the guest) but writes nothing and asks the store nothing; the cost that matters is the FRESH deliveries, which
	// are the update_received events an execution adds to the history.
	var history []EventRecord
	for exec := 1; exec <= 3; exec++ {
		before := received(history)
		_, s := drive(history)
		history = s.history
		if fresh := received(history) - before; fresh != 1 {
			t.Errorf("execution %d made %d FRESH deliveries of the request against a store that keeps failing; want exactly 1 (the frontier poll's), not a loop", exec, fresh)
		}
	}
}
