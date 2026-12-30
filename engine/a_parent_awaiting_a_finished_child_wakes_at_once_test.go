package engine

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3782. A parent that awaits a child suspends with the 30 s fallback wake. A child that finishes while its parent is still `running` -- after the parent's
// GetChildResult read and before the parent's finalize commit -- wakes nothing, because finalize_workflow_status wakes the parent only WHERE status IN ('ready',
// 'suspended'). The parent then slept the fallback for a child that had long finished.
//
// The fix is a lock ordering inside the parent's own finalize: share-lock the awaited rows that are this run's children first, read whether they are settled, and bring
// next_wake_at forward to now after the procedure. These rows drive the real stores through that finalize, in the ordering the bug needs (the child is finished through
// ClaimWorkflow + FinalizeWorkflowSegment while the parent is claimed, so the procedure's own wake misses), with no timing dependence: every phase is sequenced by the test.
// S7, S9 and S10 hold a second transaction open, and their verdicts are about WHAT BLOCKS, not about how long anything takes.

// childWakeRig is one dialect's store, a raw handle on its database and the few statements the rows need.
type childWakeRig struct {
	name   string
	store  WorkflowStore
	db     *sql.DB
	table  string
	ph     func(i int) string
	begin  func(ctx context.Context) (*sql.Tx, error)
	lockTx func(ctx context.Context, tx *sql.Tx, runID string, w ChildWake) (bool, error)
	// secondsToWake reads how far in the future a run's next_wake_at is, by the DATABASE's clock.
	secondsToWake string
}

func newChildWakeRig(t *testing.T, backend StoreBackend) *childWakeRig {
	t.Helper()
	var store WorkflowStore
	var teardown func()
	// A backend that is not enabled skips inside its own Setup, as every registeredBackends test does.
	if backend.Name() == "mssql" && backend.Enabled() {
		// The container's default is RCSI OFF, where a plain read already blocks on an uncommitted write and the lock hint could not be shown to matter. Production
		// runs RCSI ON (engine/mssql_change_feed_read.go), so this row runs in a private database of its own with it ON.
		raw := testutil.MSSQLTestDB(t)
		db, dsn := mssqlPrivateRCSIDatabase(t, raw, "3782", true)
		applyMSSQLProcedures(t, db)
		var on bool
		if err := db.QueryRow(`SELECT is_read_committed_snapshot_on FROM sys.databases WHERE name = DB_NAME()`).Scan(&on); err != nil || !on {
			t.Fatalf("UNMEASURED: RCSI is not ON in the private database (is_read_committed_snapshot_on=%v, err=%v)", on, err)
		}
		ws, closer, err := NewMSSQLStoreFactory(dsn).OpenStore(context.Background(), DefaultTenantUUID, "default")
		if err != nil {
			t.Fatalf("OpenStore: %v", err)
		}
		t.Cleanup(func() { _ = closer.Close() })
		store = ws
	} else {
		store, teardown = backend.Setup(t)
		t.Cleanup(teardown)
	}
	r := &childWakeRig{name: backend.Name(), store: store}
	switch s := store.(type) {
	case *PostgresStore:
		r.db, r.table = s.db, "workflow_leases"
		r.ph = func(i int) string { return fmt.Sprintf("$%d", i) }
		r.begin = s.beginReadCommittedTxWithRLS
		r.lockTx = s.lockAwaitedChildrenTx
		r.secondsToWake = `SELECT EXTRACT(EPOCH FROM (next_wake_at - clock_timestamp())) FROM workflow_leases WHERE id = $1`
	case *MySQLStore:
		r.db, r.table = s.db, "workflow_instances"
		r.ph = func(int) string { return "?" }
		r.begin = func(ctx context.Context) (*sql.Tx, error) { return s.db.BeginTx(ctx, nil) }
		r.lockTx = s.lockAwaitedChildrenTx
		r.secondsToWake = `SELECT TIMESTAMPDIFF(MICROSECOND, NOW(6), next_wake_at) / 1000000.0 FROM workflow_instances WHERE id = ?`
	case *MSSQLStore:
		r.db, r.table = s.db, "workflow_instances"
		r.ph = func(i int) string { return fmt.Sprintf("@p%d", i) }
		r.begin = func(ctx context.Context) (*sql.Tx, error) {
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return nil, err
			}
			if err := s.setSessionContext(tx); err != nil {
				tx.Rollback()
				return nil, err
			}
			return tx, nil
		}
		r.lockTx = s.lockAwaitedChildrenTx
		r.secondsToWake = `SELECT DATEDIFF_BIG(MILLISECOND, SYSDATETIMEOFFSET(), next_wake_at) / 1000.0 FROM workflow_instances WHERE id = @p1`
	default:
		t.Fatalf("unexpected store %T", store)
	}
	return r
}

// parent starts a parent run and claims it, so it is `running` as it is mid-segment.
func (r *childWakeRig) parent(t *testing.T) (id string, generation int64) {
	t.Helper()
	ctx := context.Background()
	id = newIntentWorkflow(t, ctx, r.store, "child-wake-parent")
	wf, err := claimSpecific(t, ctx, r.store, id, "w-parent")
	if err != nil {
		t.Fatalf("claim the parent: %v", err)
	}
	return id, wf.Generation
}

// child starts a child of parent. When finish is true it then claims it and finalizes it `done` through the store, so the procedure's own wake runs against a parent that is
// `running` and matches nothing: the ordering of cleat#3782. Children are started one at a time and finished before the next starts, so a claim reaches exactly that child.
func (r *childWakeRig) child(t *testing.T, parent string, finish bool) string {
	t.Helper()
	ctx := context.Background()
	starter, ok := r.store.(interface {
		StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error)
	})
	if !ok {
		t.Fatalf("%T cannot start a child workflow", r.store)
	}
	id, err := starter.StartChildWorkflow(ctx, parent, "intent-workflow", `{}`, 1, "TERMINATE", 0)
	if err != nil {
		t.Fatalf("StartChildWorkflow: %v", err)
	}
	if finish {
		r.finish(t, id)
	}
	return id
}

func (r *childWakeRig) finish(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	wf, err := claimSpecific(t, ctx, r.store, id, "w-child")
	if err != nil {
		t.Fatalf("claim child %s: %v", id, err)
	}
	if err := r.store.FinalizeWorkflowSegment(ctx, id, "w-child", wf.Generation, nil, "done", `{"leaf":"done"}`, "", "", map[string]string{}, time0()); err != nil {
		t.Fatalf("finalize child %s done: %v", id, err)
	}
}

// continueChild continues a child as new, leaving its successor `ready`.
func (r *childWakeRig) continueChild(t *testing.T, id string) string {
	t.Helper()
	ctx := context.Background()
	wf, err := claimSpecific(t, ctx, r.store, id, "w-child")
	if err != nil {
		t.Fatalf("claim child %s: %v", id, err)
	}
	next, err := r.store.ContinueAsNew(ctx, id, "w-child", wf.Generation, "intent-workflow", 1, []byte(`{}`), nil, "", map[string]string{}, 0)
	if err != nil {
		t.Fatalf("ContinueAsNew %s: %v", id, err)
	}
	return next
}

// finalizeReady finalizes the parent `ready` with the 30 s fallback wake and the given child set, as the worker's finalize of a child-await suspension does.
func (r *childWakeRig) finalizeReady(parent string, generation int64, w *ChildWake) (context.Context, error) {
	ctx := context.Background()
	if w != nil {
		ctx = WithChildWakeOf(ctx, &SuspendResult{ChildWake: *w})
	}
	return ctx, r.store.FinalizeWorkflowSegment(ctx, parent, "w-parent", generation, nil, "ready", "", "", "", map[string]string{}, time.Now().Add(30*time.Second))
}

// wakeIn reads how many seconds ahead the parent's next_wake_at is, by the database's clock.
func (r *childWakeRig) wakeIn(t *testing.T, id string) float64 {
	t.Helper()
	var secs float64
	if err := r.db.QueryRow(r.secondsToWake, id).Scan(&secs); err != nil {
		t.Fatalf("read next_wake_at of %s: %v", id, err)
	}
	return secs
}

// assertDue / assertFallback: the stored wake is brought to now, or is still the 30 s the finalize was given. Both are relative to the database's own clock.
func (r *childWakeRig) assertDue(t *testing.T, parent string) {
	t.Helper()
	if secs := r.wakeIn(t, parent); secs > 5 {
		t.Fatalf("the parent's next_wake_at is %.1f s ahead, want it due now: an awaited child had already finished", secs)
	}
}

func (r *childWakeRig) assertFallback(t *testing.T, parent string) {
	t.Helper()
	if secs := r.wakeIn(t, parent); secs < 20 || secs > 40 {
		t.Fatalf("the parent's next_wake_at is %.1f s ahead, want the 30 s fallback", secs)
	}
}

// childWakeBlocked runs fn in a goroutine and reports whether it had NOT returned after 700 ms, returning a function that waits for its result. The block proof of
// plugins/notifications/a_send_webhook_racing_an_open_delete_is_blocked_test.go: it asserts that a lock is waited on, not that a driver returns a particular error.
func childWakeBlocked(fn func() error) (stillBlocked bool, wait func() error) {
	res := make(chan error, 1)
	go func() { res <- fn() }()
	select {
	case err := <-res:
		return false, func() error { return err }
	case <-time.After(700 * time.Millisecond):
		return true, func() error {
			select {
			case err := <-res:
				return err
			case <-time.After(10 * time.Second):
				return fmt.Errorf("still blocked 10 s after the lock was released")
			}
		}
	}
}

func TestAParentAwaitingAFinishedChildWakesAtOnce(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			r := newChildWakeRig(t, backend)
			ctx := context.Background()

			t.Run("S1 the bug: a child finished while the parent was running", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, true)
				fctx, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{c1}})
				if err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertDue(t, parent)
				if !ChildWakeFired(fctx) {
					t.Fatalf("ChildWakeFired = false after the wake was brought forward")
				}
			})

			t.Run("S2 control: the child is still running", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, false)
				fctx, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{c1}})
				if err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertFallback(t, parent)
				if ChildWakeFired(fctx) {
					t.Fatalf("ChildWakeFired = true for a child that is still running")
				}
			})

			t.Run("S3 all, partial: one of two finished", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, true)
				c2 := r.child(t, parent, false)
				if _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: sortedChildIDs(c1, c2), All: true}); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertFallback(t, parent)
			})

			t.Run("S3b all, complete: both finished", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, true)
				c2 := r.child(t, parent, true)
				if _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: sortedChildIDs(c1, c2), All: true}); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertDue(t, parent)
			})

			t.Run("S4 any: one of two finished", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, false)
				c2 := r.child(t, parent, true)
				if _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: sortedChildIDs(c1, c2)}); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertDue(t, parent)
			})

			t.Run("S5 a child that continued as new is not settled", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, false)
				r.continueChild(t, c1) // c1 is now `done` and superseded; its successor is `ready`
				if _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{c1}}); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				// GetChildResult follows the chain to the running successor and reports it unfinished, so waking would loop.
				r.assertFallback(t, parent)
			})

			t.Run("S6 no ChildWake in the context", func(t *testing.T) {
				parent, gen := r.parent(t)
				r.child(t, parent, true)
				if _, err := r.finalizeReady(parent, gen, nil); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertFallback(t, parent)
			})

			t.Run("S7 a child's write in flight is waited for", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, false)
				txA, err := r.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatalf("begin A: %v", err)
				}
				t.Cleanup(func() { txA.Rollback() })
				if _, err := txA.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET status = 'done' WHERE id = %s`, r.table, r.ph(1)), c1); err != nil {
					t.Fatalf("A: set the child done: %v", err)
				}
				stillBlocked, wait := childWakeBlocked(func() error { _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{c1}}); return err })
				if !stillBlocked {
					t.Fatalf("the parent's finalize returned while the child's write was uncommitted: nothing locked the child's row")
				}
				if err := txA.Commit(); err != nil {
					t.Fatalf("commit A: %v", err)
				}
				if err := wait(); err != nil {
					t.Fatalf("finalize after A committed: %v", err)
				}
				r.assertDue(t, parent)
			})

			t.Run("S8 a run that is not this parent's child is never locked", func(t *testing.T) {
				parent, gen := r.parent(t)
				other, _ := r.parent(t)
				x := r.child(t, other, false)
				txA, err := r.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatalf("begin A: %v", err)
				}
				t.Cleanup(func() { txA.Rollback() })
				if _, err := txA.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET status = 'done' WHERE id = %s`, r.table, r.ph(1)), x); err != nil {
					t.Fatalf("A: set the other parent's child done: %v", err)
				}
				stillBlocked, wait := childWakeBlocked(func() error { _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{x}}); return err })
				if stillBlocked {
					txA.Rollback()
					_ = wait()
					t.Fatalf("the parent's finalize waited on a row that is another parent's child")
				}
				if err := wait(); err != nil {
					t.Fatalf("finalize: %v", err)
				}
				r.assertFallback(t, parent)
			})

			t.Run("S9 the parent locks first: a later child write waits for the parent's commit", func(t *testing.T) {
				parent, _ := r.parent(t)
				c1 := r.child(t, parent, false)
				txP, err := r.begin(ctx)
				if err != nil {
					t.Fatalf("begin P: %v", err)
				}
				t.Cleanup(func() { txP.Rollback() })
				if due, err := r.lockTx(ctx, txP, parent, ChildWake{RunIDs: []string{c1}}); err != nil || due {
					t.Fatalf("lockAwaitedChildrenTx on a running child = (%v, %v), want (false, nil)", due, err)
				}
				stillBlocked, wait := childWakeBlocked(func() error {
					_, err := r.db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET status = 'done' WHERE id = %s`, r.table, r.ph(1)), c1)
					return err
				})
				if !stillBlocked {
					t.Fatalf("a child's status write went through while the parent held its share lock: the lock is not retained to commit")
				}
				if err := txP.Commit(); err != nil {
					t.Fatalf("commit P: %v", err)
				}
				if err := wait(); err != nil {
					t.Fatalf("the child's write after P committed: %v", err)
				}
			})

			t.Run("S10 a continue committed during the wait is seen", func(t *testing.T) {
				parent, gen := r.parent(t)
				c1 := r.child(t, parent, false)
				// The successor is a run of its own; naming c1 as its continued_from inside the open transaction is the same row change a continue commits.
				succ := r.child(t, parent, false)
				txA, err := r.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatalf("begin A: %v", err)
				}
				t.Cleanup(func() { txA.Rollback() })
				for _, st := range []struct {
					q    string
					args []any
				}{
					{fmt.Sprintf(`UPDATE %s SET status = 'done' WHERE id = %s`, r.table, r.ph(1)), []any{c1}},
					{fmt.Sprintf(`UPDATE %s SET continued_from = %s WHERE id = %s`, r.table, r.ph(1), r.ph(2)), []any{c1, succ}},
				} {
					if _, err := txA.ExecContext(ctx, st.q, st.args...); err != nil {
						t.Fatalf("A: %s: %v", st.q, err)
					}
				}
				stillBlocked, wait := childWakeBlocked(func() error { _, err := r.finalizeReady(parent, gen, &ChildWake{RunIDs: []string{c1}}); return err })
				if !stillBlocked {
					t.Fatalf("the finalize returned while the child's continue was uncommitted")
				}
				if err := txA.Commit(); err != nil {
					t.Fatalf("commit A: %v", err)
				}
				if err := wait(); err != nil {
					t.Fatalf("finalize after A committed: %v", err)
				}
				r.assertFallback(t, parent)
			})
		})
	}
}

func sortedChildIDs(ids ...string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}
