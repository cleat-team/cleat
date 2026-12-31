// stale_set_shape_integration_test.go — per-dialect real-database coverage
// for DBStallDetector.StaleSetShape (cleat#2006).
//
// cleat-review on cleat#2006 (2026-09-24): every existing test of
// suspectedDBStall's wiring drove a mock DBStallDetector, so nothing in the
// suite ever executed a real dialect's SQL. MSSQLStore.StaleSetShape ran
// over s.db directly, with no SESSION_CONTEXT set -- under the shipped RLS
// security policies (fn_tenant_filter) a statement with no session context
// matches no rows, so it silently reported Running: 0, err: nil on every
// SQL Server call, and the suspected-stall detector could never fire on
// that dialect. Nothing in the suite noticed, because nothing in the suite
// ran the real query. These tests do.
package engine

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// staleSetShapeExpect is what one dialect's StaleSetShape call is checked
// against. Kept as a struct (not five separate assertions inline) so the
// three dialect tests below read as the same shape-check called three ways.
type staleSetShapeExpect struct {
	running            int
	missedBeat         int
	distinctAssignedTo int
	noRecentHeartbeat  bool
	stale              int
}

func assertStaleSetShape(t *testing.T, dialect string, got StaleSetShape, want staleSetShapeExpect) {
	t.Helper()
	if got.Running != want.running {
		t.Errorf("%s: StaleSetShape.Running = %d, want %d -- if this is 0 with every other field also zero and no error, the read likely matched no rows at all (the exact MSSQL failure mode cleat-review found: a query with no error and no rows, because RLS/session context silently hid everything)", dialect, got.Running, want.running)
	}
	if got.MissedBeat != want.missedBeat {
		t.Errorf("%s: StaleSetShape.MissedBeat = %d, want %d", dialect, got.MissedBeat, want.missedBeat)
	}
	if got.DistinctAssignedTo != want.distinctAssignedTo {
		t.Errorf("%s: StaleSetShape.DistinctAssignedTo = %d, want %d", dialect, got.DistinctAssignedTo, want.distinctAssignedTo)
	}
	if got.NoRecentHeartbeat != want.noRecentHeartbeat {
		t.Errorf("%s: StaleSetShape.NoRecentHeartbeat = %v, want %v", dialect, got.NoRecentHeartbeat, want.noRecentHeartbeat)
	}
	if got.Stale != want.stale {
		t.Errorf("%s: StaleSetShape.Stale = %d, want %d", dialect, got.Stale, want.stale)
	}
}

// deployStaleShapeTestDef deploys one workflow def every raw INSERT below
// depends on -- workflow_instances carries FOREIGN KEY (tenant_id,
// def_name, def_version) REFERENCES workflow_defs on all three dialects.
func deployStaleShapeTestDef(t *testing.T, ctx context.Context, store WorkflowStore) {
	t.Helper()
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: "stale-shape-def", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("deploy def: %v", err)
	}
}

// --- PostgreSQL -------------------------------------------------------

func TestStaleSetShapePostgresAgainstARealDatabase(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
	testutil.CleanupPostgresTestData(t, db)
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresStore(db)
	deployStaleShapeTestDef(t, ctx, store)

	ids := make([]string, 3)
	for i, assignedTo := range []string{"worker-a", "worker-b", "worker-c"} {
		ids[i] = fmt.Sprintf("stale-shape-pg-%d-%d", time.Now().UnixNano(), i)
		ageSeconds := 0
		if i == 2 {
			ageSeconds = 3600 // one stale row
		}
		testutil.SeedRun(t, db, testutil.RunSeed{
			ID: ids[i], TenantID: store.tenantID, DefName: "stale-shape-def", DefVersion: 1,
			Status: "running", AssignedTo: assignedTo,
		})
		// StaleSetShape reads workflow_leases, which holds heartbeat_at's
		// only copy since cleat#3245 B2.
		if _, err := db.ExecContext(ctx, `
			UPDATE workflow_leases SET heartbeat_at = now() - make_interval(secs => $2)
			WHERE id = $1`,
			ids[i], ageSeconds); err != nil {
			t.Fatalf("seeding heartbeat for row %d: %v", i, err)
		}
	}
	t.Cleanup(func() {
		for _, id := range ids {
			db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, id)
		}
	})

	// Two fresh, one stale, three distinct workers -- NoRecentHeartbeat
	// must read false: a survivor exists.
	shape, err := store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (mixed freshness): %v", err)
	}
	assertStaleSetShape(t, "postgres", shape, staleSetShapeExpect{
		running: 3, missedBeat: 1, distinctAssignedTo: 3, noRecentHeartbeat: false, stale: 0,
	})

	if _, err := db.ExecContext(ctx,
		`UPDATE workflow_leases SET heartbeat_at = now() - interval '1 hour' WHERE id = ANY($1)`,
		pgTextArray(ids)); err != nil {
		t.Fatalf("age every row: %v", err)
	}
	shape, err = store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (all stale): %v", err)
	}
	assertStaleSetShape(t, "postgres", shape, staleSetShapeExpect{
		running: 3, missedBeat: 3, distinctAssignedTo: 3, noRecentHeartbeat: true, stale: 0,
	})
}

// --- MySQL --------------------------------------------------------------

func TestStaleSetShapeMySQLAgainstARealDatabase(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MYSQL") == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL integration test")
	}
	if testing.Short() {
		t.Skip("Skipping MySQL integration test in short mode")
	}
	db := openMySQLTestDB(t)
	testutil.SetupMySQLFullSchema(t, db)
	testutil.CleanupMySQLTestData(t, db)
	defer db.Close()

	ctx := context.Background()
	store := NewMySQLStore(db)
	deployStaleShapeTestDef(t, ctx, store)

	ids := make([]string, 3)
	for i, assignedTo := range []string{"worker-a", "worker-b", "worker-c"} {
		ids[i] = fmt.Sprintf("stale-shape-my-%d-%d", time.Now().UnixNano(), i)
		ageSeconds := 0
		if i == 2 {
			ageSeconds = 3600
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input,
			                                assigned_to, heartbeat_at, tenant_id)
			VALUES (?, 'stale-shape-def', 1, 'running', '{}', ?,
			        NOW(6) - INTERVAL ? SECOND, ?)`,
			ids[i], assignedTo, ageSeconds, store.tenantID); err != nil {
			t.Fatalf("seeding row %d: %v", i, err)
		}
	}
	t.Cleanup(func() {
		for _, id := range ids {
			db.Exec(`DELETE FROM workflow_instances WHERE id = ?`, id)
		}
	})

	shape, err := store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (mixed freshness): %v", err)
	}
	assertStaleSetShape(t, "mysql", shape, staleSetShapeExpect{
		running: 3, missedBeat: 1, distinctAssignedTo: 3, noRecentHeartbeat: false, stale: 0,
	})

	for _, id := range ids {
		if _, err := db.ExecContext(ctx,
			`UPDATE workflow_instances SET heartbeat_at = NOW(6) - INTERVAL 1 HOUR WHERE id = ?`, id); err != nil {
			t.Fatalf("age row %s: %v", id, err)
		}
	}
	shape, err = store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (all stale): %v", err)
	}
	assertStaleSetShape(t, "mysql", shape, staleSetShapeExpect{
		running: 3, missedBeat: 3, distinctAssignedTo: 3, noRecentHeartbeat: true, stale: 0,
	})
}

// --- SQL Server -----------------------------------------------------------
//
// This is the dialect cleat-review's finding is actually about: before the
// beginTxWithContext fix, every assertion below failed the same way --
// Running: 0, every other field 0, err: nil -- because StaleSetShape ran
// with no SESSION_CONTEXT and the RLS policy matched nothing.

func TestStaleSetShapeMSSQLAgainstARealDatabase(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping MSSQL integration test")
	}
	if testing.Short() {
		t.Skip("Skipping MSSQL integration test in short mode")
	}
	db := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, db)
	applyMSSQLProcedures(t, db)
	testutil.CleanupMSSQLTestData(t, db)
	defer db.Close()

	ctx := context.Background()
	// Deliberately the plain constructor, NOT the factory -- this is the
	// exact construction the bug hid behind. See MSSQLStore.StaleSetShape's
	// doc comment: it now sets SESSION_CONTEXT itself, per transaction,
	// same as ReapStaleInstances always has, so this bare pool is correct.
	store := NewMSSQLStore(db)
	deployStaleShapeTestDef(t, ctx, store)

	// admin is a session-context-bypass connection, the same one
	// setupMSSQLIntegrationTest uses for its own raw reads: `db` itself is
	// subject to the same RLS policies StaleSetShape's own fix is about, so
	// a raw seed/age/cleanup statement over `db` with no session context
	// sees (and affects) nothing -- discovered writing this test, when the
	// aging UPDATE below reported 0 rows affected against `db` directly.
	admin := testutil.MSSQLAdminDB(t, db)

	ids := make([]string, 3)
	for i, assignedTo := range []string{"worker-a", "worker-b", "worker-c"} {
		ids[i] = fmt.Sprintf("stale-shape-mssql-%d-%d", time.Now().UnixNano(), i)
		ageSeconds := 0
		if i == 2 {
			ageSeconds = 3600
		}
		if _, err := admin.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input,
			                                assigned_to, heartbeat_at, tenant_id)
			VALUES (@p1, 'stale-shape-def', 1, 'running', '{}', @p2,
			        DATEADD(SECOND, -@p3, SYSUTCDATETIME()), @p4)`,
			ids[i], assignedTo, ageSeconds, store.tenantID); err != nil {
			t.Fatalf("seeding row %d: %v", i, err)
		}
	}
	t.Cleanup(func() {
		for _, id := range ids {
			admin.Exec(`DELETE FROM workflow_instances WHERE id = @p1`, id)
		}
	})

	shape, err := store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (mixed freshness): %v", err)
	}
	assertStaleSetShape(t, "mssql", shape, staleSetShapeExpect{
		running: 3, missedBeat: 1, distinctAssignedTo: 3, noRecentHeartbeat: false, stale: 0,
	})

	for _, id := range ids {
		res, err := admin.ExecContext(ctx,
			`UPDATE workflow_instances SET heartbeat_at = DATEADD(HOUR, -1, SYSUTCDATETIME()) WHERE id = @p1`, id)
		if err != nil {
			t.Fatalf("age row %s: %v", id, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("age row %s: %d rows affected, want 1 -- the row this test just seeded is not visible to the aging UPDATE", id, n)
		}
	}
	shape, err = store.StaleSetShape(ctx, 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("StaleSetShape (all stale): %v", err)
	}
	assertStaleSetShape(t, "mssql", shape, staleSetShapeExpect{
		running: 3, missedBeat: 3, distinctAssignedTo: 3, noRecentHeartbeat: true, stale: 0,
	})
}

// --- NothingToSweep (cleat#5390) -----------------------------------------
//
// The reaper skips another tenant's ReapStaleInstances and ExpireDeferPhases
// when its StaleSetShape says NothingToSweep, so a wrong "true" stops a tenant's
// runs being reclaimed or its defer phases being ended, with nothing failing.
// The cases below are per-column known-positives: each seeds exactly one kind of
// row, and the scope must report it.
//
// The scoping case is the one that is easy to get green for the wrong reason: a
// policy USING clause is a row predicate, so against an EMPTY table it is never
// evaluated and a read succeeds whether the policy is right, wrong or absent
// (CLAUDE.md, "a probe written because you already suspected a bug"). Every
// case therefore seeds the rows the policy must EXCLUDE -- another tenant's
// running run and another tenant's pending-terminal run -- before the tenant
// under test is read, and the read must still say idle.

const nothingToSweepOtherTenant = "bbbbbbbb-0000-4000-8000-000000005390"

func assertNothingToSweep(t *testing.T, dialect, label string, store interface {
	StaleSetShape(context.Context, time.Duration, time.Duration) (StaleSetShape, error)
}, want bool) {
	t.Helper()
	shape, err := store.StaleSetShape(context.Background(), 2*time.Hour, 10*time.Second)
	if err != nil {
		t.Fatalf("%s %s: StaleSetShape: %v", dialect, label, err)
	}
	if shape.NothingToSweep != want {
		t.Errorf("%s %s: NothingToSweep = %v, want %v (Running=%d)", dialect, label, shape.NothingToSweep, want, shape.Running)
	}
}

func TestStaleSetShapeNothingToSweepPostgresAsTheRLSRole(t *testing.T) {
	su := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.SetupFullSchema(t, su, testutil.DialectPostgres)
	testutil.CleanupPostgresTestData(t, su)
	// t.Cleanup, not defer: a deferred Close runs when the test function
	// returns, BEFORE every t.Cleanup callback, so the row deletes registered
	// below would hit a closed pool. Cleanups run last-in-first-out, so these
	// two, registered first, run after all of them.
	t.Cleanup(func() { su.Close() })
	rls := testutil.OpenPostgresRLSTestDB(t, su)
	t.Cleanup(func() { rls.Close() })

	ctx := context.Background()
	mine := NewPostgresStore(rls)
	theirs := mine.WithTenant(nothingToSweepOtherTenant)
	// Definitions go in through the owner connection: the RLS role's job in
	// this test is to READ, not to be the fixture.
	for _, st := range []*PostgresStore{NewPostgresStore(su), NewPostgresStore(su).WithTenant(nothingToSweepOtherTenant)} {
		deployStaleShapeTestDef(t, ctx, st)
	}

	seed := func(label, tenant, status string) string {
		id := fmt.Sprintf("nothing-to-sweep-pg-%s-%d", label, time.Now().UnixNano())
		testutil.SeedRun(t, su, testutil.RunSeed{
			ID: id, TenantID: tenant, DefName: "stale-shape-def", DefVersion: 1, Status: status, AssignedTo: "worker-a",
		})
		return id
	}
	setPending := func(id, pending string) {
		t.Helper()
		if _, err := su.ExecContext(ctx, `
			UPDATE workflow_leases SET pending_terminal_status = $2, defer_phase_deadline = now() + interval '5 minutes'
			WHERE id = $1`, id, pending); err != nil {
			t.Fatalf("marking %s pending: %v", id, err)
		}
	}

	// THE KNOWN-POSITIVE FOR SCOPING: the rows the policy must exclude exist,
	// and the tenant under test has none.
	deleteRow := func(id string) {
		if _, err := su.Exec(`DELETE FROM workflow_instances WHERE id = $1`, id); err != nil {
			t.Errorf("cleanup: deleting %s: %v", id, err)
		}
	}
	otherRunning := seed("other-running", nothingToSweepOtherTenant, "running")
	otherPending := seed("other-pending", nothingToSweepOtherTenant, "terminating")
	setPending(otherPending, "terminated")
	t.Cleanup(func() {
		for _, id := range []string{otherRunning, otherPending} {
			deleteRow(id)
		}
	})
	var visibleToMine int
	if err := su.QueryRowContext(ctx, `SELECT count(*) FROM workflow_leases WHERE tenant_id = $1::uuid`, nothingToSweepOtherTenant).Scan(&visibleToMine); err != nil || visibleToMine != 2 {
		t.Fatalf("PREMISE: the other tenant's two rows must exist (got %d, err %v), or the cases below measure nothing", visibleToMine, err)
	}
	assertNothingToSweep(t, "postgres", "(a) only another tenant's running and pending rows", mine, true)
	assertNothingToSweep(t, "postgres", "(a') the other tenant itself, which has both", theirs, false)

	// (d) a completed row is neither running nor pending.
	done := seed("done", mine.tenantID, "completed")
	t.Cleanup(func() { deleteRow(done) })
	assertNothingToSweep(t, "postgres", "(d) own completed row only", mine, true)

	// (c) a terminating row carrying a pending status, and not running.
	pending := seed("own-pending", mine.tenantID, "terminating")
	setPending(pending, "terminated")
	t.Cleanup(func() { deleteRow(pending) })
	assertNothingToSweep(t, "postgres", "(c) own pending-terminal row, not running", mine, false)
	if _, err := su.ExecContext(ctx, `UPDATE workflow_leases SET pending_terminal_status = NULL, defer_phase_deadline = NULL WHERE id = $1`, pending); err != nil {
		t.Fatalf("clearing the pending mark: %v", err)
	}
	assertNothingToSweep(t, "postgres", "(c') the same row once its pending mark is cleared", mine, true)

	// (b) a running row.
	running := seed("own-running", mine.tenantID, "running")
	t.Cleanup(func() { deleteRow(running) })
	assertNothingToSweep(t, "postgres", "(b) own running row", mine, false)
}

func TestStaleSetShapeNothingToSweepMySQLClaimsNothing(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MYSQL") == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL integration test")
	}
	if testing.Short() {
		t.Skip("Skipping MySQL integration test in short mode")
	}
	db := openMySQLTestDB(t)
	testutil.SetupMySQLFullSchema(t, db)
	testutil.CleanupMySQLTestData(t, db)
	defer db.Close()

	// An empty scope: the zero value claims nothing, so MySQL's reaper keeps
	// running every statement exactly as it did before the field existed.
	assertNothingToSweep(t, "mysql", "(e) empty scope", NewMySQLStore(db), false)
}

func TestStaleSetShapeNothingToSweepMSSQLAgainstARealDatabase(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping MSSQL integration test")
	}
	if testing.Short() {
		t.Skip("Skipping MSSQL integration test in short mode")
	}
	db := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, db)
	applyMSSQLProcedures(t, db)
	testutil.CleanupMSSQLTestData(t, db)
	defer db.Close()

	ctx := context.Background()
	mine := NewMSSQLStore(db)
	theirs := mine.WithTenant(nothingToSweepOtherTenant)
	deployStaleShapeTestDef(t, ctx, mine)
	deployStaleShapeTestDef(t, ctx, theirs)
	admin := testutil.MSSQLAdminDB(t, db)

	seed := func(label, tenant, status string, pending bool) string {
		id := fmt.Sprintf("nothing-to-sweep-mssql-%s-%d", label, time.Now().UnixNano())
		var pend any
		if pending {
			pend = "terminated"
		}
		if _, err := admin.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input, assigned_to, heartbeat_at, tenant_id,
			                                pending_terminal_status, defer_phase_deadline)
			VALUES (@p1, 'stale-shape-def', 1, @p2, '{}', 'worker-a', SYSUTCDATETIME(), @p3,
			        @p4, CASE WHEN @p4 IS NULL THEN NULL ELSE DATEADD(MINUTE, 5, SYSUTCDATETIME()) END)`,
			id, status, tenant, pend); err != nil {
			t.Fatalf("seeding %s: %v", label, err)
		}
		t.Cleanup(func() { admin.Exec(`DELETE FROM workflow_instances WHERE id = @p1`, id) })
		return id
	}

	// The rows the policy must exclude exist before the tenant under test is read.
	seed("other-running", nothingToSweepOtherTenant, "running", false)
	seed("other-pending", nothingToSweepOtherTenant, "terminating", true)
	assertNothingToSweep(t, "mssql", "(a) only another tenant's running and pending rows", mine, true)
	assertNothingToSweep(t, "mssql", "(a') the other tenant itself, which has both", theirs, false)

	seed("done", mine.tenantID, "completed", false)
	assertNothingToSweep(t, "mssql", "(d) own completed row only", mine, true)

	pending := seed("own-pending", mine.tenantID, "terminating", true)
	assertNothingToSweep(t, "mssql", "(c) own pending-terminal row, not running", mine, false)
	if _, err := admin.ExecContext(ctx, `UPDATE workflow_instances SET pending_terminal_status = NULL, defer_phase_deadline = NULL WHERE id = @p1`, pending); err != nil {
		t.Fatalf("clearing the pending mark: %v", err)
	}
	assertNothingToSweep(t, "mssql", "(c') the same row once its pending mark is cleared", mine, true)

	seed("own-running", mine.tenantID, "running", false)
	assertNothingToSweep(t, "mssql", "(b) own running row", mine, false)
}
