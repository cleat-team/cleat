package engine

// cleat#4553 (SQL Server, producers, part two). The trigger's rows belong to a tenant like every other row:
//
//   * TestMSSQLATenantDropLeavesNoFeedRows -- admin.drop_tenant deletes the tenant's runs first (which makes the trigger write tombstones) and then the three feed tables, so nothing of the
//     tenant is left in any of them, and another tenant's rows are untouched. Known-positives, read through the SAME observer connection as the zero: every table holds rows before the drop, and
//     the trigger writes a tombstone for this tenant (read inside a transaction that is rolled back).
//   * TestMSSQLTheChangeFeedRowsAreTenantIsolated -- each tenant's observer reads its own rows and none of the other's.
//
// Mutants (working tree only; the rig applies the migrations from disk): in 026, move the three feed DELETEs above the DELETE of workflow_instances in admin.drop_tenant -> the drop test reds
// (the tombstones the delete then writes survive the drop); in 026, drop the filter predicate from TenantFilter_WorkflowChanges -> the isolation test reds (tenant A's observer reads tenant B's rows).

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMSSQLATenantDropLeavesNoFeedRows(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t8")
	A, B := rig.tenantA, rig.tenantB
	obsA, obsB := rig.observe(A), rig.observe(B)
	ctx := context.Background()
	rig.deployDef(A, "feed-drop")
	rig.deployDef(B, "feed-drop")
	rig.enable()

	rig.startRun(A, "drop-a1", "feed-drop")
	rig.startRun(A, "drop-a2", "feed-drop")
	wf := rig.claim(A, "drop-a2", "w-drop")
	if err := rig.storeFor(A).FinalizeWorkflowSegment(ctx, "drop-a2", "w-drop", wf.Generation, nil, "done", `{}`, "", "", map[string]string{"x": "1"}, time.Time{}); err != nil {
		t.Fatalf("settle drop-a2: %v", err)
	}
	rig.startRun(B, "drop-b1", "feed-drop")
	// The trigger never writes a mark, so a zero in that table would be vacuous without one.
	if _, err := obsA.ExecContext(ctx, `INSERT INTO dbo.workflow_change_marks (tenant_id) VALUES (@p1)`, A); err != nil {
		t.Fatalf("seed a mark: %v", err)
	}

	// Known-positives, through the same connections the zeros are read on.
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if n := rig.countAll(obsA, tbl); n == 0 {
			t.Fatalf("PRECONDITION FAILED: tenant A's observer reads 0 rows in %s before the drop", tbl)
		}
	}
	beforeB := rig.countAll(obsB, "workflow_changes")
	if beforeB == 0 {
		t.Fatalf("PRECONDITION FAILED: tenant B's observer reads 0 feed rows before the drop")
	}
	// The trigger can write a tombstone for this tenant: delete a run in a transaction, count, roll back. The drop's own delete of the runs is what writes the tombstones it then removes.
	tx, err := obsA.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM dbo.workflow_instances WHERE id = @p1`, "drop-a1"); err != nil {
		_ = tx.Rollback()
		t.Fatalf("delete drop-a1: %v", err)
	}
	var tomb int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dbo.workflow_changes WHERE run_id = @p1 AND kind = N'deleted'`, "drop-a1").Scan(&tomb); err != nil {
		_ = tx.Rollback()
		t.Fatalf("count tombstones: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if tomb != 1 {
		t.Fatalf("PRECONDITION FAILED: the delete wrote %d tombstone(s) for tenant A, want 1", tomb)
	}

	if _, err := rig.app.ExecContext(ctx, `EXEC admin.drop_tenant @tenant_id = @p1`, A); err != nil {
		t.Fatalf("admin.drop_tenant as the app login: %v", err)
	}
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if n := rig.countAll(obsA, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) for the dropped tenant, want 0", tbl, n)
		}
	}
	var runs int
	if err := obsA.QueryRowContext(ctx, `SELECT count(*) FROM dbo.workflow_instances`).Scan(&runs); err != nil || runs != 0 {
		t.Errorf("the dropped tenant still has %d run(s) (err %v)", runs, err)
	}
	if got := rig.countAll(obsB, "workflow_changes"); got != beforeB {
		t.Errorf("tenant B's feed rows went from %d to %d across tenant A's drop", beforeB, got)
	}
}

func TestMSSQLTheChangeFeedRowsAreTenantIsolated(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t9")
	A, B := rig.tenantA, rig.tenantB
	obsA, obsB := rig.observe(A), rig.observe(B)
	ctx := context.Background()
	rig.deployDef(A, "feed-iso")
	rig.deployDef(B, "feed-iso")
	rig.enable()
	for tenant, id := range map[string]string{A: "iso-a", B: "iso-b"} {
		rig.startRun(tenant, id, "feed-iso")
		wf := rig.claim(tenant, id, "w-iso")
		if err := rig.storeFor(tenant).PublishQueryState(ctx, id, "w-iso", wf.Generation, map[string]string{"t": id}); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
	}
	for _, c := range []struct{ name, mine, theirs, tenant string }{{"A", "iso-a", "iso-b", A}, {"B", "iso-b", "iso-a", B}} {
		conn := obsA
		if c.name == "B" {
			conn = obsB
		}
		mine := rig.fullRows(conn, c.mine)
		if len(mine) != 2 {
			t.Fatalf("PRECONDITION FAILED: tenant %s's observer reads %d row(s) of its own run %s, want 2", c.name, len(mine), c.mine)
		}
		for _, r := range mine {
			if !strings.EqualFold(r.Tenant, c.tenant) {
				t.Errorf("tenant %s's observer read a row of tenant %s", c.name, r.Tenant)
			}
		}
		if n := rig.count(conn, c.theirs); n != 0 {
			t.Errorf("tenant %s's observer reads %d row(s) of the other tenant's run %s, want 0", c.name, n, c.theirs)
		}
	}
}
