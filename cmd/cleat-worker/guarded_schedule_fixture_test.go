package main

// The fixture behind the cleat#3552 S5e-2 guarded schedule route tests (a_guarded_schedule_*_test.go).
//
// WHICH ROLE EACH CONNECTION IS, because every claim these tests make depends on it:
//
//   - owner: the scratch database's creator. It seeds schedules, reads their state back, recreates a tenant's
//     row and drops the lock routine. Nothing it does is evidence about the guarded routes.
//   - app: the worker's runtime login (cleat_app on PostgreSQL; on SQL Server a login whose only role is
//     cleat_app_role). The core factory, the plugin pool, the auth.TenantStore that resolves keys and the
//     guarded writes all run as it. The premise is checked rather than assumed (guardedScratch).
//
// Schedules are seeded by the owner and READ BACK by the owner, so "unchanged" after a refusal is a
// comparison of two real readings, and a seed that does not read back fails the test as UNMEASURED.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/scheduler"
)

// requireGuardedScheduleDialect skips the dialect's subtest when its DSN is unset. It is called at the dialect
// level, so a skip is named `.../postgres` or `.../mssql` and never a case below it (scripts/skip-ledger.d).
func requireGuardedScheduleDialect(t *testing.T, d testutil.Dialect) {
	t.Helper()
	switch d {
	case testutil.DialectPostgres:
		if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
			t.Skip("set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB for the PostgreSQL guarded schedule test")
		}
	case testutil.DialectMSSQL:
		if os.Getenv("CLEAT_TEST_MSSQL") == "" {
			t.Skip("set CLEAT_TEST_MSSQL for the SQL Server guarded schedule test")
		}
	case testutil.DialectMySQL:
		if os.Getenv("CLEAT_TEST_MYSQL") == "" {
			t.Skip("set CLEAT_TEST_MYSQL for the MySQL guarded schedule test")
		}
	}
}

var guardedScheduleDialects = []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMSSQL}

// driverFlag is the --driver flag's value for a dialect, which is what guardedLockVerdicts takes.
func driverFlag(d testutil.Dialect) string { return string(d) }

// ---------------------------------------------------------------------------
// one scratch database, the runtime login on it, and the scheduler's tables
// ---------------------------------------------------------------------------

type guardedScratch struct {
	dialect testutil.Dialect
	owner   *sql.DB
	app     *sql.DB
	// appDSN opens another pool as the same login on the same database (the default configuration's plugin
	// pool is exactly that), through appDriver.
	appDSN    string
	appDriver string
	factory   engine.StoreFactory
	// store is the runtime store the worker opens for the default tenant, what main.go hands guardedLockVerdicts.
	store engine.WorkflowStore
}

func newGuardedScratch(t *testing.T, dialect testutil.Dialect) *guardedScratch {
	t.Helper()
	requireGuardedScheduleDialect(t, dialect)
	ctx := context.Background()
	owner := testutil.ScratchDatabase(t, dialect, "s5e2_guarded")
	// Owner setup: the scheduler's shipped migrations.
	p := scheduler.New().(*scheduler.Plugin)
	if err := plugin.RunMigrations(ctx, owner, plugin.Dialect(dialect), nil, []*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
		t.Fatal(err)
	}
	g := &guardedScratch{dialect: dialect, owner: owner}
	if dialect == testutil.DialectPostgres {
		var dbName string
		if err := owner.QueryRow("SELECT current_database()").Scan(&dbName); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(testutil.PostgresTestDSN())
		if err != nil {
			t.Fatal(err)
		}
		u.Path, u.RawPath = "/"+dbName, ""
		// Owner setup: enable the shipped app role's login in this test cluster.
		g.appDSN, g.appDriver = pgAppRoleDSN(t, owner, u.String()), "postgres"
		app, err := sql.Open(g.appDriver, g.appDSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		var restricted bool
		if err := app.QueryRow(`SELECT current_database() = $1 AND current_user = 'cleat_app' AND NOT rolsuper AND NOT rolbypassrls
			FROM pg_roles WHERE rolname = current_user`, dbName).Scan(&restricted); err != nil || !restricted {
			t.Fatalf("UNMEASURED: expected restricted cleat_app on %s, got %t, %v", dbName, restricted, err)
		}
		g.app = app
		g.factory = engine.NewPostgresStoreFactory(app, "public")
		g.store = engine.NewPostgresStore(app)
	} else {
		u := mssqlDatabaseURL(t, owner)
		mssqlAppLoginURL(t, owner, u, false)
		g.appDSN, g.appDriver = u.String(), "sqlserver"
		app, err := sql.Open(g.appDriver, g.appDSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		var restricted bool
		if err := app.QueryRow(`SELECT CAST(CASE WHEN DB_NAME() = @p1 AND ORIGINAL_LOGIN() = @p2 AND USER_NAME() = @p2
			AND IS_ROLEMEMBER('cleat_app_role') = 1
			AND NOT EXISTS (SELECT 1 FROM sys.user_token WHERE type = 'DATABASE ROLE' AND name NOT IN ('public', 'cleat_app_role'))
			AND NOT EXISTS (SELECT 1 FROM sys.login_token WHERE type = 'SERVER ROLE' AND name <> 'public')
			THEN 1 ELSE 0 END AS bit)`, u.Query().Get("database"), u.User.Username()).Scan(&restricted); err != nil || !restricted {
			t.Fatalf("UNMEASURED: expected only cleat_app_role on %s, got %t, %v", u.Query().Get("database"), restricted, err)
		}
		g.app = app
		f := engine.NewMSSQLStoreFactory(g.appDSN)
		t.Cleanup(func() { f.Close() })
		g.factory = f
		g.store = engine.NewMSSQLStore(app)
	}
	return g
}

// openPool opens another pool on the runtime login's DSN: a second *sql.DB on the same database.
func (g *guardedScratch) openPool(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open(g.appDriver, g.appDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// ph is the dialect's n-th placeholder.
func (g *guardedScratch) ph(n int) string {
	if g.dialect == testutil.DialectMSSQL {
		return "@p" + strconv.Itoa(n)
	}
	return "$" + strconv.Itoa(n)
}

// ownerConn is a connection of the owner pool carrying tenant's session context: SQL Server's security policy
// keys on it and grants the owner no exemption, so a raw read without it sees no row.
func (g *guardedScratch) ownerConn(t *testing.T, tenant uuid.UUID) (*sql.Conn, func()) {
	t.Helper()
	c, err := g.owner.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if g.dialect == testutil.DialectMSSQL {
		if _, err := c.ExecContext(context.Background(), `EXEC sp_set_session_context @key=N'tenant_id', @value=@p1`, tenant.String()); err != nil {
			c.Close()
			t.Fatal(err)
		}
	}
	return c, func() { c.Close() }
}

func (g *guardedScratch) ownerExec(t *testing.T, tenant uuid.UUID, query string, args ...any) {
	t.Helper()
	c, done := g.ownerConn(t, tenant)
	defer done()
	if _, err := c.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("UNMEASURED: owner statement %q: %v", firstLineOf(query), err)
	}
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// seedTenantRow inserts a tenant row as the owner (a tenant with no key), for the cases that need only the lock's row.
func (g *guardedScratch) seedTenantRow(t *testing.T, tenant uuid.UUID) {
	t.Helper()
	g.ownerExec(t, tenant, `INSERT INTO admin.tenants (tenant_id, name) VALUES (`+g.ph(1)+`, `+g.ph(2)+`)`, tenant.String(), tenant.String())
}

// coreSchedule is the core schedule's state, read as the owner. disabled=true is disabled_at set.
func (g *guardedScratch) coreSchedule(t *testing.T, tenant uuid.UUID, name string) (disabled, found bool) {
	t.Helper()
	c, done := g.ownerConn(t, tenant)
	defer done()
	q := `SELECT CASE WHEN disabled_at IS NULL THEN 0 ELSE 1 END FROM workflow_schedules WHERE tenant_id = ` + g.ph(1) + ` AND name = ` + g.ph(2)
	var n int
	err := c.QueryRowContext(context.Background(), q, tenant.String(), name).Scan(&n)
	if err == sql.ErrNoRows {
		return false, false
	}
	if err != nil {
		t.Fatalf("UNMEASURED: read core schedule %s: %v", name, err)
	}
	return n == 1, true
}

// seedCoreSchedule inserts a core schedule as the owner, in the given state, and fails as UNMEASURED unless it reads back so.
func (g *guardedScratch) seedCoreSchedule(t *testing.T, tenant uuid.UUID, name string, disabled bool) {
	t.Helper()
	at := "NULL"
	if disabled {
		at = "now()"
		if g.dialect == testutil.DialectMSSQL {
			at = "SYSUTCDATETIME()"
		}
	}
	g.ownerExec(t, tenant, `INSERT INTO workflow_schedules (tenant_id, name, def_name, cron_expression, disabled_at)
		VALUES (`+g.ph(1)+`, `+g.ph(2)+`, 'fixture', '0 3 * * *', `+at+`)`, tenant.String(), name)
	if got, ok := g.coreSchedule(t, tenant, name); !ok || got != disabled {
		t.Fatalf("UNMEASURED: seed core schedule %s reads back disabled=%t found=%t, want disabled=%t", name, got, ok, disabled)
	}
}

// pluginSchedule is the plugin schedule's `enabled`, read as the owner.
func (g *guardedScratch) pluginSchedule(t *testing.T, tenant, id uuid.UUID) (enabled, found bool) {
	t.Helper()
	c, done := g.ownerConn(t, tenant)
	defer done()
	var n int
	q := `SELECT CASE WHEN enabled THEN 1 ELSE 0 END FROM schedules WHERE tenant_id = ` + g.ph(1) + ` AND id = ` + g.ph(2)
	if g.dialect == testutil.DialectMSSQL {
		q = `SELECT CAST(enabled AS int) FROM schedules WHERE tenant_id = ` + g.ph(1) + ` AND id = ` + g.ph(2)
	}
	err := c.QueryRowContext(context.Background(), q, tenant.String(), id.String()).Scan(&n)
	if err == sql.ErrNoRows {
		return false, false
	}
	if err != nil {
		t.Fatalf("UNMEASURED: read plugin schedule %s: %v", id, err)
	}
	return n == 1, true
}

func (g *guardedScratch) seedPluginSchedule(t *testing.T, tenant, id uuid.UUID, enabled bool) {
	t.Helper()
	en := map[bool]string{true: "true", false: "false"}[enabled]
	if g.dialect == testutil.DialectMSSQL {
		en = map[bool]string{true: "1", false: "0"}[enabled]
	}
	g.ownerExec(t, tenant, `INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, enabled)
		VALUES (`+g.ph(1)+`, `+g.ph(2)+`, 'fixture', '0 3 * * *', 'fixture', `+en+`)`, tenant.String(), id.String())
	if got, ok := g.pluginSchedule(t, tenant, id); !ok || got != enabled {
		t.Fatalf("UNMEASURED: seed plugin schedule %s reads back enabled=%t found=%t, want enabled=%t", id, got, ok, enabled)
	}
}

// incarnation reads the incarnation the tenant's row holds, as the owner.
func (g *guardedScratch) incarnation(t *testing.T, tenant uuid.UUID) int64 {
	t.Helper()
	var n int64
	if err := g.owner.QueryRow(`SELECT incarnation FROM admin.tenants WHERE tenant_id = `+g.ph(1), tenant.String()).Scan(&n); err != nil || n <= 0 {
		t.Fatalf("UNMEASURED: incarnation of %s = %d, %v", tenant, n, err)
	}
	return n
}

// dropLockRoutine removes admin.lock_tenant_incarnation from this database, as the owner, after registering the
// restore: the database is a scratch one and goes with the test, but a test that is later pointed at a persistent
// one must not leave a shipped routine dropped (the engine package's guard, a_test_that_drops_a_migrated_object_
// restores_it_test.go, asks the same of every test there).
func (g *guardedScratch) dropLockRoutine(t *testing.T) {
	t.Helper()
	dir := map[testutil.Dialect]string{testutil.DialectPostgres: "postgres", testutil.DialectMSSQL: "mssql"}[g.dialect]
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", dir, "*_a_lock_tenant_incarnation.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("UNMEASURED: found %d migration file(s) that create admin.lock_tenant_incarnation (%v)", len(files), err)
	}
	src, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, batch := range regexp.MustCompile(`(?m)^GO[ \t]*$`).Split(string(src), -1) {
			if strings.TrimSpace(batch) == "" {
				continue
			}
			if _, err := g.owner.Exec(batch); err != nil {
				t.Errorf("restoring admin.lock_tenant_incarnation: %v", err)
				return
			}
		}
	})
	q := `DROP FUNCTION admin.lock_tenant_incarnation()`
	if g.dialect == testutil.DialectMSSQL {
		q = `DROP PROCEDURE admin.lock_tenant_incarnation`
	}
	if _, err := g.owner.Exec(q); err != nil {
		t.Fatalf("UNMEASURED: drop the lock routine: %v", err)
	}
}

// ---------------------------------------------------------------------------
// counting decorators
// ---------------------------------------------------------------------------

// scheduleCalls counts the schedule writes that reached a store.
type scheduleCalls struct {
	guarded   atomic.Int64
	unguarded atomic.Int64
}

func (c *scheduleCalls) total() int64 { return c.guarded.Load() + c.unguarded.Load() }

// countingScheduleStore counts SetScheduleEnabledGuarded and SetScheduleEnabled and forwards both. It is a
// store the worker cannot mistake for the engine's own, so the verdict's `implements` test sees it.
type countingScheduleStore struct {
	engine.WorkflowStore
	c *scheduleCalls
}

func (s *countingScheduleStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	s.c.unguarded.Add(1)
	return s.WorkflowStore.SetScheduleEnabled(ctx, name, enabled)
}

func (s *countingScheduleStore) SetScheduleEnabledGuarded(ctx context.Context, name string, enabled bool, inc int64) error {
	s.c.guarded.Add(1)
	gs, ok := s.WorkflowStore.(engine.GuardedScheduleStore)
	if !ok {
		return fmt.Errorf("%T does not implement engine.GuardedScheduleStore", s.WorkflowStore)
	}
	return gs.SetScheduleEnabledGuarded(ctx, name, enabled, inc)
}

// countingFactory wraps every store its inner factory opens.
type countingFactory struct {
	engine.StoreFactory
	c *scheduleCalls
}

func (f countingFactory) OpenStore(ctx context.Context, tenantID string, queues ...string) (engine.WorkflowStore, io.Closer, error) {
	st, closer, err := f.StoreFactory.OpenStore(ctx, tenantID, queues...)
	if err != nil {
		return nil, nil, err
	}
	return &countingScheduleStore{WorkflowStore: st, c: f.c}, closer, nil
}

// countingPluginDB counts the transactions a plugin route opens and every statement it runs.
type countingPluginDB struct {
	plugin.PluginDB
	begins atomic.Int64
	stmts  atomic.Int64
}

func (d *countingPluginDB) Begin(ctx context.Context) (plugin.PluginTx, error) {
	d.begins.Add(1)
	tx, err := d.PluginDB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &countingPluginTx{PluginTx: tx, d: d}, nil
}

func (d *countingPluginDB) Exec(ctx context.Context, q string, args ...any) (int64, error) {
	d.stmts.Add(1)
	return d.PluginDB.Exec(ctx, q, args...)
}

func (d *countingPluginDB) Query(ctx context.Context, q string, args ...any) (plugin.Rows, error) {
	d.stmts.Add(1)
	return d.PluginDB.Query(ctx, q, args...)
}

func (d *countingPluginDB) QueryRow(ctx context.Context, q string, args ...any) plugin.RowScanner {
	d.stmts.Add(1)
	return d.PluginDB.QueryRow(ctx, q, args...)
}

type countingPluginTx struct {
	plugin.PluginTx
	d *countingPluginDB
}

func (x *countingPluginTx) Exec(ctx context.Context, q string, args ...any) (int64, error) {
	x.d.stmts.Add(1)
	return x.PluginTx.Exec(ctx, q, args...)
}

func (x *countingPluginTx) Query(ctx context.Context, q string, args ...any) (plugin.Rows, error) {
	x.d.stmts.Add(1)
	return x.PluginTx.Query(ctx, q, args...)
}

func (x *countingPluginTx) QueryRow(ctx context.Context, q string, args ...any) plugin.RowScanner {
	x.d.stmts.Add(1)
	return x.PluginTx.QueryRow(ctx, q, args...)
}

// ---------------------------------------------------------------------------
// the worker: both routes behind the real auth chain
// ---------------------------------------------------------------------------

// guardedWorker serves the core route and the plugin's from one mux, behind the chain main.go composes, with
// the real auth.TenantStore resolving keys, as the runtime login.
type guardedWorker struct {
	*guardedScratch
	t     *testing.T
	ts    *auth.TenantStore
	calls *scheduleCalls
	pdb   *countingPluginDB
	mux   *http.ServeMux
	held  *heldChain
	org   string
	// the verdicts the worker was started with.
	core, plugin bool
}

// newGuardedWorker starts a worker on g. pluginPool is the plugin runtime pool: nil means no separate pool
// (--max-plugin-connections 0), so the plugin uses g.app itself, exactly as getPluginDB falls back. The two
// verdicts are guardedLockVerdicts' own, from the inputs main.go passes it.
func newGuardedWorker(t *testing.T, g *guardedScratch, pluginPool *sql.DB) *guardedWorker {
	t.Helper()
	core, plug := guardedLockVerdicts(context.Background(), guardedVerdictInputs{
		Driver: driverFlag(g.dialect), Store: g.store, DB: g.app, PluginDB: pluginPool,
	})
	return newGuardedWorkerWithVerdicts(t, g, pluginPool, core, plug)
}

func newGuardedWorkerWithVerdicts(t *testing.T, g *guardedScratch, pluginPool *sql.DB, core, plug bool) *guardedWorker {
	t.Helper()
	ts, err := auth.NewTenantStoreForDialect(g.app, string(g.dialect))
	if err != nil {
		t.Fatal(err)
	}
	w := &guardedWorker{guardedScratch: g, t: t, ts: ts, calls: new(scheduleCalls), org: "s5e2-" + uuid.NewString(), core: core, plugin: plug}
	api := &apiServer{
		factory:              countingFactory{StoreFactory: g.factory, c: w.calls},
		db:                   g.app,
		guardedNoTenantTable: g.dialect == testutil.DialectMySQL,
		guardedLockColocated: core,
	}
	mux := registerRoutes(http.NewServeMux(), api)
	w.pdb = &countingPluginDB{PluginDB: getPluginDB(g.app, pluginPool, plugin.Dialect(g.dialect))}
	p := scheduler.New().(*scheduler.Plugin)
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: plugin.Dialect(g.dialect), DB: w.pdb, GuardedWriteLockColocated: plug}); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterRoutes(&pluginBodyLimitRouter{mux: mux, defaultLimit: *pluginMaxBodySize, currentPlugin: p.Info().Name}); err != nil {
		t.Fatal(err)
	}
	w.mux = mux
	w.held = newHeldChain(t, mux, mux, authChain{Tenants: ts, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
	return w
}

// provision makes tenant id live (as the app login) and returns its key's secret and its incarnation, read
// from the database.
func (w *guardedWorker) provision(id uuid.UUID) (secret string, incarnation int64) {
	w.t.Helper()
	res, err := w.ts.ProvisionTenant(context.Background(), auth.ProvisionRequest{TenantID: id, OrgName: w.org, Creator: "s5e2-fixture"})
	if err != nil || res.Key == nil {
		w.t.Fatalf("UNMEASURED: provision %s: %+v, %v", id, res, err)
	}
	return res.Key.Secret, w.incarnation(w.t, id)
}

// recreate drops tenant id, clears its tombstone and provisions the id again: a second incarnation.
func (w *guardedWorker) recreate(id uuid.UUID) (secret string, incarnation int64) {
	w.t.Helper()
	ctx := context.Background()
	if err := w.ts.SetTenantSuspended(ctx, id, true); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.ts.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "s5e2-fixture"}); err != nil {
		w.t.Fatalf("drop the first incarnation: %v", err)
	}
	if _, err := w.ts.DeleteTombstone(ctx, id); err != nil {
		w.t.Fatalf("clear the tombstone: %v", err)
	}
	return w.provision(id)
}

// route is one of the two guarded routes.
type guardedRoute struct {
	name string // "core" or "plugin"
	// path is the request path for a schedule that this tenant owns.
	path func(core string, plugin uuid.UUID) string
}

var (
	coreGuardedRoute   = guardedRoute{"core", func(core string, _ uuid.UUID) string { return "/api/schedules/" + core + "/set-enabled-guarded" }}
	pluginGuardedRoute = guardedRoute{"plugin", func(_ string, p uuid.UUID) string { return "/schedules/" + p.String() + "/set-enabled-guarded" }}
	guardedRoutes      = []guardedRoute{coreGuardedRoute, pluginGuardedRoute}
)

func guardedBody(enabled bool, incarnation int64) string {
	return fmt.Sprintf(`{"enabled":%t,"incarnation":%d}`, enabled, incarnation)
}

// keyedRequest is a POST authenticated by a tenant key.
func keyedRequest(method, path, key, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	return r
}

// directRequest sends a POST with no auth chain: the context carries the tenant and, when hasIa, the
// incarnation the chain would have put there. The release of a core request's store lease is the cancel's.
func directRequest(h http.Handler, tenant uuid.UUID, ia int64, hasIa bool, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	ctx, cancel := context.WithCancel(auth.WithTenantID(req.Context(), tenant))
	defer cancel()
	if hasIa {
		ctx = auth.WithTenantIncarnation(ctx, ia)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// guardedReply is a decoded reply of a guarded route.
type guardedReply struct {
	Code    int
	Header  http.Header
	Status  string
	Error   string
	Detail  string
	Guarded bool
	Raw     string
}

func readGuardedReply(rec *httptest.ResponseRecorder) guardedReply {
	r := guardedReply{Code: rec.Code, Header: rec.Header(), Raw: rec.Body.String()}
	var b struct {
		Status  string `json:"status"`
		Error   string `json:"error"`
		Detail  string `json:"detail"`
		Guarded bool   `json:"guarded"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	r.Status, r.Error, r.Detail, r.Guarded = b.Status, b.Error, b.Detail, b.Guarded
	return r
}

// want fails the test unless the reply has this status, `detail` (empty: none) and `guarded: true`.
func (r guardedReply) want(t *testing.T, code int, detail string) {
	t.Helper()
	if r.Code != code || r.Detail != detail || !r.Guarded {
		t.Errorf("reply = %d detail=%q guarded=%t (%s), want %d detail=%q guarded=true", r.Code, r.Detail, r.Guarded, r.Raw, code, detail)
	}
}

// waitBlocked waits until the SERVER says some session is waiting on the holder pid. The bound is a hang
// guard, not an assertion: failing it fails the test as UNMEASURED.
func (g *guardedScratch) waitBlocked(t *testing.T, holderPID int64, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatal("the guarded request was answered while the tenant row was held by another transaction: it did not take the row lock")
		default:
		}
		var n int
		var err error
		if g.dialect == testutil.DialectPostgres {
			err = g.owner.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holderPID).Scan(&n)
		} else {
			err = g.owner.QueryRow(`SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id = @p1`, holderPID).Scan(&n)
		}
		if err != nil {
			t.Fatalf("UNMEASURED: read the server's view of the block: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("UNMEASURED: the guarded request was never seen waiting on the tenant row within 45s")
}
