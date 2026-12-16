package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/scheduler"
	"github.com/google/uuid"
)

const schedulesGuardedHeader = "X-Cleat-Schedules-Guarded"

type scheduleListingFixture struct {
	owner   *sql.DB
	factory engine.StoreFactory
	mux     *http.ServeMux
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

	mux := registerRoutes(http.NewServeMux(), &apiServer{factory: factory, db: app})
	if err := p.Init(ctx, &plugin.Environment{Dialect: plugin.Dialect(dialect), DB: getPluginDB(app, nil, plugin.Dialect(dialect))}); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterRoutes(&pluginBodyLimitRouter{mux: mux, defaultLimit: *pluginMaxBodySize, currentPlugin: p.Info().Name}); err != nil {
		t.Fatal(err)
	}
	return scheduleListingFixture{owner: owner, factory: factory, mux: mux}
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
	requireEmpty := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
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
			requireEmpty(t, positive)
			header := positive.Result().Header
			if unmarked(header) || header.Get(schedulesGuardedHeader) != "true" {
				t.Fatalf("known-positive header was not detected: %v", header)
			}

			rec := requestScheduleListing(handler, tenant, route.path)
			requireEmpty(t, rec)
			if header := rec.Result().Header; !unmarked(header) {
				t.Errorf("unexpected %s header: %q", schedulesGuardedHeader, header.Values(schedulesGuardedHeader))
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
	testScheduleListingsBesidePeer(t, testutil.DialectPostgres)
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
	tenant := uuid.New()
	a := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
	b := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
	// Owner setup: B is shard zero of [B, A]. An interrupted enable wrote only to B.
	if _, err := b.owner.Exec(`INSERT INTO workflow_schedules (tenant_id, name, def_name, cron_expression, disabled_at)
		VALUES ($1, 'legacy', 'fixture', '* * * * *', NULL)`, tenant); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, lease, err := b.factory.OpenStore(ctx, tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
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
			schedules, err := store.ListSchedules(ctx)
			if err != nil || len(schedules) != 1 || schedules[0].Name != "legacy" || schedules[0].Disabled() {
				t.Fatalf("B runtime list must contain enabled legacy schedule, got %+v, err=%v", schedules, err)
			}
			assertScheduleListingsNeverMark(t, a.mux, tenant)
		})
	}
}
