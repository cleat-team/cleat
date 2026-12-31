package webhookingest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/eventtriggers"
	"github.com/cleat-team/cleat/plugins/plugintest"
)

// TestATenantsWebhookSourcesAreCapped pins cleat#5299's webhook ceiling on every
// real backend: creates under it are 201, the one over it is 429 naming the key
// and the limit and stores NO secret, a soft-deleted source stops counting, and
// another tenant's count is separate.
//
// The ceiling is set to (sources the tenant already has) + 2 because
// webhook_sources has no per-test isolation: other tests' sources may be there.
func TestATenantsWebhookSourcesAreCapped(t *testing.T) {
	for _, be := range configuredBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedSourceSecrets(t, be)

			ctx := context.Background()
			dialect := plugin.Dialect(string(be.Dialect))
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
			testutil.SetupFullSchema(t, be.DB, be.Dialect)

			p := &Plugin{dialect: dialect, logger: quiet}
			// eventtriggers too: a delete cancels the source's pending events in its
			// own table (same pairing as the deleted-source multidb test).
			et := &eventtriggers.Plugin{}
			if err := et.Init(ctx, &plugin.Environment{Dialect: dialect, Logger: quiet}); err != nil {
				t.Fatalf("eventtriggers Init: %v", err)
			}
			if err := plugin.RunMigrations(ctx, be.DB, dialect, nil,
				[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}, {Plugin: et, Healthy: true}}); err != nil {
				t.Fatalf("migrations: %v", err)
			}
			key := make([]byte, 32)
			for i := range key {
				key[i] = 0x5a
			}
			ring, err := engine.NewKeyRing(engine.VersionedKey{Version: 1, Key: key})
			if err != nil {
				t.Fatalf("key ring: %v", err)
			}
			p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: dialect}
			p.secrets = engine.NewPluginSecrets(engine.NewSecretStoreWithRing(be.DB, string(dialect), ring))
			p.env = &plugin.Environment{Dialect: dialect, Logger: quiet}

			tenantA := uuid.MustParse(engine.DefaultTenantUUID)
			ctxA := auth.WithTenantID(context.Background(), tenantA)
			existing, err := p.liveSourceCount(ctxA, tenantA)
			if err != nil {
				t.Fatalf("count existing sources: %v", err)
			}
			p.maxSourcesPerTenant = existing + 2

			var created []string
			defer func() {
				conn := be.CrossTenantConn(t, context.Background(), "cleat#5299: removing the sources this test created")
				for _, id := range created {
					_, _ = plugintest.ExecRebound(t, context.Background(), conn, dialect,
						`DELETE FROM webhook_sources WHERE id = $1`, id)
				}
			}()

			create := func(c context.Context, name string) *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", "/ingest/sources", strings.NewReader(
					`{"name":"`+name+`","source_type":"github","secret":"test-secret"}`)).WithContext(c)
				rec := httptest.NewRecorder()
				p.handleCreateSource(rec, req)
				return rec
			}
			mustCreate := func(c context.Context, name string) string {
				rec := create(c, name)
				if rec.Code != http.StatusCreated {
					t.Fatalf("create %s: want 201, got %d: %s", name, rec.Code, rec.Body.String())
				}
				var m map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
					t.Fatalf("decode: %v", err)
				}
				id := m["id"].(string)
				created = append(created, id)
				return id
			}

			first := mustCreate(ctxA, "cap-1")
			mustCreate(ctxA, "cap-2")

			secretsBefore := countSourceSecrets(t, be, tenantA)
			rec := create(ctxA, "cap-3")
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("the create over the ceiling: want 429, got %d: %s", rec.Code, rec.Body.String())
			}
			msg := rec.Body.String()
			if !strings.Contains(msg, maxSourcesConfigKey) || !strings.Contains(msg, "at most") {
				t.Errorf("the refusal does not name the limit and its key: %s", msg)
			}
			if got := countSourceSecrets(t, be, tenantA); got != secretsBefore {
				t.Errorf("a refused create left %d secret(s) behind (%d before, %d after)", got-secretsBefore, secretsBefore, got)
			}

			// A soft-deleted source stops counting.
			delReq := httptest.NewRequest("DELETE", "/ingest/sources/"+first, nil).WithContext(ctxA)
			delReq.SetPathValue("id", first)
			delRec := httptest.NewRecorder()
			p.handleDeleteSource(delRec, delReq)
			if delRec.Code != http.StatusNoContent {
				t.Fatalf("delete: want 204, got %d: %s", delRec.Code, delRec.Body.String())
			}
			mustCreate(ctxA, "cap-4")

			// Another tenant is counted separately. MySQL has a single-tenant guard
			// (migrations/mysql/001_schema.sql), and tenant_secrets references admin.tenants there,
			// so this arm is UNMEASURED on MySQL.
			if be.Dialect == testutil.DialectMySQL {
				t.Log("UNMEASURED on mysql: a second tenant cannot be created (single-tenant guard)")
				return
			}
			tenantB := uuid.New()
			admin := be.CrossTenantConn(t, ctx, "cleat#5299: a second tenant for the per-tenant count")
			if _, err := plugintest.ExecRebound(t, ctx, admin, dialect,
				`INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`, tenantB, "cap-5299-"+tenantB.String()); err != nil {
				t.Fatalf("seed tenant B: %v", err)
			}
			ctxB := auth.WithTenantID(context.Background(), tenantB)
			defer func() {
				plugintest.RemoveTenantSecretsWithPrefix(t, be.DB, be.Dialect, tenantB.String(), secretPrefix())
				_, _ = plugintest.ExecRebound(t, context.Background(), admin, dialect,
					`DELETE FROM webhook_sources WHERE tenant_id = $1`, tenantB)
				_, _ = plugintest.ExecRebound(t, context.Background(), admin, dialect,
					`DELETE FROM admin.tenants WHERE tenant_id = $1`, tenantB)
			}()
			p.maxSourcesPerTenant = 2
			mustCreate(ctxB, "b-1")
			mustCreate(ctxB, "b-2")
			if rec := create(ctxB, "b-3"); rec.Code != http.StatusTooManyRequests {
				t.Errorf("tenant B's third create: want 429, got %d", rec.Code)
			}
		})
	}
}

func countSourceSecrets(t *testing.T, be testutil.PluginTestBackend, tid uuid.UUID) int {
	t.Helper()
	conn := be.CrossTenantConn(t, context.Background(), "cleat#5299: counting the secrets a refused create might leave")
	var n int
	q := `SELECT COUNT(*) FROM tenant_secrets WHERE tenant_id = $1 AND LEFT(name, ` +
		strconv.Itoa(len(secretPrefix())) + `) = $2`
	if err := plugintest.QueryRowRebound(t, context.Background(), conn, plugin.Dialect(string(be.Dialect)), q,
		tid, secretPrefix()).Scan(&n); err != nil {
		t.Fatalf("count tenant_secrets: %v", err)
	}
	return n
}

// configuredBackends is testutil.NewPluginTestBackends without its "PostgreSQL is
// always attempted" rule, so a run with only the MySQL (or only the SQL Server)
// DSN set runs that dialect instead of skipping the whole test. Each dialect
// whose DSN is set must connect (the helpers Fatal on failure). With NO dialect
// configured it attempts PostgreSQL, exactly as NewPluginTestBackends does, so
// the one skip site stays inside testutil.TestDB and this adds none.
func configuredBackends(t *testing.T) []testutil.PluginTestBackend {
	t.Helper()
	pgSet := os.Getenv("CLEAT_TEST_POSTGRES") != "" || os.Getenv("CLEAT_TEST_DB") != ""
	mySet := os.Getenv("CLEAT_TEST_MYSQL") != ""
	msSet := os.Getenv("CLEAT_TEST_MSSQL") != ""
	var out []testutil.PluginTestBackend
	if pgSet || (!mySet && !msSet) {
		db := testutil.TestDB(t, testutil.DialectPostgres)
		out = append(out, testutil.PluginTestBackend{Name: "postgres", Dialect: testutil.DialectPostgres, DB: db, Cleanup: func() { db.Close() }})
	}
	if mySet {
		db := testutil.MySQLTestDB(t)
		out = append(out, testutil.PluginTestBackend{Name: "mysql", Dialect: testutil.DialectMySQL, DB: db, Cleanup: func() { db.Close() }})
	}
	if msSet {
		db := testutil.MSSQLTestDB(t)
		out = append(out, testutil.PluginTestBackend{Name: "mssql", Dialect: testutil.DialectMSSQL, DB: db, Cleanup: func() { db.Close() }})
	}
	return out
}
