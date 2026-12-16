package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/engine/testutil"
)

// StoreBackend represents a database backend that can be tested.
// Each backend (PostgreSQL, MySQL, SQL Server) implements this interface
// so that shared test groups can run against all of them.
type StoreBackend interface {
	// Name returns the backend name, e.g. "postgres", "mysql", "mssql".
	Name() string
	// Setup creates a WorkflowStore for testing and returns a teardown function.
	Setup(t *testing.T) (WorkflowStore, func())
	// Enabled reports whether this backend is available in the current environment.
	Enabled() bool
}

// registeredBackends holds all backends registered via RegisterBackend.
var registeredBackends []StoreBackend

// RegisterBackend adds a backend to the test suite.
func RegisterBackend(b StoreBackend) {
	registeredBackends = append(registeredBackends, b)
}

// PostgresBackend implements StoreBackend for PostgreSQL.
type PostgresBackend struct{}

func (b *PostgresBackend) Name() string {
	return "postgres"
}

func (b *PostgresBackend) Enabled() bool {
	return true
}

func (b *PostgresBackend) Setup(t *testing.T) (WorkflowStore, func()) {
	t.Helper()
	db := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
	applyPostgresProcedures(t, db)
	testutil.CleanupPostgresTestData(t, db)
	store := NewPostgresStore(db)
	teardown := func() {
		testutil.CleanupPostgresTestData(t, db)
		db.Close()
	}
	return store, teardown
}

// SetupForTenant returns a store that genuinely enforces Row-Level Security.
//
// The superuser/owner connection that adminDB (and Setup, above) uses
// bypasses RLS entirely -- that's a hard PostgreSQL rule for superusers, and
// applies to the table-owning role too unless FORCE ROW LEVEL SECURITY is
// set. So the WorkflowStore returned here is built on a *second* connection,
// authenticated as testutil.PostgresRLSTestRole: an ordinary, non-owning
// role for which Postgres always evaluates RLS policies. Without this,
// every cross-tenant isolation assertion in tenant_isolation_test.go would
// trivially "pass" by seeing every row and simply not asserting on the ones
// it shouldn't -- or, worse, silently prove nothing about whether RLS
// actually blocks cross-tenant access. See testutil.OpenPostgresRLSTestDB.
func (b *PostgresBackend) SetupForTenant(t *testing.T, tenantID string) (WorkflowStore, func()) {
	t.Helper()
	adminDB := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.SetupFullSchema(t, adminDB, testutil.DialectPostgres)
	testutil.CleanupPostgresTestData(t, adminDB)

	appDB := testutil.OpenPostgresRLSTestDB(t, adminDB)
	store := NewPostgresStore(appDB)
	store.tenantID = tenantID
	teardown := func() {
		testutil.CleanupPostgresTestData(t, adminDB)
		appDB.Close()
		adminDB.Close()
	}
	return store, teardown
}

// MySQLBackend implements StoreBackend for MySQL 8.0+ / MariaDB 10.6+.
type MySQLBackend struct{}

func (b *MySQLBackend) Name() string {
	return "mysql"
}

func (b *MySQLBackend) Enabled() bool {
	return os.Getenv("CLEAT_TEST_MYSQL") != ""
}

func (b *MySQLBackend) Setup(t *testing.T) (WorkflowStore, func()) {
	t.Helper()
	if !b.Enabled() {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	db := testutil.MySQLTestDB(t)
	testutil.SetupMySQLFullSchema(t, db)
	applyMySQLProcedures(t, db)
	testutil.CleanupMySQLTestData(t, db)
	store := NewMySQLStore(db)
	teardown := func() {
		testutil.CleanupMySQLTestData(t, db)
		db.Close()
	}
	return store, teardown
}

func (b *MySQLBackend) SetupForTenant(t *testing.T, tenantID string) (WorkflowStore, func()) {
	t.Helper()
	if !b.Enabled() {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping MySQL tests")
	}
	db := testutil.MySQLTestDB(t)
	testutil.SetupMySQLFullSchema(t, db)
	testutil.CleanupMySQLTestData(t, db)
	store := NewMySQLStore(db)
	store.tenantID = tenantID
	teardown := func() {
		testutil.CleanupMySQLTestData(t, db)
		db.Close()
	}
	return store, teardown
}

// MSSQLBackend implements StoreBackend for SQL Server 2017+ / Azure SQL Database.
type MSSQLBackend struct{}

func (b *MSSQLBackend) Name() string {
	return "mssql"
}

func (b *MSSQLBackend) Enabled() bool {
	return os.Getenv("CLEAT_TEST_MSSQL") != ""
}

// openMSSQLTenantStore builds an MSSQLStore the way production builds one.
//
// NewMSSQLStore(db) on a plain pool sets sp_set_session_context on none of its
// connections, so under the shipped security policies every tenant-scoped read
// matches nothing and the store cannot see rows it just wrote. Every non-test
// caller goes through the factory (cmd/cleat-worker, cmd/cleat-bench,
// cmd/deploy-workflow); OpenStore is what wraps the connector.
//
// SetupForTenant previously assigned store.tenantID directly, which set the Go
// field without ever setting the session context -- so the store filtered as
// the default tenant while believing it was another one. That is the §1.3
// shape: a scope that exists in the process and not in the database.
func openMSSQLTenantStore(t *testing.T, tenantID string) *MSSQLStore {
	t.Helper()
	ws, closer, err := NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL")).OpenStore(
		context.Background(), tenantID, "default")
	if err != nil {
		t.Fatalf("open a tenant-scoped MSSQL store for %s: %v", tenantID, err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	store, ok := ws.(*MSSQLStore)
	if !ok {
		t.Fatalf("OpenStore returned %T, want *MSSQLStore", ws)
	}
	return store
}

// mssqlRowDisappearanceReporter returns cleat#982's instrument as a function
// the teardown calls FIRST, so a SQL Server failure says whether the row it
// could not find was DELETED or merely INVISIBLE to the pool that looked.
//
// IT IS NOT REGISTERED WITH t.Cleanup, AND THAT IS THE WHOLE POINT. Both
// obvious placements were tried and both report UNMEASURED or a clean reading
// on every real failure -- measured 2026-09-16 by forcing a failure through
// Setup rather than by reasoning about the ordering:
//
//	placement                     what defeats it                 reading
//	----------------------------  ------------------------------  ---------------
//	t.Cleanup in Setup            the test's `defer teardown()`    UNMEASURED:
//	                              closes db first                  "database is closed"
//	t.Cleanup, pools kept open    teardown's CleanupMSSQLTestData  truth=0 visible=0
//	                              wipes the table first            "consistent"
//
// A deferred call in the test body runs before any t.Cleanup callback, and
// every backend test in this suite is written `defer teardown()`. So the
// handle is closed, and -- worse, because it survives the obvious fix -- the
// blanket DELETE that teardown issues has already removed the rows the
// instrument exists to count.
//
// The second row is the dangerous one and was measured with the pools
// deliberately left open, so "closed" could not be the explanation. The SAME
// readers, over the SAME run, read `truth=5 visible=0 PRESENT BUT INVISIBLE`
// at failure time and `truth=0 visible=0 consistent` from a t.Cleanup a moment
// later. Nothing reports an error in between; the instrument simply arrives
// after the evidence has gone, and prints the reassuring branch.
//
// THE READER HAS TO BE THE STORE. Arming this in testutil.TestDB beside
// ReportForeignSessionsOnFailure is the other obvious placement; it cannot
// work either, because the handle TestDB returns is a plain pool with no
// session context and since migration 075 the shipped fn_tenant_filter grants
// sa no exemption -- so it reads physical=1 visible=0 on a HEALTHY database, a
// verdict that never changes. The four measurements are in
// testutil.MSSQLRowDisappearanceReaders' doc comment.
//
// A passing test runs no query: the returned function checks t.Failed() first.
func mssqlRowDisappearanceReporter(t *testing.T, db *sql.DB, store *MSSQLStore) func() {
	t.Helper()
	// Resolved at Setup time, while db is certainly open.
	//
	// Stats is a process-lived pool rather than db, because db is closed by
	// the same teardown that calls this. Truth needs to read across tenants;
	// MSSQLAdminDB returns db unchanged when the database has no policies, and
	// in that case the stats pool is the right answer anyway -- with no policy
	// there is nothing to be invisible behind, and sa can see everything.
	stats := testutil.MSSQLStatsDB(t)
	truth := testutil.MSSQLAdminDB(t, db)
	if truth == db {
		truth = stats
	}
	readers := testutil.MSSQLRowDisappearanceReaders{
		Stats:    stats,
		Truth:    truth,
		TenantID: store.tenantID,
		Reader:   store.db,
	}
	return func() {
		if !t.Failed() {
			return
		}
		t.Log(testutil.MSSQLRowDisappearanceReportFor(readers))
	}
}

func (b *MSSQLBackend) Setup(t *testing.T) (WorkflowStore, func()) {
	t.Helper()
	if !b.Enabled() {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	db := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, db)
	applyMSSQLProcedures(t, db)
	// cleat#982: arm the deletion audit and clear it, so this test's report sees
	// only this test's deletes rather than every cleanup accumulated before it.
	// Both are no-ops unless CLEAT_TEST_MSSQL_ROW_AUDIT is set.
	testutil.InstallMSSQLRowDisappearanceAudit(t, db)
	testutil.ClearMSSQLRowDisappearanceAudit(t, db)
	testutil.CleanupMSSQLTestData(t, db)
	store := openMSSQLTenantStore(t, DefaultTenantUUID)
	report := mssqlRowDisappearanceReporter(t, db, store)
	teardown := func() {
		// Before the cleanup below, which would wipe what it counts.
		report()
		testutil.CleanupMSSQLTestData(t, db)
		db.Close()
	}
	return store, teardown
}

func (b *MSSQLBackend) SetupForTenant(t *testing.T, tenantID string) (WorkflowStore, func()) {
	t.Helper()
	if !b.Enabled() {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	db := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, db)
	// cleat#982: arm the deletion audit and clear it, so this test's report sees
	// only this test's deletes rather than every cleanup accumulated before it.
	// Both are no-ops unless CLEAT_TEST_MSSQL_ROW_AUDIT is set.
	testutil.InstallMSSQLRowDisappearanceAudit(t, db)
	testutil.ClearMSSQLRowDisappearanceAudit(t, db)
	testutil.CleanupMSSQLTestData(t, db)
	store := openMSSQLTenantStore(t, tenantID)
	report := mssqlRowDisappearanceReporter(t, db, store)
	teardown := func() {
		// Before the cleanup below, which would wipe what it counts.
		report()
		testutil.CleanupMSSQLTestData(t, db)
		db.Close()
	}
	return store, teardown
}

func init() {
	RegisterBackend(&PostgresBackend{})
	RegisterBackend(&MySQLBackend{})
	RegisterBackend(&MSSQLBackend{})
}

// setupTestData creates standard test fixtures needed by most test groups.
// Call this after backend.Setup() in each test.
func setupTestData(t *testing.T, store WorkflowStore) {
	t.Helper()

	// Deploy a workflow def so instances can reference it
	def := &WorkflowDef{
		Name:       "test-workflow",
		Version:    1,
		WASMBytes:  []byte{0x00, 0x61, 0x73, 0x6d}, // minimal WASM magic bytes
		ABIVersion: 1,
		MinVersion: 1,
	}
	if err := store.DeployWorkflowDef(context.Background(), def); err != nil {
		t.Fatalf("setupTestData: DeployWorkflowDef: %v", err)
	}

	// The runs below are started for DefaultTenantUUID explicitly, while the
	// deploy above lands under whatever tenant the store carries -- which for
	// some callers is not the default. Since D7 the FK on workflow_instances
	// carries tenant_id (IMPROVEMENT-PLAN 3.77), so the default tenant needs
	// its own row of the same definition or those runs are refused.
	//
	// Done through a tenant-scoped store rather than by changing the runs to
	// use the store's tenant: the callers that pass a non-default tenant here
	// are asserting exactly that mismatch, so making it disappear would remove
	// what they test.
	switch st := store.(type) {
	case *PostgresStore:
		if err := st.WithTenant(DefaultTenantUUID).DeployWorkflowDef(context.Background(), def); err != nil {
			t.Fatalf("setupTestData: DeployWorkflowDef(default tenant): %v", err)
		}
	case *MySQLStore:
		if err := st.WithTenant(DefaultTenantUUID).DeployWorkflowDef(context.Background(), def); err != nil {
			t.Fatalf("setupTestData: DeployWorkflowDef(default tenant): %v", err)
		}
	case *MSSQLStore:
		if err := st.WithTenant(DefaultTenantUUID).DeployWorkflowDef(context.Background(), def); err != nil {
			t.Fatalf("setupTestData: DeployWorkflowDef(default tenant): %v", err)
		}
	}

	// Create workflow instances in various states for testing
	now := time.Now()

	// runner is store, except on SQL Server when store's own tenant is not
	// DefaultTenantUUID. The two StartNewRun calls below deliberately write
	// for DefaultTenantUUID regardless of what tenant store carries (see the
	// comment above) -- fine for the write's own row, but unlike
	// DeployWorkflowDef, StartNewRun sets no SESSION_CONTEXT of its own
	// (mssql_lifecycle.go's startNewRunOnce opens a plain s.db.BeginTx and
	// relies entirely on the connector). So when store's pool is
	// connectored for a DIFFERENT tenant, cleat#2205's block predicate
	// refuses the write outright: the row names DefaultTenantUUID, the
	// connection's session context names store's own tenant. A store
	// connectored for DefaultTenantUUID specifically is opened here for
	// exactly these two calls, the same way the deploy above already
	// handles the identical mismatch for DeployWorkflowDef.
	runner := store
	if st, ok := store.(*MSSQLStore); ok && st.tenantID != DefaultTenantUUID {
		runner = openMSSQLTenantStore(t, DefaultTenantUUID)
	}

	// A "ready" workflow instance
	readyWfID, _, err := runner.StartNewRun(context.Background(), "", "test-workflow", 1,
		json.RawMessage(`{"key":"value"}`), "setup-ready-1", DefaultTenantUUID, 0)
	if err != nil {
		t.Fatalf("setupTestData: StartNewRun ready: %v", err)
	}

	// A "running" workflow instance
	_, _, err = runner.StartNewRun(context.Background(), "", "test-workflow", 1,
		json.RawMessage(`{"key":"running"}`), "setup-running-1", DefaultTenantUUID, 0)
	if err != nil {
		t.Fatalf("setupTestData: StartNewRun running: %v", err)
	}
	// Claim it to make it running
	_, err = store.ClaimWorkflow(context.Background(), "test-worker")
	if err != nil {
		t.Fatalf("setupTestData: ClaimWorkflow: %v", err)
	}

	// Create a schedule for testing
	err = store.CreateSchedule(context.Background(), Schedule{
		Name:           "test-schedule",
		DefName:        "test-workflow",
		EntryPoint:     "main",
		CronExpression: "* * * * *",
		Input:          json.RawMessage(`{}`),
		NextRunAt:      now.Add(-1 * time.Hour), // due now
	})
	if err != nil {
		t.Fatalf("setupTestData: CreateSchedule: %v", err)
	}

	// Create a promise for testing
	err = store.CreatePromise(context.Background(), readyWfID, "test-promise", "promise-1")
	if err != nil {
		t.Fatalf("setupTestData: CreatePromise: %v", err)
	}
}

// describeClaimState reports what the claim predicate would see right now.
//
// TestClaimWorkflow, TestClaimSkipLocked and TestListWorkflows_ByStatus fail
// intermittently on some machines and in the cluster CI job -- with
// "ClaimWorkflow returned nil", "first claim returned 10, want 3" and
// "expected at least 1 result" respectively. Those messages say a claim did
// not behave, and nothing about why: not how many rows existed, what status or
// task_queue they carried, or whether they were due. Reproducing has so far
// needed the exact machine state that produced it.
//
// Rather than guess, the assertions call this so the next failure arrives with
// the evidence attached. It is deliberately read-only and best-effort: a
// diagnostic that can itself fail the test would be worse than none.
func describeClaimState(t *testing.T, store WorkflowStore) {
	t.Helper()

	var db *sql.DB
	switch s := store.(type) {
	case *PostgresStore:
		db = s.db
		t.Logf("claim state: store.taskQueues=%v store.tenantID=%q", s.taskQueues, s.tenantID)
	default:
		t.Logf("claim state: no diagnostic for %T", store)
		return
	}

	var total, ready, due, running int
	err := db.QueryRow(`
		SELECT count(*),
		       count(*) FILTER (WHERE status = 'ready'),
		       count(*) FILTER (WHERE status = 'ready' AND next_wake_at <= now()),
		       count(*) FILTER (WHERE status = 'running')
		FROM workflow_leases`).Scan(&total, &ready, &due, &running)
	if err != nil {
		t.Logf("claim state: query failed: %v", err)
		return
	}
	t.Logf("claim state: workflow_instances total=%d ready=%d ready+due=%d running=%d",
		total, ready, due, running)

	rows, err := db.Query(`
		SELECT coalesce(task_queue, '<null>'), status, count(*)
		FROM workflow_leases GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var tq, status string
		var n int
		if err := rows.Scan(&tq, &status, &n); err != nil {
			return
		}
		t.Logf("claim state:   task_queue=%q status=%q count=%d", tq, status, n)
	}
}

// truncateAll cleans up ALL test data between test cases.
// setupTestData leaves behind a "ready" workflow and a "running" workflow
// that DeleteExpiredEvents does not touch (it only cleans events for
// terminal workflows).  We delete every row from all dynamic tables so that
// subtests and subsequent tests each start with a truly empty database.
func truncateAll(t *testing.T, store WorkflowStore) {
	t.Helper()
	ctx := context.Background()

	// Delete schedules via the store interface.
	_ = store.DeleteSchedule(ctx, "test-schedule")
	_ = store.DeleteSchedule(ctx, "test-schedule-2")

	// Delete expired events for terminal workflows (a no-op for ready/running
	// instances, but harmless).
	_, _ = store.DeleteExpiredEvents(ctx, time.Now().Add(1*time.Hour))

	// Wipe rows from dynamic tables so the next test section starts clean.
	// Type-switch on the concrete store so we can access the unexported *sql.DB.
	//
	// Only tables present in all three backend test schemas are included.
	// The deletion order respects MySQL's FK constraints (child rows first).
	// MySQL-only tables (workflow_update_requests, idempotency_keys) are
	// handled in a separate branch.
	switch s := store.(type) {
	case *MySQLStore:
		s.db.Exec("DELETE FROM workflow_update_requests")
		s.db.Exec("DELETE FROM workflow_promises")
		s.db.Exec("DELETE FROM workflow_signals")
		s.db.Exec("DELETE FROM concurrency_keys")
		s.db.Exec("DELETE FROM idempotency_keys")
		s.db.Exec("DELETE FROM event_history")
		s.db.Exec("DELETE FROM workflow_instances")
	case *PostgresStore:
		s.db.Exec("DELETE FROM workflow_update_requests")
		s.db.Exec("DELETE FROM workflow_promises")
		s.db.Exec("DELETE FROM workflow_signals")
		s.db.Exec("DELETE FROM concurrency_keys")
		s.db.Exec("DELETE FROM idempotency_keys")
		s.db.Exec("DELETE FROM event_history")
		s.db.Exec("DELETE FROM workflow_instances")
	case *MSSQLStore:
		s.db.Exec("DELETE FROM workflow_update_requests")
		s.db.Exec("DELETE FROM workflow_promises")
		s.db.Exec("DELETE FROM workflow_signals")
		s.db.Exec("DELETE FROM concurrency_keys")
		s.db.Exec("DELETE FROM idempotency_keys")
		s.db.Exec("DELETE FROM event_history")
		s.db.Exec("DELETE FROM workflow_instances")
	}
}

// TestCascadeDelete verifies that ON DELETE CASCADE foreign keys work correctly
// on the child tables referencing workflow_instances. It tests against each
// available database backend using raw SQL.
//
// event_history is asserted on MySQL and SQL Server, not PostgreSQL. All
// three dialects' 001_schema.sql ship it with the same
// "ON DELETE CASCADE" FK, but migrations/postgres/003_procedures.sql
// deliberately drops fk_event_history_workflow on PostgreSQL alone ("no
// longer needed; events are deleted on terminal", by
// finalize_workflow_status itself), and migrations/postgres/032's comment
// re-derives the same fact independently, checked against pg_constraint on
// a live database rather than assumed from the CREATE TABLE text: "NO FK AT
// ALL". Adding fk_test_cascade_eh back here and asserting it cascades
// tested a constraint the shipped PostgreSQL schema has not had since 003,
// and goes out of its way to explain why it does not have it -- not this
// test's job to reassert.
//
// This was found from a full-package run failing with
// `ALTER TABLE event_history ADD CONSTRAINT fk_test_cascade_eh ... : pq:
// insert or update on table "event_history" violates foreign key
// constraint (23503)` -- meaning a row already in event_history at that
// point referenced a workflow_instances id that no longer existed, which
// "no FK at all" is exactly what permits. The specific earlier test that
// left that row could not be pinned down (five separate full and partial
// reruns against freshly recreated databases, including two back-to-back
// runs against the same database, all passed with zero orphaned
// event_history rows found afterward by direct query) so this is not
// claimed as the full explanation, only as what is independently true
// regardless of it: the assertion this test made was never something
// production's PostgreSQL schema promises, with or without an orphan
// anywhere in the table. MySQL and SQL Server never dropped their
// equivalent FK, so their event_history assertion below is a real, current
// invariant and stays.
func TestCascadeDelete(t *testing.T) {
	dialects := []struct {
		name    string
		dialect testutil.Dialect
	}{
		{"postgres", testutil.DialectPostgres},
		{"mysql", testutil.DialectMySQL},
		{"mssql", testutil.DialectMSSQL},
	}

	for _, d := range dialects {
		t.Run(d.name, func(t *testing.T) {
			if d.name == "mysql" && os.Getenv("CLEAT_TEST_MYSQL") == "" {
				t.Skip("CLEAT_TEST_MYSQL not set")
			}
			if d.name == "mssql" && os.Getenv("CLEAT_TEST_MSSQL") == "" {
				t.Skip("CLEAT_TEST_MSSQL not set")
			}

			db := testutil.TestDB(t, d.dialect)
			testutil.SetupFullSchema(t, db, d.dialect)
			// Clean any data left from previous test runs. Dispatched by
			// dialect: this loop runs against all three, and calling the
			// PostgreSQL cleanup for every one of them worked only for as long
			// as that helper issued dialect-neutral SQL.
			testutil.CleanupAllTestData(t, db, d.dialect)

			addCascadeFKs(t, db, d.dialect)

			// The privileged handle, for the DELETE that is meant to cascade
			// and for the counts that check it did. db stays as it is for the
			// DDL above and below, which needs ALTER rather than DML rights.
			//
			// This test is the clearest case for the distinction. The DELETE
			// ran on db, and on a SQL Server built from the shipped migrations
			// db is subject to the tenant filter -- so it matched no rows and
			// nothing cascaded. Three of the five child tables then reported a
			// surviving row. The other two, event_history and workflow_signals,
			// reported 0 and *passed*: their rows were still there too, and the
			// same policy that stopped the DELETE hid them from the count.
			// Getting a green from two assertions whose subject the test could
			// no longer see is the failure mode this handle exists to remove.
			verify := testutil.AdminDB(t, db, d.dialect)

			// The seeding handle. On SQL Server, cleat#2205's migration 103
			// added AFTER INSERT / AFTER UPDATE block predicates to every
			// table this test writes, and a block predicate checks
			// SESSION_CONTEXT('tenant_id') regardless of the tenant_id value a
			// statement names -- so an INSERT on db (a plain pool with no
			// session context) is refused outright, not merely filtered.
			// sp_set_session_context is connection-scoped and
			// database/sql's ResetSession clears it between pool checkouts
			// (see mssql_double_claim_test.go), so a plain db.Exec cannot
			// carry it: one dedicated *sql.Conn is pinned instead, matching
			// what every row this test seeds relies on by default
			// (tenant_id DEFAULT '00000000-0000-0000-0000-000000000000', i.e.
			// DefaultTenantUUID). The other two dialects have no such
			// requirement, so seed is just db there.
			var seed dbExecer = db
			if d.dialect == testutil.DialectMSSQL {
				cascadeCtx := context.Background()
				conn, err := db.Conn(cascadeCtx)
				if err != nil {
					t.Fatalf("pin a connection for seeding: %v", err)
				}
				defer conn.Close()
				if _, err := conn.ExecContext(cascadeCtx,
					`EXEC sp_set_session_context @key=N'tenant_id', @value=N'`+DefaultTenantUUID+`'`,
				); err != nil {
					t.Fatalf("set the tenant session context: %v", err)
				}
				seed = pinnedConnExecer{conn}
			}

			// Insert a workflow def so workflow_instances FK is satisfied.
			// The DELETE is what makes a re-run possible, so it goes through
			// verify: on db it would match nothing on SQL Server and the
			// INSERT below would fail on the primary key the second time this
			// test ever ran against a database.
			verify.Exec(`DELETE FROM workflow_defs WHERE name = 'cascade-test-def'`)
			var emptyBlob string
			switch d.dialect {
			case testutil.DialectMSSQL:
				emptyBlob = "0x00" // MSSQL requires hex literal for varbinary
			default:
				emptyBlob = "'\\x'" // Postgres/MySQL accept hex string
			}
			_, err := seed.Exec(`INSERT INTO workflow_defs (name, version, wasm_bytes) VALUES ('cascade-test-def', 1, ` + emptyBlob + `)`)
			if err != nil {
				t.Fatalf("insert workflow_defs: %v", err)
			}

			wfID := "cascade-test-001"

			// Insert workflow instance.
			insertWorkflowInstance(t, seed, d.dialect, wfID)

			// Insert child rows in all 5 tables.
			insertChildRows(t, seed, d.dialect, wfID)

			// Delete the workflow instance - cascade should clean up children.
			res, err := verify.Exec(`DELETE FROM workflow_instances WHERE id = '` + wfID + `'`)
			if err != nil {
				t.Fatalf("delete workflow_instances: %v", err)
			}
			// Assert the parent actually went. Without this the whole test can
			// pass on a DELETE that matched nothing, provided the counts below
			// are equally blind -- which is exactly what happened on SQL
			// Server.
			if n, err := res.RowsAffected(); err != nil {
				t.Fatalf("rows affected by the parent delete: %v", err)
			} else if n != 1 {
				t.Fatalf("deleting workflow_instances %q affected %d rows, want 1 -- "+
					"nothing was deleted, so nothing could cascade and the child "+
					"counts below say nothing about ON DELETE CASCADE", wfID, n)
			}

			// Verify all child rows are gone.
			//
			// event_history is excluded on PostgreSQL: addCascadeFKs does not
			// add a CASCADE FK for it there (see TestCascadeDelete's doc
			// comment), so the row insertChildRows wrote for it is not
			// expected to go away with the parent -- that omission is
			// production's, not a gap in this test. CleanupTestData's
			// pattern-based delete at the end of this subtest still removes
			// it.
			childTables := []string{
				"workflow_signals",
				"workflow_promises",
				"concurrency_keys",
				"workflow_update_requests",
			}
			if d.dialect != testutil.DialectPostgres {
				childTables = append([]string{"event_history"}, childTables...)
			}
			for _, table := range childTables {
				var count int
				query := `SELECT COUNT(*) FROM ` + table + ` WHERE workflow_id = '` + wfID + `'`
				switch d.dialect {
				case testutil.DialectMSSQL:
					query = `SELECT COUNT(*) FROM [` + table + `] WHERE workflow_id = '` + wfID + `'`
				}
				if err := verify.QueryRow(query).Scan(&count); err != nil {
					t.Errorf("count %s: %v", table, err)
				}
				if count != 0 {
					t.Errorf("%s: expected 0 rows after cascade delete, got %d", table, count)
				}
			}

			// Clean up test FK constraints so other tests don't see them.
			removeCascadeFKs(t, db, d.dialect)

			// Clean up workflow_defs.
			verify.Exec(`DELETE FROM workflow_defs WHERE name = 'cascade-test-def'`)

			testutil.CleanupTestData(t, verify, d.dialect, "cascade-test-%")
			db.Close()
		})
	}
}

// mysqlCascadeChildTables are the tables the shipped MySQL migrations declare
// with a FOREIGN KEY to workflow_instances ON DELETE CASCADE -- five in
// 001_schema.sql, plus queue_holders in 093 (cleat#1116) and
// workflow_state_sort in 029 (cleat#4647). Re-derive with:
//
//	grep -rc "REFERENCES workflow_instances(id) ON DELETE CASCADE" migrations/mysql/*.sql
var mysqlCascadeChildTables = []string{
	"event_history",
	"workflow_signals",
	"workflow_promises",
	"workflow_update_requests",
	"concurrency_keys",
	"queue_holders",
	"workflow_state_sort",
}

// addCascadeFKs adds ON DELETE CASCADE foreign keys to the test schema.
// The approach differs by dialect because the test schemas have different FK states:
//   - Postgres: no FKs at all, so add them directly.
//   - MySQL: verify the shipped cascade FKs in place.
//   - MSSQL: 4 tables have inline REFERENCES (auto-named, IF EXISTS skips them),
//     ADD CONSTRAINT creates named CASCADE FK alongside. concurrency_keys has no FK.
func addCascadeFKs(t *testing.T, db *sql.DB, dialect testutil.Dialect) {
	t.Helper()

	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatalf("add CASCADE FK: %v\nSQL: %s", err, sql)
		}
	}

	switch dialect {
	case testutil.DialectPostgres:
		// event_history is deliberately not here. See TestCascadeDelete's doc
		// comment: migrations/postgres/003_procedures.sql drops
		// fk_event_history_workflow on this dialect alone, so adding it back
		// under a test-only name would assert a constraint the shipped
		// schema has never had since 003 -- and would validate it against
		// whatever event_history already holds, including rows a prior
		// test's own (permitted, FK-less) state legitimately left behind.
		//
		// Drop test constraints from prior runs so re-runs are idempotent.
		exec(`ALTER TABLE workflow_signals DROP CONSTRAINT IF EXISTS fk_test_cascade_ws`)
		exec(`ALTER TABLE workflow_promises DROP CONSTRAINT IF EXISTS fk_test_cascade_wp`)
		exec(`ALTER TABLE concurrency_keys DROP CONSTRAINT IF EXISTS fk_test_cascade_ck`)
		exec(`ALTER TABLE workflow_update_requests DROP CONSTRAINT IF EXISTS fk_test_cascade_wu`)
		exec(`ALTER TABLE workflow_signals ADD CONSTRAINT fk_test_cascade_ws FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE`)
		exec(`ALTER TABLE workflow_promises ADD CONSTRAINT fk_test_cascade_wp FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE`)
		exec(`ALTER TABLE concurrency_keys ADD CONSTRAINT fk_test_cascade_ck FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE`)
		exec(`ALTER TABLE workflow_update_requests ADD CONSTRAINT fk_test_cascade_wu FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE`)

	case testutil.DialectMySQL:
		// NOTHING IS ADDED HERE, AND NOTHING IS REMOVED LATER. cleat#1364.
		//
		// The shipped migrations declare these foreign keys with ON DELETE
		// CASCADE already (001_schema.sql plus queue_holders in 093) -- which is
		// exactly what this test needs, so there was never anything to add. What
		// the code here used to do was drop each shipped constraint and re-add an
		// equivalent, and removeCascadeFKs then dropped it again on the way out,
		// leaving the test database permanently without the constraints its own
		// schema ships. Measured on a database created empty: 5 before
		// TestCascadeDelete, 0 after, with the test PASSING.
		//
		// The damage landed on other tests. MySQL's DeleteCompletedWorkflows
		// and DeleteDeadLetteredWorkflows rely on that cascade for the child
		// tables, deliberately and documented as such, so
		// TestRetentionDeletesEveryChildRowOnPostgresAndMySQL failed its MySQL
		// arm on every full-suite run and passed in isolation.
		//
		// PostgreSQL and SQL Server are different and their arms are correct:
		// there the constraints are genuinely test-only (fk_test_cascade_* and
		// fk_*_workflow), added here and dropped by name afterwards. Only
		// MySQL's were the shipped ones, and only MySQL's teardown searched for
		// "any constraint referencing workflow_instances" rather than naming
		// what it had created.
		//
		// VERIFIED RATHER THAN RECREATED. A test that silently proceeds when
		// its precondition is absent proves nothing, so this asserts the shape
		// it depends on instead of imposing it -- and if a migration ever drops
		// one of these, this fails here with the table named rather than
		// somewhere downstream.
		for _, tbl := range mysqlCascadeChildTables {
			var rule string
			err := db.QueryRow(`
				SELECT rc.DELETE_RULE
				FROM information_schema.REFERENTIAL_CONSTRAINTS rc
				WHERE rc.CONSTRAINT_SCHEMA = DATABASE()
				  AND rc.TABLE_NAME = ?
				  AND rc.REFERENCED_TABLE_NAME = 'workflow_instances'`, tbl).Scan(&rule)
			if err != nil {
				t.Fatalf("%s has no foreign key to workflow_instances: %v\n\n"+
					"The shipped MySQL migrations declare one with ON DELETE CASCADE, "+
					"and MySQL's retention sweeps depend on it. If a test dropped it, that "+
					"test is the defect (cleat#1364); if a migration did, this test is "+
					"reporting a real schema change.", tbl, err)
			}
			if rule != "CASCADE" {
				t.Fatalf("%s foreign key to workflow_instances has DELETE_RULE %q, want CASCADE",
					tbl, rule)
			}
		}

	case testutil.DialectMSSQL:
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_event_history_workflow') ALTER TABLE dbo.event_history DROP CONSTRAINT fk_event_history_workflow`)
		exec(`ALTER TABLE dbo.event_history ADD CONSTRAINT fk_event_history_workflow FOREIGN KEY (workflow_id) REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE`)

		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_signals_workflow') ALTER TABLE dbo.workflow_signals DROP CONSTRAINT fk_signals_workflow`)
		exec(`ALTER TABLE dbo.workflow_signals ADD CONSTRAINT fk_signals_workflow FOREIGN KEY (workflow_id) REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE`)

		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_promises_workflow') ALTER TABLE dbo.workflow_promises DROP CONSTRAINT fk_promises_workflow`)
		exec(`ALTER TABLE dbo.workflow_promises ADD CONSTRAINT fk_promises_workflow FOREIGN KEY (workflow_id) REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE`)

		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_concurrency_keys_workflow') ALTER TABLE dbo.concurrency_keys DROP CONSTRAINT fk_concurrency_keys_workflow`)
		exec(`ALTER TABLE dbo.concurrency_keys ADD CONSTRAINT fk_concurrency_keys_workflow FOREIGN KEY (workflow_id) REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE`)

		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_update_requests_workflow') ALTER TABLE dbo.workflow_update_requests DROP CONSTRAINT fk_update_requests_workflow`)
		exec(`ALTER TABLE dbo.workflow_update_requests ADD CONSTRAINT fk_update_requests_workflow FOREIGN KEY (workflow_id) REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE`)
	}
}

// dbExecer is satisfied by both *sql.DB and pinnedConnExecer, so
// TestCascadeDelete's SQL Server arm can hand insertWorkflowInstance and
// insertChildRows a single dedicated connection (see pinnedConnExecer)
// without those two functions needing to know which dialect they got.
//
// ExecContext is here too, which is what lets insertWorkflowInstance's
// PostgreSQL arm call testutil.SeedRun directly -- SeedRun's own Execer
// interface asks for nothing more.
type dbExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// pinnedConnExecer adapts a *sql.Conn -- which has no Exec, only
// ExecContext -- to dbExecer. It exists for cleat#2205: on SQL Server,
// sp_set_session_context is connection-scoped and does not survive
// database/sql's ResetSession between pool checkouts (see
// mssql_double_claim_test.go's identical need), so a write gated by one of
// migration 103's block predicates has to run on the SAME *sql.Conn the
// session context was set on, not on a plain *sql.DB that may hand back a
// different pooled connection per call.
type pinnedConnExecer struct{ conn *sql.Conn }

func (p pinnedConnExecer) Exec(query string, args ...any) (sql.Result, error) {
	return p.conn.ExecContext(context.Background(), query, args...)
}

func (p pinnedConnExecer) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return p.conn.ExecContext(ctx, query, args...)
}

// insertWorkflowInstance inserts a single workflow_instances row for cascade testing.
func insertWorkflowInstance(t *testing.T, db dbExecer, dialect testutil.Dialect, wfID string) {
	t.Helper()

	switch dialect {
	case testutil.DialectPostgres:
		testutil.SeedRun(t, db, testutil.RunSeed{
			ID: wfID, DefName: "cascade-test-def", DefVersion: 1, Status: "dead_lettered",
		})
		if _, err := db.ExecContext(context.Background(),
			`UPDATE workflow_payloads SET completed_at = NOW() WHERE id = $1`, wfID); err != nil {
			t.Fatalf("insert workflow_instances (postgres, workflow_payloads completed_at): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO workflow_instances (id, def_name, def_version, status, completed_at) VALUES (?, 'cascade-test-def', 1, 'dead_lettered', NOW(6))`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_instances (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		_, err := db.Exec(`INSERT INTO workflow_instances (id, def_name, def_version, status, completed_at) VALUES (@p1, 'cascade-test-def', 1, 'dead_lettered', SYSUTCDATETIME())`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_instances (mssql): %v", err)
		}
	}
}

// insertChildRows inserts one row into each of the 5 child tables for cascade testing.
func insertChildRows(t *testing.T, db dbExecer, dialect testutil.Dialect, wfID string) {
	t.Helper()

	// event_history
	switch dialect {
	case testutil.DialectPostgres:
		_, err := db.Exec(`INSERT INTO event_history (workflow_id, step, service, operation, request, event_type) VALUES ($1, 1, 'test-svc', 'test-op', '{}', 'call')`, wfID)
		if err != nil {
			t.Fatalf("insert event_history (postgres): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO event_history (workflow_id, step, service, operation, request, event_type) VALUES (?, 1, 'test-svc', 'test-op', '{}', 'call')`, wfID)
		if err != nil {
			t.Fatalf("insert event_history (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		_, err := db.Exec(`INSERT INTO event_history (workflow_id, step, service, operation, request, event_type) VALUES (@p1, 1, 'test-svc', 'test-op', '{}', 'call')`, wfID)
		if err != nil {
			t.Fatalf("insert event_history (mssql): %v", err)
		}
	}

	// workflow_signals
	switch dialect {
	case testutil.DialectPostgres:
		_, err := db.Exec(`INSERT INTO workflow_signals (workflow_id, signal_name) VALUES ($1, 'test-signal')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_signals (postgres): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO workflow_signals (workflow_id, signal_name, payload) VALUES (?, 'test-signal', '{}')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_signals (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		_, err := db.Exec(`INSERT INTO workflow_signals (workflow_id, signal_name, payload) VALUES (@p1, 'test-signal', '{}')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_signals (mssql): %v", err)
		}
	}

	// workflow_promises
	switch dialect {
	case testutil.DialectPostgres:
		_, err := db.Exec(`INSERT INTO workflow_promises (workflow_id, promise_id, promise_name) VALUES ($1, 'promise-1', 'test-promise')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_promises (postgres): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO workflow_promises (workflow_id, promise_id, promise_name, tenant_id) VALUES (?, 'promise-1', 'test-promise', '')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_promises (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		// tenant_id, not '': the column is NVARCHAR(255), but
		// TenantFilter_Promises binds it through dbo.fn_tenant_filter(@tenant_id
		// UNIQUEIDENTIFIER) same as every other table this migration protects,
		// so SQL Server converts the stored value to UNIQUEIDENTIFIER to
		// evaluate the predicate -- on INSERT since cleat#2205's migration 103,
		// and already on any policy-enforced SELECT before it. '' is not a
		// UUID, so it fails that conversion outright now rather than merely
		// being unreadable later. seed (above, this test's dbExecer) already
		// runs as DefaultTenantUUID's session context, so this value has to
		// match it.
		_, err := db.Exec(`INSERT INTO workflow_promises (workflow_id, promise_id, promise_name, tenant_id) VALUES (@p1, 'promise-1', 'test-promise', '`+DefaultTenantUUID+`')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_promises (mssql): %v", err)
		}
	}

	// concurrency_keys
	switch dialect {
	case testutil.DialectPostgres:
		_, err := db.Exec(`INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at) VALUES (digest('cascade-test-key', 'sha256'), 'cascade-test-key', $1, NOW() + INTERVAL '1 hour')`, wfID)
		if err != nil {
			t.Fatalf("insert concurrency_keys (postgres): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at) VALUES (UNHEX(SHA2('cascade-test-key', 256)), 'cascade-test-key', ?, NOW(6) + INTERVAL 1 HOUR)`, wfID)
		if err != nil {
			t.Fatalf("insert concurrency_keys (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		_, err := db.Exec(`INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at) VALUES (HASHBYTES('SHA2_256', 'cascade-test-key'), 'cascade-test-key', @p1, DATEADD(HOUR, 1, SYSUTCDATETIME()))`, wfID)
		if err != nil {
			t.Fatalf("insert concurrency_keys (mssql): %v", err)
		}
	}

	// workflow_update_requests
	switch dialect {
	case testutil.DialectPostgres:
		_, err := db.Exec(`INSERT INTO workflow_update_requests (workflow_id, request_id, update_name) VALUES ($1, 'ureq-' || $1, 'test-update')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_update_requests (postgres): %v", err)
		}
	case testutil.DialectMySQL:
		_, err := db.Exec(`INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload) VALUES (?, CONCAT('ureq-', ?), 'test-update', '{}')`, wfID, wfID)
		if err != nil {
			t.Fatalf("insert workflow_update_requests (mysql): %v", err)
		}
	case testutil.DialectMSSQL:
		_, err := db.Exec(`INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload) VALUES (@p1, 'ureq-'+@p1, 'test-update', '{}')`, wfID)
		if err != nil {
			t.Fatalf("insert workflow_update_requests (mssql): %v", err)
		}
	}
}

// removeCascadeFKs drops the test-specific CASCADE FK constraints so they
// don't interfere with other tests sharing the same database.
func removeCascadeFKs(t *testing.T, db *sql.DB, dialect testutil.Dialect) {
	t.Helper()

	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Logf("remove CASCADE FK (non-fatal): %v\nSQL: %s", err, sql)
		}
	}

	switch dialect {
	case testutil.DialectPostgres:
		// event_history is not here; addCascadeFKs never adds fk_test_cascade_eh
		// on this dialect. See TestCascadeDelete's doc comment.
		exec(`ALTER TABLE workflow_signals DROP CONSTRAINT IF EXISTS fk_test_cascade_ws`)
		exec(`ALTER TABLE workflow_promises DROP CONSTRAINT IF EXISTS fk_test_cascade_wp`)
		exec(`ALTER TABLE concurrency_keys DROP CONSTRAINT IF EXISTS fk_test_cascade_ck`)
		exec(`ALTER TABLE workflow_update_requests DROP CONSTRAINT IF EXISTS fk_test_cascade_wu`)
	case testutil.DialectMySQL:
		// Deliberately empty. addCascadeFKs adds nothing on this dialect -- the
		// shipped schema already provides the cascade -- so there is nothing to
		// take away, and the version of this arm that searched for "any
		// constraint referencing workflow_instances" was dropping the shipped
		// ones (cleat#1364).

	case testutil.DialectMSSQL:
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_event_history_workflow') ALTER TABLE event_history DROP CONSTRAINT fk_event_history_workflow`)
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_signals_workflow') ALTER TABLE workflow_signals DROP CONSTRAINT fk_signals_workflow`)
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_promises_workflow') ALTER TABLE workflow_promises DROP CONSTRAINT fk_promises_workflow`)
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_concurrency_keys_workflow') ALTER TABLE concurrency_keys DROP CONSTRAINT fk_concurrency_keys_workflow`)
		exec(`IF EXISTS (SELECT 1 FROM sys.foreign_keys WHERE name = N'fk_update_requests_workflow') ALTER TABLE workflow_update_requests DROP CONSTRAINT fk_update_requests_workflow`)
	}
}
