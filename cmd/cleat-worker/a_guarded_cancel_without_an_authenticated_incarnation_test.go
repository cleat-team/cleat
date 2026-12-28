package main

// cleat#3552 S5e-3, (o6) no authenticated incarnation, for `cancel-guarded`. Only auth.TenantStore reports the incarnation its key
// resolved to; the engine's own stores (PostgresStore, MSSQLStore, MySQLStore, ShardedStore) resolve a key against the engine's tables and
// stay legacy, and TenantStore on MySQL has no admin.tenants to join. A request authenticated by any of them has no incarnation on its
// context, so a guarded cancel cannot be made: 403 `incarnation_unauthenticated`, `guarded`, no X-Cleat-Tenant-Incarnation, and no store
// resolved or called.
//
// THE WORKER HERE IS PostgreSQL-SHAPED and has a store DOUBLE behind it: the resolvers differ, the route does not. (The MySQL answer, a 501
// that carries no `detail`, is TestAGuardedCancelAnswers501OnAMySQLWorker, on a MySQL-configured worker: a worker's dialect is not a
// property of its key resolver.) Each leg first shows the key authenticates and reaches the route, through a resolver that DOES report an
// incarnation, so the 403 is not a 401's and the zero is not an unreachable store.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cancelChainWorker serves cancel-guarded for a run the tenant `owner` owns, behind a real auth chain over whatever resolver a test hands
// it.
type cancelChainWorker struct {
	d     *cancelDouble
	owner *uuid.UUID
}

func newCancelChainWorker(t *testing.T) *cancelChainWorker {
	t.Helper()
	w := &cancelChainWorker{owner: new(uuid.UUID)}
	ms := storeServing(engine.ExposureAuth, true)
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running", TenantID: w.owner.String()}, nil
	}
	g := &guardedDouble{mockStore: ms}
	f := &fakeStoreFactory{fallback: g}
	api := newTestAPIServer(ms)
	api.store, api.factory = g, f
	mux := registerRoutes(http.NewServeMux(), api)
	w.d = &cancelDouble{g: g, factory: f, h: mux, mux: mux}
	return w
}

func (w *cancelChainWorker) through(r auth.TenantResolver, key, body string) *httptest.ResponseRecorder {
	h := composeAuthChain(w.d.h, w.d.mux, authChain{Tenants: r, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, keyedRequest(http.MethodPost, "/api/workflows/RUN/cancel-guarded", key, body))
	return rec
}

// assertNoIncarnationCancelRefusal sends cancel-guarded through a real chain over resolver, with key, and wants the 403 and no store call.
// controlResolver, when set, is a resolver that DOES report an incarnation, and the same request through it must reach the store.
func assertNoIncarnationCancelRefusal(t *testing.T, resolver auth.TenantResolver, key string, keyTenant uuid.UUID, controlResolver auth.TenantResolver, controlIncarnation int64) {
	t.Helper()
	w := newCancelChainWorker(t)
	*w.owner = keyTenant
	if controlResolver != nil {
		// CONTROL: the real TenantStore resolves this key to an incarnation, and the same request reaches the store.
		rec := w.through(controlResolver, key, fmt.Sprintf(`{"incarnation":%d}`, controlIncarnation))
		if rec.Header().Get(tenantIncarnationHeader) == "" || w.d.g.callCount() != 1 || len(w.d.factory.opened) == 0 {
			t.Fatalf("CONTROL: TenantStore did not carry an incarnation to a store call (%d %s, header %q, %d guarded call(s))",
				rec.Code, rec.Body.String(), rec.Header().Get(tenantIncarnationHeader), w.d.g.callCount())
		}
	}
	opens, calls := len(w.d.factory.opened), w.d.g.callCount()
	rec := w.through(resolver, key, `{"incarnation":1}`)
	readGuardedReply(rec).want(t, http.StatusForbidden, "incarnation_unauthenticated")
	if got, ok := rec.Header()[http.CanonicalHeaderKey(tenantIncarnationHeader)]; ok {
		t.Errorf("%s = %v on a request with no authenticated incarnation", tenantIncarnationHeader, got)
	}
	if got := len(w.d.factory.opened) - opens; got != 0 {
		t.Errorf("%d store resolution(s) for a request with no authenticated incarnation, want 0", got)
	}
	if got := w.d.g.callCount() - calls; got != 0 {
		t.Errorf("%d guarded call(s) for a request with no authenticated incarnation, want 0", got)
	}
}

func TestAGuardedCancelWithoutAnAuthenticatedIncarnationIsRefused(t *testing.T) {
	// A resolver that knows the key and reports no incarnation, with no database.
	t.Run("resolver_double", func(t *testing.T) {
		secret := auth.GenerateAPIKey()
		var h [32]byte
		copy(h[:], auth.HashAPIKey(secret))
		tenant := uuid.New()
		double := &keyTable{tenants: map[[32]byte]uuid.UUID{h: tenant}}
		if _, ok := auth.TenantResolver(double).(auth.IncarnationResolver); ok {
			t.Fatal("UNMEASURED: the double reports an incarnation")
		}
		assertNoIncarnationCancelRefusal(t, double, secret, tenant, nil, 0)
	})

	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			w := newGuardedWorker(t, g, nil)
			tenant := uuid.New()
			secret, inc := w.provision(tenant)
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
					assertNoIncarnationCancelRefusal(t, r, secret, tenant, w.ts, inc)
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
		tenant := uuid.MustParse(engine.DefaultTenantUUID)
		if err := ts.CreateAPIKey(context.Background(), tenant, "s5e3", secret); err != nil {
			t.Fatalf("UNMEASURED: seed a key: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, auth.HashAPIKey(secret)) })
		for name, r := range map[string]auth.TenantResolver{"TenantStore on MySQL": ts, "MySQLStore": engine.NewMySQLStore(db)} {
			name, r := name, r
			t.Run(name, func(t *testing.T) {
				if _, ok := r.(auth.IncarnationResolver); ok && name != "TenantStore on MySQL" {
					t.Fatalf("%T satisfies auth.IncarnationResolver", r)
				}
				assertNoIncarnationCancelRefusal(t, r, secret, tenant, nil, 0)
			})
		}
	})
}
