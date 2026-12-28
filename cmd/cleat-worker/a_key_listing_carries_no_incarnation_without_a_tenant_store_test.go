package main

// cleat#3552 S5e-1. Only auth.TenantStore reports an incarnation. The engine's own stores (PostgresStore,
// MSSQLStore, MySQLStore, ShardedStore) resolve a key against the engine's tables and stay legacy, and
// TenantStore on MySQL has no admin.tenants to join (D41). On each of those, behind the real chain, GET
// /api/keys authenticates and carries NO X-Cleat-Tenant-Incarnation.
//
// Real stores, not fakes: the test goes red if one of them starts reporting an incarnation, which a fake
// that reports none could never say. Each leg first shows the key authenticates (200), so the absence of
// the header is not a 401's.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

func TestTheKeyListingCarriesNoIncarnationWithoutATenantStore(t *testing.T) {
	for _, dialect := range []string{auth.DialectPostgres, auth.DialectMSSQL, auth.DialectMySQL} {
		t.Run(dialect, func(t *testing.T) {
			var resolvers map[string]auth.TenantResolver
			var secret string
			var keys *auth.TenantStore
			switch dialect {
			case auth.DialectMySQL:
				db := testutil.TestDB(t, testutil.DialectMySQL)
				ts, err := auth.NewTenantStoreForDialect(db, dialect)
				if err != nil {
					t.Fatal(err)
				}
				secret = auth.GenerateAPIKey()
				if err := ts.CreateAPIKey(context.Background(), uuid.MustParse(engine.DefaultTenantUUID), "s5e1", secret); err != nil {
					t.Fatalf("seed a key: %v", err)
				}
				t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, auth.HashAPIKey(secret)) })
				keys = ts
				// TenantStore itself on MySQL (no join, D41), and the engine's MySQLStore.
				resolvers = map[string]auth.TenantResolver{"TenantStore on MySQL": ts, "MySQLStore": engine.NewMySQLStore(db)}
			default:
				f := newIncarnationHTTP(t, dialect)
				var inc int64
				secret, inc = f.provision(t, uuid.New())
				if inc <= 0 {
					t.Fatalf("UNMEASURED: incarnation %d", inc)
				}
				keys = f.ts
				if dialect == auth.DialectPostgres {
					pg := engine.NewPostgresStore(f.app)
					sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "s0"}}, []engine.WorkflowStore{pg}, []func() error{func() error { return nil }})
					if err != nil {
						t.Fatal(err)
					}
					resolvers = map[string]auth.TenantResolver{"PostgresStore": pg, "ShardedStore": sharded}
				} else {
					resolvers = map[string]auth.TenantResolver{"MSSQLStore": engine.NewMSSQLStore(f.app)}
				}
			}
			for name, r := range resolvers {
				t.Run(name, func(t *testing.T) {
					if _, ok := r.(auth.IncarnationResolver); ok && name != "TenantStore on MySQL" {
						t.Fatalf("%T satisfies auth.IncarnationResolver", r)
					}
					enableAdminRoutes(t)
					api, _, _, _ := twoTenantServer(t, true)
					api.keys = keys
					mux := http.NewServeMux()
					registerRoutes(mux, api)
					h := composeAuthChain(mux, mux, authChain{Tenants: r, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
					req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
					req.Header.Set("Authorization", "Bearer "+secret)
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("the key did not list (%d %s), so the missing header measures nothing", rec.Code, rec.Body.String())
					}
					if got, ok := rec.Header()[http.CanonicalHeaderKey(tenantIncarnationHeader)]; ok {
						t.Errorf("%s answered %s %v: it must report no incarnation", name, tenantIncarnationHeader, got)
					}
				})
			}
		})
	}
}
