package engine

// cleat#4553 (SQL Server, producers, part two): the rig the producer-trigger tests share.
//
// WHICH CONNECTION DOES WHAT. A row-level security policy filters every connection that carries no tenant context, the database's owner and `sa` included, so a read "through admin"
// of a tenant table sees nothing and a zero read there means nothing. Every assertion read therefore goes through rig.observe(tenant), `sa` pinned to one tenant, and every producer
// call goes through the NON-sa login, because the trigger runs as the caller and the grants on the feed tables are only exercised by a principal that is not the owner.
//
//	rig.admin        sa, no tenant context   logins, users, sys.* and DMVs, change_feed_meta, EXEC admin.change_feed_enable/_disable. Never a tenant table.
//	rig.observe(t)   sa pinned to tenant t   every assertion read; setup writes such as a backdate.
//	rig.app          the non-sa login        the store (OpenStore on its DSN); rig.appConn(t) for a raw transaction; EXEC admin.drop_tenant.

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// mssqlFeedProducerPassword is the fixed password of the throwaway login the rig creates. A fixed value is what makes the login's creation idempotent across an interrupted run: a login
// left behind by a killed process keeps the password it had, so a random per-run one would lock every later run out. The login exists only on the CLEAT_TEST_MSSQL server.
const mssqlFeedProducerPassword = "Cleat-feed-producer-1!" //nolint:gosec // G101: a fixed login for a throwaway test database

type mssqlFeedRig struct {
	t       *testing.T // the test failures are attributed to; a test reassigns it to its subtest
	root    *testing.T // the test that built the rig; every cleanup and every cached resource belongs to it, so a subtest ending cannot close what the next subtest reuses
	ctx     context.Context
	admin   *sql.DB
	app     *sql.DB
	appDSN  string
	login   string
	dbName  string
	tenantA string
	tenantB string

	mu     sync.Mutex
	stores map[string]*MSSQLStore
	obs    map[string]*sql.Conn
	// held: runs a claim swept past while looking for another run. Same-instant runs have no defined claim order, and claimSpecific discards what it passes, so a later claim of one of them would find the queue empty.
	held map[string]*WorkflowInstance
}

type mssqlFeedRigOpt func(*mssqlFeedRig, *rigConfig)

type rigConfig struct{ rcsi bool }

// withRCSI turns READ_COMMITTED_SNAPSHOT on before any pool or store is opened.
func withRCSI() mssqlFeedRigOpt { return func(_ *mssqlFeedRig, c *rigConfig) { c.rcsi = true } }

// mssqlFeedProducerRig builds a private database with the full schema (031 included), a non-sa login in cleat_app_role, and the pools.
func mssqlFeedProducerRig(t *testing.T, suffix string, opts ...mssqlFeedRigOpt) *mssqlFeedRig {
	t.Helper()
	admin, adminDSN := mssqlFeedDB(t, suffix)
	rig := &mssqlFeedRig{
		t: t, root: t, ctx: context.Background(), admin: admin,
		login:   "cleat_4553_fp_" + suffix,
		tenantA: "aaaaaaaa-0000-4000-8000-000000000001",
		tenantB: "bbbbbbbb-0000-4000-8000-000000000002",
		stores:  map[string]*MSSQLStore{},
		obs:     map[string]*sql.Conn{},
	}
	var cfg rigConfig
	for _, o := range opts {
		o(rig, &cfg)
	}
	if err := admin.QueryRowContext(rig.ctx, `SELECT DB_NAME()`).Scan(&rig.dbName); err != nil {
		t.Fatalf("read the database name: %v", err)
	}
	if cfg.rcsi {
		c, err := admin.Conn(rig.ctx)
		if err != nil {
			t.Fatalf("open a connection for ALTER DATABASE: %v", err)
		}
		if _, err := c.ExecContext(rig.ctx, `ALTER DATABASE CURRENT SET READ_COMMITTED_SNAPSHOT ON WITH ROLLBACK IMMEDIATE`); err != nil {
			_ = c.Close()
			t.Fatalf("enable read committed snapshot: %v", err)
		}
		_ = c.Close()
		admin.SetMaxIdleConns(0)
		admin.SetMaxIdleConns(2)
		var on bool
		if err := admin.QueryRowContext(rig.ctx, `SELECT is_read_committed_snapshot_on FROM sys.databases WHERE name = DB_NAME()`).Scan(&on); err != nil || !on {
			t.Fatalf("PRECONDITION FAILED: read committed snapshot is %v (err %v), want on", on, err)
		}
	}

	// The login is server-wide and the test may have been killed before cleanup, so creation is idempotent and the password is reset on the branch where it already exists.
	for _, stmt := range []string{
		fmt.Sprintf(`IF SUSER_ID(N'%[1]s') IS NULL CREATE LOGIN [%[1]s] WITH PASSWORD = N'%[2]s', CHECK_POLICY = OFF
			ELSE ALTER LOGIN [%[1]s] WITH PASSWORD = N'%[2]s'`, rig.login, mssqlFeedProducerPassword),
		fmt.Sprintf(`IF DATABASE_PRINCIPAL_ID(N'%[1]s') IS NULL CREATE USER [%[1]s] FOR LOGIN [%[1]s]`, rig.login),
		fmt.Sprintf(`ALTER ROLE cleat_app_role ADD MEMBER [%s]`, rig.login),
	} {
		if _, err := admin.ExecContext(rig.ctx, stmt); err != nil {
			t.Fatalf("provision the producer login: %v\n%s", err, stmt)
		}
	}
	t.Cleanup(func() {
		// The database is dropped by mssqlFeedScratchDB's cleanup, after this one; the login is the part that outlives it.
		raw := admin
		// Sessions of the just-closed pools can linger server-side and block DROP LOGIN (Msg 15434): end them first.
		_, _ = raw.ExecContext(context.Background(), fmt.Sprintf(`DECLARE @k nvarchar(max) = N''; SELECT @k = @k + N'KILL ' + CONVERT(nvarchar(10), session_id) + N';' FROM sys.dm_exec_sessions WHERE login_name = N'%s' AND session_id <> @@SPID; EXEC (@k)`, rig.login))
		if _, err := raw.ExecContext(context.Background(), fmt.Sprintf(`IF SUSER_ID(N'%[1]s') IS NOT NULL DROP LOGIN [%[1]s]`, rig.login)); err != nil {
			// Msg 15434 while a session of the just-closed pool lingers; the next run recreates the login idempotently, so this leaves a server login behind and nothing worse.
			t.Logf("could not drop login %s (left behind on the test server): %v", rig.login, err)
		}
	})

	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse the admin DSN: %v", err)
	}
	u.User = url.UserPassword(rig.login, mssqlFeedProducerPassword)
	rig.appDSN = u.String()
	rig.app, err = sql.Open("sqlserver", rig.appDSN)
	if err != nil {
		t.Fatalf("open the app pool: %v", err)
	}
	t.Cleanup(func() { _ = rig.app.Close() })
	if err := rig.app.PingContext(rig.ctx); err != nil {
		t.Fatalf("the producer login cannot connect: %v", err)
	}
	for _, tenant := range []string{rig.tenantA, rig.tenantB} {
		if _, err := admin.ExecContext(rig.ctx,
			`IF NOT EXISTS (SELECT 1 FROM admin.tenants WHERE tenant_id = @p1) INSERT INTO admin.tenants (tenant_id, name) VALUES (@p1, @p2)`,
			tenant, "feed-"+tenant[:8]); err != nil {
			t.Fatalf("register tenant %s: %v", tenant, err)
		}
	}
	return rig
}

// storeFor opens (once) the app-login store for a tenant.
func (r *mssqlFeedRig) storeFor(tenant string) *MSSQLStore {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.stores[tenant]; ok {
		return s
	}
	ws, closer, err := NewMSSQLStoreFactory(r.appDSN).OpenStore(r.ctx, tenant, "default")
	if err != nil {
		r.t.Fatalf("OpenStore for %s as the app login: %v", tenant, err)
	}
	r.root.Cleanup(func() { _ = closer.Close() })
	s, ok := ws.(*MSSQLStore)
	if !ok {
		r.t.Fatalf("OpenStore returned %T, want *MSSQLStore", ws)
	}
	r.stores[tenant] = s
	return s
}

// observe is `sa` pinned to one tenant, one connection per tenant for the life of the test.
func (r *mssqlFeedRig) observe(tenant string) *sql.Conn {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.obs[tenant]; ok {
		return c
	}
	c := mssqlFeedConn(r.root, r.admin, tenant)
	r.obs[tenant] = c
	return c
}

// appConn is the app login pinned to one tenant, for a raw transaction.
func (r *mssqlFeedRig) appConn(tenant string) *sql.Conn {
	r.t.Helper()
	return mssqlFeedConn(r.t, r.app, tenant)
}

func (r *mssqlFeedRig) enable() string  { r.t.Helper(); return mssqlFeedEnable(r.t, r.admin) }
func (r *mssqlFeedRig) disable() string { r.t.Helper(); return mssqlFeedDisable(r.t, r.admin) }

func (r *mssqlFeedRig) deployDef(tenant, name string) {
	r.t.Helper()
	if err := r.storeFor(tenant).DeployWorkflowDef(r.ctx, &WorkflowDef{
		Name: name, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		r.t.Fatalf("deploy %s: %v", name, err)
	}
}

func (r *mssqlFeedRig) startRun(tenant, runID, def string) {
	r.t.Helper()
	if _, _, err := r.storeFor(tenant).StartNewRun(r.ctx, runID, def, 1, []byte(`{}`), "", tenant, 0); err != nil {
		r.t.Fatalf("start run %s: %v", runID, err)
	}
}

func (r *mssqlFeedRig) claim(tenant, runID, worker string) *WorkflowInstance {
	r.t.Helper()
	key := tenant + "/" + worker + "/" + runID
	r.mu.Lock()
	if wf, ok := r.held[key]; ok {
		delete(r.held, key)
		r.mu.Unlock()
		return wf
	}
	r.mu.Unlock()
	store := r.storeFor(tenant)
	const maxClaims = 50
	for i := 0; i < maxClaims; i++ {
		wf, err := store.ClaimWorkflow(r.ctx, worker)
		if err != nil {
			r.t.Fatalf("claim %s: %v", runID, err)
		}
		if wf == nil {
			r.t.Fatalf("claim %s: the queue went empty after %d claim(s) without offering it -- it is not claimable (status, next_wake_at, tenant or assigned_to)", runID, i)
		}
		if wf.ID == runID {
			return wf
		}
		r.mu.Lock()
		if r.held == nil {
			r.held = map[string]*WorkflowInstance{}
		}
		r.held[tenant+"/"+worker+"/"+wf.ID] = wf
		r.mu.Unlock()
	}
	r.t.Fatalf("claim %s: claimed %d other runs without reaching it", runID, maxClaims)
	return nil
}

// runStatus and runState read the run's own row through an observer.
func (r *mssqlFeedRig) runStatus(conn *sql.Conn, runID string) string {
	r.t.Helper()
	var s string
	if err := conn.QueryRowContext(r.ctx, `SELECT status FROM dbo.workflow_instances WHERE id = @p1`, runID).Scan(&s); err != nil {
		r.t.Fatalf("PRECONDITION FAILED: the observer cannot read run %s: %v", runID, err)
	}
	return s
}

func (r *mssqlFeedRig) runState(conn *sql.Conn, runID string) string {
	r.t.Helper()
	var s sql.NullString
	if err := conn.QueryRowContext(r.ctx, `SELECT query_state FROM dbo.workflow_instances WHERE id = @p1`, runID).Scan(&s); err != nil {
		r.t.Fatalf("PRECONDITION FAILED: the observer cannot read run %s: %v", runID, err)
	}
	return s.String
}

// count counts feed rows through an observer.
func (r *mssqlFeedRig) count(conn *sql.Conn, runID string) int {
	r.t.Helper()
	var n int
	if err := conn.QueryRowContext(r.ctx, `SELECT count(*) FROM dbo.workflow_changes WHERE run_id = @p1`, runID).Scan(&n); err != nil {
		r.t.Fatalf("count feed rows for %s: %v", runID, err)
	}
	return n
}

// countAll counts every row of one feed table through an observer.
func (r *mssqlFeedRig) countAll(conn *sql.Conn, table string) int {
	r.t.Helper()
	return mssqlFeedCount(r.t, conn, table)
}

// mssqlFeedFullRow is a feed row with every column a producer writes.
type mssqlFeedFullRow struct {
	Tenant       string
	DefName      string
	RunID        string
	ChangeSeq    int64
	StateVersion int64
	Status       sql.NullString
	Kind         string
	RunCreatedAt sql.NullTime
	State        sql.NullString
}

// fullRows returns one run's feed rows in pos order, through an observer.
func (r *mssqlFeedRig) fullRows(conn *sql.Conn, runID string) []mssqlFeedFullRow {
	r.t.Helper()
	rows, err := conn.QueryContext(r.ctx, `
		SELECT CONVERT(nvarchar(36), tenant_id), def_name, run_id, change_seq, state_version, status, kind, run_created_at, state
		FROM dbo.workflow_changes WHERE run_id = @p1 ORDER BY pos`, runID)
	if err != nil {
		r.t.Fatalf("read feed rows for %s: %v", runID, err)
	}
	defer rows.Close()
	var out []mssqlFeedFullRow
	for rows.Next() {
		var x mssqlFeedFullRow
		if err := rows.Scan(&x.Tenant, &x.DefName, &x.RunID, &x.ChangeSeq, &x.StateVersion, &x.Status, &x.Kind, &x.RunCreatedAt, &x.State); err != nil {
			r.t.Fatalf("scan a feed row: %v", err)
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read feed rows for %s: %v", runID, err)
	}
	return out
}

// assertContiguous fails unless the rows' change_seq is 1..n in pos order.
func (r *mssqlFeedRig) assertContiguous(runID string, rows []mssqlFeedFullRow) {
	r.t.Helper()
	for i, x := range rows {
		if x.ChangeSeq != int64(i+1) {
			r.t.Fatalf("run %s: row %d has change_seq %d, want %d (rows in pos order: %+v)", runID, i, x.ChangeSeq, i+1, rows)
		}
	}
}

// expectDelta runs fn and asserts it added exactly want feed rows to runID, returning the new last row (if any).
func (r *mssqlFeedRig) expectDelta(conn *sql.Conn, what, runID string, want int, fn func() error) *mssqlFeedFullRow {
	r.t.Helper()
	before := r.count(conn, runID)
	if err := fn(); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
	rows := r.fullRows(conn, runID)
	if got := len(rows) - before; got != want {
		r.t.Fatalf("%s added %d feed row(s) to %s, want %d: %+v", what, got, runID, want, rows)
	}
	r.assertContiguous(runID, rows)
	if len(rows) == 0 {
		return nil
	}
	return &rows[len(rows)-1]
}

// spid returns the session id of conn.
func mssqlFeedSpid(t *testing.T, conn *sql.Conn) int {
	t.Helper()
	var n int
	if err := conn.QueryRowContext(context.Background(), `SELECT @@SPID`).Scan(&n); err != nil {
		t.Fatalf("read @@SPID: %v", err)
	}
	return n
}

// mssqlFeedWait polls cond until it holds or d expires; on expiry it says what it was waiting for.
func mssqlFeedWait(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", d, what)
}

// mssqlFeedTrimSQL is for failure messages.
func mssqlFeedTrimSQL(s string) string { return strings.Join(strings.Fields(s), " ") }
