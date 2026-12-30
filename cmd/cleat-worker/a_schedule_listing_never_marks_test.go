package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/scheduler"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const schedulesGuardedHeader = plugin.SchedulesGuardedHeader

type scheduleListingFixture struct {
	owner   *sql.DB
	factory engine.StoreFactory
	// mux is the worker with NO gate, which is what a production worker with no coverage controller is: its two
	// verdicts are the shipped ones (guardedLockVerdicts), so condition 3 is what keeps each never-marks leg
	// unmarked, not a wiring verdict left at its zero value. muxWith builds the same worker with a gate.
	mux    http.Handler
	tenant uuid.UUID
	// app is the runtime-role pool (cleat_app on PostgreSQL, a login only in cleat_app_role on
	// SQL Server): the same pool the routes read through.
	app     *sql.DB
	dialect testutil.Dialect
}

func newScheduleListingFixture(t *testing.T, dialect testutil.Dialect, tenant uuid.UUID) scheduleListingFixture {
	t.Helper()
	ctx := context.Background()
	owner := testutil.ScratchDatabase(t, dialect, "s5p_listing")
	// Owner setup: provision the tenant and run the scheduler's shipped migrations.
	seed := `INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`
	if dialect == testutil.DialectMSSQL {
		seed = `INSERT INTO admin.tenants (tenant_id, name) VALUES (@p1, @p2)`
	}
	if _, err := owner.Exec(seed, tenant.String(), tenant.String()); err != nil {
		t.Fatal(err)
	}
	p := scheduler.New().(*scheduler.Plugin)
	if err := plugin.RunMigrations(ctx, owner, plugin.Dialect(dialect), nil, []*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
		t.Fatal(err)
	}

	var app *sql.DB
	var factory engine.StoreFactory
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
		dsn := pgAppRoleDSN(t, owner, u.String())
		app, err = sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		var matches bool
		if err := app.QueryRow(`SELECT current_database() = $1 AND current_user = 'cleat_app'
			AND NOT rolsuper AND NOT rolbypassrls FROM pg_roles WHERE rolname = current_user`, dbName).Scan(&matches); err != nil || !matches {
			t.Fatalf("expected restricted cleat_app on %s, got match=%t, err=%v", dbName, matches, err)
		}
		factory = engine.NewPostgresStoreFactory(app, "public")
	} else {
		u := mssqlDatabaseURL(t, owner)
		// Owner setup: create a per-fixture login with only the shipped app role.
		mssqlAppLoginURL(t, owner, u, false)
		var err error
		app, err = sql.Open("sqlserver", u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		var matches bool
		if err := app.QueryRow(`SELECT CAST(CASE WHEN DB_NAME() = @p1 AND ORIGINAL_LOGIN() = @p2
			AND USER_NAME() = @p2 AND IS_ROLEMEMBER('cleat_app_role') = 1
			AND NOT EXISTS (SELECT 1 FROM sys.user_token WHERE type = 'DATABASE ROLE'
				AND name NOT IN ('public', 'cleat_app_role'))
			AND NOT EXISTS (SELECT 1 FROM sys.login_token WHERE type = 'SERVER ROLE' AND name <> 'public')
			THEN 1 ELSE 0 END AS bit)`, u.Query().Get("database"), u.User.Username()).Scan(&matches); err != nil || !matches {
			t.Fatalf("expected only cleat_app_role on %s, got match=%t, err=%v", u.Query().Get("database"), matches, err)
		}
		f := engine.NewMSSQLStoreFactory(u.String())
		t.Cleanup(func() { f.Close() })
		factory = f
	}

	f := scheduleListingFixture{owner: owner, factory: factory, app: app, dialect: dialect, tenant: tenant}
	f.mux = f.muxWith(t, nil, muxOpts{})
	return f
}

// muxOpts varies the worker muxWith builds.
type muxOpts struct {
	// pluginPool is the --plugin-db pool; nil is the default configuration (the plugin uses the engine pool).
	pluginPool *sql.DB
	// wrapFactory and wrapPluginDB wrap what the core route and the plugin route read through, so a test can run
	// something in the middle of a listing's read (the interlock's seams).
	wrapFactory  func(engine.StoreFactory) engine.StoreFactory
	wrapPluginDB func(plugin.PluginDB) plugin.PluginDB
}

// muxWith is a worker over this fixture's database whose two verdicts come from the shipped guardedLockVerdicts and whose
// two listings are wired to gate exactly as main.go wires it (scheduleCoverageAcquirer). A nil gate is a worker with no
// coverage controller. It builds a fresh apiServer and a fresh scheduler on the same migrated database.
func (f scheduleListingFixture) muxWith(t *testing.T, gate *sc.Gate, o muxOpts) http.Handler {
	t.Helper()
	ctx := context.Background()
	store, lease, err := f.factory.OpenStore(ctx, f.tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	coreVerdict, pluginVerdict := guardedLockVerdicts(ctx, guardedVerdictInputs{
		Driver: driverFlag(f.dialect), Store: store, DB: f.app, PluginDB: o.pluginPool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	lease.Close()
	factory := f.factory
	if o.wrapFactory != nil {
		factory = o.wrapFactory(factory)
	}
	acquire := scheduleCoverageAcquirer(gate)
	mux := registerRoutes(http.NewServeMux(), &apiServer{factory: factory, db: f.app,
		guardedLockColocated: coreVerdict, acquireScheduleCoverage: acquire})
	var pdb plugin.PluginDB = getPluginDB(f.app, o.pluginPool, plugin.Dialect(f.dialect))
	if o.wrapPluginDB != nil {
		pdb = o.wrapPluginDB(pdb)
	}
	p := scheduler.New().(*scheduler.Plugin)
	if err := p.Init(ctx, &plugin.Environment{Dialect: plugin.Dialect(f.dialect), DB: pdb,
		GuardedWriteLockColocated: pluginVerdict, AcquireScheduleCoverage: acquire}); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterRoutes(&pluginBodyLimitRouter{mux: mux, defaultLimit: *pluginMaxBodySize, currentPlugin: p.Info().Name}); err != nil {
		t.Fatal(err)
	}
	return mux
}

func requestScheduleListing(handler http.Handler, tenant uuid.UUID, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ctx, cancel := context.WithCancel(auth.WithTenantID(req.Context(), tenant))
	defer cancel() // Release the core route's store lease when dispatch finishes.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func assertScheduleListingsNeverMark(t *testing.T, handler http.Handler, tenant uuid.UUID) {
	t.Helper()
	assertScheduleListingsNeverMarkWith(t, handler, tenant, "")
}

// assertScheduleListingsNeverMarkWith is assertScheduleListingsNeverMark for a worker whose plugin listing reads another
// database: both are a complete 200 and unmarked, the core listing is `[]`, and the plugin listing carries pluginHas (an id),
// or is `[]` when pluginHas is empty.
func assertScheduleListingsNeverMarkWith(t *testing.T, handler http.Handler, tenant uuid.UUID, pluginHas string) {
	t.Helper()
	requireEmpty := func(t *testing.T, rec *httptest.ResponseRecorder, path string) {
		t.Helper()
		if path == "/schedules" && pluginHas != "" {
			if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(pluginHas)) {
				t.Fatalf("want 200 listing schedule %s, got %d %s", pluginHas, rec.Code, rec.Body)
			}
			return
		}
		if rec.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(rec.Body.Bytes()), []byte("[]")) {
			t.Fatalf("want 200 [], got %d %s", rec.Code, rec.Body)
		}
	}
	unmarked := func(h http.Header) bool {
		_, present := h[http.CanonicalHeaderKey(schedulesGuardedHeader)]
		return !present
	}
	for _, route := range []struct{ name, path string }{{"core", "/api/schedules"}, {"plugin", "/schedules"}} {
		t.Run(route.name, func(t *testing.T) {
			control := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(schedulesGuardedHeader, "true")
				handler.ServeHTTP(w, r)
			})
			positive := requestScheduleListing(control, tenant, route.path)
			requireEmpty(t, positive, route.path)
			header := positive.Result().Header
			if unmarked(header) || header.Get(schedulesGuardedHeader) != "true" {
				t.Fatalf("known-positive header was not detected: %v", header)
			}

			rec := requestScheduleListing(handler, tenant, route.path)
			requireEmpty(t, rec, route.path)
			if header := rec.Result().Header; !unmarked(header) {
				t.Errorf("unexpected %s header: %q", schedulesGuardedHeader, header.Values(schedulesGuardedHeader))
			}
		})
	}
}

// assertScheduleListingsMark is the positive: both listings answer a complete `200 []` carrying the header exactly "true".
// unmarked is the same request through a worker with no gate, which must answer it without the header, so the assertion is
// seen to read an absence as well as a presence.
func assertScheduleListingsMark(t *testing.T, marked, unmarked http.Handler, tenant uuid.UUID) {
	t.Helper()
	for _, route := range []struct{ name, path string }{{"core", "/api/schedules"}, {"plugin", "/schedules"}} {
		t.Run(route.name, func(t *testing.T) {
			rec := requestScheduleListing(marked, tenant, route.path)
			if rec.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(rec.Body.Bytes()), []byte("[]")) {
				t.Fatalf("want 200 [], got %d %s", rec.Code, rec.Body)
			}
			if got := rec.Result().Header.Values(schedulesGuardedHeader); len(got) != 1 || got[0] != "true" {
				t.Fatalf("%s: want exactly one %s: true, got %q", route.path, schedulesGuardedHeader, got)
			}
			neg := requestScheduleListing(unmarked, tenant, route.path)
			if _, present := neg.Result().Header[http.CanonicalHeaderKey(schedulesGuardedHeader)]; present || neg.Code != http.StatusOK {
				t.Fatalf("%s: the no-gate worker answered %d with %q, want an unmarked 200", route.path, neg.Code, neg.Result().Header.Values(schedulesGuardedHeader))
			}
		})
	}
}

func TestScheduleListingsNeverMarkOnPostgres(t *testing.T) {
	tenant := uuid.New()
	w1 := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
	assertScheduleListingsNeverMark(t, w1.mux, tenant)
}

func TestScheduleListingsNeverMarkWithSecondPostgresPluginDatabase(t *testing.T) {
	// (a) the design's fixture: a co-located W1 with no gate beside a peer database holding an enabled schedule.
	t.Run("beside-a-peer", func(t *testing.T) { testScheduleListingsBesidePeer(t, testutil.DialectPostgres) })
	// (b) W1 with --plugin-db naming that second database: the plugin verdict is false and the gate is a WithheldGate
	// (boot refuses an admission token with --plugin-db, docs/design/schedule-coverage-guard.md), so both listings are a
	// complete 200 with no header, and the plugin listing is the second database's, which holds the schedule.
	t.Run("plugin-db", func(t *testing.T) {
		tenant, scheduleID := uuid.New(), uuid.New()
		w1 := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
		d2 := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
		// Owner setup: the enabled plugin schedule exists only in the second database.
		if _, err := d2.owner.Exec(`INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, enabled)
			VALUES ($1, $2, 'peer', '* * * * *', 'fixture', true)`, tenant, scheduleID); err != nil {
			t.Fatal(err)
		}
		// The premise, read rather than assumed: the shipped verdict is false for this plugin pool.
		store, lease, err := w1.factory.OpenStore(context.Background(), tenant.String())
		if err != nil {
			t.Fatal(err)
		}
		_, pluginVerdict := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: "postgres", Store: store, DB: w1.app,
			PluginDB: d2.app, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		lease.Close()
		t.Logf("plugin verdict with --plugin-db on a second database: %t", pluginVerdict)
		if pluginVerdict {
			t.Fatal("the plugin verdict is true for a plugin pool on another database")
		}
		withheld := w1.muxWith(t, sc.WithheldGate(coverageTopologyReason), muxOpts{pluginPool: d2.app})
		assertScheduleListingsNeverMarkWith(t, withheld, tenant, scheduleID.String())
	})
}

func TestScheduleListingsNeverMarkBesideUnverifiedSQLServerPeer(t *testing.T) {
	testScheduleListingsBesidePeer(t, testutil.DialectMSSQL)
}

func testScheduleListingsBesidePeer(t *testing.T, dialect testutil.Dialect) {
	t.Helper()
	tenant, scheduleID := uuid.New(), uuid.New()
	w1 := newScheduleListingFixture(t, dialect, tenant)
	d2 := newScheduleListingFixture(t, dialect, tenant)
	// Owner setup: insert the enabled plugin schedule only on the peer database.
	if dialect == testutil.DialectPostgres {
		if _, err := d2.owner.Exec(`INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, enabled)
			VALUES ($1, $2, 'peer', '* * * * *', 'fixture', true)`, tenant, scheduleID); err != nil {
			t.Fatal(err)
		}
	} else {
		seedSQLServerPeerSchedule(t, d2.owner, tenant, scheduleID)
	}
	rec := requestScheduleListing(d2.mux, tenant, "/schedules")
	var rows []struct {
		ID      uuid.UUID `json:"id"`
		Enabled bool      `json:"enabled"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &rows) != nil ||
		len(rows) != 1 || rows[0].ID != scheduleID || !rows[0].Enabled {
		t.Fatalf("peer runtime list must contain enabled schedule %s, got %d %s", scheduleID, rec.Code, rec.Body)
	}
	assertScheduleListingsNeverMark(t, w1.mux, tenant)
}

func seedSQLServerPeerSchedule(t *testing.T, owner *sql.DB, tenant, scheduleID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	conn, err := owner.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `EXEC sys.sp_set_session_context @key=N'tenant_id', @value=@p1`, tenant.String()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.ExecContext(ctx, `EXEC sys.sp_set_session_context @key=N'tenant_id', @value=NULL`); err != nil {
			t.Errorf("clear owner session tenant: %v", err)
		}
	}()
	if _, err := conn.ExecContext(ctx, `INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, enabled)
		VALUES (@p1, @p2, 'peer', '* * * * *', 'fixture', 1)`, tenant.String(), scheduleID.String()); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleListingsNeverMarkWithLegacyShardedPostgresWorker(t *testing.T) {
	legacyShardedStates(t, nil)
}

// legacyShardedStates is the legacy [B, A] sharded scenario through its running, stopped and
// restarted states. perState, when set, runs inside each state's subtest after the listing
// assertions, with A (the worker under test) and the tenant; the scenario's own assertions
// are unchanged by it.
func legacyShardedStates(t *testing.T, perState func(t *testing.T, state string, a, b scheduleListingFixture, tenant uuid.UUID)) {
	t.Helper()
	tenant := uuid.New()
	a := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
	b := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
	ctx := context.Background()
	factory := shardedStoreFactory{
		configs:   []engine.ShardConfig{{Name: "B"}, {Name: "A"}},
		factories: []engine.StoreFactory{b.factory, a.factory},
	}
	store, lease, err := factory.OpenStore(ctx, tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	sharded, ok := store.(*engine.ShardedStore)
	if !ok {
		t.Fatalf("expected a sharded store, got %T", store)
	}
	shards := sharded.Shards()
	if len(shards) != 2 || shards[0].Config.Name != "B" || shards[1].Config.Name != "A" {
		t.Fatal("expected shard order [B, A]")
	}
	shardB, shardA := shards[0], shards[1]
	// Read each shard independently because the sharded listing deduplicates by name.
	assertLegacySchedule := func(t *testing.T, shard *engine.Shard, disabled bool) {
		t.Helper()
		schedules, err := shard.Store.ListSchedules(ctx)
		if err != nil || len(schedules) != 1 || schedules[0].Name != "legacy" || schedules[0].Disabled() != disabled {
			t.Fatalf("shard %s must list one legacy schedule with disabled=%t, got %+v, err=%v",
				shard.Config.Name, disabled, schedules, err)
		}
	}

	for _, owner := range []*sql.DB{b.owner, a.owner} {
		if _, err := owner.Exec(`INSERT INTO workflow_schedules (tenant_id, name, def_name, cron_expression, disabled_at)
			VALUES ($1, 'legacy', 'fixture', '* * * * *', now())`, tenant); err != nil {
			t.Fatal(err)
		}
	}
	// A accepts the disabled seed but rejects the enable after B commits.
	if _, err := a.owner.Exec(`ALTER TABLE workflow_schedules ADD CONSTRAINT s5p_refuse_legacy_enable
		CHECK (name <> 'legacy' OR disabled_at IS NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	assertLegacySchedule(t, shardB, true)
	assertLegacySchedule(t, shardA, true)
	err = sharded.SetScheduleEnabled(ctx, "legacy", true)
	var pgErr *pq.Error
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.Constraint != "s5p_refuse_legacy_enable" {
		t.Fatalf("expected A's enable to fail with s5p_refuse_legacy_enable (23514), got %v", err)
	}
	assertLegacySchedule(t, shardB, false)
	assertLegacySchedule(t, shardA, true)

	// Clear A's seed before exercising its unsharded HTTP routes.
	result, err := a.owner.Exec(`DELETE FROM workflow_schedules WHERE tenant_id = $1 AND name = 'legacy'`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := result.RowsAffected(); err != nil || deleted != 1 {
		t.Fatalf("expected to delete one seed schedule from A, deleted %d, err=%v", deleted, err)
	}
	if schedules, err := shardA.Store.ListSchedules(ctx); err != nil || len(schedules) != 0 {
		t.Fatalf("A runtime list must be empty, got %+v, err=%v", schedules, err)
	}

	const workerID = "legacy-worker"
	for _, state := range []string{"running", "stopped", "restarted"} {
		running := state != "stopped"
		// Owner setup across states: use the v0.7.1 insert shape on B and leave
		// the plugin registry empty. These states model the legacy lifecycle.
		if running {
			_, err = b.owner.Exec(`INSERT INTO admin.workers
				(worker_id, hostname, address, pid, concurrency, connection_budget, started_at, last_heartbeat_at, secret_key_versions)
				VALUES ($1, 'legacy', 'legacy:8080', 1, 1, 10, now(), now(), '1')`, workerID)
		} else {
			_, err = b.owner.Exec("DELETE FROM admin.workers WHERE worker_id = $1", workerID)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Run(state, func(t *testing.T) {
			var present bool
			err := b.owner.QueryRow("SELECT EXISTS (SELECT 1 FROM admin.workers WHERE worker_id = $1)", workerID).Scan(&present)
			if err != nil || present != running {
				t.Fatalf("legacy worker present=%t, want %t, err=%v", present, running, err)
			}
			assertLegacySchedule(t, shardB, false)
			assertScheduleListingsNeverMark(t, a.mux, tenant)
			if perState != nil {
				perState(t, state, a, b, tenant)
			}
		})
	}
}
