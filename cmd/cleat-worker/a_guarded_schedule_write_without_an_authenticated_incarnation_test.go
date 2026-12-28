package main

// cleat#3552 S5e-2, (o6) no authenticated incarnation. Only auth.TenantStore reports the incarnation its key
// resolved to; the engine's own stores (PostgresStore, MSSQLStore, MySQLStore, ShardedStore) resolve a key
// against the engine's tables and stay legacy, and TenantStore on MySQL has no admin.tenants to join. A request
// authenticated by any of them has no incarnation on its context, so a guarded write cannot be made: 403
// `incarnation_unauthenticated`, `guarded`, no X-Cleat-Tenant-Incarnation, and not one store call or transaction.
//
// THE WORKER HERE IS PostgreSQL-SHAPED and has no database behind it: the resolvers differ, the routes do not.
// (The MySQL answer, a 501 that carries no `detail`, is the (o9) file's MySQL leg, on a MySQL-configured worker:
// a worker's dialect is not a property of its key resolver.) Each leg first shows the key authenticates and
// reaches the route (the control reaches the store), so the 403 is not a 401's.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// assertNoIncarnationRefusal sends both guarded routes through a real chain over resolver, with key, and wants
// the 403 and no call. controlResolver, when set, is a resolver that DOES report an incarnation, and the same
// request through it must reach the store.
func assertNoIncarnationRefusal(t *testing.T, resolver auth.TenantResolver, key string, controlResolver auth.TenantResolver, controlIncarnation int64) {
	t.Helper()
	pid := uuid.New()
	paths := map[string]string{
		"core":   "/api/schedules/s-1/set-enabled-guarded",
		"plugin": "/schedules/" + pid.String() + "/set-enabled-guarded",
	}
	for route, path := range paths {
		route, path := route, path
		t.Run(route, func(t *testing.T) {
			w := newFakeGuardedWorker(t, true, plugin.DialectPostgres, nil)
			do := func(r auth.TenantResolver, body string) *httptest.ResponseRecorder {
				h := composeAuthChain(w.mux, w.mux, authChain{Tenants: r, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
				req := keyedRequest(http.MethodPost, path, key, body)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec
			}
			if controlResolver != nil {
				// CONTROL: the real TenantStore resolves this key to an incarnation, and the same request reaches the store.
				before := w.touched()
				rec := do(controlResolver, guardedBody(true, controlIncarnation))
				if rec.Header().Get(tenantIncarnationHeader) == "" || w.touched() == before {
					t.Fatalf("CONTROL: TenantStore did not carry an incarnation to a store call (%d %s, header %q)", rec.Code, rec.Body.String(), rec.Header().Get(tenantIncarnationHeader))
				}
			}
			before := w.touched()
			rec := do(resolver, `{"enabled":true,"incarnation":1}`)
			readGuardedReply(rec).want(t, http.StatusForbidden, "incarnation_unauthenticated")
			if got, ok := rec.Header()[http.CanonicalHeaderKey(tenantIncarnationHeader)]; ok {
				t.Errorf("%s = %v on a request with no authenticated incarnation", tenantIncarnationHeader, got)
			}
			if got := w.touched() - before; got != 0 {
				t.Errorf("%d store or database call(s) for a request with no authenticated incarnation, want 0", got)
			}
		})
	}
}

func TestAGuardedScheduleWriteWithoutAnAuthenticatedIncarnationIsRefused(t *testing.T) {
	// A resolver that knows the key and reports no incarnation, with no database.
	t.Run("resolver_double", func(t *testing.T) {
		secret := auth.GenerateAPIKey()
		var h [32]byte
		copy(h[:], auth.HashAPIKey(secret))
		double := &keyTable{tenants: map[[32]byte]uuid.UUID{h: uuid.New()}}
		if _, ok := auth.TenantResolver(double).(auth.IncarnationResolver); ok {
			t.Fatal("UNMEASURED: the double reports an incarnation")
		}
		assertNoIncarnationRefusal(t, double, secret, nil, 0)
	})

	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			w := newGuardedWorker(t, g, nil)
			secret, inc := w.provision(uuid.New())
			resolvers := map[string]auth.TenantResolver{}
			if d == testutil.DialectPostgres {
				pg := engine.NewPostgresStore(g.app)
				sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "s0"}}, []engine.WorkflowStore{pg}, []func() error{func() error { return nil }})
				if err != nil {
					t.Fatal(err)
				}
				resolvers["PostgresStore"], resolvers["ShardedStore"] = pg, sharded
			} else {
				resolvers["MSSQLStore"] = engine.NewMSSQLStore(g.app)
			}
			for name, r := range resolvers {
				name, r := name, r
				t.Run(name, func(t *testing.T) {
					if _, ok := r.(auth.IncarnationResolver); ok {
						t.Fatalf("%T satisfies auth.IncarnationResolver", r)
					}
					assertNoIncarnationRefusal(t, r, secret, w.ts, inc)
				})
			}
		})
	}

	t.Run("mysql", func(t *testing.T) {
		requireGuardedScheduleDialect(t, testutil.DialectMySQL)
		db := testutil.TestDB(t, testutil.DialectMySQL)
		ts, err := auth.NewTenantStoreForDialect(db, auth.DialectMySQL)
		if err != nil {
			t.Fatal(err)
		}
		secret := auth.GenerateAPIKey()
		if err := ts.CreateAPIKey(context.Background(), uuid.MustParse(engine.DefaultTenantUUID), "s5e2", secret); err != nil {
			t.Fatalf("UNMEASURED: seed a key: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, auth.HashAPIKey(secret)) })
		for name, r := range map[string]auth.TenantResolver{"TenantStore on MySQL": ts, "MySQLStore": engine.NewMySQLStore(db)} {
			name, r := name, r
			t.Run(name, func(t *testing.T) {
				if _, ok := r.(auth.IncarnationResolver); ok && name != "TenantStore on MySQL" {
					t.Fatalf("%T satisfies auth.IncarnationResolver", r)
				}
				assertNoIncarnationRefusal(t, r, secret, nil, 0)
			})
		}
	})
}
