package engine

// cleat#4553 (SQL Server, producers), part A. The PostgreSQL twin is
// engine/the_change_feed_migration_is_forward_only_test.go; this is the same proof for 026, on a
// scratch database of its own.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cleat-team/cleat/migration"
)

// TestTheChangeFeedMigrationAppliesToSQLServerAndIsRerunnable applies 026 over a database that
// already holds a run, asserts the feed's tables arrive empty with the switch off, and then
// re-executes 026's own batches to prove the file is re-runnable.
//
// Re-runnability is load bearing rather than tidy: the test helper's restore path replays 026
// verbatim after every MSSQLDropTenantFilterPolicies (it creates three security policies and
// redefines a routine 003 bundles), so an unguarded statement here would break every later test's
// teardown in that process. See migrations/mssql/026's header.
func TestTheChangeFeedMigrationAppliesToSQLServerAndIsRerunnable(t *testing.T) {
	db, _ := mssqlFeedScratchDB(t, "forward_only")
	ctx := context.Background()

	mssqlDir := filepath.Join(filepath.Dir(migrationsDir(t)), "mssql")

	// Migrations 001..025 only, through the runner, from the real bytes.
	entries, err := os.ReadDir(mssqlDir)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, e := range entries {
		n, convErr := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if convErr != nil || n > 25 || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(mssqlDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		old["mssql/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	if err := migration.NewRunner(db, migration.DialectMSSQL, "").WithFS(old).Run(ctx); err != nil {
		t.Fatalf("applying migrations 001..025: %v", err)
	}

	// VACUITY GUARD: the database really is the old shape. A test that ran against a database that
	// already had 026 would pass every assertion below without 026 having done anything.
	for _, table := range []string{"change_feed_meta", "workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		var exists int
		if err := db.QueryRowContext(ctx,
			`SELECT CASE WHEN OBJECT_ID(N'dbo.`+table+`', N'U') IS NULL THEN 1 ELSE 0 END`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("PRECONDITION FAILED: dbo.%s exists before 026", table)
		}
	}
	var policiesBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sys.security_policies WHERE name IN
		(N'TenantFilter_WorkflowChanges', N'TenantFilter_WorkflowChangeHeads', N'TenantFilter_WorkflowChangeMarks')`).
		Scan(&policiesBefore); err != nil {
		t.Fatal(err)
	}
	if policiesBefore != 0 {
		t.Fatalf("PRECONDITION FAILED: %d of the feed's policies exist before 026", policiesBefore)
	}

	// A run on the old shape, through a tenant connection so the BLOCK predicate admits it.
	const tenant = "45530000-0000-4000-8000-00000000f001"
	const runID = "feed-forward-run"
	tenantConn := mssqlFeedConn(t, db, tenant)
	// workflow_instances has an FK to workflow_defs (fk_instances_def), so the def has to exist.
	if _, err := tenantConn.ExecContext(ctx,
		`INSERT INTO dbo.workflow_defs (name, version, wasm_bytes, tenant_id)
		 VALUES ('feed-forward-def', 1, 0x00, @p1)`, tenant); err != nil {
		t.Fatalf("PRECONDITION FAILED: seed the def on the old shape: %v", err)
	}
	if _, err := tenantConn.ExecContext(ctx,
		`INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id)
		 VALUES (@p1, 'feed-forward-def', 1, @p2)`, runID, tenant); err != nil {
		t.Fatalf("PRECONDITION FAILED: seed a run on the old shape: %v", err)
	}
	var statusBefore, stateBefore string
	if err := tenantConn.QueryRowContext(ctx,
		`SELECT status, query_state FROM dbo.workflow_instances WHERE id = @p1`, runID).
		Scan(&statusBefore, &stateBefore); err != nil {
		t.Fatalf("PRECONDITION FAILED: read the seeded run: %v", err)
	}

	// Apply the whole shipped set over the real directory.
	if err := migration.NewRunner(db, migration.DialectMSSQL, filepath.Dir(mssqlDir)).Run(ctx); err != nil {
		t.Fatalf("applying the full set over a database holding a run: %v", err)
	}

	var recorded int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM schema_migrations WHERE version = '26'`).Scan(&recorded); err != nil {
		t.Fatalf("schema_migrations: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations records 026 %d time(s), want 1", recorded)
	}

	for _, table := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if n := mssqlFeedCount(t, tenantConn, table); n != 0 {
			t.Errorf("%s holds %d row(s) after 026, want 0", table, n)
		}
	}
	var metaRows int
	var enabled bool
	var retention int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*), MAX(CAST(enabled AS int)), MAX(retention_days) FROM dbo.change_feed_meta`).
		Scan(&metaRows, &enabled, &retention); err != nil {
		t.Fatalf("read dbo.change_feed_meta: %v", err)
	}
	if metaRows != 1 {
		t.Errorf("dbo.change_feed_meta holds %d row(s), want exactly 1", metaRows)
	}
	if enabled {
		t.Error("the switch is on after 026, want off")
	}
	if retention != 7 {
		t.Errorf("retention_days = %d, want 7", retention)
	}

	// The run that existed before the migration is still there and unchanged.
	var statusAfter, stateAfter string
	if err := tenantConn.QueryRowContext(ctx,
		`SELECT status, query_state FROM dbo.workflow_instances WHERE id = @p1`, runID).
		Scan(&statusAfter, &stateAfter); err != nil {
		t.Fatalf("the run seeded before 026 is gone after it: %v", err)
	}
	if statusAfter != statusBefore || stateAfter != stateBefore {
		t.Errorf("026 changed the run it should have left alone: status %q->%q, state %q->%q",
			statusBefore, statusAfter, stateBefore, stateAfter)
	}

	// The three policies exist, exactly once each, bound to dbo.fn_tenant_filter.
	for _, policy := range []string{"TenantFilter_WorkflowChanges", "TenantFilter_WorkflowChangeHeads", "TenantFilter_WorkflowChangeMarks"} {
		var policyRows, predicates int
		if err := db.QueryRowContext(ctx,
			`SELECT count(*) FROM sys.security_policies WHERE name = @p1`, policy).Scan(&policyRows); err != nil {
			t.Fatal(err)
		}
		if policyRows != 1 {
			t.Errorf("sys.security_policies has %d row(s) named %s, want 1", policyRows, policy)
		}
		if err := db.QueryRowContext(ctx, `
			SELECT count(*) FROM sys.security_predicates p
			JOIN sys.security_policies pol ON pol.object_id = p.object_id
			WHERE pol.name = @p1 AND p.predicate_definition LIKE '%fn_tenant_filter%'`, policy).Scan(&predicates); err != nil {
			t.Fatal(err)
		}
		if predicates != 4 {
			t.Errorf("%s has %d predicates bound to dbo.fn_tenant_filter, want 4 (FILTER + 3 BLOCKs)", policy, predicates)
		}
	}

	// RE-EXECUTE 026's own batches: the runner will not re-apply a recorded version, so this is the
	// only way to exercise the guards. The epoch is captured first, because enable/disable are what
	// change it and a replay must not.
	epochBefore := mssqlFeedEpoch(t, db)
	sqlBytes, err := os.ReadFile(filepath.Join(mssqlDir, "026_the_change_feed_tables_exist_and_are_off.sql"))
	if err != nil {
		t.Fatal(err)
	}
	batches := migration.SplitMSSQL(string(sqlBytes))
	if len(batches) == 0 {
		t.Fatal("migration.SplitMSSQL returned no batches for 026 -- nothing would be re-executed")
	}
	for i, batch := range batches {
		if strings.TrimSpace(batch) == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, batch); err != nil {
			t.Fatalf("re-executing 026 batch %d of %d: %v\n%s", i+1, len(batches), err, firstLine(batch))
		}
	}

	if epochAfter := mssqlFeedEpoch(t, db); epochAfter != epochBefore {
		t.Errorf("re-executing 026 changed the switch epoch %q -> %q; a replay must be a no-op", epochBefore, epochAfter)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM dbo.change_feed_meta`).Scan(&metaRows); err != nil {
		t.Fatal(err)
	}
	if metaRows != 1 {
		t.Errorf("after re-executing 026, dbo.change_feed_meta holds %d row(s), want 1 -- the seed's guard is gone", metaRows)
	}
	var policyTotal int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sys.security_policies WHERE name IN
		(N'TenantFilter_WorkflowChanges', N'TenantFilter_WorkflowChangeHeads', N'TenantFilter_WorkflowChangeMarks')`).
		Scan(&policyTotal); err != nil {
		t.Fatal(err)
	}
	if policyTotal != 3 {
		t.Errorf("after re-executing 026, %d of the three feed policies exist, want 3", policyTotal)
	}
}
