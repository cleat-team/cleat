package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// cleat#4167. The stored count of consecutive segments that ended in a failed event write, on a real store of each dialect: it is
// incremented under the claim's fence, it survives the suspend and is READ BACK BY THE CLAIM, and a clear under the current claim sets it
// to zero. The worker's bound (cmd/cleat-worker) is only as good as these four properties, and none of them can be shown by a fake: the
// fence is a SQL predicate, and "survives the suspend" is a column nobody else writes.
//
// Run per dialect with only that dialect's DSN (registeredBackends skips a backend whose DSN is unset).
func TestTheEventWriteFailureCounterIsStoredFencedAndCleared(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			setupTestData(t, store)
			counter, ok := store.(EventWriteFailureCounter)
			if !ok {
				t.Fatalf("%T does not implement EventWriteFailureCounter", store)
			}

			want := func(label string, got *int64, w int64) {
				t.Helper()
				if got == nil {
					t.Fatalf("%s: the claim did not read the counter (WriteFailureSuspends is nil), want %d", label, w)
				}
				if *got != w {
					t.Fatalf("%s: the claim read %d, want %d", label, *got, w)
				}
			}
			note := func(label, runID, worker string, gen, wantN int64) {
				t.Helper()
				n, err := counter.NoteEventWriteFailure(ctx, runID, worker, gen)
				if err != nil {
					t.Fatalf("%s: NoteEventWriteFailure: %v", label, err)
				}
				if n != wantN {
					t.Fatalf("%s: Note returns %d, want %d", label, n, wantN)
				}
			}
			start := func(name string) string {
				t.Helper()
				id, _, err := store.StartNewRun(ctx, fmt.Sprintf("ewf-%s-%d", name, time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0)
				if err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				return id
			}
			past := func() time.Time { return time.Now().Add(-time.Second) }

			// 1-4: counted under the claim, survives a suspend and is read by the next claim, and keeps counting from there.
			id := start("main")
			wf := claimByID(t, ctx, store, "w-ewf-1", id)
			want("first claim", wf.WriteFailureSuspends, 0)
			gen1 := wf.Generation
			note("note 1", id, "w-ewf-1", gen1, 1)
			note("note 2", id, "w-ewf-1", gen1, 2)
			note("note 3", id, "w-ewf-1", gen1, 3)
			if err := store.FinalizeWorkflowSegment(ctx, id, "w-ewf-1", gen1, nil, "ready", "", "", "", nil, past()); err != nil {
				t.Fatalf("FinalizeWorkflowSegment(ready): %v", err)
			}
			wf = claimByID(t, ctx, store, "w-ewf-2", id)
			want("claim after the suspend", wf.WriteFailureSuspends, 3)
			gen2 := wf.Generation
			if gen2 == gen1 {
				t.Fatalf("the second claim kept generation %d", gen1)
			}
			note("note 4 under the new generation", id, "w-ewf-2", gen2, 4)

			// 5-6: a stale owner can neither add to the count nor clear it.
			if n, err := counter.NoteEventWriteFailure(ctx, id, "w-ewf-1", gen1); !errors.Is(err, ErrFenceLost) || n != 0 {
				t.Fatalf("Note under the OLD generation = (%d, %v), want (0, ErrFenceLost)", n, err)
			}
			if err := counter.ClearEventWriteFailures(ctx, id, "w-ewf-1", gen1); err != nil {
				t.Fatalf("Clear under the OLD generation: %v (a clear never reports a lost fence)", err)
			}
			if got := readEventWriteFailureCount(t, store, id); got != 4 {
				t.Fatalf("after a stale Note and a stale Clear the column reads %d, want 4", got)
			}

			// 7: the current owner clears, and a second clear is a no-op with a nil error (MySQL counts rows CHANGED).
			if err := counter.ClearEventWriteFailures(ctx, id, "w-ewf-2", gen2); err != nil {
				t.Fatalf("Clear under the current generation: %v", err)
			}
			if got := readEventWriteFailureCount(t, store, id); got != 0 {
				t.Fatalf("after Clear the column reads %d, want 0", got)
			}
			if err := counter.ClearEventWriteFailures(ctx, id, "w-ewf-2", gen2); err != nil {
				t.Fatalf("a second Clear: %v, want nil", err)
			}

			// 8: the sticky claim reads it too.
			sid := start("sticky")
			wf = claimByID(t, ctx, store, "w-ewf-s", sid)
			note("sticky note", sid, "w-ewf-s", wf.Generation, 1)
			if err := store.FinalizeWorkflowSegment(ctx, sid, "w-ewf-s", wf.Generation, nil, "ready", "", "", "", nil, past()); err != nil {
				t.Fatalf("FinalizeWorkflowSegment(ready) for the sticky run: %v", err)
			}
			if err := store.UpdateStickyWorker(ctx, sid, "w-ewf-s"); err != nil {
				t.Fatalf("UpdateStickyWorker: %v", err)
			}
			sticky, err := store.ClaimStickyWorkflows(ctx, "w-ewf-s", 10)
			if err != nil {
				t.Fatalf("ClaimStickyWorkflows: %v", err)
			}
			var got *WorkflowInstance
			for _, s := range sticky {
				if s.ID == sid {
					got = s
				}
			}
			if got == nil {
				t.Fatalf("ClaimStickyWorkflows did not return %s (returned %d run(s))", sid, len(sticky))
			}
			want("sticky claim", got.WriteFailureSuspends, 1)

			// 9: ClaimWorkflow (single) delegates to ClaimWorkflows on every store, so it reads the count as well.
			cid := start("single")
			wf = claimByID(t, ctx, store, "w-ewf-c", cid)
			note("single note", cid, "w-ewf-c", wf.Generation, 1)
			if err := store.FinalizeWorkflowSegment(ctx, cid, "w-ewf-c", wf.Generation, nil, "ready", "", "", "", nil, past()); err != nil {
				t.Fatalf("FinalizeWorkflowSegment(ready) for the single-claim run: %v", err)
			}
			one, err := store.ClaimWorkflow(ctx, "w-ewf-c2")
			if err != nil || one == nil {
				t.Fatalf("ClaimWorkflow = (%v, %v), want the run", one, err)
			}
			if one.ID != cid {
				t.Fatalf("ClaimWorkflow returned %s, want %s", one.ID, cid)
			}
			want("single claim", one.WriteFailureSuspends, 1)

			// 10: a read path does not read it, and says so with nil rather than a zero.
			read, err := store.GetWorkflowByID(ctx, id)
			if err != nil || read == nil {
				t.Fatalf("GetWorkflowByID = (%v, %v)", read, err)
			}
			if read.WriteFailureSuspends != nil {
				t.Fatalf("GetWorkflowByID returned WriteFailureSuspends = %d, want nil (not read)", *read.WriteFailureSuspends)
			}
		})
	}
}

// readEventWriteFailureCount reads the column directly, through the store's own tenant scoping (row-level security applies to it on
// PostgreSQL and SQL Server).
func readEventWriteFailureCount(t *testing.T, store WorkflowStore, id string) int64 {
	t.Helper()
	ctx := context.Background()
	var n int64
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithRLS(ctx); err == nil {
			defer tx.Rollback()
			err = tx.QueryRowContext(ctx, `SELECT write_failure_suspends FROM workflow_leases WHERE id = $1`, id).Scan(&n)
		}
	case *MySQLStore:
		err = s.db.QueryRowContext(ctx, `SELECT write_failure_suspends FROM workflow_instances WHERE id = ?`, id).Scan(&n)
	case *MSSQLStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithContext(ctx); err == nil {
			defer tx.Rollback()
			err = tx.QueryRowContext(ctx, `SELECT write_failure_suspends FROM workflow_instances WHERE id = @p1`, id).Scan(&n)
		}
	default:
		t.Fatalf("readEventWriteFailureCount: unknown store type %T", store)
	}
	if err != nil {
		t.Fatalf("reading write_failure_suspends for %s: %v", id, err)
	}
	return n
}
