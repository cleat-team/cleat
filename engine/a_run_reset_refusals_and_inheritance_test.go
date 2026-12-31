package engine

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#1985, review round 1. Four things the first round found: a finished run's reset answered as if the operator had picked a bad step; a claimed
// defer segment was reset as if it were an ordinary running run; a moved lock whose row vanished between the ownership read and the move was carried
// on without being held; and nothing read what the new run is started with beyond its link and its history.

// A run the worker finalized as done has had its event history deleted by the finalize (it is not swept: history_swept_at is
// unset), so no step can be reset to. The refusal says that, rather than "step 1 is outside 0 events".
func TestAResetOfARunWithNoHistoryToCopyIsRefusedAndSaysWhy(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			id := newIntentWorkflow(t, ctx, store, "reset-nohist-done")
			wf, err := claimSpecific(t, ctx, store, id, "w-reset-nohist")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			resetCalls(t, ctx, store, id, 3)
			if err := store.FinalizeWorkflowSegment(ctx, id, "w-reset-nohist", wf.Generation, nil, "done", `{}`, "", "", nil, time.Time{}); err != nil {
				t.Fatalf("FinalizeWorkflowSegment(done): %v", err)
			}
			if got := statusOf(t, ctx, store, id); got != statusDone {
				t.Fatalf("the run is %q, want done", got)
			}
			if hist, _ := store.LoadEventHistory(ctx, id); len(hist) != 0 {
				t.Fatalf("the finalize kept %d events, so this arm would not be the no-history case", len(hist))
			}
			before := resetTake(t, ctx, store, id)
			_, err = resetDo(t, ctx, store, id, 1)
			resetRefused(t, err, ErrAdminStateConflict, errResetNoHistory, "completed run", "no step can be reset to")
			if errors.Is(err, errResetStepOutOfRange) || errors.Is(err, ErrAdminBadRequest) {
				t.Errorf("the refusal blames the operator's step (%v)", err)
			}
			resetAssertUntouched(t, ctx, store, id, before)

			// A run that has recorded nothing yet says so in its own words.
			fresh := newIntentWorkflow(t, ctx, store, "reset-nohist-fresh")
			before = resetTake(t, ctx, store, fresh)
			_, err = resetDo(t, ctx, store, fresh, 1)
			resetRefused(t, err, ErrAdminStateConflict, errResetNoHistory, "no recorded events")
			resetAssertUntouched(t, ctx, store, fresh, before)

			// CONTROL: a step beyond a real history is still the operator's mistake.
			with := resetFailedRun(t, ctx, store, "reset-nohist-control", 2)
			_, err = resetDo(t, ctx, store, with, 9)
			resetRefused(t, err, ErrAdminBadRequest, errResetStepOutOfRange)
			if errors.Is(err, errResetNoHistory) {
				t.Errorf("CONTROL: a run with history was refused as having none")
			}
		})
	}
}

// A claimed defer segment reads `running` and keeps pending_terminal_status, so the status alone cannot tell it from an ordinary running run.
func TestAResetRefusesARunWhoseDeferSegmentIsExecuting(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id := newIntentWorkflow(t, ctx, store, "reset-defer-segment")
			if err := store.AppendEventHistoryBatch(ctx, id, []EventRecord{
				{Step: 0, EventType: EventTypeDefer, Service: "cleanup", Op: "release"}, resetCall(1), resetCall(2),
			}); err != nil {
				t.Fatalf("append: %v", err)
			}
			if err := store.AdminForceComplete(ctx, id, resetGen(t, ctx, store, id), `{"ok":true}`, "operator-1"); err != nil {
				t.Fatalf("AdminForceComplete: %v", err)
			}
			if got := statusOf(t, ctx, store, id); got != statusTerminating {
				t.Fatalf("the run is %q, want terminating", got)
			}
			// While it is waiting to be claimed, the status refuses it (U4's switch).
			_, err := resetDo(t, ctx, store, id, 1)
			resetRefused(t, err, ErrAdminStateConflict, errResetStatusNotResettable, "terminating")

			// A worker claims the segment: the status reads running and the pending outcome is still set.
			if _, err := claimSpecific(t, ctx, store, id, "w-reset-defer"); err != nil {
				t.Fatalf("claim the defer segment: %v", err)
			}
			wf, err := store.GetWorkflowByID(ctx, id)
			if err != nil || wf == nil {
				t.Fatalf("GetWorkflowByID: (%v, %v)", wf, err)
			}
			if wf.Status != "running" || wf.PendingTerminalStatus == "" {
				t.Fatalf("the claimed segment is status %q pending %q, want running with a pending outcome", wf.Status, wf.PendingTerminalStatus)
			}
			before := resetTake(t, ctx, store, id)
			_, err = resetDo(t, ctx, store, id, 1)
			resetRefused(t, err, ErrAdminStateConflict, errResetStatusNotResettable, "defer phase")
			resetAssertUntouched(t, ctx, store, id, before)
			if g := resetGen(t, ctx, store, id); g != before.generation {
				t.Errorf("the generation moved from %d to %d on a refusal", before.generation, g)
			}
		})
	}
}

// A lock row the prefix says the run holds can be released (or reaped) between the ownership read and the move. The move then changes nothing,
// and the new run must still hold the lock it replays an acquire of: it is taken, or the reset is refused and writes nothing.
func TestAResetTakesALockWhoseRowWasReleasedBeforeTheMove(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			const lockTTLMs = 600000
			recs := func() []EventRecord {
				return append(resetCalls2(1), resetLockEvent(1, "L-race", lockTTLMs), resetCall(2))
			}

			t.Run("nobody_else_took_it_so_the_new_run_takes_it", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, _, gen := resetRunWith(t, ctx, store, "reset-race-free", recs(), false)
				resetAcquire(t, store, "L-race", id, 10*time.Minute)
				released := false
				hook := func() {
					ok, err := store.ReleaseConcurrencyKey(ctx, "L-race", id)
					released = ok && err == nil
				}
				res, err := ResetRun(withResetBeforeKeyMove(ctx, hook), store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				if !released {
					t.Fatalf("the hook did not release the row, so this arm did not exercise the race")
				}
				if err != nil {
					t.Fatalf("ResetRun: %v", err)
				}
				owner, expires, ok := resetKeyRow(t, store, "L-race")
				if !ok || owner != res.NewRunID || !resetExpiryNear(t, store, expires, lockTTLMs*time.Millisecond) {
					t.Errorf("L-race = (owner %q, expires %v, row %v), want the new run %s holding it with the event's ttl", owner, expires, ok, res.NewRunID)
				}
			})

			t.Run("another_workflow_took_it_so_the_reset_is_refused_and_writes_nothing", func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				ctx := context.Background()
				id, _, gen := resetRunWith(t, ctx, store, "reset-race-taken", recs(), false)
				resetAcquire(t, store, "L-race", id, 10*time.Minute)
				other := newIntentWorkflow(t, ctx, store, "reset-race-other")
				before := resetTake(t, ctx, store, id)
				hook := func() {
					if ok, err := store.ReleaseConcurrencyKey(ctx, "L-race", id); err != nil || !ok {
						t.Errorf("release = (%v, %v)", ok, err)
					}
					if ok, err := store.AcquireConcurrencyKey(ctx, "L-race", other, 10*time.Minute); err != nil || !ok {
						t.Errorf("the other workflow's acquire = (%v, %v)", ok, err)
					}
				}
				_, err := ResetRun(withResetBeforeKeyMove(ctx, hook), store, ResetRunRequest{WorkflowID: id, Generation: gen, Step: 3, Operator: "tester"})
				resetRefused(t, err, ErrAdminStateConflict, errResetKeyHeldElsewhere, "L-race")
				resetAssertUntouched(t, ctx, store, id, before)
				if owner, _, _ := resetKeyRow(t, store, "L-race"); owner != other {
					t.Errorf("L-race is owned by %q after the refusal, want it left with %s", owner, other)
				}
			})
		})
	}
}

// resetRawRow reads the columns of a run the WorkflowInstance does not carry.
type resetRawRow struct {
	taskQueue   string
	timeouts    [4]sql.NullInt64
	closePolicy sql.NullString
	concKey     sql.NullString
}

func resetReadRaw(t *testing.T, store WorkflowStore, id string) resetRawRow {
	t.Helper()
	db, d, _ := resetDB(t, store)
	var r resetRawRow
	q := `SELECT task_queue, run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms,
	             parent_close_policy, concurrency_key FROM workflow_instances WHERE id = ?`
	if d == DialectPostgres {
		q = `SELECT l.task_queue, l.run_wasm_instance_timeout_ms, l.run_wasm_wall_clock_ceiling_ms, l.run_host_retry_budget_ms, l.run_max_workflow_duration_ms,
		            i.parent_close_policy, l.concurrency_key
		     FROM workflow_leases l JOIN workflow_instances i ON i.id = l.id AND i.tenant_id = l.tenant_id WHERE l.id = ?`
	}
	if err := db.QueryRow(resetQ(d, q), id).Scan(&r.taskQueue, &r.timeouts[0], &r.timeouts[1], &r.timeouts[2], &r.timeouts[3], &r.closePolicy, &r.concKey); err != nil {
		t.Fatalf("read the raw columns of %s: %v", id, err)
	}
	return r
}

// The new run is started with what the old one was started with: input, definition, priority, task queue, parent and its close policy, run limits.
// The parent link matters beyond display: a reset child wakes its parent and is reached by the parent's close policy through these columns.
func TestAResetCarriesWhatTheRunWasStartedWith(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			db, d, _ := resetDB(t, store)

			parent := newIntentWorkflow(t, ctx, store, "reset-inherit-parent")
			child := newIntentWorkflow(t, ctx, store, "reset-inherit-child")
			// Set the columns StartNewRun has no argument for. PostgreSQL keeps the run columns on the lease row and the close policy on the instance row.
			set := func(q string, args ...any) {
				t.Helper()
				if _, err := db.Exec(resetQ(d, q), args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			if d == DialectPostgres {
				set(`UPDATE workflow_leases SET task_queue = ?, priority = ?, parent_workflow_id = ?, run_wasm_instance_timeout_ms = 1111, run_wasm_wall_clock_ceiling_ms = 2222,
				     run_host_retry_budget_ms = 3333, run_max_workflow_duration_ms = 4444 WHERE id = ?`, "tq-inherit", 7, parent, child)
				set(`UPDATE workflow_instances SET parent_close_policy = ? WHERE id = ?`, "TERMINATE", child)
			} else {
				set(`UPDATE workflow_instances SET task_queue = ?, priority = ?, parent_workflow_id = ?, run_wasm_instance_timeout_ms = 1111, run_wasm_wall_clock_ceiling_ms = 2222,
				     run_host_retry_budget_ms = 3333, run_max_workflow_duration_ms = 4444, parent_close_policy = ? WHERE id = ?`, "tq-inherit", 7, parent, "TERMINATE", child)
			}
			resetCalls(t, ctx, store, child, 3)

			oldWF, err := store.GetWorkflowByID(ctx, child)
			if err != nil || oldWF == nil {
				t.Fatalf("old run: (%v, %v)", oldWF, err)
			}
			oldRaw := resetReadRaw(t, store, child)
			if oldRaw.taskQueue != "tq-inherit" || !oldRaw.closePolicy.Valid || oldRaw.closePolicy.String != "TERMINATE" || oldRaw.timeouts[3].Int64 != 4444 {
				t.Fatalf("the setup did not take: %+v", oldRaw)
			}

			res, err := resetDo(t, ctx, store, child, 2)
			if err != nil {
				t.Fatalf("ResetRun: %v", err)
			}
			nw, err := store.GetWorkflowByID(ctx, res.NewRunID)
			if err != nil || nw == nil {
				t.Fatalf("new run: (%v, %v)", nw, err)
			}
			if nw.DefName != oldWF.DefName || nw.DefVersion != oldWF.DefVersion || string(nw.Input) != string(oldWF.Input) {
				t.Errorf("definition/input: new (%s v%d %s), old (%s v%d %s)", nw.DefName, nw.DefVersion, nw.Input, oldWF.DefName, oldWF.DefVersion, oldWF.Input)
			}
			if nw.Priority != 7 || nw.Priority != oldWF.Priority {
				t.Errorf("priority = %d, want 7 (old %d)", nw.Priority, oldWF.Priority)
			}
			if nw.ParentWorkflowID == nil || *nw.ParentWorkflowID != parent {
				t.Errorf("parent = %v, want %s", nw.ParentWorkflowID, parent)
			}
			if nw.TenantID != oldWF.TenantID {
				t.Errorf("tenant = %q, want %q", nw.TenantID, oldWF.TenantID)
			}
			newRaw := resetReadRaw(t, store, res.NewRunID)
			if newRaw != oldRaw {
				t.Errorf("task queue, run limits, close policy and key: new %+v, old %+v", newRaw, oldRaw)
			}
		})
	}
}

// SQL Server's retry (MSSQLStore.RetryWorkflow) takes no lock of its own before its successor gate: it is the one UPDATE, which waits on the run's row
// while a reset holds it. This test shows the outcome of racing that statement against a reset, that the old run is not reopened, under
// READ_COMMITTED_SNAPSHOT (which database-backends.md recommends). It does not establish which mechanism refuses the retry, and a retry that took a
// lock first was not shown to behave differently here. The shared test database has the setting off, so the race runs in a private database with it on.
func TestARetryRacingAResetUnderSnapshotIsolationDoesNotReopenTheOldRun(t *testing.T) {
	var mssql StoreBackend
	for _, b := range registeredBackends {
		if b.Name() == "mssql" {
			mssql = b
		}
	}
	if mssql == nil || !mssql.Enabled() {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	raw := testutil.MSSQLTestDB(t)
	db, dsn := mssqlPrivateRCSIDatabase(t, raw, "1985", true)
	applyMSSQLProcedures(t, db)
	var on bool
	if err := db.QueryRow(`SELECT is_read_committed_snapshot_on FROM sys.databases WHERE name = DB_NAME()`).Scan(&on); err != nil || !on {
		t.Fatalf("UNMEASURED: RCSI is not ON in the private database (is_read_committed_snapshot_on=%v, err=%v)", on, err)
	}
	store, closer, err := NewMSSQLStoreFactory(dsn).OpenStore(context.Background(), DefaultTenantUUID, "default")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	resetRetryRaceArm(t, context.Background(), store, "rcsi-on")
}
