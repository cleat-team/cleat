package auth_test

// cleat#3552 S5e-1. The key names the incarnation of its tenant, in the same statement that resolves it, as
// the login the worker runs as (cleat_app on PostgreSQL, a cleat_app_role member on SQL Server). The
// expectations are read from the database (DropPlanHeader), never from the code under test.
//
// What this does NOT prove is that the incarnation travels to a reply: cmd/cleat-worker's tests do that.

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// keyFor provisions a live tenant and returns its first key's secret and header.
func (f *checkedDropDB) keyFor(t *testing.T, id uuid.UUID) (string, auth.DropPlanHeader) {
	t.Helper()
	res, err := f.store.ProvisionTenant(t.Context(), auth.ProvisionRequest{TenantID: id, OrgName: "incarnation-fixtures", Creator: "checked-fixture"})
	if err != nil || res.Key == nil || res.Key.Secret == "" {
		t.Fatalf("UNMEASURED: provision %s as runtime: %+v, %v", id, res, err)
	}
	return res.Key.Secret, f.header(t, id)
}

func newIncarnationDB(t *testing.T, dialect plugin.Dialect) *checkedDropDB {
	t.Helper()
	return newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
		testutil.SetupFullSchema(t, db, testutil.Dialect(dialect))
	})
}

func TestTheKeyNamesItsIncarnation(t *testing.T) {
	for _, dialect := range drainedDialects {
		t.Run(string(dialect), func(t *testing.T) {
			f := newIncarnationDB(t, dialect)
			a, b := uuid.New(), uuid.New()
			secretA, ha := f.keyFor(t, a)
			secretB, hb := f.keyFor(t, b)
			if ha.Incarnation == hb.Incarnation {
				t.Fatalf("UNMEASURED: two tenants share incarnation %d", ha.Incarnation)
			}

			t.Run("resolver", func(t *testing.T) {
				for _, c := range []struct {
					tenant uuid.UUID
					secret string
					want   int64
				}{{a, secretA, ha.Incarnation}, {b, secretB, hb.Incarnation}} {
					rk, err := f.store.ResolveAPIKeyIncarnation(t.Context(), auth.HashAPIKey(c.secret))
					if err != nil {
						t.Fatal(err)
					}
					// Read as the runtime role: a policy hiding admin.tenants from it would make this NULL,
					// and every route would read as legacy (the RLS risk the contract names).
					if !rk.HasIncarnation || rk.Incarnation != c.want {
						t.Fatalf("incarnation = %d (has %v), want %d from admin.tenants", rk.Incarnation, rk.HasIncarnation, c.want)
					}
					tid, kid, on, iss, aud, age, err := f.store.ResolveAPIKeyGrant(t.Context(), auth.HashAPIKey(c.secret))
					if err != nil {
						t.Fatal(err)
					}
					if tid != c.tenant || rk.TenantID != tid || rk.KeyID != kid || rk.ActOnBehalf != on || rk.Issuer != iss || rk.Audience != aud || rk.MaxAgeSeconds != age {
						t.Errorf("the struct and the tuple disagree: %+v against %s %s %v %q %q %d", rk, tid, kid, on, iss, aud, age)
					}
				}
			})

			t.Run("middleware", func(t *testing.T) {
				var got int64
				var have bool
				h := auth.MiddlewareWithMux(f.store, true, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					got, have = auth.TenantIncarnationFromContext(r.Context())
				}))
				req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
				req.Header.Set("Authorization", "Bearer "+secretA)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK || !have || got != ha.Incarnation {
					t.Fatalf("status %d, context incarnation %d (has %v), want %d", rec.Code, got, have, ha.Incarnation)
				}
			})

			t.Run("engine stores stay legacy", func(t *testing.T) {
				stores := map[string]auth.TenantResolver{}
				switch dialect {
				case plugin.DialectPostgres:
					pg := engine.NewPostgresStore(f.runtime)
					stores["PostgresStore"] = pg
					sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "s0"}}, []engine.WorkflowStore{pg}, []func() error{func() error { return nil }})
					if err != nil {
						t.Fatal(err)
					}
					stores["ShardedStore"] = sharded
				default:
					stores["MSSQLStore"] = engine.NewMSSQLStore(f.runtime)
				}
				for name, s := range stores {
					if _, ok := any(s).(auth.IncarnationResolver); ok {
						t.Errorf("%s satisfies auth.IncarnationResolver: only auth.TenantStore may", name)
					}
					var have bool
					h := auth.MiddlewareWithMux(s, true, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
						_, have = auth.TenantIncarnationFromContext(r.Context())
					}))
					req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
					req.Header.Set("Authorization", "Bearer "+secretA)
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					// CONTROL: the key does authenticate through this store, so "no incarnation" is not a 401.
					if rec.Code != http.StatusOK {
						t.Fatalf("%s: the key did not authenticate (%d), so this measured nothing", name, rec.Code)
					}
					if have {
						t.Errorf("%s: the request context carries an incarnation", name)
					}
				}
			})
		})
	}
}
