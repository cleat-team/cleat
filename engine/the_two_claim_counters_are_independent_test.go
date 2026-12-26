package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// cleat#4946 slice 3c. The known-positive for the positional-swap hazard.
//
// plugin_check_releases and capability_check_releases are two adjacent int64 columns appended, in that order, to every claim projection and
// every rows.Scan. A projection that gained one without its scan -- or two scan arguments in the wrong order -- swaps them with NO error:
// both are int64 and both scan into a plain int64. Every other test around this column sets only one of the two, so none of them can see it.
// This one sets DIFFERENT values in each and asserts each field carries its own, through each dialect's claim paths: the general claim
// (scanClaimedWorkflows / scanWorkflowInstanceExtra / the MSSQL inline scan) and the sticky claim (the 17-column one that omits
// pending_terminal_status, where a copy-paste from the 18-column general claim is off by one).
//
// Red-before: append the column to a projection but not its scan (or swap two scan arguments); the assertion below goes red naming the two
// values it read.
func TestTheTwoClaimCountersAreIndependent(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			setupTestData(t, store)

			start := func(name string) string {
				t.Helper()
				id, _, err := store.StartNewRun(ctx, fmt.Sprintf("two-%s-%d", name, time.Now().UnixNano()), "test-workflow", 1, []byte(`{}`), "", DefaultTenantUUID, 0)
				if err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				return id
			}
			assert := func(label string, wf *WorkflowInstance, wantPlugin, wantCapability int64) {
				t.Helper()
				if wf.PluginCheckReleases == nil || wf.CapabilityCheckReleases == nil {
					t.Fatalf("%s: the claim read plugin=%v capability=%v, want both non-nil: a projection or scan dropped a counter",
						label, wf.PluginCheckReleases, wf.CapabilityCheckReleases)
				}
				if *wf.PluginCheckReleases != wantPlugin || *wf.CapabilityCheckReleases != wantCapability {
					t.Fatalf("%s: the claim read plugin_check_releases=%d capability_check_releases=%d, want %d and %d -- a positional mismatch swaps these two adjacent int64 columns with no error",
						label, *wf.PluginCheckReleases, *wf.CapabilityCheckReleases, wantPlugin, wantCapability)
				}
			}

			// The general claim.
			gid := start("general")
			setClaimCounters(t, store, gid, 3, 7)
			assert("ClaimWorkflows", claimByID(t, ctx, store, "w-two-g", gid), 3, 7)

			// The sticky claim: ClaimWorkflow gives a generation, ReleaseWorkflow makes it due again, then make it sticky and claim it.
			sid := start("sticky")
			swf := claimByID(t, ctx, store, "w-two-s", sid)
			if err := store.ReleaseWorkflow(ctx, sid, "w-two-s", swf.Generation, time.Now().Add(-time.Second)); err != nil {
				t.Fatalf("ReleaseWorkflow: %v", err)
			}
			setClaimCounters(t, store, sid, 5, 11)
			if err := store.UpdateStickyWorker(ctx, sid, "w-two-s2"); err != nil {
				t.Fatalf("UpdateStickyWorker: %v", err)
			}
			sticky, err := store.ClaimStickyWorkflows(ctx, "w-two-s2", 10)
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
			assert("ClaimStickyWorkflows", got, 5, 11)
		})
	}
}

// setClaimCounters writes both counters directly, through the store's own tenant scoping (row-level security applies on PostgreSQL and SQL
// Server). It is a fixture: nothing in production writes these columns except the two counted release paths.
func setClaimCounters(t *testing.T, store WorkflowStore, id string, plugin, capability int64) {
	t.Helper()
	ctx := context.Background()
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithRLS(ctx); err == nil {
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `UPDATE workflow_leases SET plugin_check_releases = $2, capability_check_releases = $3 WHERE id = $1`, id, plugin, capability); err == nil {
				err = tx.Commit()
			}
		}
	case *MySQLStore:
		_, err = s.db.ExecContext(ctx, `UPDATE workflow_instances SET plugin_check_releases = ?, capability_check_releases = ? WHERE id = ?`, plugin, capability, id)
	case *MSSQLStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithContext(ctx); err == nil {
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `UPDATE workflow_instances SET plugin_check_releases = @p2, capability_check_releases = @p3 WHERE id = @p1`, id, plugin, capability); err == nil {
				err = tx.Commit()
			}
		}
	default:
		t.Fatalf("setClaimCounters: unknown store type %T", store)
	}
	if err != nil {
		t.Fatalf("setting the counters on %s: %v", id, err)
	}
}
