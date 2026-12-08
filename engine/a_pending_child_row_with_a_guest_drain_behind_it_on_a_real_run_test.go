//go:build cgo

package engine

// cleat#4537, the part that was left after #4536 shipped the stray-answer guard: does a REAL run reach the drain shape, a pending await_child row with the
// guest's own defer drain recorded behind it, and what does the answer over that row do to the chain?
//
// Scope, stated so the result is not read as more than it is: a real engine execution (a Python component on wasmtime) against a real store, with the
// child store mocked, run as two segments the way the worker runs a suspended workflow. The worker's claim and finalize are READ, not run
// (cmd/cleat-worker/setup.go: a first-claim "ready" suspension is rescheduled and replayed with the history loaded from the store, no WithDeferPhase).
// Not exercised: the adaptive batch flusher, WithNoPerStepFlush(true), and the worker's FinalizeWorkflowSegment, which re-appends rows the per-step flush
// already wrote (the live-wait test re-flushes a whole history for that case).
//
// Segment 2 has a positive control in the same test. It replays a history whose pending row is the LAST row, the ordinary wake, and requires its answer
// to reach the database. A green "step still empty" on the drain shape means something only because that control writes.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

type twoSegmentRun struct {
	seg1Err        error
	seg1Suspended  bool
	seg1Reason     string
	seg1Result     string
	seg1Mem        int
	seg1DB         []EventRecord
	pendingStep    int // the empty await_child step in the database after segment 1, or -1
	rowsAfter      int
	drainStamped   int
	seg1Verify     error
	seg1Ops        []string
	seg2Err        error
	seg2Suspended  bool
	seg2Ops        []string
	seg2Mem        []EventRecord
	seg2DB         []EventRecord
	stepKAnswered  bool // the DB row at pendingStep carries a response after segment 2
	memAnswered    bool // the engine's in-memory history at pendingStep carries a response after segment 2
	rowsRewritten  []int
	seg2Verify     error
	seg2VerifyStep string
}

func runTwoSegments(t *testing.T, d testutil.Dialect, store WorkflowStore, entry string) twoSegmentRun {
	t.Helper()
	ctx := context.Background()
	var r twoSegmentRun
	wfID := newIntentWorkflow(t, ctx, store, "drain-real-"+entry+"-"+string(d))
	cv := store.(interface {
		VerifyWorkflowEvents(ctx context.Context, workflowID string) error
	})
	base := []EngineOption{WithWorkflowStore(store), WithDB(zzStoreDB(t, store)), WithTenantID(DefaultTenantUUID), WithWorkflowID(wfID)}

	caller1 := &mockCaller{}
	wasm, eng1 := pendingChildEngine(t, entry, caller1, base...)
	result, hist, suspended, _, _, err := eng1.Execute(ctx, wasm, entry, pendingChildInput)
	r.seg1Err, r.seg1Suspended, r.seg1Result, r.seg1Mem, r.seg1Ops = err, suspended != nil, string(result), len(hist), operationsCalled(caller1)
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
	_, eng2 := pendingChildEngine(t, entry, caller2, append(append([]EngineOption{}, base...), WithChildWorkflowStore(done))...)
	_, mem2, susp2, _, _, err2 := eng2.Replay(ctx, wasm, entry, pendingChildInput, persisted)
	r.seg2Err, r.seg2Suspended, r.seg2Ops, r.seg2Mem = err2, susp2 != nil, operationsCalled(caller2), mem2
	after, lerr := store.LoadEventHistory(ctx, wfID)
	if lerr != nil {
		t.Fatalf("LoadEventHistory after segment 2: %v", lerr)
	}
	r.seg2DB = after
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
	if r.seg2Verify != nil {
		r.seg2VerifyStep = r.seg2Verify.Error()
	}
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

// The measured outcome, identical on PostgreSQL, MySQL and SQL Server (cleat#4537, 2026-12-08): segment 1 suspends on an empty await_child with the guest's own
// drain recorded behind it (two InDeferPhase rows) and its history verifies; the wake answers the row over those rows and the chain no longer verifies, at the
// step right after the answered one. The wake also re-runs both defer calls (ops=[B A]). The fix is not in the store: it is where the engine answers a pending
// row that records follow (step_dispatcher.go, OverPending), shared with cleat#4728 part 1.
func TestAGuestDrainBehindAPendingChildRowOnARealRunIsAnsweredOverOnTheWakeAndBreaksTheChainAtTheNextStep(t *testing.T) {
	eachDialectDB(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore) {
		// Positive control: the ordinary wake. The pending row is the last row, so its answer-over is the normal path and must land and verify.
		ctl := runTwoSegments(t, d, store, "await_child_pending")
		t.Logf("[d=%s CONTROL] %s", d, ctl)
		if ctl.seg1Err != nil || !ctl.seg1Suspended || ctl.rowsAfter != 0 {
			t.Fatalf("PRECONDITION FAILED (UNMEASURED): the control did not suspend with its pending row last: %s", ctl)
		}
		if !ctl.memAnswered || !ctl.stepKAnswered || ctl.seg2Verify != nil {
			t.Fatalf("CONTROL FAILED: the ordinary wake did not write its answer-over and verify, so a result on the drain shape means nothing: %s", ctl)
		}

		drain := runTwoSegments(t, d, store, "defer_drain_survives_a_pending_await")
		t.Logf("[d=%s DRAIN] %s", d, drain)
		if drain.seg1Err != nil || !drain.seg1Suspended || drain.rowsAfter < 1 || drain.drainStamped < 1 {
			t.Fatalf("segment 1 no longer reaches the drain shape (pending await_child with InDeferPhase rows behind it): %s", drain)
		}
		if drain.seg1Verify != nil {
			t.Errorf("segment 1's own history does not verify: %v", drain.seg1Verify)
		}
		if !drain.memAnswered {
			t.Fatalf("the engine did not answer over the pending row on the wake, so the store was never asked: %s", drain)
		}
		if !drain.stepKAnswered {
			t.Fatalf("the engine answered step %d in memory and the database row is still empty (the flush did not write it): %s", drain.pendingStep, drain)
		}
		want := fmt.Sprintf("step %d:", drain.pendingStep+1)
		if drain.seg2Verify == nil || !strings.Contains(drain.seg2Verify.Error(), want) {
			t.Errorf("want the chain broken at %q (the row after the answered one), got verify=%v. If verify now passes, the defect is fixed: rename this test", want, drain.seg2Verify)
		}
	})
}
