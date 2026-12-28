package auth_test

// Helpers shared by the cleat#3552 S5c-2b tests (a_drained_*_test.go). They build on checkedDropDB, whose
// `runtime` pool is a fresh login that is a member of the worker's restricted role (cleat_app on PostgreSQL,
// a cleat_app_role member on SQL Server) and whose `owner` pool is the scratch database's creator. What the
// store runs, it runs as the runtime role; the owner only seeds and reads back.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

const drainedCreator = "checked-fixture"

// drainedDialects are the dialects the drained routes exist on. MySQL answers 501 at the route (D41) and has
// no store method to test here.
var drainedDialects = []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL}

func newDrainedDB(t *testing.T, dialect plugin.Dialect) *checkedDropDB {
	t.Helper()
	return newDrainedDBWithSnapshot(t, dialect, false)
}

// newDrainedDBWithSnapshot is newDrainedDB with SQL Server's READ_COMMITTED_SNAPSHOT set as asked. With it ON a
// plain read ignores an uncommitted writer and returns the last committed row; with it OFF the same read BLOCKS
// behind the writer and then reads the new row. A test about what a read does while a resume is held says
// different things under the two, so the ones that depend on it run under both and say which.
func newDrainedDBWithSnapshot(t *testing.T, dialect plugin.Dialect, rcsi bool) *checkedDropDB {
	t.Helper()
	f := newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
		if rcsi {
			checkedDropExec(t, db, `ALTER DATABASE CURRENT SET READ_COMMITTED_SNAPSHOT ON WITH ROLLBACK IMMEDIATE`)
		}
		testutil.SetupFullSchema(t, db, testutil.Dialect(dialect))
	})
	if dialect == plugin.DialectMSSQL {
		// PRECONDITION: the setting under test is the setting in force, or two arms are one arm.
		var on bool
		if err := f.owner.QueryRowContext(t.Context(), `SELECT is_read_committed_snapshot_on FROM sys.databases WHERE name = DB_NAME()`).Scan(&on); err != nil || on != rcsi {
			t.Fatalf("UNMEASURED: is_read_committed_snapshot_on = %v, want %v (%v)", on, rcsi, err)
		}
	}
	return f
}

// liveTenant provisions a tenant that is NOT suspended and returns its header.
func (f *checkedDropDB) liveTenant(t *testing.T, id uuid.UUID) auth.DropPlanHeader {
	t.Helper()
	if _, err := f.store.ProvisionTenant(t.Context(), auth.ProvisionRequest{TenantID: id, OrgName: "drained-fixtures", Creator: drainedCreator}); err != nil {
		t.Fatalf("provision as runtime: %v", err)
	}
	return f.header(t, id)
}

// suspendedTenant provisions a tenant and suspends it, and returns its header.
func (f *checkedDropDB) suspendedTenant(t *testing.T, id uuid.UUID) auth.DropPlanHeader {
	t.Helper()
	f.provision(t, id)
	h := f.header(t, id)
	if !h.Suspended {
		t.Fatalf("UNMEASURED: the fixture tenant %s is not suspended: %+v", id, h)
	}
	return h
}

func (f *checkedDropDB) header(t *testing.T, id uuid.UUID) auth.DropPlanHeader {
	t.Helper()
	h, err := f.store.DropPlanHeader(t.Context(), id)
	if err != nil || h.DrainFence <= 0 || h.Incarnation <= 0 {
		t.Fatalf("UNMEASURED: drop plan header of %s = %+v, %v", id, h, err)
	}
	return h
}

// suspended reads the flag as the owner, and says whether the row exists.
func (f *checkedDropDB) suspended(t *testing.T, id uuid.UUID) (flag, exists bool) {
	t.Helper()
	err := f.owner.QueryRowContext(t.Context(), "SELECT suspended FROM admin.tenants WHERE tenant_id = "+f.placeholder(), id.String()).Scan(&flag)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return flag, true
}

// recreated drops a tenant, deletes its tombstone and provisions the same id again, so the id names a second
// incarnation. It returns the first incarnation's header and the second's. The replacement is suspended when
// suspend is true. The two must differ in BOTH counters, or the case it is used for proves nothing.
func (f *checkedDropDB) recreated(t *testing.T, id uuid.UUID, suspend bool) (first, second auth.DropPlanHeader) {
	t.Helper()
	ctx := t.Context()
	first = f.suspendedTenant(t, id)
	if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture"}); err != nil {
		t.Fatalf("drop the first incarnation: %v", err)
	}
	if _, err := f.store.DeleteTombstone(ctx, id); err != nil {
		t.Fatalf("delete the tombstone: %v", err)
	}
	if suspend {
		second = f.suspendedTenant(t, id)
	} else {
		second = f.liveTenant(t, id)
	}
	if second.Incarnation == first.Incarnation || second.DrainFence == first.DrainFence {
		t.Fatalf("UNMEASURED: the recreated tenant has incarnation %d and fence %d, the first had %d and %d; a case that needs two incarnations has one",
			second.Incarnation, second.DrainFence, first.Incarnation, first.DrainFence)
	}
	return first, second
}

// seedRun starts an unsettled run for the tenant, as the owner, and reads the unsettled count back so a seed
// that did not take is UNMEASURED and not a zero.
func (f *checkedDropDB) seedRun(t *testing.T, id uuid.UUID) string {
	t.Helper()
	ctx := t.Context()
	tenant := id.String()
	var store interface {
		engine.WorkflowStore
	}
	switch f.dialect {
	case plugin.DialectPostgres:
		store = engine.NewPostgresStore(f.owner).WithTenant(tenant)
	default:
		store = engine.NewMSSQLStore(f.owner).WithTenant(tenant)
	}
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: "drained-fixture", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("UNMEASURED: seed: deploy the definition for %s: %v", id, err)
	}
	run := uuid.NewString()
	if _, _, err := store.StartNewRun(ctx, run, "drained-fixture", 1, json.RawMessage(`{}`), "", tenant, 0); err != nil {
		t.Fatalf("UNMEASURED: seed: start a run for %s: %v", id, err)
	}
	return run
}

// engineStore is the engine's store for the tenant, on the RUNTIME pool: what a guarded cancel runs as.
func (f *checkedDropDB) engineStore(id uuid.UUID) interface {
	engine.WorkflowStore
	engine.GuardedSettleStore
} {
	if f.dialect == plugin.DialectPostgres {
		return engine.NewPostgresStore(f.runtime).WithTenant(id.String())
	}
	return engine.NewMSSQLStore(f.runtime).WithTenant(id.String())
}

// hooked returns a second TenantStore over the runtime pool, so a test that races two parties can give one of
// them hooks without the other seeing them.
func (f *checkedDropDB) hooked(t *testing.T) *auth.TenantStore {
	t.Helper()
	s, err := auth.NewTenantStoreForDialect(f.runtime, string(f.dialect))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// waitBlocked polls the server until some session of THIS database is waiting on a lock, and fails the test
// as UNMEASURED if none is within the bound. The server's own view of the wait is the evidence; a sleep is
// not. Each test database is its own, so any waiter is this test's.
func (f *checkedDropDB) waitBlocked(t *testing.T, what string) {
	t.Helper()
	q := `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`
	if f.dialect == plugin.DialectMSSQL {
		q = `SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id <> 0 AND database_id = DB_ID()`
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		if err := f.owner.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNMEASURED: %s was never observed waiting on a lock", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// heldResume holds a resume of the tenant, written as the statement the store writes and not committed: it
// moves the tenant's fence inside its own transaction and says what it moved it to. commit ends it.
type heldResume struct {
	tx    *sql.Tx
	Fence int64
}

func (f *checkedDropDB) holdResume(t *testing.T, id uuid.UUID) *heldResume {
	t.Helper()
	ctx := t.Context()
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &heldResume{tx: tx}
	t.Cleanup(func() { _ = tx.Rollback() })
	if f.dialect == plugin.DialectPostgres {
		err = tx.QueryRowContext(ctx, `UPDATE admin.tenants SET suspended = false, drain_fence = nextval('admin.tenant_drain_fence_seq') WHERE tenant_id = $1 RETURNING drain_fence`, id.String()).Scan(&h.Fence)
	} else {
		err = tx.QueryRowContext(ctx, `DECLARE @f bigint = NEXT VALUE FOR admin.tenant_drain_fence_seq;
DECLARE @out TABLE (drain_fence bigint NOT NULL);
UPDATE admin.tenants SET suspended = 0, drain_fence = @f OUTPUT INSERTED.drain_fence INTO @out WHERE tenant_id = @p1;
SELECT drain_fence FROM @out;`, id.String()).Scan(&h.Fence)
	}
	if err != nil {
		t.Fatalf("UNMEASURED: hold a resume: %v", err)
	}
	return h
}

func (h *heldResume) commit(t *testing.T) {
	t.Helper()
	if err := h.tx.Commit(); err != nil {
		t.Fatalf("commit the held resume: %v", err)
	}
}

// result is one call's outcome, delivered on a channel.
type drainedResult struct {
	fence auth.TenantFence
	drop  auth.DropResult
	err   error
}

func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(60 * time.Second):
		t.Fatalf("UNMEASURED: %s never returned", what)
		panic("unreachable")
	}
}

func i64(v int64) *int64 { return &v }

func future() time.Time { return time.Now().Add(time.Hour) }
func past() time.Time   { return time.Now().Add(-time.Hour) }

func (f *checkedDropDB) suspendDrained(ctx context.Context, s *auth.TenantStore, id uuid.UUID, creator string, notAfter time.Time, fence *int64, inc int64) (auth.TenantFence, error) {
	return s.SuspendDrained(ctx, auth.DrainedSuspendRequest{TenantID: id, OnlyCreator: creator, NotAfter: notAfter, Fence: fence, Incarnation: inc})
}

func (f *checkedDropDB) dropDrained(ctx context.Context, s *auth.TenantStore, id uuid.UUID, creator string, notAfter time.Time, fence *int64, inc int64) (auth.DropResult, error) {
	return s.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture", OnlyCreator: creator, NotAfter: &notAfter, Fence: fence, Incarnation: &inc})
}

// isIncarnationMoved reports whether err is an *IncarnationMovedError for the requested incarnation.
func isIncarnationMoved(err error, requested int64) bool {
	var moved *auth.IncarnationMovedError
	return errors.As(err, &moved) && moved.Requested == requested
}

// ownerConn returns a connection of the owner pool carrying the tenant's session context where the dialect
// needs one: SQL Server's security policy keys on it and grants the owner no exemption, so a raw read of a
// tenant-scoped table without it sees no row.
func (f *checkedDropDB) ownerConn(t *testing.T, tenant uuid.UUID) *sql.Conn {
	t.Helper()
	c, err := f.owner.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if f.dialect == plugin.DialectMSSQL {
		if _, err := c.ExecContext(t.Context(), `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenant.String()); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// runState reads a run's status and its cancellation flag as the owner.
func (f *checkedDropDB) runState(t *testing.T, tenant uuid.UUID, run string) (status string, cancelRequested bool) {
	t.Helper()
	c := f.ownerConn(t, tenant)
	q, args := `SELECT status, cancellation_requested FROM workflow_leases WHERE id = $1 AND tenant_id = $2`, []any{run, tenant.String()}
	if f.dialect == plugin.DialectMSSQL {
		q = `SELECT status, cancellation_requested FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`
	}
	if err := c.QueryRowContext(t.Context(), q, args...).Scan(&status, &cancelRequested); err != nil {
		t.Fatalf("UNMEASURED: read run %s back: %v", run, err)
	}
	return status, cancelRequested
}

// settleRun puts a seeded run in a terminal status, so the tenant has a run and no UNSETTLED one.
func (f *checkedDropDB) settleRun(t *testing.T, tenant uuid.UUID, run string) {
	t.Helper()
	f.setRunStatus(t, f.ownerConn(t, tenant), tenant, run, "done")
	if status, _ := f.runState(t, tenant, run); status != "done" {
		t.Fatalf("UNMEASURED: the run reads back as %q, not done", status)
	}
}

// setRunStatus writes a run's status on db (a connection or a transaction).
func (f *checkedDropDB) setRunStatus(t *testing.T, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, tenant uuid.UUID, run, status string) {
	t.Helper()
	q := `UPDATE workflow_leases SET status = $2 WHERE id = $1 AND tenant_id = $3`
	if f.dialect == plugin.DialectMSSQL {
		q = `UPDATE workflow_instances SET status = @p2 WHERE id = @p1 AND tenant_id = @p3`
	}
	if _, err := db.ExecContext(t.Context(), q, run, status, tenant.String()); err != nil {
		t.Fatalf("UNMEASURED: set run %s to %s: %v", run, status, err)
	}
}

// gate is a test hook that says it was reached and waits to be released.
type gate struct {
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGate() *gate { return &gate{reached: make(chan struct{}), release: make(chan struct{})} }

func (g *gate) hook() func() {
	return func() {
		g.once.Do(func() { close(g.reached) })
		<-g.release
	}
}

func (g *gate) waitReached(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(60 * time.Second):
		t.Fatal("UNMEASURED: the hook was never reached")
	}
}

func (g *gate) open() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

// dbClock reads the database's clock as the owner.
func (f *checkedDropDB) dbClock(t *testing.T) time.Time {
	t.Helper()
	q := `SELECT clock_timestamp()`
	if f.dialect == plugin.DialectMSSQL {
		q = `SELECT SYSUTCDATETIME()`
	}
	var now time.Time
	if err := f.owner.QueryRowContext(t.Context(), q).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now.UTC()
}
