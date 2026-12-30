package engine_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

// The fixture behind the cleat#3552 S5c-1 guarded-cancel store tests (a_guarded_cancel_*_test.go).
//
// WHICH ROLE EACH CONNECTION IS, because the claim these tests make depends on it.
//
//   - owner: the scratch database's creator. It seeds runs, flips a tenant to suspended, and reads
//     rows back. Nothing it does is evidence about the guarded cancel.
//   - runtime: a fresh login that is a member of the worker's runtime role (`cleat_app` on
//     PostgreSQL, `cleat_app_role` on SQL Server), which is what every guarded cancel in these tests
//     runs as. Verified by runtimeIsRestricted, not assumed.
//   - MySQL declares no restricted role (no CREATE USER in migrations/mysql), so there the runtime
//     handle IS the owner's, and a MySQL result is not role evidence. The MySQL subtests say so.
//
// Seeds are READ BACK before any call. A seed that does not read back fails the test as
// "UNMEASURED: seed ...": a row that was never written reads as "unchanged" afterwards, which is the
// empty green this repo's CLAUDE.md warns about.

// guardedStore is what the tests need of a store: the verbs, both guarded forms and the plain
// receipt form (the control a guarded run is compared with).
type guardedStore interface {
	engine.WorkflowStore
	engine.GuardedSettleStore
	engine.SettleReceiptStore
}

type guardedFixture struct {
	t       *testing.T
	dialect testutil.Dialect
	tenant  string
	owner   *sql.DB
	runtime *sql.DB
	// defs records the tenants whose definition is deployed.
	defs map[string]bool
}

// guardedDialect is one dialect a guarded-cancel test runs on.
type guardedDialect struct {
	name       string
	dialect    testutil.Dialect
	runtimeRol string // "" on MySQL
}

var (
	guardedPostgres  = guardedDialect{"postgresql", testutil.DialectPostgres, "cleat_app"}
	guardedSQLServer = guardedDialect{"sqlserver", testutil.DialectMSSQL, "cleat_app_role"}
	guardedMySQL     = guardedDialect{"mysql", testutil.DialectMySQL, ""}
)

// requireGuardedDialect skips the dialect's subtest when its DSN is not set, at the dialect level so a
// skip is named `.../postgresql`, `.../sqlserver` or `.../mysql` and never a case below it
// (scripts/skip-ledger.d reads those names).
func requireGuardedDialect(t *testing.T, d guardedDialect) {
	t.Helper()
	switch d.dialect {
	case testutil.DialectPostgres:
		if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
			t.Skip("set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB for the PostgreSQL guarded cancel test")
		}
	case testutil.DialectMSSQL:
		if os.Getenv("CLEAT_TEST_MSSQL") == "" {
			t.Skip("set CLEAT_TEST_MSSQL for the SQL Server guarded cancel test")
		}
	case testutil.DialectMySQL:
		if os.Getenv("CLEAT_TEST_MYSQL") == "" {
			t.Skip("set CLEAT_TEST_MYSQL for the MySQL guarded cancel test")
		}
	}
}

// newGuardedFixture builds the fixture for one dialect. The caller has already passed
// requireGuardedDialect; a configured DSN that does not connect fails here rather than skipping.
func newGuardedFixture(t *testing.T, d guardedDialect) *guardedFixture {
	t.Helper()
	requireGuardedDialect(t, d)
	f := &guardedFixture{t: t, dialect: d.dialect, defs: map[string]bool{}}
	switch d.dialect {
	case testutil.DialectPostgres:
		f.owner = testutil.ScratchDatabase(t, d.dialect, "guarded_cancel")
		f.runtime = f.login(d.runtimeRol)
		f.tenant = uuid.NewString()
		f.exec(f.tenant, `INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, $2, $2)`, f.tenant, "t-"+f.tenant[:8])
	case testutil.DialectMSSQL:
		f.owner = testutil.ScratchDatabase(t, d.dialect, "guarded_cancel")
		f.runtime = f.login(d.runtimeRol)
		f.tenant = uuid.NewString()
		f.exec(f.tenant, `INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES (@p1, @p2, @p2)`, f.tenant, "t-"+f.tenant[:8])
	case testutil.DialectMySQL:
		db := testutil.MySQLTestDB(t)
		testutil.SetupMySQLFullSchema(t, db)
		testutil.CleanupMySQLTestData(t, db)
		t.Cleanup(func() {
			testutil.CleanupMySQLTestData(t, db)
			db.Close()
		})
		f.owner, f.runtime = db, db
		f.tenant = engine.DefaultTenantUUID
	default:
		t.Fatalf("no guarded cancel fixture for %s", d.dialect)
	}
	return f
}

// login creates a fresh login that is a member of role in the scratch database and returns its pool,
// after checking that it is not the owner, not a superuser, and a member of the role.
func (f *guardedFixture) login(role string) *sql.DB {
	t := f.t
	t.Helper()
	mssql := f.dialect == testutil.DialectMSSQL
	helper := coverageEvidenceFixture{mssql: mssql, owner: f.owner}
	db := helper.login(t, role) // creates the login, verifies user/database/membership, registers cleanup

	var ownerUser, runtimeUser string
	var elevated bool
	if mssql {
		must(t, f.owner.QueryRow(`SELECT USER_NAME()`).Scan(&ownerUser))
		must(t, db.QueryRow(`SELECT USER_NAME(), CAST(IS_SRVROLEMEMBER('sysadmin') AS bit)`).Scan(&runtimeUser, &elevated))
	} else {
		must(t, f.owner.QueryRow(`SELECT current_user`).Scan(&ownerUser))
		must(t, db.QueryRow(`SELECT current_user, (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user)`).Scan(&runtimeUser, &elevated))
	}
	if runtimeUser == ownerUser || elevated {
		t.Fatalf("UNMEASURED: the runtime login %q is the owner %q or is elevated=%v, so what runs as it is not evidence about the runtime role", runtimeUser, ownerUser, elevated)
	}
	return db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// stores
// ---------------------------------------------------------------------------

func (f *guardedFixture) storeOn(db *sql.DB, tenant string) guardedStore {
	f.t.Helper()
	switch f.dialect {
	case testutil.DialectPostgres:
		return engine.NewPostgresStore(db).WithTenant(tenant)
	case testutil.DialectMSSQL:
		return engine.NewMSSQLStore(db).WithTenant(tenant)
	default:
		return engine.NewMySQLStore(db)
	}
}

// guardIncarnation is the incarnation a guarded cancel on this fixture names: the one the tenant row holds, read as the owner. MySQL has no tenant row and its guarded cancel
// refuses whatever it is given (ErrAdminOpNotImplemented, cleat#3552 S5e-3), so it names 1.
func (f *guardedFixture) guardIncarnation() int64 {
	f.t.Helper()
	if f.dialect == testutil.DialectMySQL {
		return 1
	}
	return f.tenantIncarnation(f.tenant)
}

// ownerStore seeds. runtimeStore is what the guarded cancel runs as.
func (f *guardedFixture) ownerStore(tenant string) guardedStore { return f.storeOn(f.owner, tenant) }
func (f *guardedFixture) runtimeStore(tenant string) guardedStore {
	return f.storeOn(f.runtime, tenant)
}

// ---------------------------------------------------------------------------
// raw SQL as the owner, with the tenant's session context where the dialect needs one
// ---------------------------------------------------------------------------

// conn returns a connection of the owner pool carrying tenant's session context. SQL Server's
// security policy keys on it and grants the owner no exemption, so a raw read without it sees no row.
func (f *guardedFixture) conn(tenant string) (*sql.Conn, func()) {
	f.t.Helper()
	c, err := f.owner.Conn(context.Background())
	must(f.t, err)
	if f.dialect == testutil.DialectMSSQL {
		_, err := c.ExecContext(context.Background(), `EXEC sp_set_session_context @key=N'tenant_id', @value=@p1`, tenant)
		must(f.t, err)
	}
	return c, func() { c.Close() }
}

func (f *guardedFixture) exec(tenant, query string, args ...any) {
	f.t.Helper()
	c, done := f.conn(tenant)
	defer done()
	if _, err := c.ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatalf("%s: %v", firstLine(query), err)
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// ---------------------------------------------------------------------------
// runs
// ---------------------------------------------------------------------------

// runRow is the columns a guarded cancel must leave alone when it refuses.
type runRow struct {
	Status     string
	Pending    sql.NullString
	Deadline   sql.NullString
	Generation int64
	Assigned   sql.NullString
	CancelReq  bool
}

func (r runRow) String() string {
	return fmt.Sprintf("status=%s pending=%v deadline=%v generation=%d assigned_to=%v cancellation_requested=%t",
		r.Status, r.Pending, r.Deadline, r.Generation, r.Assigned, r.CancelReq)
}

func (f *guardedFixture) read(tenant, id string) (runRow, bool) {
	f.t.Helper()
	c, done := f.conn(tenant)
	defer done()
	var q string
	var args []any
	switch f.dialect {
	case testutil.DialectPostgres:
		q = `SELECT status, pending_terminal_status, defer_phase_deadline::text, generation, assigned_to, cancellation_requested
		     FROM workflow_leases WHERE id = $1 AND tenant_id = $2`
		args = []any{id, tenant}
	case testutil.DialectMSSQL:
		q = `SELECT status, pending_terminal_status, CONVERT(nvarchar(40), defer_phase_deadline, 126), generation, assigned_to, cancellation_requested
		     FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`
		args = []any{id, tenant}
	default:
		q = `SELECT status, pending_terminal_status, CAST(defer_phase_deadline AS CHAR), generation, assigned_to, cancellation_requested
		     FROM workflow_instances WHERE id = ? AND tenant_id = ?`
		args = []any{id, tenant}
	}
	var r runRow
	err := c.QueryRowContext(context.Background(), q, args...).Scan(&r.Status, &r.Pending, &r.Deadline, &r.Generation, &r.Assigned, &r.CancelReq)
	if err == sql.ErrNoRows {
		return runRow{}, false
	}
	must(f.t, err)
	return r, true
}

// runKind is the state a seeded run is put in.
type runKind struct {
	name string
	// defers records a defer event, so a pre-emptive cancel takes the two-phase arm.
	defers bool
	// set is the dialect-neutral description of the columns written after the run is started.
	status, assigned, pending string
	deadline                  bool
}

var (
	// runningNothingPending is a run a worker holds that owes its defers, with nothing marked.
	runningOwingDefers = runKind{name: "running, owes defers", defers: true, status: "running", assigned: "w-seed"}
	runningNoDefers    = runKind{name: "running, no defers", status: "running", assigned: "w-seed"}
	// terminatingRun is what a pre-emptive cancel or terminate leaves a run that owes defers.
	terminatingRun = runKind{name: "terminating", defers: true, status: "terminating", pending: "cancelled", deadline: true}
	// claimedDeferSegment is that run after a worker claimed its defer segment: running, marker still set.
	claimedDeferSegment = runKind{name: "claimed defer segment", defers: true, status: "running", assigned: "w-seed", pending: "cancelled", deadline: true}
	settledDone         = runKind{name: "settled (done)", status: "done"}
)

func (f *guardedFixture) deployDefinition(tenant string) {
	f.t.Helper()
	if f.defs[tenant] {
		return
	}
	err := f.ownerStore(tenant).DeployWorkflowDef(context.Background(), &engine.WorkflowDef{
		Name: "guarded-cancel", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	})
	if err != nil {
		f.t.Fatalf("UNMEASURED: seed: deploy the definition for %s: %v", tenant, err)
	}
	f.defs[tenant] = true
}

// seed starts a run for tenant, puts it in kind's state, reads it back and fails the test as
// UNMEASURED when it is not in that state.
func (f *guardedFixture) seed(tenant string, kind runKind) string {
	f.t.Helper()
	ctx := context.Background()
	f.deployDefinition(tenant)
	id := uuid.NewString()
	store := f.ownerStore(tenant)
	if _, _, err := store.StartNewRun(ctx, id, "guarded-cancel", 1, json.RawMessage(`{}`), "", tenant, 0); err != nil {
		f.t.Fatalf("UNMEASURED: seed %s: start: %v", kind.name, err)
	}
	if kind.defers {
		err := store.AppendEventHistoryBatch(ctx, id, []engine.EventRecord{
			{Step: 0, EventType: engine.EventTypeDefer, DeferID: "defer-0", DeferDescription: "cleanup"},
		})
		if err != nil {
			f.t.Fatalf("UNMEASURED: seed %s: record a defer: %v", kind.name, err)
		}
	}
	if kind.status != "ready" && kind.status != "" {
		f.setState(tenant, id, kind)
	}
	got, ok := f.read(tenant, id)
	if !ok {
		f.t.Fatalf("UNMEASURED: seed %s: the run %s does not read back", kind.name, id)
	}
	if got.Status != kind.status || got.Pending.Valid != (kind.pending != "") || got.Pending.String != kind.pending ||
		got.Deadline.Valid != kind.deadline || got.Assigned.Valid != (kind.assigned != "") || got.Assigned.String != kind.assigned || got.CancelReq {
		f.t.Fatalf("UNMEASURED: seed %s: the run reads back as %s", kind.name, got)
	}
	if kind.defers && !f.hasDefer(tenant, id) {
		f.t.Fatalf("UNMEASURED: seed %s: no defer event reads back for %s", kind.name, id)
	}
	return id
}

func (f *guardedFixture) hasDefer(tenant, id string) bool {
	f.t.Helper()
	c, done := f.conn(tenant)
	defer done()
	var q string
	switch f.dialect {
	case testutil.DialectPostgres:
		q = `SELECT count(*) FROM event_history WHERE workflow_id = $1 AND event_type = 'defer'`
	case testutil.DialectMSSQL:
		q = `SELECT COUNT(*) FROM event_history WHERE workflow_id = @p1 AND event_type = 'defer'`
	default:
		q = `SELECT COUNT(*) FROM event_history WHERE workflow_id = ? AND event_type = 'defer'`
	}
	var n int
	must(f.t, c.QueryRowContext(context.Background(), q, id).Scan(&n))
	return n > 0
}

// setState writes kind's columns on a started run. The deadline is a database timestamp: the Go
// process and the server do not share a clock.
func (f *guardedFixture) setState(tenant, id string, kind runKind) {
	f.t.Helper()
	assigned := sql.NullString{String: kind.assigned, Valid: kind.assigned != ""}
	pending := sql.NullString{String: kind.pending, Valid: kind.pending != ""}
	switch f.dialect {
	case testutil.DialectPostgres:
		dl := `NULL`
		if kind.deadline {
			dl = `now() + interval '60 seconds'`
		}
		f.exec(tenant, `UPDATE workflow_leases SET status = $2, assigned_to = $3, pending_terminal_status = $4, defer_phase_deadline = `+dl+` WHERE id = $1`,
			id, kind.status, assigned, pending)
	case testutil.DialectMSSQL:
		dl := `NULL`
		if kind.deadline {
			dl = `DATEADD(SECOND, 60, SYSUTCDATETIME())`
		}
		f.exec(tenant, `UPDATE workflow_instances SET status = @p2, assigned_to = @p3, pending_terminal_status = @p4, defer_phase_deadline = `+dl+` WHERE id = @p1 AND tenant_id = @p5`,
			id, kind.status, assigned, pending, tenant)
	default:
		dl := `NULL`
		if kind.deadline {
			dl = `NOW(6) + INTERVAL 60 SECOND`
		}
		f.exec(tenant, `UPDATE workflow_instances SET status = ?, assigned_to = ?, pending_terminal_status = ?, defer_phase_deadline = `+dl+` WHERE id = ?`,
			kind.status, assigned, pending, id)
	}
}

// waitFor polls cond until it is true or the limit passes.
func waitFor(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}
