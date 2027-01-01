//go:build cgo

package engine

// cleat#4537, the part that was left after #4536 shipped the stray-answer guard: does a REAL run reach the drain shape, a pending await_child row with the
// guest's own defer drain recorded behind it, and what does the answer over that row do to the chain? Since cleat#5185 the answer is that a real run does NOT
// reach it: the await answers err(suspended) and the drain stops at it, so the test below measures that instead.
//
// Scope, stated so the result is not read as more than it is: a real engine execution (a Python component on wasmtime) against a real store, with the
// child store mocked, run as two segments the way the worker runs a suspended workflow. The worker's claim and finalize are READ, not run
// (cmd/cleat-worker/setup.go: a first-claim "ready" suspension is rescheduled and replayed with the history loaded from the store, no WithDeferPhase).
// Not exercised: the adaptive batch flusher, WithNoPerStepFlush(true), and the worker's FinalizeWorkflowSegment, which re-appends rows the per-step flush
// already wrote (the live-wait test re-flushes a whole history for that case).
//
// Why a Replay writes the answer-over at all, because a reader who checks the obvious line concludes it cannot: the per-step flush is gated on
// `!s.isReplay` (lifecycle.go, recordEvent's persist branch). The answer lands because the step that finds its own pending row leaves replay first
// (step_dispatcher.go, the pending-row branch -> leaveReplayAtPending; lifecycle.go exitReplay), so the answer-over is recorded as a live event and flushed.
// The drain rows behind it are not read by that step, and the guest then runs its own defers again (see the measured outcome below).
//
// Segment 2 has a positive control in the same test. It replays a history whose pending row is the LAST row, the ordinary wake, and requires its answer
// to reach the database, verify, and finish without an error. The drain case asserts the row WAS answered, so it means something only because that
// control writes.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

type twoSegmentRun struct {
	seg1Err       error
	seg1Suspended bool
	seg1Reason    string
	seg1Result    string
	seg1Mem       int
	seg1DB        []EventRecord
	pendingStep   int // the empty await_child step in the database after segment 1, or -1
	rowsAfter     int
	drainStamped  int
	seg1Verify    error
	seg1Ops       []string
	seg2Err       error
	seg2Suspended bool
	seg2Ops       []string
	stepKAnswered bool // the DB row at pendingStep carries a response after segment 2
	memAnswered   bool // the engine's in-memory history at pendingStep carries a response after segment 2
	rowsRewritten []int
	seg2Verify    error
}

// The Python component is compiled once per entry for the whole test binary (componentize-py has no cache of its own, and every call to
// pendingChildEngine runs it again); a later call builds only a fresh engine around the same bytes.
var (
	drainWasmMu    sync.Mutex
	drainWasmCache = map[string][]byte{}
)

func cachedPendingChildEngine(t *testing.T, entry string, caller ServiceCaller, opts ...EngineOption) ([]byte, *Engine) {
	t.Helper()
	drainWasmMu.Lock()
	wasm, ok := drainWasmCache[entry]
	drainWasmMu.Unlock()
	if !ok {
		wasm, eng := pendingChildEngine(t, entry, caller, opts...)
		drainWasmMu.Lock()
		drainWasmCache[entry] = wasm
		drainWasmMu.Unlock()
		return wasm, eng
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
	return wasm, NewEngine(rt, caller, append([]EngineOption{WithBackends(WasmtimeLanguages, wt), WithChildWorkflowStore(&mockChildStore{})}, opts...)...)
}

func runTwoSegments(t *testing.T, d testutil.Dialect, store WorkflowStore, entry string) twoSegmentRun {
	t.Helper()
	ctx := context.Background()
	var r twoSegmentRun
	wfID := newIntentWorkflow(t, ctx, store, "drain-real-"+entry+"-"+string(d))
	cv, ok := store.(interface {
		VerifyWorkflowEvents(ctx context.Context, workflowID string) error
	})
	if !ok {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): %T has no VerifyWorkflowEvents, so the chain cannot be checked", store)
	}
	startMs := time.Now().UnixMilli()
	base := []EngineOption{WithWorkflowStore(store), WithDB(zzStoreDB(t, store)), WithTenantID(DefaultTenantUUID), WithWorkflowID(wfID), WithWorkflowStartTime(startMs)}

	caller1 := &mockCaller{}
	wasm, eng1 := cachedPendingChildEngine(t, entry, caller1, base...)
	result, hist, suspended, _, _, err := eng1.Execute(ctx, wasm, entry, pendingChildInput)
	r.seg1Err, r.seg1Suspended, r.seg1Result, r.seg1Mem, r.seg1Ops = err, suspended != nil, result, len(hist), operationsCalled(caller1)
	if suspended != nil {
		r.seg1Reason = suspended.Reason
	}
	persisted, lerr := store.LoadEventHistory(ctx, wfID)
	if lerr != nil {
		t.Fatalf("LoadEventHistory: %v", lerr)
	}
	r.seg1DB = persisted

	// Known-positive before anything is classified: a harness whose database holds nothing has measured nothing.
	if len(persisted) != len(hist) {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): the engine held %d events after segment 1 and the database holds %d", len(hist), len(persisted))
	}
	r.pendingStep = -1
	for _, e := range persisted {
		if e.EventType == EventTypeAwaitChild && e.Response == "" && e.Err == "" && r.pendingStep < 0 {
			r.pendingStep = e.Step
		}
	}
	if r.pendingStep < 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): no empty await_child row in the database after segment 1 (%d rows)", len(persisted))
	}
	for _, e := range persisted {
		if e.Step > r.pendingStep {
			r.rowsAfter++
			if e.InDeferPhase {
				r.drainStamped++
			}
		}
	}
	r.seg1Verify = cv.VerifyWorkflowEvents(ctx, wfID)

	// Segment 2: the wake. The history is what the store holds, as the worker loads it; the child has now completed. READ: a first-claim "ready" suspension
	// leaves deferPhase false, so no WithDeferPhase and no WithStopAtLastStoppable.
	caller2 := &mockCaller{}
	done := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: `{"ok":true}`}, nil
	}}
	_, eng2 := cachedPendingChildEngine(t, entry, caller2, append(append([]EngineOption{}, base...), WithChildWorkflowStore(done))...)
	_, mem2, susp2, _, _, err2 := eng2.Replay(ctx, wasm, entry, pendingChildInput, persisted)
	r.seg2Err, r.seg2Suspended, r.seg2Ops = err2, susp2 != nil, operationsCalled(caller2)
	after, lerr := store.LoadEventHistory(ctx, wfID)
	if lerr != nil {
		t.Fatalf("LoadEventHistory after segment 2: %v", lerr)
	}
	for _, e := range after {
		if e.Step == r.pendingStep {
			r.stepKAnswered = e.Response != "" || e.Err != ""
		}
	}
	for _, e := range mem2 {
		if e.Step == r.pendingStep {
			r.memAnswered = e.Response != "" || e.Err != ""
		}
	}
	for _, before := range persisted {
		for _, now := range after {
			if now.Step == before.Step && now.Step > r.pendingStep && (now.Response != before.Response || now.Err != before.Err || now.TimestampMs != before.TimestampMs) {
				r.rowsRewritten = append(r.rowsRewritten, now.Step)
			}
		}
	}
	r.seg2Verify = cv.VerifyWorkflowEvents(ctx, wfID)
	return r
}

func (r twoSegmentRun) String() string {
	short := func(s string) string {
		if len(s) > 80 {
			return s[:80] + "..."
		}
		return s
	}
	return fmt.Sprintf("seg1 err=%v suspended=%v reason=%q result=%q mem=%d db=%d pendingStep=%d rowsAfter=%d drainStamped=%d ops=%v verify=%v | "+
		"seg2 err=%v suspended=%v ops=%v memAnswered=%v dbAnswered=%v rowsRewritten=%v verify=%v",
		short(fmt.Sprint(r.seg1Err)), r.seg1Suspended, r.seg1Reason, short(r.seg1Result), r.seg1Mem, len(r.seg1DB), r.pendingStep, r.rowsAfter, r.drainStamped, r.seg1Ops, r.seg1Verify,
		r.seg2Err, r.seg2Suspended, r.seg2Ops, r.memAnswered, r.stepKAnswered, r.rowsRewritten, r.seg2Verify)
}

// The measured outcome (cleat#5185, 2027-01-01; it was cleat#4537's defect until then): segment 1 suspends on an empty await_child and the guest's own drain
// STOPS there, so the pending row is the LAST row, with no defer-phase rows behind it, and the history verifies. The wake answers the row, runs the guest's two
// defer bodies once each (ops=[B A]) and reports the body's error. Before cleat#5185 the await answered an empty value inside the drain, so the drain ran on and
// recorded two InDeferPhase rows behind the pending one; the wake answered the row over them, broke the chain at the next step, and re-ran both defer calls.
// That the chain now verifies on the wake is a consequence of the drain not running on, which is measured here and not argued from the code: if the chain
// breaks again with no drain rows behind the pending one, the defect is cleat#4728's and not this test's.
func TestAGuestDrainStopsAtAPendingChildRowOnARealRunAndTheWakeRunsItsDefersOnce(t *testing.T) {
	eachDialectDB(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore) {
		// Positive control: the ordinary wake. The pending row is the last row, so its answer-over is the normal path and must land and verify.
		ctl := runTwoSegments(t, d, store, "await_child_pending")
		t.Logf("[d=%s CONTROL] %s", d, ctl)
		if ctl.seg1Err != nil || !ctl.seg1Suspended || ctl.rowsAfter != 0 {
			t.Fatalf("PRECONDITION FAILED (UNMEASURED): the control did not suspend with its pending row last: %s", ctl)
		}
		if ctl.seg2Err != nil || !ctl.memAnswered || !ctl.stepKAnswered || ctl.seg2Verify != nil {
			t.Fatalf("CONTROL FAILED: the ordinary wake did not write its answer-over and verify, so a result on the drain shape means nothing: %s", ctl)
		}

		drain := runTwoSegments(t, d, store, "defer_drain_stops_at_a_pending_await")
		t.Logf("[d=%s DRAIN] %s", d, drain)
		if drain.seg1Err != nil || !drain.seg1Suspended {
			t.Fatalf("PRECONDITION FAILED (UNMEASURED): segment 1 did not suspend on the pending await_child: %s", drain)
		}
		// The drain STOPPED: nothing is recorded behind the pending row, and only the body's call ran.
		if drain.rowsAfter != 0 || drain.drainStamped != 0 {
			t.Errorf("segment 1's drain ran past the pending await_child: %d row(s) behind it, %d in a defer phase: %s", drain.rowsAfter, drain.drainStamped, drain)
		}
		if got := strings.Join(drain.seg1Ops, ","); got != "body" {
			t.Errorf("segment 1 made %v, want [body] alone: B's call and A ran behind an unfinished wait", drain.seg1Ops)
		}
		if drain.seg1Verify != nil {
			t.Errorf("segment 1's own history does not verify: %v", drain.seg1Verify)
		}
		if !drain.memAnswered {
			t.Fatalf("the engine did not answer the pending row on the wake, so the store was never asked: %s", drain)
		}
		if !drain.stepKAnswered {
			t.Fatalf("the engine answered step %d in memory and the database row is still empty (the flush did not write it): %s", drain.pendingStep, drain)
		}
		// The wake runs each defer once, and nothing it wrote is rewritten.
		if got := strings.Join(ctl.seg2Ops, ","); got != "side_effect" {
			t.Errorf("control wake: want exactly the guest's first fresh call [side_effect], got %v", ctl.seg2Ops)
		}
		if got := strings.Join(drain.seg2Ops, ","); got != "B,A" {
			t.Errorf("drain wake: want the defers [B A] once each, got %v", drain.seg2Ops)
		}
		if len(drain.rowsRewritten) != 0 {
			t.Errorf("the wake rewrote rows %v that segment 1 had written", drain.rowsRewritten)
		}
		if drain.seg2Verify != nil {
			t.Errorf("the wake's history does not verify: %v. The drain left no rows behind the pending one, so a chain break here is cleat#4728's defect and is a finding, not this test's to hide", drain.seg2Verify)
		}
	})
}
