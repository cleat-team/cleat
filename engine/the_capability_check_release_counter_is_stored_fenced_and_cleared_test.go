package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// cleat#4946 slice 3c. The stored count of consecutive capability_check releases, on a real store of each dialect: ReleaseForCapabilityCheck
// adds one in the SAME UPDATE that releases the run, under the claim's fence; ReleaseWorkflow (every other release reason) leaves it alone;
// the claim reads it back; and a clear under the current claim sets it to zero. The worker's bound (cmd/cleat-worker) is only as good as
// these properties, and none of them can be shown by a fake: the fence is a SQL predicate, and "survives the release" is a column nobody
// else writes.
//
// The last two subtests are the ones that are NOT a mirror: the plugin_check and capability_check counters are independent, and a copy-paste
// that made one release increment the other would otherwise be invisible here (the precedent's release_leaves_it calls ReleaseWorkflow
// only, and its parity subtest compares one counter's release with ReleaseWorkflow).
//
// Run per dialect with only that dialect's DSN (registeredBackends skips a backend whose DSN is unset).
func TestTheCapabilityCheckReleaseCounterIsStoredFencedAndCleared(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			setupTestData(t, store)
			counter, ok := store.(CapabilityCheckReleaser)
			if !ok {
				t.Fatalf("%T does not implement CapabilityCheckReleaser", store)
			}
			start := func(name string) string {
				t.Helper()
				id, _, err := store.StartNewRun(ctx, fmt.Sprintf("ccr-%s-%d", name, time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0)
				if err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				return id
			}
			// A wake in the past, so the next claim finds the run due.
			past := func() time.Time { return time.Now().Add(-time.Second) }
			wantCount := func(label, id string, w int64) {
				t.Helper()
				if got := readCapabilityCheckReleases(t, store, id); got != w {
					t.Fatalf("%s: capability_check_releases reads %d, want %d", label, got, w)
				}
			}

			t.Run("increments", func(t *testing.T) {
				id := start("inc")
				wf := claimByID(t, ctx, store, "w-ccr-1", id)
				if wf.CapabilityCheckReleases == nil || *wf.CapabilityCheckReleases != 0 {
					t.Fatalf("first claim: CapabilityCheckReleases = %v, want a non-nil 0", wf.CapabilityCheckReleases)
				}
				wake := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
				if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-1", wf.Generation, wake); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck: %v", err)
				}
				wantCount("after one release", id, 1)
				got := mustGetWorkflow(t, ctx, store, id)
				if got.Status != "ready" || got.AssignedTo != "" {
					t.Fatalf("after the release status=%q assigned_to=%q, want ready and unassigned", got.Status, got.AssignedTo)
				}
				if d := got.NextWakeAt.Sub(wake); d < -2*time.Second || d > 2*time.Second {
					t.Fatalf("next_wake_at = %v, want about %v", got.NextWakeAt, wake)
				}
			})

			t.Run("terminating", func(t *testing.T) {
				id := startTerminableWorkflow(t, ctx, store, "ccr-term", true)
				if err := store.TerminateWorkflow(ctx, id, "terminated by test"); err != nil {
					t.Fatalf("TerminateWorkflow: %v", err)
				}
				wf := claimByID(t, ctx, store, "w-ccr-t", id)
				if wf.PendingTerminalStatus == "" {
					t.Fatalf("PRECONDITION FAILED: the claim carried no pending terminal status, so this subtest cannot show the CASE")
				}
				if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-t", wf.Generation, time.Now().Add(time.Hour)); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck: %v", err)
				}
				wantCount("terminating run", id, 1)
				if got := mustGetWorkflow(t, ctx, store, id); got.Status != statusTerminating {
					t.Fatalf("a run with a recorded terminal outcome is released to %q, want %q", got.Status, statusTerminating)
				}
			})

			t.Run("fence", func(t *testing.T) {
				id := start("fence")
				wf := claimByID(t, ctx, store, "w-ccr-f", id)
				for _, c := range []struct {
					label, worker string
					gen           int64
				}{{"wrong generation", "w-ccr-f", wf.Generation + 1}, {"wrong worker", "someone-else", wf.Generation}} {
					if err := counter.ReleaseForCapabilityCheck(ctx, id, c.worker, c.gen, time.Now().Add(time.Hour)); !errors.Is(err, ErrFenceLost) {
						t.Fatalf("%s: ReleaseForCapabilityCheck = %v, want ErrFenceLost", c.label, err)
					}
				}
				wantCount("after two refused releases", id, 0)
				if got := mustGetWorkflow(t, ctx, store, id); got.Status != "running" || got.AssignedTo != "w-ccr-f" {
					t.Fatalf("a refused release changed the row: status=%q assigned_to=%q", got.Status, got.AssignedTo)
				}
			})

			t.Run("release_leaves_it", func(t *testing.T) {
				id := start("other")
				wf := claimByID(t, ctx, store, "w-ccr-o", id)
				if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-o", wf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck: %v", err)
				}
				wf = claimByID(t, ctx, store, "w-ccr-o2", id)
				if wf.CapabilityCheckReleases == nil || *wf.CapabilityCheckReleases != 1 {
					t.Fatalf("the claim read %v, want 1", wf.CapabilityCheckReleases)
				}
				if err := store.ReleaseWorkflow(ctx, id, "w-ccr-o2", wf.Generation, past()); err != nil {
					t.Fatalf("ReleaseWorkflow: %v", err)
				}
				wantCount("after a release for another reason", id, 1)
			})

			t.Run("parity", func(t *testing.T) {
				// Two runs in the same state, released by the two statements with the same wake. They must be released identically, which is
				// what stops the copied UPDATE drifting from ReleaseWorkflow's.
				for _, terminating := range []bool{false, true} {
					terminating := terminating
					name := fmt.Sprintf("terminating=%v", terminating)
					mk := func(tag string) (string, *WorkflowInstance) {
						var id string
						if terminating {
							id = startTerminableWorkflow(t, ctx, store, "ccr-par-"+tag, true)
							if err := store.TerminateWorkflow(ctx, id, "by test"); err != nil {
								t.Fatalf("TerminateWorkflow: %v", err)
							}
						} else {
							id = start("par-" + tag)
						}
						return id, claimByID(t, ctx, store, "w-ccr-par-"+tag, id)
					}
					wake := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
					aID, a := mk("a")
					if err := store.ReleaseWorkflow(ctx, aID, "w-ccr-par-a", a.Generation, wake); err != nil {
						t.Fatalf("%s: ReleaseWorkflow: %v", name, err)
					}
					bID, b := mk("b")
					if err := counter.ReleaseForCapabilityCheck(ctx, bID, "w-ccr-par-b", b.Generation, wake); err != nil {
						t.Fatalf("%s: ReleaseForCapabilityCheck: %v", name, err)
					}
					ra, rb := mustGetWorkflow(t, ctx, store, aID), mustGetWorkflow(t, ctx, store, bID)
					if ra.Status != rb.Status || ra.AssignedTo != rb.AssignedTo || ra.Generation != rb.Generation || !ra.NextWakeAt.Equal(rb.NextWakeAt) {
						t.Fatalf("%s: ReleaseWorkflow left (status=%q assigned_to=%q gen=%d wake=%v) and ReleaseForCapabilityCheck left (status=%q assigned_to=%q gen=%d wake=%v)",
							name, ra.Status, ra.AssignedTo, ra.Generation, ra.NextWakeAt, rb.Status, rb.AssignedTo, rb.Generation, rb.NextWakeAt)
					}
					wantCount(name+": the plain release", aID, 0)
					wantCount(name+": the counted release", bID, 1)
				}
			})

			t.Run("claim_reads_it", func(t *testing.T) {
				// ClaimWorkflows, ClaimStickyWorkflows and ClaimWorkflow (which delegates) all read the count back.
				id := start("claims")
				wf := claimByID(t, ctx, store, "w-ccr-c1", id)
				for i := 0; i < 3; i++ {
					if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-c1", wf.Generation, past()); err != nil {
						t.Fatalf("ReleaseForCapabilityCheck #%d: %v", i+1, err)
					}
					wf = claimByID(t, ctx, store, "w-ccr-c1", id)
				}
				if wf.CapabilityCheckReleases == nil || *wf.CapabilityCheckReleases != 3 {
					t.Fatalf("ClaimWorkflows read %v, want 3", wf.CapabilityCheckReleases)
				}

				sid := start("sticky")
				swf := claimByID(t, ctx, store, "w-ccr-s", sid)
				if err := counter.ReleaseForCapabilityCheck(ctx, sid, "w-ccr-s", swf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck (sticky run): %v", err)
				}
				if err := store.UpdateStickyWorker(ctx, sid, "w-ccr-s"); err != nil {
					t.Fatalf("UpdateStickyWorker: %v", err)
				}
				sticky, err := store.ClaimStickyWorkflows(ctx, "w-ccr-s", 10)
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
				if got.CapabilityCheckReleases == nil || *got.CapabilityCheckReleases != 1 {
					t.Fatalf("ClaimStickyWorkflows read %v, want 1", got.CapabilityCheckReleases)
				}

				cid := start("single")
				cwf := claimByID(t, ctx, store, "w-ccr-x", cid)
				if err := counter.ReleaseForCapabilityCheck(ctx, cid, "w-ccr-x", cwf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck (single run): %v", err)
				}
				one, err := store.ClaimWorkflow(ctx, "w-ccr-x2")
				if err != nil || one == nil || one.ID != cid {
					t.Fatalf("ClaimWorkflow = (%v, %v), want run %s", one, err, cid)
				}
				if one.CapabilityCheckReleases == nil || *one.CapabilityCheckReleases != 1 {
					t.Fatalf("ClaimWorkflow read %v, want 1", one.CapabilityCheckReleases)
				}

				// A read path does not read it, and says so with nil rather than a zero.
				read, err := store.GetWorkflowByID(ctx, id)
				if err != nil || read == nil {
					t.Fatalf("GetWorkflowByID = (%v, %v)", read, err)
				}
				if read.CapabilityCheckReleases != nil {
					t.Fatalf("GetWorkflowByID returned CapabilityCheckReleases = %d, want nil (not read)", *read.CapabilityCheckReleases)
				}
			})

			t.Run("clear", func(t *testing.T) {
				id := start("clear")
				wf := claimByID(t, ctx, store, "w-ccr-k1", id)
				if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-k1", wf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck: %v", err)
				}
				wf2 := claimByID(t, ctx, store, "w-ccr-k2", id)
				wantCount("before the clear", id, 1)
				// A stale owner cannot clear, and is not told so.
				if err := counter.ClearCapabilityCheckReleases(ctx, id, "w-ccr-k1", wf.Generation); err != nil {
					t.Fatalf("Clear under the OLD generation: %v (a clear never reports a lost fence)", err)
				}
				wantCount("after a stale clear", id, 1)
				if err := counter.ClearCapabilityCheckReleases(ctx, id, "w-ccr-k2", wf2.Generation); err != nil {
					t.Fatalf("Clear under the current generation: %v", err)
				}
				wantCount("after the clear", id, 0)
				if err := counter.ClearCapabilityCheckReleases(ctx, id, "w-ccr-k2", wf2.Generation); err != nil {
					t.Fatalf("a second Clear: %v, want nil", err)
				}
			})

			// cleat#4946: the two bounds are independent. A plugin_check release must not add to the capability counter, and a
			// capability_check release must not add to the plugin counter. Without these a copied literal that gained the wrong +1 would
			// make one check's releases fail the other's bound, and nothing above would see it.
			t.Run("counters_are_independent", func(t *testing.T) {
				id := start("indep")
				wf := claimByID(t, ctx, store, "w-ccr-i1", id)
				if err := counter.ReleaseForCapabilityCheck(ctx, id, "w-ccr-i1", wf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForCapabilityCheck: %v", err)
				}
				if got := readPluginCheckReleases(t, store, id); got != 0 {
					t.Fatalf("a capability_check release moved plugin_check_releases to %d, want 0", got)
				}
				wf = claimByID(t, ctx, store, "w-ccr-i1", id)
				plugin, ok := store.(PluginCheckReleaser)
				if !ok {
					t.Fatalf("%T does not implement PluginCheckReleaser", store)
				}
				if err := plugin.ReleaseForPluginCheck(ctx, id, "w-ccr-i1", wf.Generation, past()); err != nil {
					t.Fatalf("ReleaseForPluginCheck: %v", err)
				}
				if got := readCapabilityCheckReleases(t, store, id); got != 1 {
					t.Fatalf("a plugin_check release moved capability_check_releases to %d, want the 1 from the capability release only", got)
				}
				if got := readPluginCheckReleases(t, store, id); got != 1 {
					t.Fatalf("plugin_check_releases reads %d, want 1", got)
				}
			})
		})
	}
}

// readCapabilityCheckReleases reads the column directly, through the store's own tenant scoping (row-level security applies to it on
// PostgreSQL and SQL Server).
func readCapabilityCheckReleases(t *testing.T, store WorkflowStore, id string) int64 {
	t.Helper()
	ctx := context.Background()
	var n int64
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithRLS(ctx); err == nil {
			defer tx.Rollback()
			err = tx.QueryRowContext(ctx, `SELECT capability_check_releases FROM workflow_leases WHERE id = $1`, id).Scan(&n)
		}
	case *MySQLStore:
		err = s.db.QueryRowContext(ctx, `SELECT capability_check_releases FROM workflow_instances WHERE id = ?`, id).Scan(&n)
	case *MSSQLStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithContext(ctx); err == nil {
			defer tx.Rollback()
			err = tx.QueryRowContext(ctx, `SELECT capability_check_releases FROM workflow_instances WHERE id = @p1`, id).Scan(&n)
		}
	default:
		t.Fatalf("readCapabilityCheckReleases: unknown store type %T", store)
	}
	if err != nil {
		t.Fatalf("reading capability_check_releases for %s: %v", id, err)
	}
	return n
}
