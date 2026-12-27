package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	"github.com/cleat-team/cleat/migration"
	"github.com/cleat-team/cleat/plugin"
)

// The plan reads unsettled status from workflow_leases on PostgreSQL and workflow_instances on
// SQL Server. Both fixtures keep an unrelated tenant's internal run ready while checking the total
// and the internal subset, including a run pinned to an older definition version.

const dropPlanOrdinaryDef = "drop-plan-ordinary"
const dropPlanInternalDef = "drop-plan-internal"

func deployDropPlanDef(t *testing.T, ctx context.Context, factory engine.StoreFactory, tenant uuid.UUID, name string, version int, exposure engine.ExposureClass) {
	t.Helper()
	st, c, err := factory.OpenStore(ctx, tenant.String(), "default")
	if err != nil {
		t.Fatalf("OpenStore(%s): %v", tenant, err)
	}
	defer c.Close()
	if err := st.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: name, Version: version, Exposure: exposure, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("deploy %s v%d for %s: %v", name, version, tenant, err)
	}
}

func seedDropPlanRuns(t *testing.T, ctx context.Context, factory engine.StoreFactory, target, other uuid.UUID) (ordinary, internal string) {
	t.Helper()
	deployDropPlanDef(t, ctx, factory, target, dropPlanOrdinaryDef, 1, engine.ExposureAuth)
	deployDropPlanDef(t, ctx, factory, target, dropPlanInternalDef, 1, engine.ExposureInternal)
	deployDropPlanDef(t, ctx, factory, other, dropPlanOrdinaryDef, 1, engine.ExposureInternal)
	processStore, c, err := factory.OpenStore(ctx, engine.DefaultTenantUUID, "default")
	if err != nil {
		t.Fatalf("OpenStore(default): %v", err)
	}
	defer c.Close()
	start := func(tenant uuid.UUID, name, key string) string {
		t.Helper()
		id, err := startPluginWorkflow(ctx, processStore, plugin.StartRequest{
			DefName: name, Input: json.RawMessage(`{}`), IdempotencyKey: key, TenantID: tenant.String(),
		})
		if err != nil || id == "" {
			t.Fatalf("start %s for %s: id=%q err=%v", name, tenant, id, err)
		}
		return id
	}
	ordinary = start(target, dropPlanOrdinaryDef, "t1")
	internal = start(target, dropPlanInternalDef, "t2")
	start(other, dropPlanOrdinaryDef, "o1")
	return ordinary, internal
}

func assertDropPlanUnsettled(t *testing.T, scenario string, plan tenantdrop.Plan, total, internal int64) {
	t.Helper()
	if plan.UnsettledRuns != total {
		t.Errorf("%s: unsettled_runs = %d; want %d", scenario, plan.UnsettledRuns, total)
	}
	if plan.UnsettledInternalRuns == nil {
		t.Errorf("%s: unsettled_internal_runs is missing; want %d", scenario, internal)
	} else if got := *plan.UnsettledInternalRuns; got != internal {
		t.Errorf("%s: unsettled_internal_runs = %d; want %d", scenario, got, internal)
	}
}

func checkDropPlanRunStates(t *testing.T, ctx context.Context, factory engine.StoreFactory, target uuid.UUID, ordinary, internal string, plan func() tenantdrop.Plan, setStatus func(id, status string)) {
	t.Helper()
	setStatus(internal, "done")
	assertDropPlanUnsettled(t, "ordinary only", plan(), 1, 0)
	setStatus(internal, "ready")
	setStatus(ordinary, "done")
	assertDropPlanUnsettled(t, "internal only", plan(), 1, 1)
	setStatus(internal, "done")
	assertDropPlanUnsettled(t, "both settled", plan(), 0, 0)

	deployDropPlanDef(t, ctx, factory, target, dropPlanOrdinaryDef, 2, engine.ExposureInternal)
	setStatus(ordinary, "ready")
	assertDropPlanUnsettled(t, "ordinary v1 with internal v2", plan(), 1, 0)
	setStatus(ordinary, "done")
}

func requireDropPlanStatusUpdate(t *testing.T, id, status string, res sql.Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("set run %s to %s: %v", id, status, err)
	}
	if n, err := res.RowsAffected(); n != 1 || err != nil {
		t.Fatalf("set run %s to %s affected %d rows (%v); want 1", id, status, n, err)
	}
}

func rowsOf(counts []tenantdrop.RowCount, table string) (int64, bool) {
	for _, c := range counts {
		if c.Table == table {
			return c.Rows, true
		}
	}
	return 0, false
}

func mustRows(t *testing.T, plan tenantdrop.Plan, table string) int64 {
	t.Helper()
	n, ok := rowsOf(plan.Tables, table)
	if !ok {
		t.Fatalf("the plan does not list %s at all (it lists %d tables)", table, len(plan.Tables))
	}
	return n
}

func TestTheDropPlanSeesUnsettledRunsOnPostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Skip("CLEAT_TEST_POSTGRES not set, skipping database-backed cleat#3552 test")
	}
	db := testutil.SuiteTestDB(t, "cleat_worker")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, db)
	factory := engine.NewPostgresStoreFactory(rlsDB, "public")
	ctx := context.Background()

	ts := auth.NewTenantStore(db)
	orgID, err := ts.CreateOrg(ctx, "drop-plan-"+uuid.NewString())
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	mk := func() uuid.UUID {
		id, err := ts.CreateTenant(ctx, "drop-plan-"+uuid.NewString(), "t", orgID)
		if err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		return id
	}
	target, other := mk(), mk()

	ordinary, internal := seedDropPlanRuns(t, ctx, factory, target, other)

	// A registered plugin table, with a row for the target and one for the other tenant, plus a registry row
	// naming a table that does not exist. The suite database is shared, so everything is removed again.
	//
	// plugTable is readable by the tenant role, as a real plugin's table is (its migration grants it).
	// deniedTable is the same but never granted: the plan must list it as uncounted, not as zero and not
	// as a failure of the whole plan.
	const plugTable, ghostTable, deniedTable = "zz3552_plugin_rows", "zz3552_ghost", "zz3552_denied"
	var rlsRole string
	if err := rlsDB.QueryRowContext(ctx, `SELECT current_user`).Scan(&rlsRole); err != nil {
		t.Fatalf("read the RLS role: %v", err)
	}
	for _, tb := range []string{plugTable, deniedTable} {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE public.%s (tenant_id uuid NOT NULL, v int NOT NULL DEFAULT 0)`, tb)); err != nil {
			t.Fatalf("create %s: %v", tb, err)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`GRANT SELECT ON public.%s TO %q`, plugTable, rlsRole)); err != nil {
		t.Fatalf("grant on the plugin table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO admin.plugin_tables (plugin_name, table_name, schema_name, tenant_scoped) VALUES ('zz3552', $1, 'public', true), ('zz3552', $2, 'public', true), ('zz3552', $3, 'public', true)`, plugTable, ghostTable, deniedTable); err != nil {
		t.Fatalf("register the plugin tables: %v", err)
	}
	t.Cleanup(func() {
		// The OTHER tenant's run is still `ready` here, and the suite database is shared. A later test in
		// this package that claims "the next ready workflow" (TestADryRunReportsWithoutDeleting does) claims
		// this one instead of its own, and fails on a fixture that looks correct -- deterministically, 4 runs
		// of 4 on a fresh suite database, when this test ran immediately before it. The target tenant is
		// dropped by the test body; this drops the other, and with it that run.
		_, _ = db.ExecContext(context.Background(), `SELECT admin.drop_tenant($1::uuid, 'public')`, other.String())
		_, _ = db.ExecContext(context.Background(), `DELETE FROM admin.plugin_tables WHERE plugin_name = 'zz3552'`)
		_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS public.%s, public.%s`, plugTable, deniedTable))
	})
	for _, tid := range []uuid.UUID{target, other} {
		for _, tb := range []string{plugTable, deniedTable} {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO public.%s (tenant_id) VALUES ($1)`, tb), tid.String()); err != nil {
				t.Fatalf("seed %s: %v", tb, err)
			}
		}
	}

	plan := func() tenantdrop.Plan {
		t.Helper()
		before := time.Now().UTC().Add(-time.Minute)
		header, err := ts.DropPlanHeader(ctx, target)
		if err != nil {
			t.Fatalf("DropPlanHeader: %v", err)
		}
		facts, err := ts.DropPlanFacts(ctx, target)
		if err != nil {
			t.Fatalf("DropPlanFacts: %v", err)
		}
		st, c, err := factory.OpenStore(ctx, target.String(), "default")
		if err != nil {
			t.Fatalf("OpenStore(target): %v", err)
		}
		defer c.Close()
		p, err := buildDropPlan(ctx, st.(engine.TenantRowCounter), st, target.String(), header, facts)
		if err != nil {
			t.Fatalf("buildDropPlan: %v", err)
		}
		assertDropPlanFenceAndClock(t, p, header, before)
		return p
	}

	p := plan()
	assertDropPlanUnsettled(t, "mixed", p, 2, 1)
	if got := mustRows(t, p, "workflow_instances"); got != 2 {
		t.Errorf("workflow_instances = %d; want 2", got)
	}
	if got := mustRows(t, p, "workflow_leases"); got != 2 {
		t.Errorf("workflow_leases = %d; want 2 -- the table the unsettled count reads", got)
	}
	if got := mustRows(t, p, "admin.tenants"); got != 1 {
		t.Errorf("admin.tenants = %d; want 1 (counted on the admin connection)", got)
	}
	// The admin.* tables the tenant's scope may not read must be PRESENT, not silently absent.
	for _, want := range []string{"admin.tenant_api_keys", "admin.tenant_roles", "admin.tenant_egress_allow"} {
		if _, ok := rowsOf(p.Tables, want); !ok {
			t.Errorf("the plan does not list %s", want)
		}
	}
	if got, ok := rowsOf(p.PluginTables, "public."+plugTable); !ok || got != 1 {
		t.Errorf("plugin table %s = %d (listed=%v); want 1 -- the target's row, not the other tenant's too", plugTable, got, ok)
	}
	if len(p.SkippedPluginTables) != 1 || p.SkippedPluginTables[0] != "public."+ghostTable {
		t.Errorf("skipped plugin tables = %v; want [public.%s] (a registry row naming a table that does not exist)", p.SkippedPluginTables, ghostTable)
	}
	if len(p.UncountedPluginTables) != 1 || p.UncountedPluginTables[0] != "public."+deniedTable {
		t.Errorf("uncounted plugin tables = %v; want [public.%s] (registered, exists, not readable by the tenant role)", p.UncountedPluginTables, deniedTable)
	}
	if _, listed := rowsOf(p.PluginTables, "public."+deniedTable); listed {
		t.Errorf("public.%s is listed with a count although it could not be read; an unreadable table must not read as a number", deniedTable)
	}
	total := int64(0)
	for _, c := range p.Tables {
		total += c.Rows
	}
	for _, c := range p.PluginTables {
		total += c.Rows
	}
	if total != p.TotalRows {
		t.Errorf("total_rows = %d; the listed tables sum to %d", p.TotalRows, total)
	}

	checkDropPlanRunStates(t, ctx, factory, target, ordinary, internal, plan, func(id, status string) {
		res, err := db.ExecContext(ctx, `UPDATE workflow_leases SET status = $1 WHERE tenant_id = $2::uuid AND id = $3`, status, target.String(), id)
		requireDropPlanStatusUpdate(t, id, status, res, err)
	})
	p = plan()
	if got := mustRows(t, p, "workflow_instances"); got != 2 {
		t.Errorf("workflow_instances = %d after settling; want 2 (settling deletes nothing)", got)
	}

	// PLANNED AND DROPPED: everything the plan reported with rows is gone after the drop, the registered
	// plugin table included, and the other tenant's row in it is not.
	before := p
	if _, err := db.ExecContext(ctx, `SELECT admin.drop_tenant($1::uuid, 'public')`, target.String()); err != nil {
		t.Fatalf("admin.drop_tenant: %v", err)
	}
	var plugLeft, otherLeft int
	_ = db.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM public.%s WHERE tenant_id = $1::uuid`, plugTable), target.String()).Scan(&plugLeft)
	_ = db.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM public.%s WHERE tenant_id = $1::uuid`, plugTable), other.String()).Scan(&otherLeft)
	if plugLeft != 0 {
		t.Errorf("the registered plugin table still holds %d row(s) for the dropped tenant although the plan listed it", plugLeft)
	}
	if otherLeft != 1 {
		t.Errorf("the other tenant has %d row(s) in the plugin table after the drop; want 1", otherLeft)
	}
	for _, c := range append(append([]tenantdrop.RowCount{}, before.Tables...), before.PluginTables...) {
		if c.Rows == 0 {
			continue
		}
		if c.Table == "admin.tenants" {
			var n int
			_ = db.QueryRowContext(ctx, `SELECT count(*) FROM admin.tenants WHERE tenant_id = $1::uuid`, target.String()).Scan(&n)
			if n != 0 {
				t.Errorf("admin.tenants still has the dropped tenant")
			}
		}
	}
}

func TestTheDropPlanSeesUnsettledRunsOnSQLServer(t *testing.T) {
	base := os.Getenv("CLEAT_TEST_MSSQL")
	if base == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping database-backed cleat#3552 test")
	}
	ctx := context.Background()
	suffix := "local"
	if session := os.Getenv("CLEW_SESSION"); session != "" {
		digest := sha256.Sum256([]byte(session))
		suffix = fmt.Sprintf("%x", digest[:12])
	}
	dbName := "cleat_drop_plan_3552_test_" + suffix
	master, err := mssqlConnStrForDB(base, "master")
	if err != nil {
		t.Fatalf("derive master DSN: %v", err)
	}
	adminDB, err := sql.Open("sqlserver", master)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	t.Cleanup(func() { _ = adminDB.Close() })
	adminConn, err := adminDB.Conn(ctx)
	if err != nil {
		t.Fatalf("connect to SQL Server at %s: %v", redactMSSQLDSN(base), err)
	}
	t.Cleanup(func() { _ = adminConn.Close() })

	// Keep the session lock through teardown so another invocation can safely reclaim a stale slot.
	var lockResult int
	if err := adminConn.QueryRowContext(ctx, `
		DECLARE @result int;
		EXEC @result = sp_getapplock @Resource = @p1, @LockMode = 'Exclusive',
			@LockOwner = 'Session', @LockTimeout = 120000;
		SELECT @result;`, dbName).Scan(&lockResult); err != nil {
		t.Fatalf("acquire database lock for %s: %v", dbName, err)
	}
	if lockResult != 0 && lockResult != 1 {
		t.Fatalf("acquire database lock for %s: sp_getapplock returned %d", dbName, lockResult)
	}
	t.Cleanup(func() {
		if _, err := adminConn.ExecContext(ctx, `EXEC sp_releaseapplock @Resource = @p1, @LockOwner = 'Session'`, dbName); err != nil {
			t.Errorf("release database lock for %s: %v", dbName, err)
		}
	})
	drop := fmt.Sprintf("ALTER DATABASE %s SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE %s", dbName, dbName)
	if _, err := adminConn.ExecContext(ctx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL BEGIN %s; END", dbName, drop)); err != nil {
		t.Fatalf("drop stale test database %s: %v", dbName, err)
	}
	if _, err := adminConn.ExecContext(ctx, "CREATE DATABASE "+dbName); err != nil {
		t.Fatalf("create test database %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		if _, err := adminConn.ExecContext(ctx, drop); err != nil {
			t.Errorf("drop test database %s: %v", dbName, err)
		}
	})
	connStr, err := mssqlConnStrForDB(base, dbName)
	if err != nil {
		t.Fatalf("derive test DSN: %v", err)
	}
	testDB, err := sql.Open("sqlserver", connStr)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	defer testDB.Close()
	if err := migration.NewRunner(testDB, migration.DialectMSSQL, "../../migrations").Run(ctx); err != nil {
		t.Fatalf("apply mssql migrations: %v", err)
	}

	ts, err := auth.NewTenantStoreForDialect(testDB, auth.DialectMSSQL)
	if err != nil {
		t.Fatalf("NewTenantStoreForDialect: %v", err)
	}
	orgID, err := ts.CreateOrg(ctx, "drop-plan-"+uuid.NewString())
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	mk := func() uuid.UUID {
		id, err := ts.CreateTenant(ctx, "drop-plan-"+uuid.NewString(), "t", orgID)
		if err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		return id
	}
	target, other := mk(), mk()

	factory := engine.NewMSSQLStoreFactory(connStr)
	defer factory.Close()
	ordinary, internal := seedDropPlanRuns(t, ctx, factory, target, other)

	plan := func() tenantdrop.Plan {
		t.Helper()
		before := time.Now().UTC().Add(-time.Minute)
		header, err := ts.DropPlanHeader(ctx, target)
		if err != nil {
			t.Fatalf("DropPlanHeader: %v", err)
		}
		facts, err := ts.DropPlanFacts(ctx, target)
		if err != nil {
			t.Fatalf("DropPlanFacts: %v", err)
		}
		st, c, err := factory.OpenStore(ctx, target.String(), "default")
		if err != nil {
			t.Fatalf("OpenStore(target): %v", err)
		}
		defer c.Close()
		p, err := buildDropPlan(ctx, st.(engine.TenantRowCounter), st, target.String(), header, facts)
		if err != nil {
			t.Fatalf("buildDropPlan: %v", err)
		}
		assertDropPlanFenceAndClock(t, p, header, before)
		return p
	}

	p := plan()
	assertDropPlanUnsettled(t, "mixed", p, 2, 1)
	if got := mustRows(t, p, "dbo.workflow_instances"); got != 2 {
		t.Errorf("dbo.workflow_instances = %d; want 2", got)
	}
	// SQL Server counts every table, admin ones included, from the one derived list.
	if got := mustRows(t, p, "admin.tenants"); got != 1 {
		t.Errorf("admin.tenants = %d; want 1", got)
	}
	if _, ok := rowsOf(p.Tables, "admin.tenant_api_keys"); !ok {
		t.Errorf("the derived list does not include admin.tenant_api_keys")
	}

	// The same query, shown to see the other state: settle the target's runs under its own session key.
	conn, err := testDB.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, sql.Named("p1", target.String())); err != nil {
		t.Fatalf("set the session key: %v", err)
	}
	checkDropPlanRunStates(t, ctx, factory, target, ordinary, internal, plan, func(id, status string) {
		res, err := conn.ExecContext(ctx, `UPDATE workflow_instances SET status = @p1 WHERE tenant_id = @p2 AND id = @p3`, status, target.String(), id)
		requireDropPlanStatusUpdate(t, id, status, res, err)
	})
	p = plan()
	if got := mustRows(t, p, "dbo.workflow_instances"); got != 2 {
		t.Errorf("dbo.workflow_instances = %d after settling; want 2 (settling deletes nothing)", got)
	}
}

// assertDropPlanFenceAndClock measures, on a real database, that the plan carries the header's drain fence
// and database clock through buildDropPlan (S5d (e) and (l)). The database clock is compared against the
// test host's with a minute either side, which is slack for a container's clock and says nothing about
// ordering; the ordering against two database reads is auth's TestTenantDrainFenceRuntime.
func assertDropPlanFenceAndClock(t *testing.T, p tenantdrop.Plan, header auth.DropPlanHeader, hostBefore time.Time) {
	t.Helper()
	if p.Fence <= 0 || p.Fence != header.DrainFence {
		t.Errorf("plan fence = %d, header drain fence = %d; want equal and positive", p.Fence, header.DrainFence)
	}
	if p.Now.IsZero() || !p.Now.Equal(header.Now) || p.Now.Before(hostBefore) || p.Now.After(time.Now().Add(time.Minute)) {
		t.Errorf("plan now = %s, header now = %s, host window starts %s; want the header's database clock, near the host's", p.Now, header.Now, hostBefore)
	}
}
