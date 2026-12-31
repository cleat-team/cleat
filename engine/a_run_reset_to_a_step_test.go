package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// cleat#1985: reset a run to step N as a new run that replays the old history. Each test is a registeredBackends subtest with a real store; a
// refusal asserts that NOTHING was written (the instance count, the old run's status, generation and history, and the key rows).

// resetDB is a store's own pool, dialect and tenant, for the few reads the WorkflowStore interface has no verb for.
func resetDB(t *testing.T, store WorkflowStore) (*sql.DB, Dialect, string) {
	t.Helper()
	switch s := store.(type) {
	case *PostgresStore:
		return s.db, s.dialect, s.tenantID
	case *MySQLStore:
		return s.db, s.dialect, s.tenantID
	case *MSSQLStore:
		return s.db, s.dialect, s.tenantID
	}
	t.Fatalf("no raw pool for %T", store)
	return nil, "", ""
}

// resetQ turns '?' placeholders into the dialect's.
func resetQ(d Dialect, q string) string {
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString(d.placeholder(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func resetCount(t *testing.T, store WorkflowStore, q string, args ...any) int {
	t.Helper()
	db, d, _ := resetDB(t, store)
	var n int
	if err := db.QueryRow(resetQ(d, q), args...).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", q, err)
	}
	return n
}

// resetCalls appends n ordinary `call` events at steps 0..n-1 to a run.
func resetCalls(t *testing.T, ctx context.Context, store WorkflowStore, id string, n int) {
	t.Helper()
	recs := make([]EventRecord, n)
	for i := range recs {
		recs[i] = EventRecord{
			Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i),
			Request: fmt.Sprintf(`{"n":%d}`, i), Response: fmt.Sprintf(`{"ok":%d}`, i), TimestampMs: time.Now().UnixMilli(),
		}
	}
	if err := store.AppendEventHistoryBatch(ctx, id, recs); err != nil {
		t.Fatalf("append %d calls: %v", n, err)
	}
}

func resetGen(t *testing.T, ctx context.Context, store WorkflowStore, id string) int64 {
	t.Helper()
	wf, err := store.GetWorkflowByID(ctx, id)
	if err != nil || wf == nil {
		t.Fatalf("GetWorkflowByID(%s) = (%v, %v)", id, wf, err)
	}
	return wf.Generation
}

func resetDo(t *testing.T, ctx context.Context, store WorkflowStore, id string, step int) (ResetRunResult, error) {
	t.Helper()
	return ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: resetGen(t, ctx, store, id), Step: step, Operator: "tester"})
}

// resetStoredChecksums reads the checksum COLUMN of a run, which VerifyWorkflowEvents does not (it passes when none is stored).
func resetStoredChecksums(t *testing.T, store WorkflowStore, id string) map[int]string {
	t.Helper()
	db, d, _ := resetDB(t, store)
	rows, err := db.Query(resetQ(d, `SELECT step, checksum FROM event_history WHERE workflow_id = ? ORDER BY step`), id)
	if err != nil {
		t.Fatalf("read checksums: %v", err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var step int
		var cs sql.NullString
		if err := rows.Scan(&step, &cs); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out[step] = cs.String
	}
	return out
}

// resetAssertChainFromEmpty: the stored column holds, for steps 0..n-1, exactly the chain computeEventChecksum gives from "".
func resetAssertChainFromEmpty(t *testing.T, ctx context.Context, store WorkflowStore, id string, n int) {
	t.Helper()
	hist, err := store.LoadEventHistory(ctx, id)
	if err != nil {
		t.Fatalf("LoadEventHistory(%s): %v", id, err)
	}
	if len(hist) < n {
		t.Fatalf("run %s has %d events, want at least %d", id, len(hist), n)
	}
	stored := resetStoredChecksums(t, store, id)
	prev := ""
	for i := 0; i < n; i++ {
		want := computeEventChecksum(hist[i], prev)
		if stored[i] == "" || stored[i] != want {
			t.Fatalf("run %s step %d: stored checksum %q, want %q (the chain recomputed from \"\" under this run's id)", id, i, stored[i], want)
		}
		prev = want
	}
}

func resetSameEvent(a, b EventRecord) bool { return reflect.DeepEqual(a, b) }

// resetOpenArm brings a fresh run to an open status with n call events. "suspended" has no arm: finalize_workflow_status refuses it
// as a final status, so no run reaches it through the store. It returns the id and the worker that holds it ("" when none).
func resetOpenArm(t *testing.T, ctx context.Context, store WorkflowStore, name, status string, n int) (id, worker string) {
	t.Helper()
	id = newIntentWorkflow(t, ctx, store, name)
	switch status {
	case "ready":
		resetCalls(t, ctx, store, id, n)
	case "running":
		worker = "w-reset-old"
		if _, err := claimSpecific(t, ctx, store, id, worker); err != nil {
			t.Fatalf("claim: %v", err)
		}
		resetCalls(t, ctx, store, id, n)
	default:
		t.Fatalf("no arm %q", status)
	}
	if got := statusOf(t, ctx, store, id); got != status {
		t.Fatalf("arm %s: the run is %q", status, got)
	}
	return id, worker
}

// resetFailedRun returns a claimed run, with n call events, that FailWorkflow settled as failed.
func resetFailedRun(t *testing.T, ctx context.Context, store WorkflowStore, name string, n int) string {
	t.Helper()
	id := newIntentWorkflow(t, ctx, store, name)
	wf, err := claimSpecific(t, ctx, store, id, "w-reset-fail")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	resetCalls(t, ctx, store, id, n)
	if err := store.FailWorkflow(ctx, id, "w-reset-fail", wf.Generation, "boom", ErrUnknown.String(), "call", nil); err != nil {
		t.Fatalf("FailWorkflow: %v", err)
	}
	return id
}

func resetRefused(t *testing.T, err error, class, sentinel error, mention ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the reset was accepted, want a refusal (%v)", sentinel)
	}
	if class != nil && !errors.Is(err, class) {
		t.Errorf("error %q is not class %v", err, class)
	}
	if sentinel != nil && !errors.Is(err, sentinel) {
		t.Errorf("error %q does not wrap %v", err, sentinel)
	}
	for _, m := range mention {
		if !strings.Contains(err.Error(), m) {
			t.Errorf("error %q does not mention %q", err, m)
		}
	}
}

// resetSnapshot is what a refusal must leave alone.
type resetSnapshot struct {
	instances  int
	status     string
	generation int64
	events     int
}

func resetTake(t *testing.T, ctx context.Context, store WorkflowStore, id string) resetSnapshot {
	t.Helper()
	snap := resetTakeLite(t, ctx, store, id)
	snap.instances = resetCount(t, store, `SELECT COUNT(*) FROM workflow_instances`)
	return snap
}

// resetTakeLite is resetTake without the raw instance count, for a store on a tenant-bound pool (the pool the test reads through sets no tenant).
func resetTakeLite(t *testing.T, ctx context.Context, store WorkflowStore, id string) resetSnapshot {
	t.Helper()
	wf, err := store.GetWorkflowByID(ctx, id)
	if err != nil || wf == nil {
		t.Fatalf("GetWorkflowByID(%s) = (%v, %v)", id, wf, err)
	}
	hist, _ := store.LoadEventHistory(ctx, id)
	return resetSnapshot{
		status:     wf.Status,
		generation: wf.Generation,
		events:     len(hist),
	}
}

func resetAssertUntouched(t *testing.T, ctx context.Context, store WorkflowStore, id string, before resetSnapshot) {
	t.Helper()
	if after := resetTake(t, ctx, store, id); after != before {
		t.Errorf("a refused reset changed something: before %+v, after %+v", before, after)
	}
}

// T1. An open run is closed and a new run replays the prefix.
func TestAResetOfAnOpenRunClosesItAndStartsARunThatReplaysThePrefix(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			for _, status := range []string{"running", "ready"} {
				status := status
				t.Run(status, func(t *testing.T) {
					store, teardown := backend.Setup(t)
					defer teardown()
					ctx := context.Background()
					old, worker := resetOpenArm(t, ctx, store, "reset-open", status, 5)
					gen := resetGen(t, ctx, store, old)
					oldHist, _ := store.LoadEventHistory(ctx, old)

					res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: old, Generation: gen, Step: 3, Operator: "tester"})
					if err != nil {
						t.Fatalf("ResetRun: %v", err)
					}
					if res.NewRunID == "" || res.NewRunID == old || !res.OldClosed || res.Step != 3 || res.OldStatus != status {
						t.Fatalf("result = %+v", res)
					}
					if res.ReexecutesFrom == nil || res.ReexecutesFrom.Step != 3 || res.ReexecutesFrom.EventType != string(EventTypeCall) {
						t.Errorf("ReexecutesFrom = %+v, want the call at step 3", res.ReexecutesFrom)
					}

					// The old run: terminated, generation bumped, unowned, marked, audited, its own events untouched.
					wf, err := store.GetWorkflowByID(ctx, old)
					if err != nil || wf == nil {
						t.Fatalf("old run: (%v, %v)", wf, err)
					}
					if wf.Status != statusTerminated || wf.Generation != gen+1 || wf.ErrorOp != "reset" || wf.AssignedTo != "" {
						t.Errorf("old run = status %q generation %d (want %d) error_op %q assigned_to %q", wf.Status, wf.Generation, gen+1, wf.ErrorOp, wf.AssignedTo)
					}
					// The reason is what an operator reads on the closed run: who reset it, to which step, and the run that took over.
					if want := resetOldRunMessage(3, res.NewRunID, "tester"); wf.Error != want || wf.ErrorCode != ErrOperator.String() {
						t.Errorf("old run error = (%q, code %q), want (%q, code %q)", wf.Error, wf.ErrorCode, want, ErrOperator.String())
					}
					hist, err := store.LoadEventHistory(ctx, old)
					if err != nil || len(hist) != 6 {
						t.Fatalf("old history = %d events, err %v, want the 5 calls and one audit", len(hist), err)
					}
					for i := 0; i < 5; i++ {
						if !resetSameEvent(hist[i], oldHist[i]) {
							t.Errorf("old step %d changed", i)
						}
					}
					if hist[5].EventType != EventTypeAdminAction || hist[5].Op != adminActionReset {
						t.Errorf("old step 5 = %s/%s, want the reset audit event", hist[5].EventType, hist[5].Op)
					}

					// The new run: ready, linked, the prefix field by field, the chain recomputed from "" under its own id.
					nw, err := store.GetWorkflowByID(ctx, res.NewRunID)
					if err != nil || nw == nil {
						t.Fatalf("new run: (%v, %v)", nw, err)
					}
					if nw.Status != "ready" || nw.ContinuedFrom != old {
						t.Errorf("new run = status %q continued_from %q", nw.Status, nw.ContinuedFrom)
					}
					nhist, err := store.LoadEventHistory(ctx, res.NewRunID)
					if err != nil || len(nhist) != 3 {
						t.Fatalf("new history = %d events, err %v, want 3", len(nhist), err)
					}
					for i := range nhist {
						if !resetSameEvent(nhist[i], oldHist[i]) {
							t.Errorf("new step %d = %+v, want %+v", i, nhist[i], oldHist[i])
						}
					}
					resetAssertChainFromEmpty(t, ctx, store, res.NewRunID, 3)
					if err := store.VerifyWorkflowEvents(ctx, res.NewRunID); err != nil {
						t.Errorf("VerifyWorkflowEvents(new): %v", err)
					}
					if err := validateReplayHistory(nhist, nil); err != nil {
						t.Errorf("the new history does not replay: %v", err)
					}

					// It claims, continues live, and still verifies.
					nwf, err := claimSpecific(t, ctx, store, res.NewRunID, "w-reset-new")
					if err != nil {
						t.Fatalf("the new run is not claimable: %v", err)
					}
					if err := store.AppendEventHistory(ctx, res.NewRunID, EventRecord{Step: 3, EventType: EventTypeCall, Service: "svc", Op: "op3", Request: `{"n":3}`, Response: `{"live":true}`, TimestampMs: time.Now().UnixMilli()}); err != nil {
						t.Fatalf("append step 3 live: %v", err)
					}
					if err := store.VerifyWorkflowEvents(ctx, res.NewRunID); err != nil {
						t.Errorf("VerifyWorkflowEvents(new) after a live step: %v", err)
					}
					_ = nwf

					// The worker that held the old run is fenced out.
					if worker != "" {
						err := store.FinalizeWorkflowSegment(ctx, old, worker, gen, nil, "done", `{}`, "", "", nil, time.Time{})
						if !errors.Is(err, ErrFenceLost) {
							t.Errorf("the old worker's finalize = %v, want ErrFenceLost", err)
						}
					}
					end, err := store.GetTerminalRun(ctx, old)
					if err != nil || end == nil || end.ID != res.NewRunID {
						t.Errorf("GetTerminalRun(old) = (%v, %v), want %s", end, err, res.NewRunID)
					}
				})
			}
		})
	}
}

// T2. A failed run is reset and its old row is left exactly as it was.
func TestAResetOfAFailedRunLeavesTheOldRowAsItIs(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			old := resetFailedRun(t, ctx, store, "reset-failed", 4)
			beforeWF, _ := store.GetWorkflowByID(ctx, old)
			beforeHist, _ := store.LoadEventHistory(ctx, old)

			res, err := resetDo(t, ctx, store, old, 2)
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			if res.OldClosed || res.OldStatus != statusFailed {
				t.Errorf("result = %+v, want a settled old run left alone", res)
			}
			afterWF, _ := store.GetWorkflowByID(ctx, old)
			if !reflect.DeepEqual(beforeWF, afterWF) {
				t.Errorf("the failed run's row changed:\n before %+v\n after  %+v", beforeWF, afterWF)
			}
			afterHist, _ := store.LoadEventHistory(ctx, old)
			if !reflect.DeepEqual(beforeHist, afterHist) {
				t.Errorf("the failed run's history changed")
			}
			nhist, _ := store.LoadEventHistory(ctx, res.NewRunID)
			if len(nhist) != 2 {
				t.Fatalf("new history = %d events, want 2", len(nhist))
			}
			resetAssertChainFromEmpty(t, ctx, store, res.NewRunID, 2)
			nw, _ := store.GetWorkflowByID(ctx, res.NewRunID)
			if nw == nil || nw.Status != "ready" || nw.ContinuedFrom != old {
				t.Errorf("new run = %+v", nw)
			}
		})
	}
}

// T3. No settled status is written by a reset.
func TestAResetOfASettledRunNeverWritesTheOldRow(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			for _, settle := range []string{statusTerminated, statusDeadLettered, statusCancelled, statusDone} {
				settle := settle
				t.Run(settle, func(t *testing.T) {
					store, teardown := backend.Setup(t)
					defer teardown()
					ctx := context.Background()
					id := newIntentWorkflow(t, ctx, store, "reset-settled-"+settle)
					wf, err := claimSpecific(t, ctx, store, id, "w-reset-settle")
					if err != nil {
						t.Fatalf("claim: %v", err)
					}
					resetCalls(t, ctx, store, id, 3)
					switch settle {
					case statusTerminated:
						err = store.TerminateWorkflow(ctx, id, "stop")
					case statusCancelled:
						err = store.CancelWorkflow(ctx, id, "stop")
					case statusDeadLettered:
						err = store.MoveToDeadLetterQueue(ctx, id, "w-reset-settle", wf.Generation, "dlq", ErrUnknown.String(), "call", nil)
					case statusDone:
						err = store.CompleteWorkflow(ctx, id, "w-reset-settle", wf.Generation, `{}`, nil)
					}
					if err != nil {
						t.Fatalf("settle as %s: %v", settle, err)
					}
					if got := statusOf(t, ctx, store, id); got != settle {
						t.Fatalf("the run is %q, want %q", got, settle)
					}
					beforeWF, _ := store.GetWorkflowByID(ctx, id)
					beforeHist, _ := store.LoadEventHistory(ctx, id)
					t.Logf("%s run keeps %d history events", settle, len(beforeHist))
					if len(beforeHist) == 0 {
						t.Fatalf("a %s run settled through the store has no history, so this arm has nothing to copy (a done run FINALIZED by the worker is the case that has none: "+
							"TestAResetOfARunWithNoHistoryToCopyIsRefusedAndSaysWhy)", settle)
					}
					res, err := resetDo(t, ctx, store, id, 2)
					if err != nil {
						t.Fatalf("ResetRun: %v", err)
					}
					if res.OldClosed {
						t.Errorf("a settled run was reported closed")
					}
					afterWF, _ := store.GetWorkflowByID(ctx, id)
					afterHist, _ := store.LoadEventHistory(ctx, id)
					if !reflect.DeepEqual(beforeWF, afterWF) || !reflect.DeepEqual(beforeHist, afterHist) {
						t.Errorf("the %s run was written: before %+v, after %+v", settle, beforeWF, afterWF)
					}
					resetAssertChainFromEmpty(t, ctx, store, res.NewRunID, 2)
				})
			}
		})
	}
}

// resetRunWith creates a claimed run holding exactly recs (steps dense from 0) and leaves it OPEN (`running`), or settles it as failed.
func resetRunWith(t *testing.T, ctx context.Context, store WorkflowStore, name string, recs []EventRecord, settle bool) (id, worker string, gen int64) {
	t.Helper()
	id = newIntentWorkflow(t, ctx, store, name)
	worker = "w-reset-with"
	wf, err := claimSpecific(t, ctx, store, id, worker)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(recs) > 0 {
		if err := store.AppendEventHistoryBatch(ctx, id, recs); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if settle {
		if err := store.FailWorkflow(ctx, id, worker, wf.Generation, "boom", ErrUnknown.String(), "call", nil); err != nil {
			t.Fatalf("FailWorkflow: %v", err)
		}
	}
	return id, worker, resetGen(t, ctx, store, id)
}

func resetCall(step int) EventRecord {
	return EventRecord{Step: step, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", step),
		Request: fmt.Sprintf(`{"n":%d}`, step), Response: `{"ok":true}`, TimestampMs: time.Now().UnixMilli()}
}

func resetCalls2(n int) []EventRecord {
	out := make([]EventRecord, n)
	for i := range out {
		out[i] = resetCall(i)
	}
	return out
}

// T4. Retention removed the history.
func TestAResetOfARunWhoseHistoryRetentionRemovedIsRefused(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id, _, _ := resetRunWith(t, ctx, store, "reset-swept", resetCalls2(3), true)
			if n, err := store.DeleteExpiredEvents(ctx, time.Now().Add(time.Hour)); err != nil || n == 0 {
				t.Fatalf("DeleteExpiredEvents = (%d, %v), want it to remove the failed run's history", n, err)
			}
			if swept, err := store.IsHistorySwept(ctx, id); err != nil || !swept {
				t.Fatalf("IsHistorySwept = (%v, %v), want true", swept, err)
			}
			before := resetTake(t, ctx, store, id)
			_, err := resetDo(t, ctx, store, id, 1)
			resetRefused(t, err, ErrAdminStateConflict, errResetHistoryRemoved, "--retention-days")
			resetAssertUntouched(t, ctx, store, id, before)
		})
	}
}

// T5. A compacted run cannot be reset at any step.
func TestAResetOfACompactedRunIsRefusedAtEveryStep(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id, _, _ := resetRunWith(t, ctx, store, "reset-compacted", resetCalls2(12), true)
			if err := CompactWorkflowHistory(ctx, store, id, 4, nil); err != nil {
				t.Fatalf("CompactWorkflowHistory: %v", err)
			}
			cs, err := store.LoadCompactionState(ctx, id)
			if err != nil || cs == nil {
				t.Fatalf("the run was not compacted: (%v, %v)", cs, err)
			}
			first := cs.firstRetainedStep()
			if first < 2 {
				t.Fatalf("first retained step = %d, want compaction to have removed some rows", first)
			}
			before := resetTake(t, ctx, store, id)
			for _, n := range []int{1, first, first + 1} {
				_, err := resetDo(t, ctx, store, id, n)
				resetRefused(t, err, ErrAdminStateConflict, errResetCompacted, fmt.Sprintf("below %d", first))
				resetAssertUntouched(t, ctx, store, id, before)
			}
		})
	}
}

// T6. A prefix a reset cannot replay is refused, naming the step.
func TestAResetRefusesAPrefixItCannotReplay(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			type row struct {
				name    string
				recs    func() []EventRecord
				n       int
				class   error
				want    error
				mention string
			}
			withEvent := func(ev EventRecord) func() []EventRecord {
				return func() []EventRecord {
					r := resetCalls2(2)
					ev.Step = 2
					return append(r, ev, resetCall(3))
				}
			}
			rows := []row{
				{"a defer-segment event", withEvent(EventRecord{EventType: EventTypeCall, Service: "s", Op: "o", Request: `{}`, Response: `{}`, InDeferSegment: true}), 4, ErrAdminStateConflict, errResetUnreplayable, "step 2"},
				{"a defer-phase event", withEvent(EventRecord{EventType: EventTypeCall, Service: "s", Op: "o", Request: `{}`, Response: `{}`, InDeferPhase: true}), 4, ErrAdminStateConflict, errResetUnreplayable, "step 2"},
				{"a child workflow", withEvent(EventRecord{EventType: EventTypeChildWorkflow, ChildName: "c", ChildInput: `{}`, RunID: "child-1"}), 4, ErrAdminStateConflict, errResetUnreplayable, "step 2"},
				{"a promise", withEvent(EventRecord{EventType: EventTypeCreatePromise, PromiseName: "p", PromiseID: "p-1"}), 4, ErrAdminStateConflict, errResetUnreplayable, "step 2"},
				{"an update request", withEvent(EventRecord{EventType: EventTypeUpdateReceived, Service: "u", Op: "u"}), 4, ErrAdminStateConflict, errResetUnreplayable, "step 2"},
				{"step 0", func() []EventRecord { return resetCalls2(3) }, 0, ErrAdminBadRequest, nil, "step must be >= 1"},
				{"a step past the end", func() []EventRecord { return resetCalls2(3) }, 4, ErrAdminBadRequest, errResetStepOutOfRange, "outside"},
				// D6: the cut between a failed attempt and what follows. N=3 cuts [call_attempt_failed@2, call@3]; N=2 cuts nothing.
				{"a cut after a failed attempt", func() []EventRecord {
					r := resetCalls2(2)
					return append(r,
						EventRecord{Step: 2, EventType: EventTypeCallAttemptFailed, Service: "s", Op: "o", Err: "e1", TimestampMs: time.Now().UnixMilli()},
						EventRecord{Step: 3, EventType: EventTypeCall, Service: "s", Op: "o", Request: `{}`, Response: `{}`, TimestampMs: time.Now().UnixMilli()})
				}, 3, ErrAdminBadRequest, errResetCutsACall, "Reset to step 2"},
				{"a cut between an await and its delivery", func() []EventRecord {
					r := resetCalls2(2)
					return append(r,
						EventRecord{Step: 2, EventType: EventTypeAwaitSignals, SignalNames: `["a"]`, TimeoutMs: 5000, TimestampMs: time.Now().UnixMilli()},
						EventRecord{Step: 3, EventType: EventTypeSignalReceived, SignalName: "a", SignalPayload: `{}`, TimestampMs: time.Now().UnixMilli()})
				}, 3, ErrAdminBadRequest, errResetCutsACall, "Reset to step 2"},
				{"a cut between two stream chunks", func() []EventRecord {
					r := resetCalls2(1)
					return append(r,
						EventRecord{Step: 1, EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: "a", TimestampMs: time.Now().UnixMilli()},
						EventRecord{Step: 2, EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: "b", TimestampMs: time.Now().UnixMilli()},
						EventRecord{Step: 3, EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: "c", StreamFinish: true, TimestampMs: time.Now().UnixMilli()})
				}, 2, ErrAdminBadRequest, errResetCutsACall, "Reset to step 1"},
			}
			for _, r := range rows {
				r := r
				t.Run(strings.ReplaceAll(r.name, " ", "_"), func(t *testing.T) {
					store, teardown := backend.Setup(t)
					defer teardown()
					ctx := context.Background()
					id, _, gen := resetRunWith(t, ctx, store, "reset-refuse", r.recs(), false)
					before := resetTake(t, ctx, store, id)
					_, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: r.n, Operator: "tester"})
					resetRefused(t, err, r.class, r.want, r.mention)
					resetAssertUntouched(t, ctx, store, id, before)
				})
			}

			// The cut rows' controls: the same history, reset AT the call's first step, is accepted.
			t.Run("a_cut_at_the_calls_first_step_is_accepted", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				recs := append(resetCalls2(2),
					EventRecord{Step: 2, EventType: EventTypeCallAttemptFailed, Service: "s", Op: "o", Err: "e1", TimestampMs: time.Now().UnixMilli()},
					EventRecord{Step: 3, EventType: EventTypeCall, Service: "s", Op: "o", Request: `{}`, Response: `{}`, TimestampMs: time.Now().UnixMilli()})
				id, _, gen := resetRunWith(t, ctx, store, "reset-cut-ok", recs, false)
				res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 2, Operator: "tester"})
				if err != nil || res.NewRunID == "" {
					t.Fatalf("a reset to step 2 = (%+v, %v), want it accepted", res, err)
				}
			})

			t.Run("a_stale_generation", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, _, gen := resetRunWith(t, ctx, store, "reset-gen", resetCalls2(3), false)
				before := resetTake(t, ctx, store, id)
				_, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen + 7, Step: 2, Operator: "tester"})
				resetRefused(t, err, ErrAdminGenerationMismatch, nil)
				resetAssertUntouched(t, ctx, store, id, before)
			})

			t.Run("a_second_reset_and_a_continued_run", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id := resetFailedRun(t, ctx, store, "reset-twice", 4)
				if _, err := resetDo(t, ctx, store, id, 2); err != nil {
					t.Fatalf("first reset: %v", err)
				}
				before := resetTake(t, ctx, store, id)
				_, err := resetDo(t, ctx, store, id, 2)
				resetRefused(t, err, ErrAdminStateConflict, errResetHasSuccessor, "successor")
				resetAssertUntouched(t, ctx, store, id, before)

				parent := newIntentWorkflow(t, ctx, store, "reset-continued-parent")
				first := settleRunOpen(t, ctx, store, parent)
				_ = continueChain(t, ctx, store, first)
				_, err = resetDo(t, ctx, store, first, 1)
				if err == nil {
					t.Errorf("a reset of a run that continued as new was accepted")
				}
			})
		})
	}
}

// T7. A tampered prefix is refused, not re-chained.
func TestAResetRefusesATamperedPrefixRatherThanRechainingIt(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id, _, gen := resetRunWith(t, ctx, store, "reset-tampered", resetCalls2(4), false)
			db, d, _ := resetDB(t, store)

			// CONTROL: the untouched chain is accepted at N=1 on a sibling run, so the refusal below is the tamper and not the fixture.
			sibling, _, sgen := resetRunWith(t, ctx, store, "reset-untampered", resetCalls2(4), false)
			if _, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: sibling, Generation: sgen, Step: 3, Operator: "tester"}); err != nil {
				t.Fatalf("CONTROL: the untampered run was refused: %v", err)
			}

			// The event's content is in `payload` (it overrides the flat columns on read), so that is the column a tamper has to change.
			var payload string
			if err := db.QueryRow(resetQ(d, `SELECT payload FROM event_history WHERE workflow_id = ? AND step = ?`), id, 1).Scan(&payload); err != nil || !strings.Contains(payload, "op1") {
				t.Fatalf("read the step 1 payload = (%q, %v), want it to name op1", payload, err)
			}
			if _, err := db.Exec(resetQ(d, `UPDATE event_history SET payload = ? WHERE workflow_id = ? AND step = ?`), strings.Replace(payload, "op1", "opX", 1), id, 1); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			before := resetTake(t, ctx, store, id)
			_, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
			resetRefused(t, err, ErrAdminStateConflict, errResetChainBroken, "step 1")
			resetAssertUntouched(t, ctx, store, id, before)
			// A prefix BEFORE the tampered step still verifies.
			if _, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 1, Operator: "tester"}); err != nil {
				t.Errorf("a reset to a step before the tampered one = %v, want it accepted", err)
			}
		})
	}
}

// T9. What the reset drops is reported.
func TestAResetReportsWhatItDropped(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			recs := append(resetCalls2(2),
				EventRecord{Step: 2, EventType: EventTypeSignalReceived, SignalName: "s", SignalPayload: `{}`, TimestampMs: time.Now().UnixMilli()},
				EventRecord{Step: 3, EventType: EventTypeSignalReceived, SignalName: "s", SignalPayload: `{}`, TimestampMs: time.Now().UnixMilli()},
				resetCall(4))
			id, _, gen := resetRunWith(t, ctx, store, "reset-dropped", recs, false)
			if err := store.DeliverSignal(ctx, id, "pending", `{}`); err != nil {
				t.Fatalf("DeliverSignal: %v", err)
			}
			if err := store.CreatePromise(ctx, id, "pr", "pr-"+id); err != nil {
				t.Fatalf("CreatePromise: %v", err)
			}
			if _, err := store.(interface {
				StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error)
			}).StartChildWorkflow(ctx, id, "intent-workflow", `{}`, 1, "ABANDON", 0); err != nil {
				t.Fatalf("StartChildWorkflow: %v", err)
			}
			res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 2, Operator: "tester"})
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			if res.DroppedSignals != 2 || res.PendingSignalsLeft != 1 || res.DroppedPromises != 1 || res.DroppedChildren != 1 {
				t.Errorf("dropped = signals %d pending %d promises %d children %d, want 2/1/1/1", res.DroppedSignals, res.PendingSignalsLeft, res.DroppedPromises, res.DroppedChildren)
			}
			if res.ReexecutesFrom == nil || res.ReexecutesFrom.Step != 2 || res.ReexecutesFrom.EventType != string(EventTypeSignalReceived) {
				t.Errorf("ReexecutesFrom = %+v, want the signal_received at step 2", res.ReexecutesFrom)
			}
		})
	}
}

// T10. Another tenant's run is not found, and is not changed.
func TestAResetOfAnotherTenantsRunFindsNothing(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			mt, ok := backend.(MultiTenantStoreBackend)
			if !ok {
				t.Fatalf("%s backend does not implement MultiTenantStoreBackend", backend.Name())
			}
			const tenantA = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
			const tenantB = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
			storeA, teardownA := mt.SetupForTenant(t, tenantA)
			defer teardownA()
			storeB, teardownB := mt.SetupForTenant(t, tenantB)
			defer teardownB()
			ctx := context.Background()
			def := &WorkflowDef{Name: "reset-oracle", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}
			if err := storeA.DeployWorkflowDef(ctx, def); err != nil {
				t.Fatalf("DeployWorkflowDef: %v", err)
			}
			id, _, err := storeA.StartNewRun(ctx, "", def.Name, 1, []byte(`{}`), "reset-oracle-a", tenantA, 0)
			if err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			wf, err := claimSpecific(t, ctx, storeA, id, "w-oracle")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			resetCalls(t, ctx, storeA, id, 3)
			before := resetTakeLite(t, ctx, storeA, id)

			_, err = ResetRun(ctx, storeB, ResetRunRequest{WorkflowID: id, Generation: wf.Generation, Step: 2, Operator: "tester"})
			resetRefused(t, err, ErrAdminNotFound, nil)
			if after := resetTakeLite(t, ctx, storeA, id); after != before {
				t.Errorf("another tenant's refused reset changed the run: before %+v, after %+v", before, after)
			}

			// CONTROL: its own tenant resets it.
			if _, err := ResetRun(ctx, storeA, ResetRunRequest{WorkflowID: id, Generation: wf.Generation, Step: 2, Operator: "tester"}); err != nil {
				t.Errorf("CONTROL: the owning tenant's reset = %v", err)
			}
		})
	}
}

// T11. A signal or a cancel to a reset run reaches the new run, and a cancel request is carried or reported dropped.
func TestASignalOrCancelToAResetRunReachesTheNewRun(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			failed := resetFailedRun(t, ctx, store, "reset-forward", 3)
			res, err := resetDo(t, ctx, store, failed, 2)
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			rcpt, err := store.(SignalReceiptStore).DeliverSignalReceipt(ctx, failed, "go", `{}`, "")
			if err != nil || rcpt.DeliveredTo != res.NewRunID || !rcpt.Forwarded {
				t.Errorf("a signal to the reset run = (%+v, %v), want it delivered to %s", rcpt, err, res.NewRunID)
			}
			if got := drainSignalPayloads(t, ctx, store, res.NewRunID, "go"); len(got) != 1 {
				t.Errorf("the new run holds %d deliveries, want 1", len(got))
			}
			for _, verb := range settleVerbs {
				verb := verb
				t.Run(verb.name, func(t *testing.T) {
					id := resetFailedRun(t, ctx, store, "reset-forward-"+verb.name, 3)
					r, err := resetDo(t, ctx, store, id, 2)
					if err != nil {
						t.Fatalf("ResetRun: %v", err)
					}
					rec, err := verb.receipt(ctx, store, id, "from the old id")
					if err != nil || rec.SettledRun != r.NewRunID || !rec.Forwarded {
						t.Errorf("%s to the reset run = (%+v, %v), want SettledRun %s", verb.name, rec, err, r.NewRunID)
					}
					if got := statusOf(t, ctx, store, r.NewRunID); got != verb.status {
						t.Errorf("the new run is %q after %s, want %q", got, verb.name, verb.status)
					}
				})
			}

			// A cancel requested on an OPEN run is carried; on a settled one it is not, and the reply says so.
			open, _, gen := resetRunWith(t, ctx, store, "reset-cancel-open", resetCalls2(3), false)
			if err := store.RequestCancellation(ctx, open, "stop it"); err != nil {
				t.Fatalf("RequestCancellation: %v", err)
			}
			or, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: open, Generation: gen, Step: 2, Operator: "tester"})
			if err != nil {
				t.Fatalf("ResetRun (open, flagged): %v", err)
			}
			if got, reason, err := store.CheckCancellation(ctx, or.NewRunID); err != nil || !got || reason != "stop it" {
				t.Errorf("the new run's cancellation = (%v, %q, %v), want it carried", got, reason, err)
			}
			if or.CancelRequestDropped {
				t.Errorf("CancelRequestDropped is set for an open run, whose flag was carried")
			}

			settled, worker, _ := resetRunWith(t, ctx, store, "reset-cancel-settled", resetCalls2(3), false)
			if err := store.RequestCancellation(ctx, settled, "stop it"); err != nil {
				t.Fatalf("RequestCancellation: %v", err)
			}
			wf, _ := store.GetWorkflowByID(ctx, settled)
			if err := store.FailWorkflow(ctx, settled, worker, wf.Generation, "boom", ErrUnknown.String(), "call", nil); err != nil {
				t.Fatalf("FailWorkflow: %v", err)
			}
			sr, err := resetDo(t, ctx, store, settled, 2)
			if err != nil {
				t.Fatalf("ResetRun (settled, flagged): %v", err)
			}
			if got, _, err := store.CheckCancellation(ctx, sr.NewRunID); err != nil || got {
				t.Errorf("the new run of a settled flagged run has cancellation = (%v, %v), want none", got, err)
			}
			if !sr.CancelRequestDropped {
				t.Errorf("CancelRequestDropped is not set for a settled run that carried a cancel request")
			}
		})
	}
}

// T12. A run that was reset cannot be redriven.
func TestARunThatWasResetCannotBeRedriven(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id := resetFailedRun(t, ctx, store, "reset-redrive", 3)
			res, err := resetDo(t, ctx, store, id, 2)
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			gen := resetGen(t, ctx, store, id)

			// The engine's early answer names the successor.
			err = ReReplay(ctx, store, id, gen, "tester")
			resetRefused(t, err, ErrAdminStateConflict, nil, res.NewRunID)
			// The store statement refuses it on its own, which is what closes the race: call it past the engine's pre-check.
			err = store.AdminReReplay(ctx, id, gen, "tester")
			resetRefused(t, err, ErrAdminStateConflict, nil, res.NewRunID)
			if got := statusOf(t, ctx, store, id); got != statusFailed {
				t.Errorf("the reset run is %q after a refused re-replay, want it left failed", got)
			}
			if g := resetGen(t, ctx, store, id); g != gen {
				t.Errorf("the generation moved from %d to %d on a refused re-replay", gen, g)
			}

			// A dead-lettered reset run is not retried, by either door.
			dl, worker, dgen := resetRunWith(t, ctx, store, "reset-redrive-dlq", resetCalls2(3), false)
			if err := store.MoveToDeadLetterQueue(ctx, dl, worker, dgen, "dlq", ErrUnknown.String(), "call", nil); err != nil {
				t.Fatalf("MoveToDeadLetterQueue: %v", err)
			}
			if _, err := resetDo(t, ctx, store, dl, 2); err != nil {
				t.Fatalf("ResetRun (dead-lettered): %v", err)
			}
			err = RetryWorkflow(ctx, store, dl)
			resetRefused(t, err, ErrAdminStateConflict, nil, "successor")
			if err := store.RetryWorkflow(ctx, dl); err != nil {
				t.Fatalf("store.RetryWorkflow on a reset run = %v, want a silent no-op (the gate is in the statement, so a malformed one fails here)", err)
			}
			if got := statusOf(t, ctx, store, dl); got != statusDeadLettered {
				t.Errorf("the reset dead-lettered run is %q after a retry, want it left dead_lettered", got)
			}

			// A retry that starts WHILE a reset of the dead-lettered run is in flight (SQL Server under snapshot isolation has a test of its own below).
			resetRetryRaceArm(t, ctx, store, "default")

			// CONTROL: a failed run that was NOT reset is re-replayable, so the refusals above are the successor and not the verb.
			plain := resetFailedRun(t, ctx, store, "reset-redrive-control", 3)
			if err := ReReplay(ctx, store, plain, resetGen(t, ctx, store, plain), "tester"); err != nil {
				t.Errorf("CONTROL: re-replay of a failed run with no successor = %v", err)
			}
		})
	}
}

// resetKeyRow reads the concurrency_keys row for a key's text: its owner and expiry. ok is false when there is none.
func resetKeyRow(t *testing.T, store WorkflowStore, key string) (owner string, expires time.Time, ok bool) {
	t.Helper()
	db, d, _ := resetDB(t, store)
	err := db.QueryRow(resetQ(d, `SELECT workflow_id, expires_at FROM concurrency_keys WHERE key_text = ?`), key).Scan(&owner, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read concurrency_keys row %q: %v", key, err)
	}
	return owner, expires, true
}

// resetExpiryNear reports whether got is about ttl from now, measured against a control row taken through the store's own AcquireConcurrencyKey with the
// same ttl, so the comparison does not depend on this process's clock or time zone (a MySQL timestamp is not read back in UTC).
func resetExpiryNear(t *testing.T, store WorkflowStore, got time.Time, ttl time.Duration) bool {
	t.Helper()
	ctx := context.Background()
	ctl := fmt.Sprintf("reset-expiry-control-%d", time.Now().UnixNano())
	// concurrency_keys.workflow_id references a real run, so the control's holder is one.
	holder := newIntentWorkflow(t, ctx, store, "reset-expiry-control-holder")
	if ok, err := store.AcquireConcurrencyKey(ctx, ctl, holder, ttl); err != nil || !ok {
		t.Fatalf("control key: (%v, %v)", ok, err)
	}
	_, want, ok := resetKeyRow(t, store, ctl)
	if !ok {
		t.Fatalf("the control key has no row")
	}
	d := got.Sub(want)
	return d > -3*time.Minute && d < 3*time.Minute
}

// resetLockEvent is the acquire_lock record a guest leaves for a lock it took.
func resetLockEvent(step int, key string, ttlMs int64) EventRecord {
	return EventRecord{Step: step, EventType: EventTypeAcquireLock, LockKey: key, LockTTLMs: ttlMs, LockAcquired: 1, TimestampMs: time.Now().UnixMilli()}
}

func resetScopeEvent(step int, key string) EventRecord {
	return EventRecord{Step: step, EventType: EventTypeScopeAcquired, ScopeKey: key, TimestampMs: time.Now().UnixMilli()}
}

// resetAcquire takes a key for a run through the store, as the guest's AcquireLock does.
func resetAcquire(t *testing.T, store WorkflowStore, key, run string, ttl time.Duration) {
	t.Helper()
	if ok, err := store.AcquireConcurrencyKey(context.Background(), key, run, ttl); err != nil || !ok {
		t.Fatalf("AcquireConcurrencyKey(%q, %s) = (%v, %v)", key, run, ok, err)
	}
}

// T8. The queue slot moves in the reset's own transaction.
func TestAResetMovesTheQueueSlotInItsOwnTransaction(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()
			db := queueClaimTestDB(t, store)
			name := queueTestName("reset-queue")
			qs := NewQueueStore(db, backend.Name())
			if err := qs.CreateQueue(ctx, DefaultTenantUUID, name, 1, nil, nil, nil); err != nil {
				t.Fatalf("CreateQueue: %v", err)
			}
			starter := store.(claimQueueConcurrencyKeyStarter)
			var ids []string
			for i := 0; i < 2; i++ {
				id, _, err := starter.StartNewRunWithConcurrencyKey(ctx, fmt.Sprintf("reset-q-%d-%d", i, time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0, name)
				if err != nil {
					t.Fatalf("start run %d: %v", i, err)
				}
				ids = append(ids, id)
			}
			claimed, err := store.ClaimWorkflows(ctx, "w-queue-old", 10)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("ClaimWorkflows = (%d runs, %v), want exactly the one the limit admits", len(claimed), err)
			}
			old := claimed[0].ID
			resetCalls(t, ctx, store, old, 4)
			holder := func() (run string, worker sql.NullString, expires time.Time, n int) {
				rows, err := db.Query(resetQ(backendDialect(store), `SELECT workflow_id, worker_id, expires_at FROM queue_holders WHERE queue_name = ?`), name)
				if err != nil {
					t.Fatalf("read holders: %v", err)
				}
				defer rows.Close()
				for rows.Next() {
					n++
					if err := rows.Scan(&run, &worker, &expires); err != nil {
						t.Fatalf("scan: %v", err)
					}
				}
				return
			}
			if run, w, _, n := holder(); n != 1 || run != old || w.String != "w-queue-old" {
				t.Fatalf("before the reset the holder is (%q, %q, n=%d), want (%s, w-queue-old, 1)", run, w.String, n, old)
			}
			gen := resetGen(t, ctx, store, old)

			// ROLLBACK ARM: a failure after every move leaves the old holder, no new run, the old run open and unchanged.
			before := resetTake(t, ctx, store, old)
			boom := errors.New("injected failure after the moves")
			_, err = ResetRun(withResetFailAfterMove(ctx, boom), store, ResetRunRequest{WorkflowID: old, Generation: gen, Step: 2, Operator: "tester"})
			if !errors.Is(err, boom) {
				t.Fatalf("ResetRun with a failpoint = %v, want the injected error", err)
			}
			resetAssertUntouched(t, ctx, store, old, before)
			if run, w, _, n := holder(); n != 1 || run != old || w.String != "w-queue-old" {
				t.Errorf("after a rolled-back reset the holder is (%q, %q, n=%d), want it still (%s, w-queue-old, 1): neither held nor acquired", run, w.String, n, old)
			}

			res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: old, Generation: gen, Step: 2, Operator: "tester"})
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			run, w, expires, n := holder()
			if n != 1 || run != res.NewRunID || w.Valid {
				t.Fatalf("after the reset the holder is (%q, worker %v, n=%d), want one row (%s, NULL)", run, w, n, res.NewRunID)
			}
			// A registered queue's slot is in queue_holders: the reset gave the new run no concurrency_keys row for the queue's name.
			if rows := resetCount(t, store, `SELECT COUNT(*) FROM concurrency_keys WHERE workflow_id = ?`, res.NewRunID); rows != 0 {
				t.Errorf("the new run has %d concurrency_keys rows, want 0 for a run on a registered queue", rows)
			}

			// The new run is claimable and the second queued run is still refused by the limit.
			next, err := store.ClaimWorkflows(ctx, "w-queue-new", 10)
			if err != nil {
				t.Fatalf("ClaimWorkflows after the reset: %v", err)
			}
			// After the claim, not before: the expiry control makes a run of its own, which a claim would take.
			if !resetExpiryNear(t, store, expires, claimedKeyTTL) {
				t.Errorf("the moved holder expires at %v, want about claimedKeyTTL from now", expires)
			}
			if len(next) != 1 || next[0].ID != res.NewRunID {
				got := []string{}
				for _, c := range next {
					got = append(got, c.ID)
				}
				t.Errorf("claimed %v after the reset, want exactly the new run %s (the other queued run %v must stay refused by the limit)", got, res.NewRunID, ids)
			}
		})
	}
}

// backendDialect is a store's dialect.
func backendDialect(store WorkflowStore) Dialect {
	switch s := store.(type) {
	case *PostgresStore:
		return s.dialect
	case *MySQLStore:
		return s.dialect
	case *MSSQLStore:
		return s.dialect
	}
	panic(fmt.Sprintf("no dialect for %T", store))
}

// T13. A reset holds exactly the keys the prefix holds.
func TestAResetHoldsExactlyTheKeysThePrefixHolds(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			const lockTTLMs = 600000

			t.Run("a_settled_run_re-takes_a_lock_the_prefix_never_released", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, worker, gen := resetRunWith(t, ctx, store, "reset-lock-a", append(resetCalls2(1), resetLockEvent(1, "L-a", lockTTLMs), resetCall(2)), false)
				resetAcquire(t, store, "L-a", id, 10*time.Minute)
				if err := store.FailWorkflow(ctx, id, worker, gen, "boom", ErrUnknown.String(), "call", nil); err != nil {
					t.Fatalf("FailWorkflow: %v", err)
				}
				if _, _, ok := resetKeyRow(t, store, "L-a"); ok {
					t.Fatalf("a failed run still owns its lock row, so this arm would not exercise the re-take")
				}
				res, err := resetDo(t, ctx, store, id, 3)
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				owner, expires, ok := resetKeyRow(t, store, "L-a")
				if !ok || owner != res.NewRunID || !resetExpiryNear(t, store, expires, lockTTLMs*time.Millisecond) {
					t.Errorf("lock L-a = (owner %q, expires %v, row %v), want the new run %s with the event's ttl", owner, expires, ok, res.NewRunID)
				}
				// The replayed critical section is held, so another workflow cannot enter it.
				if got, err := store.AcquireConcurrencyKey(ctx, "L-a", newIntentWorkflow(t, ctx, store, "reset-intruder"), time.Minute); err != nil || got {
					t.Errorf("another workflow acquired L-a = (%v, %v) while the new run holds it", got, err)
				}
			})

			t.Run("an_open_run_moves_what_the_prefix_holds_and_drops_what_it_took_after", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				recs := append(resetCalls2(1), resetLockEvent(1, "L-b", lockTTLMs), resetCall(2), resetCall(3), resetLockEvent(4, "M-b", lockTTLMs))
				id, _, gen := resetRunWith(t, ctx, store, "reset-lock-b", recs, false)
				resetAcquire(t, store, "L-b", id, 10*time.Minute)
				resetAcquire(t, store, "M-b", id, 10*time.Minute)
				res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				if owner, _, ok := resetKeyRow(t, store, "L-b"); !ok || owner != res.NewRunID {
					t.Errorf("L-b = (owner %q, row %v), want it moved to %s", owner, ok, res.NewRunID)
				}
				if _, _, ok := resetKeyRow(t, store, "M-b"); ok {
					t.Errorf("M-b, taken at step 4 (at or after the cut), is still held")
				}
				// The re-executed AcquireLock at step 4 gets its lock, as the old run did.
				if got, err := store.AcquireConcurrencyKey(ctx, "M-b", res.NewRunID, time.Minute); err != nil || !got {
					t.Errorf("the new run's re-executed AcquireLock(M-b) = (%v, %v), want true", got, err)
				}
			})

			t.Run("another_workflow_holding_the_lock_refuses_and_writes_nothing", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, worker, gen := resetRunWith(t, ctx, store, "reset-lock-c", append(resetCalls2(1), resetLockEvent(1, "L-c", lockTTLMs), resetCall(2)), false)
				resetAcquire(t, store, "L-c", id, 10*time.Minute)
				if err := store.FailWorkflow(ctx, id, worker, gen, "boom", ErrUnknown.String(), "call", nil); err != nil {
					t.Fatalf("FailWorkflow: %v", err)
				}
				someoneElse := newIntentWorkflow(t, ctx, store, "reset-someone-else")
				resetAcquire(t, store, "L-c", someoneElse, 10*time.Minute)
				before := resetTake(t, ctx, store, id)
				_, err := resetDo(t, ctx, store, id, 3)
				resetRefused(t, err, ErrAdminStateConflict, errResetKeyHeldElsewhere, "L-c")
				resetAssertUntouched(t, ctx, store, id, before)
				if owner, _, _ := resetKeyRow(t, store, "L-c"); owner != someoneElse {
					t.Errorf("L-c is owned by %q after the refusal, want it left with %s", owner, someoneElse)
				}
			})

			t.Run("an_expired_unreaped_lock_row_moves_with_a_fresh_expiry", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, _, gen := resetRunWith(t, ctx, store, "reset-lock-g", append(resetCalls2(1), resetLockEvent(1, "L-g", lockTTLMs), resetCall(2)), false)
				resetAcquire(t, store, "L-g", id, time.Millisecond)
				time.Sleep(1100 * time.Millisecond)
				res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				owner, expires, ok := resetKeyRow(t, store, "L-g")
				if !ok || owner != res.NewRunID || !resetExpiryNear(t, store, expires, lockTTLMs*time.Millisecond) {
					t.Errorf("L-g = (owner %q, expires %v, row %v), want the new run with a FRESH expiry, not the expired one", owner, expires, ok)
				}
			})

			t.Run("a_scope_is_moved_only_when_the_old_run_still_owns_it", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				// d1: open, owns X, nothing scope-related at or after the cut.
				id, _, gen := resetRunWith(t, ctx, store, "reset-scope-d1", append(resetCalls2(1), resetScopeEvent(1, "vo:t:X1"), resetCall(2), resetCall(3)), false)
				resetAcquire(t, store, "vo:t:X1", id, 24*time.Hour)
				res, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				if err != nil {
					t.Fatalf("d1: ResetRun: %v", err)
				}
				if owner, expires, ok := resetKeyRow(t, store, "vo:t:X1"); !ok || owner != res.NewRunID || !resetExpiryNear(t, store, expires, 24*time.Hour) {
					t.Errorf("d1: scope = (owner %q, expires %v, row %v), want moved to %s for 24h", owner, expires, ok, res.NewRunID)
				}

				// d2: the prefix took X, then the guest cleared it (no event; the row is released).
				id2, _, gen2 := resetRunWith(t, ctx, store, "reset-scope-d2", append(resetCalls2(1), resetScopeEvent(1, "vo:t:X2"), resetCall(2), resetCall(3)), false)
				resetAcquire(t, store, "vo:t:X2", id2, 24*time.Hour)
				if ok, err := store.ReleaseConcurrencyKey(ctx, "vo:t:X2", id2); err != nil || !ok {
					t.Fatalf("clear the scope: (%v, %v)", ok, err)
				}
				before := resetTake(t, ctx, store, id2)
				_, err = ResetRun(ctx, store, ResetRunRequest{WorkflowID: id2, Generation: gen2, Step: 3, Operator: "tester"})
				resetRefused(t, err, ErrAdminStateConflict, errResetScopeUnknown, "vo:t:X2", "step 1")
				resetAssertUntouched(t, ctx, store, id2, before)
				if _, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id2, Generation: gen2, Step: 1, Operator: "tester"}); err != nil {
					t.Errorf("d2: a reset to the step the message names = %v, want it accepted", err)
				}

				// d3: cleared, then the SAME scope taken again at or after the cut. The old run owns that row, so only the history can say it was not held at the cut.
				id3, _, gen3 := resetRunWith(t, ctx, store, "reset-scope-d3", append(resetCalls2(1), resetScopeEvent(1, "vo:t:X3"), resetCall(2), resetCall(3), resetScopeEvent(4, "vo:t:X3")), false)
				resetAcquire(t, store, "vo:t:X3", id3, 24*time.Hour)
				before = resetTake(t, ctx, store, id3)
				_, err = ResetRun(ctx, store, ResetRunRequest{WorkflowID: id3, Generation: gen3, Step: 3, Operator: "tester"})
				resetRefused(t, err, ErrAdminStateConflict, errResetScopeUnknown, "vo:t:X3")
				resetAssertUntouched(t, ctx, store, id3, before)

				// d4: a settled run whose last prefix scope succeeded.
				id4, worker4, gen4 := resetRunWith(t, ctx, store, "reset-scope-d4", append(resetCalls2(1), resetScopeEvent(1, "vo:t:X4"), resetCall(2)), false)
				resetAcquire(t, store, "vo:t:X4", id4, 24*time.Hour)
				if err := store.FailWorkflow(ctx, id4, worker4, gen4, "boom", ErrUnknown.String(), "call", nil); err != nil {
					t.Fatalf("FailWorkflow: %v", err)
				}
				before = resetTake(t, ctx, store, id4)
				_, err = resetDo(t, ctx, store, id4, 3)
				resetRefused(t, err, ErrAdminStateConflict, errResetScopeUnknown, "vo:t:X4")
				resetAssertUntouched(t, ctx, store, id4, before)
			})

			t.Run("a_queued_run_holds_no_bare_key_and_is_claimable_once_the_holder_releases", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				truncateAll(t, store)
				ctx := context.Background()
				starter := store.(claimQueueConcurrencyKeyStarter)
				key := fmt.Sprintf("bare-key-%d", time.Now().UnixNano())
				var ids []string
				for i := 0; i < 2; i++ {
					id, _, err := starter.StartNewRunWithConcurrencyKey(ctx, fmt.Sprintf("reset-bare-%d-%d", i, time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0, key)
					if err != nil {
						t.Fatalf("start %d: %v", i, err)
					}
					ids = append(ids, id)
				}
				claimed, err := store.ClaimWorkflows(ctx, "w-bare", 10)
				if err != nil || len(claimed) != 1 {
					t.Fatalf("ClaimWorkflows = (%d, %v), want one run to take the key", len(claimed), err)
				}
				holder := claimed[0].ID
				queued := ids[0]
				if holder == ids[0] {
					queued = ids[1]
				}
				resetCalls(t, ctx, store, queued, 3)
				res, err := resetDo(t, ctx, store, queued, 2)
				if err != nil {
					t.Fatalf("ResetRun of the queued run: %v", err)
				}
				if rows := resetCount(t, store, `SELECT COUNT(*) FROM concurrency_keys WHERE workflow_id = ?`, res.NewRunID); rows != 0 {
					t.Errorf("the new queued run owns %d concurrency_keys rows, want 0 (only the claim takes the bare key)", rows)
				}
				if owner, _, ok := resetKeyRow(t, store, key); !ok || owner != holder {
					t.Errorf("the key's row is (%q, %v), want it left with the holder %s", owner, ok, holder)
				}
				if err := store.TerminateWorkflow(ctx, holder, "release"); err != nil {
					t.Fatalf("TerminateWorkflow(holder): %v", err)
				}
				next, err := store.ClaimWorkflows(ctx, "w-bare-2", 10)
				if err != nil || len(next) != 1 || next[0].ID != res.NewRunID {
					t.Errorf("ClaimWorkflows after the holder released = (%d runs, %v), want the new run %s", len(next), err, res.NewRunID)
				}
			})

			t.Run("a_ready_run_whose_key_is_free_holds_no_row_until_it_is_claimed", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				truncateAll(t, store)
				ctx := context.Background()
				key := fmt.Sprintf("bare-free-%d", time.Now().UnixNano())
				id, _, err := store.(claimQueueConcurrencyKeyStarter).StartNewRunWithConcurrencyKey(ctx, fmt.Sprintf("reset-bare-free-%d", time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0, key)
				if err != nil {
					t.Fatalf("start: %v", err)
				}
				resetCalls(t, ctx, store, id, 3)
				res, err := resetDo(t, ctx, store, id, 2)
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				// Only the claim takes the bare key. A reset that took it for a run nobody has claimed would hold the key for a run that is not running.
				if _, _, ok := resetKeyRow(t, store, key); ok {
					t.Errorf("the free key %q has a row after a reset of an unclaimed run, want none (the claim takes it)", key)
				}
				claimed, err := store.ClaimWorkflows(ctx, "w-bare-free", 10)
				if err != nil || len(claimed) != 1 || claimed[0].ID != res.NewRunID {
					t.Fatalf("ClaimWorkflows = (%d, %v), want the new run %s", len(claimed), err, res.NewRunID)
				}
				if owner, _, ok := resetKeyRow(t, store, key); !ok || owner != res.NewRunID {
					t.Errorf("after the claim the key is (%q, %v), want the new run to hold it", owner, ok)
				}
			})

			t.Run("an_expired_unreaped_bare_key_the_old_run_owns_moves_with_a_fresh_expiry", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				truncateAll(t, store)
				ctx := context.Background()
				key := fmt.Sprintf("bare-own-%d", time.Now().UnixNano())
				id, _, err := store.(claimQueueConcurrencyKeyStarter).StartNewRunWithConcurrencyKey(ctx, fmt.Sprintf("reset-bare-own-%d", time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0, key)
				if err != nil {
					t.Fatalf("start: %v", err)
				}
				claimed, err := store.ClaimWorkflows(ctx, "w-bare-own", 10)
				if err != nil || len(claimed) != 1 || claimed[0].ID != id {
					t.Fatalf("ClaimWorkflows = (%d, %v)", len(claimed), err)
				}
				resetCalls(t, ctx, store, id, 3)
				if owner, _, ok := resetKeyRow(t, store, key); !ok || owner != id {
					t.Fatalf("the claim did not take the bare key: (%q, %v)", owner, ok)
				}
				// Expired but unreaped: the row's expiry is put an hour in the past before the reset, so a reset that moved the row and kept its expiry would hand
				// the new run a key the next acquire (or the reaper) deletes while the run is live.
				db, d, _ := resetDB(t, store)
				past := map[Dialect]string{DialectPostgres: "now() - interval '1 hour'", DialectMySQL: "NOW(6) - INTERVAL 1 HOUR", DialectMSSQL: "DATEADD(HOUR, -1, SYSUTCDATETIME())"}[d]
				if _, err := db.Exec(resetQ(d, `UPDATE concurrency_keys SET expires_at = `+past+` WHERE key_text = ?`), key); err != nil {
					t.Fatalf("expire the bare key: %v", err)
				}
				res, err := resetDo(t, ctx, store, id, 2)
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				owner, expires, ok := resetKeyRow(t, store, key)
				if !ok || owner != res.NewRunID || !resetExpiryNear(t, store, expires, claimedKeyTTL) {
					t.Errorf("bare key = (owner %q, expires %v, row %v), want the new run with a fresh claimedKeyTTL lease, not the expired one", owner, expires, ok)
				}
			})

			t.Run("a_sharded_store_refuses_a_reset_that_would_carry_a_lock_or_scope", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := withResetMultiShard(context.Background())
				// L in H and old owns the row: refused. L in H and old owns no row (a settled run): refused too.
				id, _, gen := resetRunWith(t, ctx, store, "reset-shard-h", append(resetCalls2(1), resetLockEvent(1, "L-h", lockTTLMs), resetCall(2)), false)
				resetAcquire(t, store, "L-h", id, 10*time.Minute)
				before := resetTake(t, ctx, store, id)
				_, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				resetRefused(t, err, ErrAdminStateConflict, errResetMultiShardKey, "L-h")
				resetAssertUntouched(t, ctx, store, id, before)
				id2, worker2, gen2 := resetRunWith(t, ctx, store, "reset-shard-h2", append(resetCalls2(1), resetLockEvent(1, "L-h2", lockTTLMs), resetCall(2)), false)
				if err := store.FailWorkflow(ctx, id2, worker2, gen2, "boom", ErrUnknown.String(), "call", nil); err != nil {
					t.Fatalf("FailWorkflow: %v", err)
				}
				_, err = ResetRun(ctx, store, ResetRunRequest{WorkflowID: id2, Generation: resetGen(t, ctx, store, id2), Step: 3, Operator: "tester"})
				resetRefused(t, err, ErrAdminStateConflict, errResetMultiShardKey, "L-h2")
				// CONTROL: the same flag does not refuse a prefix that holds no lock.
				id3, _, gen3 := resetRunWith(t, ctx, store, "reset-shard-ok", resetCalls2(3), false)
				if _, err := ResetRun(ctx, store, ResetRunRequest{WorkflowID: id3, Generation: gen3, Step: 2, Operator: "tester"}); err != nil {
					t.Errorf("CONTROL: a lock-free reset under the multi-shard flag = %v", err)
				}
			})
		})
	}
}

// T14. A successor reset by its own id reaches the shard that holds it (two real PostgreSQL databases, as a_verb_to_a_successor_by_its_own_id_...).
func TestAResetOfASuccessorByItsOwnIDReachesTheShardThatHoldsIt(t *testing.T) {
	ctx := context.Background()
	rs := newRealShards(t, []string{"a", "b"})
	first, second, holder, other := chainWhoseSuccessorHashesElsewhere(t, ctx, rs, "reset-shard")
	t.Logf("chain %s -> %s: the successor's row is on shard %s, its own id hashes to shard %s", first[:12], second[:12], rs.names[holder], rs.names[other])
	held := rs.storeOn(holder)
	if err := held.AppendEventHistoryBatch(ctx, second, resetCalls2(3)); err != nil {
		t.Fatalf("append: %v", err)
	}
	wf, err := held.GetWorkflowByID(ctx, second)
	if err != nil || wf == nil {
		t.Fatalf("read the successor: (%v, %v)", wf, err)
	}
	res, err := ResetRun(ctx, rs.store, ResetRunRequest{WorkflowID: second, Generation: wf.Generation, Step: 2, Operator: "tester"})
	if err != nil {
		t.Fatalf("ResetRun addressed to the successor by its own id: %v (it must reach shard %s, not answer not-found)", err, rs.names[holder])
	}
	if nw, err := held.GetWorkflowByID(ctx, res.NewRunID); err != nil || nw == nil || nw.ContinuedFrom != second {
		t.Errorf("the new run on the holding shard = (%v, %v), want a run continued from %s", nw, err, second)
	}
	if o, _ := rs.storeOn(other).GetWorkflowByID(ctx, res.NewRunID); o != nil {
		t.Errorf("the other shard %s holds a row for the new run, want none", rs.names[other])
	}
	// A run no shard holds is not found, not a 500.
	_, err = ResetRun(ctx, rs.store, ResetRunRequest{WorkflowID: "no-such-run-1985", Generation: 0, Step: 1, Operator: "tester"})
	resetRefused(t, err, ErrAdminNotFound, nil)
}

// U1. The chain walk follows a successor from a run in ANY status (cleat#1985).
func TestLockChainEndFollowsASuccessorFromAnyStatus(t *testing.T) {
	successors := map[string]string{"old-terminated": "new-1", "new-1": "", "old-done": "new-2", "new-2": "", "plain-done": ""}
	statuses := map[string]string{"old-terminated": statusTerminated, "new-1": "ready", "old-done": statusDone, "new-2": "ready", "plain-done": statusDone}
	walk := func(addressed string) (string, error) {
		return lockChainEnd(addressed, "",
			func(run string) (string, bool, error) {
				s, ok := statuses[run]
				return s, ok, nil
			},
			func(run string) (string, error) { return successors[run], nil })
	}
	for _, tc := range []struct{ from, want string }{
		{"old-terminated", "new-1"}, // a reset run: not `done`, and still superseded
		{"old-done", "new-2"},       // a continued run, as before
		{"plain-done", "plain-done"},
		{"no-such-run", "no-such-run"},
	} {
		if got, err := walk(tc.from); err != nil || got != tc.want {
			t.Errorf("lockChainEnd(%s) = (%q, %v), want %q", tc.from, got, err, tc.want)
		}
	}
}

// U2. The pure rules: what a prefix may hold, where a cut may fall, which keys it holds.
func TestCheckResetPrefix(t *testing.T) {
	chain := func(recs []EventRecord) map[int]string {
		out := map[int]string{}
		prev := ""
		for _, r := range recs {
			prev = computeEventChecksum(r, prev)
			out[r.Step] = prev
		}
		return out
	}
	call := func(i int) EventRecord { return resetCall(i) }
	hist := func(recs ...EventRecord) []EventRecord {
		for i := range recs {
			recs[i].Step = i
		}
		return recs
	}
	failedAttempt := EventRecord{EventType: EventTypeCallAttemptFailed, Service: "s", Op: "o", Err: "e"}
	hb := EventRecord{EventType: EventTypeHeartbeat, Service: "s", Op: "o"}
	awaitSig := EventRecord{EventType: EventTypeAwaitSignals, SignalNames: `["a"]`, TimeoutMs: 1000}
	sigRecv := EventRecord{EventType: EventTypeSignalReceived, SignalName: "a"}
	awaitPromise := EventRecord{EventType: EventTypeAwaitPromise, PromiseID: "p", TimeoutMs: 1000}
	promiseRes := EventRecord{EventType: EventTypePromiseResolved, PromiseID: "p"}
	chunk := EventRecord{EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: "x"}
	failedScope := EventRecord{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:k", Err: "scope held by another workflow"}
	anyChildEmpty := EventRecord{EventType: EventTypeAwaitAnyChild, Request: `["c"]`}
	anyChildAnswered := EventRecord{EventType: EventTypeAwaitAnyChild, Request: `["c"]`, Response: `{}`}

	// Every continuation pair in the cut table: a cut between them is refused, and the cut at the call's first step is not.
	for _, tc := range []struct {
		name  string
		recs  []EventRecord
		cut   int // the N that splits the call
		first int // the call's first step
	}{
		{"call_with_retry attempt then call", hist(call(0), failedAttempt, call(0)), 2, 1},
		{"call_with_retry two attempts", hist(call(0), failedAttempt, failedAttempt, call(0)), 3, 1},
		{"call_with_heartbeat", hist(call(0), hb, call(0)), 2, 1},
		{"call_with_heartbeat two heartbeats", hist(call(0), hb, hb, call(0)), 2, 1},
		{"plugin_call_streaming", hist(call(0), chunk, chunk), 2, 1},
		{"await_signals", hist(call(0), awaitSig, sigRecv), 2, 1},
		{"await_promise", hist(call(0), awaitPromise, promiseRes), 2, 1},
		{"set_scope failed then acquired", hist(call(0), failedScope, EventRecord{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:k"}), 2, 1},
		{"await_any_child empty then answered", hist(call(0), anyChildEmpty, anyChildAnswered), 2, 1},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := resetCallStart(tc.recs, tc.cut); got != tc.first {
				t.Errorf("resetCallStart(cut %d) = %d, want %d", tc.cut, got, tc.first)
			}
			if got := resetCallStart(tc.recs, tc.first); got != tc.first {
				t.Errorf("a cut at the call's first step is reported as a cut: %d", got)
			}
			if got := resetCallStart(tc.recs, len(tc.recs)); got != len(tc.recs) {
				t.Errorf("N = len cuts nothing, got %d", got)
			}
		})
	}

	// The refusals checkResetPrefix decides from the history and the stored column alone.
	good := hist(call(0), call(1), call(2), call(3))
	if _, err := checkResetPrefix("wf", good, chain(good), 2); err != nil {
		t.Errorf("a clean prefix = %v", err)
	}
	if _, err := checkResetPrefix("wf", good, chain(good), 5); !errors.Is(err, errResetStepOutOfRange) {
		t.Errorf("a step past the end = %v", err)
	}
	empty := chain(good)
	empty[1] = ""
	if _, err := checkResetPrefix("wf", good, empty, 3); !errors.Is(err, errResetChainBroken) || !strings.Contains(err.Error(), "step 1") {
		t.Errorf("an empty stored checksum = %v, want chain broken at step 1", err)
	}
	wrong := chain(good)
	wrong[2] = "deadbeef"
	if _, err := checkResetPrefix("wf", good, wrong, 3); !errors.Is(err, errResetChainBroken) || !strings.Contains(err.Error(), "step 2") {
		t.Errorf("a wrong stored checksum = %v, want chain broken at step 2", err)
	}
	// A checksum that is wrong BEYOND the cut is not read.
	late := chain(good)
	late[3] = "deadbeef"
	if _, err := checkResetPrefix("wf", good, late, 3); err != nil {
		t.Errorf("a tampered step past the cut was refused: %v", err)
	}

	// resetHeldKeys: a release after an acquire, a scope switch, a failed last scope, and a scope event past the cut.
	acq := func(k string) EventRecord { return resetLockEvent(0, k, 1000) }
	rel := func(k string) EventRecord { return EventRecord{EventType: EventTypeReleaseLock, LockKey: k} }
	keys := func(recs []EventRecord) []string {
		var out []string
		for _, k := range resetHeldKeys(hist(recs...)) {
			out = append(out, k.Key)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		recs []EventRecord
		want []string
	}{
		{"an acquire", []EventRecord{call(0), acq("A")}, []string{"A"}},
		{"a release after the acquire", []EventRecord{acq("A"), rel("A"), call(2)}, nil},
		{"a re-acquire after the release", []EventRecord{acq("A"), rel("A"), acq("A")}, []string{"A"}},
		{"a refused acquire", []EventRecord{{EventType: EventTypeAcquireLock, LockKey: "A", LockAcquired: 0}}, nil},
		{"a scope", []EventRecord{{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:x"}}, []string{"vo:t:x"}},
		{"a scope switch", []EventRecord{{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:x"}, {EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:y"}}, []string{"vo:t:y"}},
		{"a failed last scope releases the earlier one", []EventRecord{{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:x"}, failedScope}, nil},
	} {
		if got := keys(tc.recs); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("resetHeldKeys(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	withScope := hist(call(0), EventRecord{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:x"}, call(2), EventRecord{EventType: EventTypeScopeAcquired, ScopeKey: "vo:t:y"})
	if _, err := checkResetPrefix("wf", withScope, chain(withScope), 3); !errors.Is(err, errResetScopeUnknown) {
		t.Errorf("a scope event at or after the cut with a scope in the prefix = %v, want errResetScopeUnknown", err)
	}
	if _, err := checkResetPrefix("wf", withScope, chain(withScope), 1); err != nil {
		t.Errorf("a cut before the first scope = %v", err)
	}
}

// U3. Every step spec that records a run of records is known to the reset's cut table.
func TestEveryMultiRecordStepIsKnownToTheResetCut(t *testing.T) {
	known := map[string]bool{}
	for _, p := range resetMultiRecordSteps {
		known[p.spec] = true
	}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: (%v, %v)", files, err)
	}
	var withRole []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "stepSpec" {
				return true
			}
			var name string
			hasRole := false
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch k, _ := kv.Key.(*ast.Ident); k.Name {
				case "Name":
					if bl, ok := kv.Value.(*ast.BasicLit); ok {
						name = strings.Trim(bl.Value, `"`)
					}
				case "Role":
					hasRole = true
				}
			}
			if hasRole {
				withRole = append(withRole, name)
			}
			return true
		})
	}
	if len(withRole) < 7 {
		t.Fatalf("the scan found %d stepSpec literals with a Role (%v), want at least the seven this was written against: the scan is looking at the wrong thing", len(withRole), withRole)
	}
	for _, name := range withRole {
		if !known[name] {
			t.Errorf("stepSpec %q records a run of records (it sets Role) and is not in resetMultiRecordSteps: a reset could cut it in two (engine/run_reset.go)", name)
		}
	}
	for name := range known {
		found := false
		for _, w := range withRole {
			found = found || w == name
		}
		if !found {
			t.Errorf("resetMultiRecordSteps names %q, which is not a stepSpec with a Role", name)
		}
	}
}

// U4. D5's switch is closed: an open status and a settled one go on, a run in its defer phase and a status nobody has decided about are refused.
func TestAResetOnlyActsOnAStatusItHasADecisionFor(t *testing.T) {
	for _, status := range []string{"ready", "running", "suspended", statusDone, statusFailed, statusDeadLettered, statusTerminated, statusCancelled} {
		if err := resetStatusRefusal("wf", status, ""); err != nil {
			t.Errorf("status %q was refused: %v", status, err)
		}
	}
	for _, status := range []string{statusTerminating, "a-status-added-later", ""} {
		err := resetStatusRefusal("wf", status, "")
		resetRefused(t, err, ErrAdminStateConflict, errResetStatusNotResettable, "wf")
	}
	// A claimed defer segment reads running and keeps its pending outcome: refused. An ordinary running run, with none, goes on.
	resetRefused(t, resetStatusRefusal("wf", "running", "done"), ErrAdminStateConflict, errResetStatusNotResettable, "defer phase")
	if err := resetStatusRefusal("wf", "running", ""); err != nil {
		t.Errorf("an ordinary running run was refused: %v", err)
	}
	// Every settled status the engine knows is one this switch has decided about: a new one fails here until someone decides what a reset does with it.
	for _, status := range []string{statusDone, statusFailed, statusDeadLettered, statusTerminated, statusCancelled} {
		if !isSettledStatus(status) {
			t.Errorf("%q is not settled", status)
		}
	}
}

// resetRetryRaceArm starts a retry of a dead-lettered run while a reset of it is in flight. The reset holds the run's rows but writes nothing to a
// settled run, so a retry that only waited on a row lock would run its successor gate against a snapshot taken before the successor existed. The
// hook starts the retry (straight at the store, past the engine's pre-check) and gives it time to reach its statement.
func resetRetryRaceArm(t *testing.T, ctx context.Context, store WorkflowStore, label string) {
	t.Helper()
	race, rworker, rgen := resetRunWith(t, ctx, store, "reset-redrive-race-"+label, resetCalls2(3), false)
	if err := store.MoveToDeadLetterQueue(ctx, race, rworker, rgen, "dlq", ErrUnknown.String(), "call", nil); err != nil {
		t.Fatalf("MoveToDeadLetterQueue: %v", err)
	}
	retried := make(chan error, 1)
	hook := func() {
		go func() { retried <- store.RetryWorkflow(ctx, race) }()
		resetWaitForALockWait(t, store)
	}
	rres, err := ResetRun(withResetBeforeKeyMove(ctx, hook), store, ResetRunRequest{WorkflowID: race, Generation: resetGen(t, ctx, store, race), Step: 2, Operator: "tester"})
	if err != nil {
		t.Fatalf("%s: ResetRun (racing a retry): %v", label, err)
	}
	select {
	case err := <-retried:
		if err != nil {
			t.Errorf("%s: the racing retry = %v, want a silent no-op", label, err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the racing retry never returned", label)
	}
	if got := statusOf(t, ctx, store, race); got != statusDeadLettered {
		t.Errorf("%s: a retry that raced the reset reopened the old run: it is %q beside the new run %s", label, got, rres.NewRunID)
	}
}

// resetWaitForALockWait returns once a session of the test database is held up by a lock (on MySQL: the retry's statement is in flight while the reset holds its row), which is the retry reaching the row the reset holds, or
// after a fixed pause where the server will not say (a login without the monitoring view). A timing assumption that cannot be checked is logged, not hidden.
func resetWaitForALockWait(t *testing.T, store WorkflowStore) {
	t.Helper()
	db, d, _ := resetDB(t, store)
	q := map[Dialect]string{
		DialectPostgres: `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`,
		// MySQL's retry is a multi-table UPDATE that waits for the reset's rows while still in its "statistics" phase, which innodb_trx does not report
		// as a lock wait (measured: the statement sits in the processlist for as long as the reset holds the row). The reset's own statements carry no alias.
		DialectMySQL: `SELECT COUNT(*) FROM information_schema.processlist WHERE info REGEXP '^[[:space:]]*UPDATE workflow_instances w[[:space:]]'`,
		DialectMSSQL: `SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id <> 0 AND database_id = DB_ID()`,
	}[d]
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Logf("cannot read lock waits (%v): pausing instead, so this arm rests on timing", err)
			time.Sleep(1500 * time.Millisecond)
			return
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("UNMEASURED: no session waited on a lock within 15s, so the retry never met the reset")
}
