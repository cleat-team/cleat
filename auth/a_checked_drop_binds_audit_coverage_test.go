package auth_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/cleat/backendkit"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	droptest "github.com/cleat-team/cleat/internal/tenantdrop/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/auditlog"
)

type checkedDropDB struct {
	dialect    plugin.Dialect
	owner      *sql.DB
	runtime    *sql.DB
	runtimeDSN string
	store      *auth.TenantStore
}

func checkedDropExec(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func newCheckedDropDB(t *testing.T, dialect plugin.Dialect, migrate func(*testing.T, *sql.DB)) *checkedDropDB {
	t.Helper()
	driver, env := "postgres", "CLEAT_TEST_POSTGRES"
	if dialect == plugin.DialectMSSQL {
		driver, env = "sqlserver", "CLEAT_TEST_MSSQL"
	}
	dsn := os.Getenv(env)
	if dsn == "" && dialect == plugin.DialectPostgres {
		dsn = os.Getenv("CLEAT_TEST_DB")
	}
	if dsn == "" {
		t.Skipf("%s not set", env)
	}
	base, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := "checked_drop_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	session := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, os.Getenv("CLEW_SESSION"))
	if session != "" {
		name += "_" + session[:min(len(session), 12)]
	}
	checkedDropExec(t, admin, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if dialect == plugin.DialectMSSQL {
			_, _ = admin.ExecContext(ctx, "ALTER DATABASE "+name+" SET SINGLE_USER WITH ROLLBACK IMMEDIATE")
		}
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+name); err != nil {
			t.Errorf("drop checked test database: %v", err)
		}
	})
	if dialect == plugin.DialectPostgres {
		base.Path = "/" + name
	} else {
		q := base.Query()
		q.Set("database", name)
		base.RawQuery = q.Encode()
	}
	owner, err := sql.Open(driver, base.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	migrate(t, owner)

	const password = "Checked_Drop_Fixture_42!"
	login := name + "_app"
	if dialect == plugin.DialectPostgres {
		checkedDropExec(t, admin, "CREATE ROLE "+login+" LOGIN PASSWORD '"+password+"'")
		checkedDropExec(t, admin, "GRANT cleat_app TO "+login)
	} else {
		checkedDropExec(t, admin, "CREATE LOGIN "+login+" WITH PASSWORD = '"+password+"', CHECK_POLICY = OFF")
		checkedDropExec(t, owner, "CREATE USER "+login+" FOR LOGIN "+login)
		checkedDropExec(t, owner, "ALTER ROLE cleat_app_role ADD MEMBER "+login)
	}
	t.Cleanup(func() { dropFixtureLogin(t, admin, dialect, login) })
	base.User = url.UserPassword(login, password)
	runtime, err := sql.Open(driver, base.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	store, err := auth.NewTenantStoreForDialect(runtime, string(dialect))
	if err != nil {
		t.Fatal(err)
	}
	return &checkedDropDB{dialect: dialect, owner: owner, runtime: runtime, runtimeDSN: base.String(), store: store}
}

func dropFixtureLogin(t *testing.T, db *sql.DB, dialect plugin.Dialect, login string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stmt := "DROP ROLE " + login
	if dialect == plugin.DialectMSSQL {
		stmt = "DROP LOGIN " + login
	}
	for {
		_, err := db.ExecContext(ctx, stmt)
		if err == nil {
			return
		}
		if dialect != plugin.DialectMSSQL || !hasDropMSSQLError(err, 15434) {
			t.Errorf("drop runtime login: %v", err)
			return
		}
		select {
		case <-ctx.Done():
			t.Errorf("drop runtime login after disconnect: %v", err)
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (f *checkedDropDB) placeholder() string {
	if f.dialect == plugin.DialectMSSQL {
		return "@p1"
	}
	return "$1"
}

func (f *checkedDropDB) count(t *testing.T, table, column string, id uuid.UUID) int64 {
	t.Helper()
	var n int64
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s = %s", table, column, f.placeholder())
	if err := f.owner.QueryRowContext(t.Context(), query, id.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *checkedDropDB) provision(t *testing.T, id uuid.UUID) int64 {
	t.Helper()
	if _, err := f.store.ProvisionTenant(t.Context(), auth.ProvisionRequest{
		TenantID: id, OrgName: "checked-drop-fixtures", Creator: "checked-fixture",
	}); err != nil {
		t.Fatalf("provision as runtime: %v", err)
	}
	if err := f.store.SetTenantSuspended(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	h, err := f.store.DropPlanHeader(t.Context(), id)
	if err != nil || h.Incarnation <= 0 {
		t.Fatalf("drop plan header = %+v, %v", h, err)
	}
	return h.Incarnation
}

func (f *checkedDropDB) assertTenant(t *testing.T, id uuid.UUID, live, tomb int64) {
	t.Helper()
	if got := f.count(t, "admin.tenants", "tenant_id", id); got != live {
		t.Errorf("tenant rows = %d, want %d", got, live)
	}
	if got := f.count(t, "admin.tenant_tombstones", "dropped_tenant_id", id); got != tomb {
		t.Errorf("tombstones = %d, want %d", got, tomb)
	}
}

func (f *checkedDropDB) migrateAudit(t *testing.T) string {
	t.Helper()
	p := auditlog.New()
	if err := plugin.RunMigrations(t.Context(), f.owner, f.dialect, nil,
		[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}, plugin.WithSchema("public")); err != nil {
		t.Fatal(err)
	}
	schema := "public"
	if f.dialect == plugin.DialectMSSQL {
		schema = "dbo"
		for _, table := range []string{"audit_events", "audit_chain_heads"} {
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON dbo."+table+" TO cleat_app_role")
		}
	}
	return schema
}

type recordEventFunc struct{ fn plugin.PluginFunc }

func (r *recordEventFunc) Register(_ plugin.FuncOptions, fn plugin.PluginFunc) error {
	r.fn = fn
	return nil
}

func (f *checkedDropDB) initAuditWriter(t *testing.T, db *sql.DB) (*auditlog.Plugin, plugin.PluginFunc) {
	t.Helper()
	p := auditlog.New().(*auditlog.Plugin)
	if err := p.Init(t.Context(), &plugin.Environment{
		DB: &engine.SQLDBAdapter{DB: db, Dialect: f.dialect}, Dialect: f.dialect,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err != nil {
		t.Fatal(err)
	}
	register := &recordEventFunc{}
	if err := p.RegisterHostFunctions(register); err != nil {
		t.Fatal(err)
	}
	return p, register.fn
}

func (f *checkedDropDB) auditWriter(t *testing.T, db *sql.DB) (*auditlog.Plugin, plugin.PluginFunc) {
	t.Helper()
	p, fn := f.initAuditWriter(t, db)
	runDropAuditWriter(t, p)
	return p, fn
}

func runDropAuditWriter(t *testing.T, p *auditlog.Plugin) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("audit writer: %v", err)
		}
	})
}

func recordDropDomain(ctx context.Context, record plugin.PluginFunc, id uuid.UUID, event string) error {
	ctx = plugin.WithCallContext(plugin.ForTenant(ctx, id), &plugin.CallContext{TenantID: id.String(), WorkflowID: "checked-drop-test"})
	_, err := record(ctx, fmt.Sprintf(`{"event_type":"checked.drop.test","event_id":%q}`, event))
	return err
}

func recordDropAccess(p *auditlog.Plugin, id uuid.UUID, path string) {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), id))
	p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(httptest.NewRecorder(), req)
}

func (f *checkedDropDB) eventIDs(t *testing.T, schema string, id uuid.UUID) []string {
	t.Helper()
	db := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
	cast := "CAST(id AS varchar(36))"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rows, err := db.Query(plugin.ForTenant(ctx, id),
		"SELECT "+cast+" FROM "+schema+".audit_events WHERE tenant_id = "+f.placeholder()+" ORDER BY id", id.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *checkedDropDB) expect(t *testing.T, id uuid.UUID, schemas map[string]*sql.DB) backendkit.AuditExpectation {
	t.Helper()
	readers := make(map[string]io.Reader, len(schemas))
	for schema, db := range schemas {
		buf := new(bytes.Buffer)
		for _, stream := range []string{"access", "domain"} {
			if err := auditlog.ExportTenant(t.Context(), &engine.SQLDBAdapter{DB: db, Dialect: f.dialect}, f.dialect, id,
				auditlog.ExportOptions{Stream: stream}, func(line []byte) error {
					_, err := buf.Write(line)
					return err
				}); err != nil {
				t.Fatalf("export %s %s: %v", schema, stream, err)
			}
		}
		readers[schema] = buf
	}
	expect, err := backendkit.AuditExpectationFromExports(readers)
	if err != nil {
		t.Fatal(err)
	}
	return expect
}

func TestCheckedDropRuntime(t *testing.T) {
	for _, dialect := range []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			f := newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
				testutil.SetupFullSchema(t, db, testutil.Dialect(dialect))
			})
			t.Run("empty inventory and accepted replay", func(t *testing.T) {
				for _, expectation := range []*backendkit.AuditExpectation{{}, nil} {
					id := uuid.New()
					inc := f.provision(t, id)
					req := auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture"}
					disposition := "none"
					if expectation != nil {
						req.Incarnation, req.AuditExpectation = &inc, expectation
						disposition = "matched"
					}
					res, err := f.store.DropTenant(t.Context(), req)
					if err != nil || res.AuditExpectation != disposition || res.Tombstone.Incarnation == nil ||
						*res.Tombstone.Incarnation != inc || len(res.AuditCoverage.Schemas) != 0 {
						t.Fatalf("first empty drop = %+v, %v", res, err)
					}
					f.assertTenant(t, id, 0, 1)
					res, err = f.store.DropTenant(t.Context(), req)
					if err != nil || !res.AlreadyDropped || res.AuditExpectation != "" ||
						res.Tombstone.Incarnation == nil || *res.Tombstone.Incarnation != inc {
						t.Fatalf("repeat = %+v, %v", res, err)
					}
				}
			})
			t.Run("incarnation and claim ordering", func(t *testing.T) {
				checkDropIncarnationAndClaim(t, f)
			})

			schema := f.migrateAudit(t)
			p, record := f.auditWriter(t, f.runtime)
			t.Run("coverage mismatch and ordered match", func(t *testing.T) {
				id := uuid.New()
				inc := f.provision(t, id)
				recordDropAccess(p, id, "/checked/access")
				deadline := time.Now().Add(5 * time.Second)
				for len(f.eventIDs(t, schema, id)) == 0 {
					if time.Now().After(deadline) {
						t.Fatal("queued access event did not commit")
					}
					time.Sleep(20 * time.Millisecond)
				}
				initial := f.expect(t, id, map[string]*sql.DB{schema: f.runtime})
				if len(initial.Schemas) != 1 || len(initial.Schemas[0].Streams) != 1 || initial.Schemas[0].Streams[0].Stream != "access" {
					t.Fatalf("unexpected initial export: %+v", initial)
				}
				if err := recordDropDomain(t.Context(), record, id, "moved-domain"); err != nil {
					t.Fatal(err)
				}
				req := auth.DropRequest{TenantID: id, Incarnation: &inc, AuditExpectation: &initial, DroppedBy: "checked-fixture", Schema: "public"}
				_, err := f.store.DropTenant(t.Context(), req)
				var moved *auth.DropAuditCoverageError
				if !errors.As(err, &moved) || len(moved.Observed.Schemas) != 1 || moved.Observed.Schemas[0].Streams[1].Seq != 1 {
					t.Fatalf("missing domain coverage refusal: %v", err)
				}
				f.assertTenant(t, id, 1, 0)
				if got := len(f.eventIDs(t, schema, id)); got != 2 {
					t.Fatalf("events after refusal = %d", got)
				}
				final := f.expect(t, id, map[string]*sql.DB{schema: f.runtime})
				req.AuditExpectation = &final
				res, err := f.store.DropTenant(t.Context(), req)
				if err != nil || res.AuditExpectation != "matched" || len(res.AuditCoverage.Schemas) != 1 ||
					res.AuditCoverage.Schemas[0].Streams[0].Stream != "access" || res.AuditCoverage.Schemas[0].Streams[1].Stream != "domain" ||
					res.Tombstone.AuditChainSeq == nil || *res.Tombstone.AuditChainSeq != 1 ||
					res.Tombstone.AuditDomainChainSeq == nil || *res.Tombstone.AuditDomainChainSeq != 1 {
					t.Fatalf("matched drop = %+v, %v", res, err)
				}
				f.assertTenant(t, id, 0, 1)
				if got := len(f.eventIDs(t, schema, id)); got != 0 {
					t.Fatalf("events after drop = %d", got)
				}
			})
			for _, events := range []int{41, 0} {
				t.Run(fmt.Sprintf("access writer waits with %d existing events", events), func(t *testing.T) {
					checkAuditWriterWait(t, f, schema, p, events)
				})
			}

			t.Run("substituted count source", func(t *testing.T) {
				checkSubstitutedAuditCount(t, f, p, schema)
			})

			t.Run("two audit schemas", func(t *testing.T) {
				checkBothAuditSchemas(t, f, schema, p, record)
			})

			t.Run("late eligible audit events roll back", func(t *testing.T) {
				checkLateAuditRelation(t, f)
			})
			t.Run("audit events eligible after checks survive", func(t *testing.T) {
				checkAuditRelationAfterChecks(t, f)
			})
		})
	}
}

func checkLateAuditRelation(t *testing.T, f *checkedDropDB) {
	id := uuid.New()
	inc := f.provision(t, id)
	empty := backendkit.AuditExpectation{}
	req := auth.DropRequest{TenantID: id, Incarnation: &inc, AuditExpectation: &empty, DroppedBy: "checked-fixture", Schema: "public"}
	phase := "post_delete_identity"
	if f.dialect == plugin.DialectPostgres {
		checkedDropExec(t, f.owner, "CREATE SCHEMA late_eligible")
		checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA late_eligible TO cleat_app")
		t.Cleanup(func() {
			if _, err := f.owner.Exec("DROP SCHEMA late_eligible CASCADE"); err != nil {
				t.Errorf("drop late-eligible test schema: %v", err)
			}
			if _, err := f.owner.Exec("DELETE FROM admin.plugin_tables WHERE schema_name = 'late_eligible'"); err != nil {
				t.Errorf("remove late-eligible registry row: %v", err)
			}
		})
		checkedDropExec(t, f.owner, "INSERT INTO admin.plugin_tables (plugin_name, schema_name, table_name, tenant_scoped) VALUES ('audit-log', 'late_eligible', 'audit_events', true)")
	} else {
		phase = "post_delete_inventory"
		checkedDropExec(t, f.owner, "CREATE SCHEMA late_eligible")
		droptest.StageAuditPairMSSQL(t, f.owner, "late_eligible", "_staged", false)
	}
	auth.SetDropHooks(f.store, nil, nil, func() {
		if f.dialect == plugin.DialectPostgres {
			checkedDropExec(t, f.owner, "CREATE TABLE late_eligible.audit_events (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)")
			checkedDropExec(t, f.owner, "GRANT SELECT, DELETE ON late_eligible.audit_events TO cleat_app")
		} else {
			checkedDropExec(t, f.owner, "EXEC sp_rename N'late_eligible.audit_events_staged', N'audit_events', N'OBJECT'")
			t.Cleanup(func() {
				if _, err := f.owner.Exec("EXEC sp_rename N'late_eligible.audit_events', N'audit_events_staged', N'OBJECT'"); err != nil {
					t.Errorf("restore late eligible events: %v", err)
				}
			})
			checkedDropExec(t, f.owner, "GRANT SELECT, DELETE ON late_eligible.audit_events TO cleat_app_role")
		}
		if f.dialect == plugin.DialectPostgres {
			checkedDropExec(t, f.owner, "INSERT INTO late_eligible.audit_events VALUES ($1, $2)", id.String(), id.String())
		} else {
			checkedDropExec(t, f.owner, "INSERT INTO late_eligible.audit_events (id, tenant_id, method, path) VALUES (@p1, @p2, 'POST', '/late')", id.String(), id.String())
		}
	}, nil, nil)
	defer auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
	_, err := f.store.DropTenant(t.Context(), req)
	var moved *tenantdrop.ErrAuditMoved
	if !errors.As(err, &moved) || moved.Phase != phase {
		t.Fatalf("expected %s for a newly eligible relation, got %v", phase, err)
	}
	f.assertTenant(t, id, 1, 0)
	if got := f.count(t, "late_eligible.audit_events", "id", id); got != 1 {
		t.Fatalf("newly eligible original event count = %d", got)
	}
}

func waitDropEvents(t *testing.T, f *checkedDropDB, schema string, id uuid.UUID, want int) []string {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		ids := f.eventIDs(t, schema, id)
		if len(ids) == want {
			return ids
		}
		if len(ids) > want || time.Now().After(deadline) {
			t.Fatalf("events in %s = %d, want %d", schema, len(ids), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func isDropLockTimeout(err error) bool { return hasDropMSSQLError(err, 1222) }

func hasDropMSSQLError(err error, code int32) bool {
	var sqlErr mssql.Error
	return errors.As(err, &sqlErr) && (sqlErr.Number == code ||
		slices.ContainsFunc(sqlErr.All, func(e mssql.Error) bool { return e.Number == code }))
}

func checkDropIncarnationAndClaim(t *testing.T, f *checkedDropDB) {
	id := uuid.New()
	first := f.provision(t, id)
	stale := first + 1
	req := auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture",
		Incarnation: &first, OnlyCreator: "someone-else"}
	empty := backendkit.AuditExpectation{}
	t.Run("hidden live row with moved coverage", func(t *testing.T) {
		hidden := req
		hidden.AuditExpectation = &backendkit.AuditExpectation{Schemas: []auditexpect.Schema{
			{Schema: "absent", Streams: []auditexpect.Stream{{Stream: "access", Seq: 1, Events: 1, Hash: strings.Repeat("a", 64)}}},
		}}
		if _, err := f.store.DropTenant(t.Context(), hidden); !errors.Is(err, auth.ErrTenantNotFound) {
			t.Fatalf("hidden live row with moved coverage: %v", err)
		}
	})
	t.Run("hidden live row with moved incarnation", func(t *testing.T) {
		hidden := req
		hidden.Incarnation, hidden.AuditExpectation = &stale, &empty
		if _, err := f.store.DropTenant(t.Context(), hidden); !errors.Is(err, auth.ErrTenantNotFound) {
			t.Fatalf("hidden live row with moved incarnation: %v", err)
		}
	})
	req.AuditExpectation = &empty
	req.OnlyCreator, req.Incarnation = "checked-fixture", &first
	if _, err := f.store.DropTenant(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if res, err := f.store.DropTenant(t.Context(), req); err != nil || !res.AlreadyDropped {
		t.Fatalf("same-incarnation checked replay: %+v, %v", res, err)
	}
	req.Incarnation = &stale
	var moved *auth.IncarnationMovedError
	if _, err := f.store.DropTenant(t.Context(), req); !errors.As(err, &moved) || moved.Requested != stale {
		t.Fatalf("visible tombstone with stale request: %v", err)
	}
	req.OnlyCreator = "someone-else"
	if _, err := f.store.DropTenant(t.Context(), req); !errors.Is(err, auth.ErrTenantNotFound) {
		t.Fatalf("hidden tombstone with moved incarnation: %v", err)
	}
	if tomb, err := f.store.DeleteTombstone(t.Context(), id); err != nil || tomb.Incarnation == nil || *tomb.Incarnation != first {
		t.Fatalf("release reservation for first incarnation: %+v, %v", tomb, err)
	}
	req.OnlyCreator, req.Incarnation = "checked-fixture", &first
	if _, err := f.store.DropTenant(t.Context(), req); !errors.Is(err, auth.ErrTenantNotFound) {
		t.Fatalf("released id before reuse: %v", err)
	}
	second := f.provision(t, id)
	if second <= first {
		t.Fatalf("reused id has incarnation %d after %d", second, first)
	}
	for _, expectation := range []*backendkit.AuditExpectation{&empty, nil} {
		req.AuditExpectation = expectation
		if _, err := f.store.DropTenant(t.Context(), req); !errors.As(err, &moved) || moved.Requested != first {
			t.Fatalf("delayed old drop reached reused id: %v", err)
		}
		f.assertTenant(t, id, 1, 0)
		if got := f.count(t, "admin.tenant_api_keys", "tenant_id", id); got != 1 {
			t.Fatalf("reused tenant's provisional keys = %d", got)
		}
	}
	req.Incarnation = &second
	if _, err := f.store.DropTenant(t.Context(), req); err != nil {
		t.Fatalf("current incarnation failed to drop: %v", err)
	}

	legacy := uuid.New()
	ph2 := "$2"
	if f.dialect == plugin.DialectMSSQL {
		ph2 = "@p2"
	}
	checkedDropExec(t, f.owner, "INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, created_by, dropped_by) VALUES ("+
		f.placeholder()+", 'legacy', "+ph2+", 'checked-fixture', 'legacy-admin')", legacy.String(), auth.DefaultOrgUUID)
	req.TenantID = legacy
	if _, err := f.store.DropTenant(t.Context(), req); !errors.As(err, &moved) || moved.Requested != second {
		t.Fatalf("checked replay of NULL-incarnation tombstone: %v", err)
	}
	req.Incarnation = nil
	if res, err := f.store.DropTenant(t.Context(), req); err != nil || !res.AlreadyDropped || res.Tombstone.Incarnation != nil {
		t.Fatalf("plain replay of NULL-incarnation tombstone: %+v, %v", res, err)
	}
}

func (f *checkedDropDB) secondAuditSchema(t *testing.T, schema string) *sql.DB {
	t.Helper()
	checkedDropExec(t, f.owner, "CREATE SCHEMA "+schema)
	if f.dialect == plugin.DialectPostgres {
		if err := plugin.RunMigrations(t.Context(), f.owner, f.dialect, nil,
			[]*plugin.LoadedPlugin{{Plugin: auditlog.New(), Healthy: true}}, plugin.WithSchema(schema)); err != nil {
			t.Fatal(err)
		}
		checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA "+schema+" TO cleat_app")
		for _, table := range []string{"audit_events", "audit_chain_heads"} {
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+schema+"."+table+" TO cleat_app")
		}
	} else {
		droptest.StageAuditPairMSSQL(t, f.owner, schema, "_second", true)
		for _, table := range []string{"audit_events", "audit_chain_heads"} {
			checkedDropExec(t, f.owner, "EXEC sp_rename @p1, @p2, 'OBJECT'", schema+"."+table+"_second", table)
			t.Cleanup(func() {
				if _, err := f.owner.Exec("EXEC sp_rename @p1, @p2, 'OBJECT'", schema+"."+table, table+"_second"); err != nil {
					t.Errorf("restore %s staging name: %v", table, err)
				}
			})
			checkedDropExec(t, f.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON "+schema+"."+table+" TO cleat_app_role")
		}
	}
	return f.auditSchemaRuntime(t, schema)
}

func (f *checkedDropDB) auditSchemaRuntime(t *testing.T, schema string) *sql.DB {
	t.Helper()
	driver := "postgres"
	dsn, err := url.Parse(f.runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	if f.dialect == plugin.DialectPostgres {
		q := dsn.Query()
		q.Set("search_path", schema+",public")
		dsn.RawQuery = q.Encode()
	} else {
		driver = "sqlserver"
		login := dsn.User.Username() + "_" + schema
		const password = "Checked_Second_Fixture_43!"
		checkedDropExec(t, f.owner, "CREATE LOGIN "+login+" WITH PASSWORD = '"+password+"', CHECK_POLICY = OFF")
		t.Cleanup(func() { dropFixtureLogin(t, f.owner, f.dialect, login) })
		checkedDropExec(t, f.owner, "CREATE USER "+login+" FOR LOGIN "+login+" WITH DEFAULT_SCHEMA = "+schema)
		checkedDropExec(t, f.owner, "ALTER ROLE cleat_app_role ADD MEMBER "+login)
		dsn.User = url.UserPassword(login, password)
	}
	db, err := sql.Open(driver, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func checkBothAuditSchemas(t *testing.T, f *checkedDropDB, first string, firstWriter *auditlog.Plugin, firstDomain plugin.PluginFunc) {
	const second = "z_audit"
	id, zero, limited, unbound, bound := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	inc, zeroInc, limitedInc := f.provision(t, id), f.provision(t, zero), f.provision(t, limited)
	f.provision(t, unbound)
	boundInc := f.provision(t, bound)
	for _, tenant := range []uuid.UUID{id, zero, limited} {
		recordDropAccess(firstWriter, tenant, "/checked/first")
		waitDropEvents(t, f, first, tenant, 1)
	}
	if err := recordDropDomain(t.Context(), firstDomain, id, "first"); err != nil {
		t.Fatal(err)
	}
	firstExports := map[uuid.UUID]backendkit.AuditExpectation{}
	for _, tenant := range []uuid.UUID{id, zero, limited} {
		firstExports[tenant] = f.expect(t, tenant, map[string]*sql.DB{first: f.runtime})
	}

	secondDB := f.secondAuditSchema(t, second)
	secondWriter, secondDomain := f.auditWriter(t, secondDB)
	recordDropAccess(secondWriter, id, "/checked/second")
	waitDropEvents(t, f, second, id, 1)
	if err := recordDropDomain(t.Context(), secondDomain, id, "second"); err != nil {
		t.Fatal(err)
	}
	combined := func(tenant uuid.UUID) backendkit.AuditExpectation {
		t.Helper()
		e := firstExports[tenant]
		e.Schemas = slices.Clone(e.Schemas)
		other := f.expect(t, tenant, map[string]*sql.DB{second: secondDB})
		e.Schemas = append(e.Schemas, other.Schemas...)
		return e
	}
	initial := combined(id)
	if len(initial.Schemas) != 2 || initial.Schemas[0].Schema != first || initial.Schemas[1].Schema != second {
		t.Fatalf("combined runtime exports = %+v", initial)
	}
	if err := recordDropDomain(t.Context(), secondDomain, id, "second-advance"); err != nil {
		t.Fatal(err)
	}
	drop := func(id uuid.UUID, inc *int64, expected *backendkit.AuditExpectation) (auth.DropResult, error) {
		return f.store.DropTenant(t.Context(), auth.DropRequest{TenantID: id, Schema: "public",
			DroppedBy: "checked-fixture", Incarnation: inc, AuditExpectation: expected})
	}
	a, b := f.eventIDs(t, first, id), f.eventIDs(t, second, id)
	_, err := drop(id, &inc, &initial)
	var moved *auth.DropAuditCoverageError
	if !errors.As(err, &moved) || len(moved.Observed.Schemas) != 2 ||
		moved.Observed.Schemas[1].Schema != second || moved.Observed.Schemas[1].Streams[1].Seq != 2 {
		t.Fatalf("second schema's moved head was not reported: %v", err)
	}
	f.assertTenant(t, id, 1, 0)
	if !slices.Equal(a, f.eventIDs(t, first, id)) || !slices.Equal(b, f.eventIDs(t, second, id)) {
		t.Fatal("second-schema mismatch changed original event identities")
	}
	updated := combined(id)
	res, err := drop(id, &inc, &updated)
	if err != nil || len(res.AuditCoverage.Schemas) != 2 || res.AuditCoverage.Schemas[0].Schema != first ||
		res.AuditCoverage.Schemas[1].Schema != second || res.Tombstone.AuditDomainChainSeq == nil ||
		*res.Tombstone.AuditDomainChainSeq != 1 {
		t.Fatalf("expected both schemas and legacy first-schema domain head: %+v, %v", res, err)
	}
	f.assertTenant(t, id, 0, 1)
	if len(f.eventIDs(t, first, id))+len(f.eventIDs(t, second, id)) != 0 {
		t.Fatal("matched two-schema drop left events")
	}

	for _, stream := range []string{"access", "domain"} {
		values := "$1, 0, $2, $3"
		if f.dialect == plugin.DialectMSSQL {
			values = "@p1, 0, @p2, @p3"
		}
		checkedDropExec(t, f.owner, "INSERT INTO "+second+".audit_chain_heads (tenant_id, seq, hash, stream) VALUES ("+
			values+")", zero.String(), strings.Repeat("0", 64), stream)
	}
	zeroExpected := combined(zero)
	res, err = drop(zero, &zeroInc, &zeroExpected)
	if err != nil || len(res.AuditCoverage.Schemas) != 1 || res.AuditCoverage.Schemas[0].Schema != first ||
		f.count(t, second+".audit_chain_heads", "tenant_id", zero) != 0 {
		t.Fatalf("zero-only schema should be omitted and its heads removed: %+v, %v", res, err)
	}
	f.assertTenant(t, zero, 0, 1)

	if f.dialect == plugin.DialectPostgres {
		checkPostgresAuditRenames(t, f, first, second, firstWriter, secondWriter, secondDB)
	} else {
		checkSQLServerAuditPinNeighbors(t, f, first, second, firstWriter, secondWriter, secondDB)
	}

	t.Run("checked privileges and two accepted loss modes", func(t *testing.T) {
		for _, tenant := range []uuid.UUID{limited, unbound, bound} {
			recordDropAccess(secondWriter, tenant, "/checked/second-limited")
			waitDropEvents(t, f, second, tenant, 1)
		}
		limitedExpected := combined(limited)
		role := "cleat_app"
		if f.dialect == plugin.DialectMSSQL {
			role = "cleat_app_role"
		}
		checkedDropExec(t, f.owner, "REVOKE INSERT, UPDATE ON "+second+".audit_chain_heads FROM "+role)
		t.Cleanup(func() {
			if _, err := f.owner.Exec("GRANT INSERT, UPDATE ON " + second + ".audit_chain_heads TO " + role); err != nil {
				t.Errorf("restore second audit schema grants: %v", err)
			}
		})
		_, err = drop(limited, &limitedInc, &limitedExpected)
		if err == nil || !strings.Contains(err.Error(), second) {
			t.Fatalf("checked drop should fail with a schema-bearing privilege failure, got %v", err)
		}
		t.Logf("checked drop remained atomic on the second-schema privilege failure: %v", err)
		f.assertTenant(t, limited, 1, 0)
		if len(f.eventIDs(t, first, limited)) != 1 || len(f.eventIDs(t, second, limited)) != 1 {
			t.Fatal("checked privilege failure changed original rows")
		}
		for _, tc := range []struct {
			id  uuid.UUID
			inc *int64
		}{{unbound, nil}, {bound, &boundInc}} {
			res, err := drop(tc.id, tc.inc, nil)
			if err != nil || res.AuditExpectation != "none" {
				t.Fatalf("accepted loss should use legacy privileges: %+v, %v", res, err)
			}
			f.assertTenant(t, tc.id, 0, 1)
			if got := len(f.eventIDs(t, second, tc.id)); got != 0 {
				t.Fatalf("accepted-loss drop left %d events in the second schema", got)
			}
		}
	})
}

func checkAuditWriterWait(t *testing.T, f *checkedDropDB, schema string, writer *auditlog.Plugin, events int) {
	id := uuid.New()
	inc := f.provision(t, id)
	tag := "cleat-checked-drop-" + uuid.NewString()
	dsn, err := url.Parse(f.runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := dsn.Query()
	driver, application := "postgres", "application_name"
	waitSQL := `SELECT count(*) FROM pg_stat_activity
		WHERE application_name = $1 AND wait_event_type = 'Lock' AND cardinality(pg_blocking_pids(pid)) > 0
		AND query LIKE '%audit_chain_heads%'`
	if f.dialect == plugin.DialectMSSQL {
		driver, application = "sqlserver", "app name"
		waitSQL = `SELECT count(*) FROM sys.dm_exec_requests r JOIN sys.dm_exec_sessions s ON s.session_id = r.session_id
			CROSS APPLY sys.dm_exec_sql_text(r.sql_handle) q
			WHERE q.text LIKE '%audit_chain_heads%' AND s.program_name = @p1 AND r.wait_type LIKE 'LCK[_]%' AND r.blocking_session_id <> 0`
	}
	q.Set(application, tag)
	dsn.RawQuery = q.Encode()
	contender, err := sql.Open(driver, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = contender.Close() })
	p, _ := f.initAuditWriter(t, contender)
	path := "/checked/contender/" + uuid.NewString()
	// Give the queued contender a timestamp older than the warm rows. SQL
	// Server's one-row pin covers the newest row and the gap before it, so
	// this contender probes the head lock independently of that pin.
	event, startContender := prepareDropAccessContender(t, p, id, path)
	for i := range events {
		recordDropAccess(writer, id, fmt.Sprintf("/checked/original/%d", i))
	}
	original := waitDropEvents(t, f, schema, id, events)
	expected := f.expect(t, id, map[string]*sql.DB{schema: f.runtime})
	waited := false
	var earlyID string
	auth.SetDropHooks(f.store, nil, nil, func() {
		startContender()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for ctx.Err() == nil {
			var blocked int
			if err := f.owner.QueryRowContext(ctx, waitSQL, tag).Scan(&blocked); err != nil {
				t.Errorf("observe contender wait: %v", err)
				return
			}
			if blocked == 1 {
				waited = true
				return
			}
			// An unprotected writer commits this named event while the drop is
			// still at the seam. Read its identity before letting deletion run.
			adapter := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
			from := schema + ".audit_events"
			ph := "$2"
			if f.dialect == plugin.DialectMSSQL {
				from += " WITH (READPAST, READCOMMITTEDLOCK)"
				ph = "@p2"
			}
			row := adapter.QueryRow(plugin.ForTenant(ctx, id), "SELECT CAST(id AS varchar(36)) FROM "+from+
				" WHERE tenant_id = "+f.placeholder()+" AND path = "+ph, id.String(), path)
			switch err := plugin.ScanRow(row, &earlyID); {
			case err == nil:
				return
			case !errors.Is(err, sql.ErrNoRows):
				t.Errorf("read named contender before release: %v", err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error("named audit writer neither waited nor committed before the drop")
	}, nil, nil)
	defer auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
	res, err := f.store.DropTenant(t.Context(), auth.DropRequest{TenantID: id, Schema: "public",
		DroppedBy: "checked-fixture", Incarnation: &inc, AuditExpectation: &expected})
	if err != nil || res.AuditExpectation != "matched" {
		t.Fatalf("drop with waiting contender = %+v, %v", res, err)
	}
	if !waited {
		after := f.eventIDs(t, schema, id)
		t.Fatalf("contender %q committed before release without waiting; surviving event IDs: %v", earlyID, after)
	}
	if events == 0 {
		if res.Tombstone.AuditChainSeq != nil || res.Tombstone.AuditDomainChainSeq != nil {
			t.Fatalf("first-append tombstone has a chain: %+v", res.Tombstone)
		}
	} else if res.Tombstone.AuditChainSeq == nil || *res.Tombstone.AuditChainSeq != int64(events) {
		t.Fatalf("wrong pre-drop audit head: %+v", res.Tombstone)
	}
	after := waitDropEvents(t, f, schema, id, 1)
	if slices.Contains(original, after[0]) {
		t.Fatalf("original event still present: %v", after)
	}
	if event != uuid.Nil && !strings.EqualFold(after[0], event.String()) {
		t.Fatalf("surviving event %s is not the named contender %s", after[0], event)
	}
	var seq int64
	var actualPath string
	adapter := &engine.SQLDBAdapter{DB: f.owner, Dialect: f.dialect}
	row := adapter.QueryRow(plugin.ForTenant(t.Context(), id), "SELECT seq, path FROM "+schema+".audit_events WHERE id = "+f.placeholder(), after[0])
	if err := plugin.ScanRow(row, &seq, &actualPath); err != nil || seq != 1 || actualPath != path {
		t.Fatalf("contender %s did not land on a new chain: seq %d, path %q, err %v", after[0], seq, actualPath, err)
	}
	f.assertTenant(t, id, 0, 1)
	t.Logf("named access writer waited, then committed %s at seq 1; %d original events removed", after[0], events)
}

func checkAuditRelationAfterChecks(t *testing.T, f *checkedDropDB) {
	id := uuid.New()
	inc := f.provision(t, id)
	checkedDropExec(t, f.owner, "CREATE SCHEMA after_checks")
	create := "CREATE TABLE after_checks.audit_events (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)"
	insert := "INSERT INTO after_checks.audit_events VALUES ($1, $2)"
	if f.dialect == plugin.DialectPostgres {
		checkedDropExec(t, f.owner, "GRANT USAGE ON SCHEMA after_checks TO cleat_app")
		checkedDropExec(t, f.owner, "INSERT INTO admin.plugin_tables (plugin_name, schema_name, table_name, tenant_scoped) VALUES ('audit-log', 'after_checks', 'audit_events', true)")
	} else {
		create = "CREATE TABLE after_checks.audit_events (id uniqueidentifier PRIMARY KEY, tenant_id uniqueidentifier NOT NULL)"
		insert = "INSERT INTO after_checks.audit_events VALUES (@p1, @p2)"
	}
	auth.SetDropHooks(f.store, nil, nil, nil, nil, func() {
		checkedDropExec(t, f.owner, create)
		role := "cleat_app"
		if f.dialect == plugin.DialectMSSQL {
			role = "cleat_app_role"
		}
		checkedDropExec(t, f.owner, "GRANT SELECT, DELETE ON after_checks.audit_events TO "+role)
		checkedDropExec(t, f.owner, insert, id.String(), id.String())
	})
	defer auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
	empty := backendkit.AuditExpectation{}
	res, err := f.store.DropTenant(t.Context(), auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture",
		Incarnation: &inc, AuditExpectation: &empty})
	if err != nil || res.AuditExpectation != "matched" {
		t.Fatalf("audit relation became eligible after checks: %+v, %v", res, err)
	}
	f.assertTenant(t, id, 0, 1)
	if got := f.count(t, "after_checks.audit_events", "id", id); got != 1 {
		t.Fatalf("late event was deleted, count %d", got)
	}
}
