package main

// cleat#3552 S5e-1, (o7). GET /api/keys carries X-Cleat-Tenant-Incarnation, and the value is the one the key's
// OWN resolution statement returned, as the login the worker runs as (cleat_app on PostgreSQL, a
// cleat_app_role login on SQL Server), through the real chain and the real store.
//
// The held case is the one that matters. A request authenticated as incarnation I1 is held after the key is
// resolved. Meanwhile the tenant is dropped, its tombstone cleared and the id recreated as I2. On release the
// reply must still say I1: a handler that read admin.tenants at reply time would say I2, and the caller would
// believe it had acted on the tenant it meant. Every expected value is read from the database.

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine/testutil"
)

// incarnationHTTP is a worker over a real database as the app login: the real TenantStore resolves keys and
// serves /api/keys, and the chain is the one main.go composes.
type incarnationHTTP struct {
	dialect string
	owner   *sql.DB
	app     *sql.DB
	ts      *auth.TenantStore
	mux     *http.ServeMux
	held    *heldChain
	ph1     string
	org     string
}

func newIncarnationHTTP(t *testing.T, dialect string) *incarnationHTTP {
	t.Helper()
	owner := testutil.TestDB(t, testutil.Dialect(dialect))
	var appDSN, driver, ph1 string
	switch dialect {
	case auth.DialectPostgres:
		appDSN, driver, ph1 = pgAppRoleDSN(t, owner, testutil.PostgresTestDSN()), "postgres", "$1"
	default:
		appDSN, driver, ph1 = mssqlAppRoleDSN(t, owner, os.Getenv("CLEAT_TEST_MSSQL")), "sqlserver", "@p1"
	}
	app, err := sql.Open(driver, appDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	ts, err := auth.NewTenantStoreForDialect(app, dialect)
	if err != nil {
		t.Fatal(err)
	}
	enableAdminRoutes(t)
	api, _, _, _ := twoTenantServer(t, true)
	api.keys = ts
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	f := &incarnationHTTP{dialect: dialect, owner: owner, app: app, ts: ts, mux: mux, ph1: ph1, org: "s5e1-" + uuid.NewString()}
	f.held = newHeldChain(t, mux, mux, authChain{Tenants: ts, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
	t.Cleanup(func() { _, _ = owner.Exec(`DELETE FROM admin.orgs WHERE name = `+ph1, f.org) })
	return f
}

// provision makes tenant id live (as the app login) and returns its key's secret and its incarnation, read from
// the database. It registers the cleanup of everything the tenant leaves behind.
func (f *incarnationHTTP) provision(t *testing.T, id uuid.UUID) (secret string, incarnation int64) {
	t.Helper()
	res, err := f.ts.ProvisionTenant(context.Background(), auth.ProvisionRequest{TenantID: id, OrgName: f.org, Creator: "s5e1-fixture"})
	if err != nil || res.Key == nil {
		t.Fatalf("UNMEASURED: provision %s: %+v, %v", id, res, err)
	}
	h, err := f.ts.DropPlanHeader(context.Background(), id)
	if err != nil || h.Incarnation <= 0 {
		t.Fatalf("UNMEASURED: the drop plan header of %s = %+v, %v", id, h, err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM admin.tenant_api_keys WHERE tenant_id = ` + f.ph1,
			`DELETE FROM admin.tenant_tombstones WHERE dropped_tenant_id = ` + f.ph1,
			`DELETE FROM admin.tenants WHERE tenant_id = ` + f.ph1,
		} {
			_, _ = f.owner.Exec(q, id.String())
		}
	})
	return res.Key.Secret, h.Incarnation
}

// recreate drops tenant id, clears its tombstone and provisions the id again: a second incarnation.
func (f *incarnationHTTP) recreate(t *testing.T, id uuid.UUID) (secret string, incarnation int64) {
	t.Helper()
	ctx := context.Background()
	if err := f.ts.SetTenantSuspended(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ts.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "s5e1-fixture"}); err != nil {
		t.Fatalf("drop the first incarnation: %v", err)
	}
	if _, err := f.ts.DeleteTombstone(ctx, id); err != nil {
		t.Fatalf("clear the tombstone: %v", err)
	}
	return f.provision(t, id)
}

func (f *incarnationHTTP) get(t *testing.T, h http.Handler, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheKeyListingNamesItsIncarnation(t *testing.T) {
	for _, dialect := range []string{auth.DialectPostgres, auth.DialectMSSQL} {
		t.Run(dialect, func(t *testing.T) {
			f := newIncarnationHTTP(t, dialect)
			id := uuid.New()
			key1, i1 := f.provision(t, id)

			// (o7) plain. The probe is the known positive for everything below: a chain that put no
			// incarnation on the context at all would fail it, and would pass the "I2" assertions vacuously.
			rec := f.get(t, f.held.Handler, key1)
			if rec.Code != http.StatusOK || rec.Header().Get(tenantIncarnationHeader) != strconv.FormatInt(i1, 10) {
				t.Fatalf("plain: %d %s %q, want 200 and %s %d read from admin.tenants", rec.Code, rec.Body.String(), rec.Header().Get(tenantIncarnationHeader), tenantIncarnationHeader, i1)
			}

			// SQL Server: the statement that ran, the second thing this case measures. The Go string says
			// REPEATABLEREAD; the plan cache says whether the server ran a statement that carries it. The
			// count is read BEFORE the probe and must grow, so an entry left by an earlier run on a database
			// that is not fresh cannot satisfy it.
			if dialect == auth.DialectMSSQL {
				before := f.executedKeyStatements(t)
				if rec := f.get(t, f.held.Handler, key1); rec.Code != http.StatusOK {
					t.Fatalf("the probe was %d", rec.Code)
				}
				if after := f.executedKeyStatements(t); after <= before {
					t.Errorf("executions of a statement over admin.tenant_api_keys with REPEATABLEREAD and the incarnation join: %d before the probe, %d after, want a rise", before, after)
				}
			}

			// (o7) held.
			held := f.held.Hold(func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
				r.Header.Set("Authorization", "Bearer "+key1)
				return r
			}())
			if !held.Seen.HasIncarnation || held.Seen.Incarnation != i1 {
				t.Fatalf("the chain handed the held request incarnation %+v, want %d", held.Seen, i1)
			}
			key2, i2 := f.recreate(t, id)
			if i2 == i1 {
				t.Fatalf("UNMEASURED: the recreated tenant has incarnation %d, the same as the first; the case needs two", i2)
			}
			held.NoReplyYet()
			f.held.Release()
			rec = held.Wait()
			if rec.Code != http.StatusOK {
				t.Fatalf("held reply = %d %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get(tenantIncarnationHeader); got != strconv.FormatInt(i1, 10) {
				t.Errorf("the held request authenticated as incarnation %d and the tenant is now %d, but the reply says %q", i1, i2, got)
			}
			// I2's own key replies I2, so the two values are distinguishable through this very route.
			rec = f.get(t, f.held.Handler, key2)
			if rec.Code != http.StatusOK || rec.Header().Get(tenantIncarnationHeader) != strconv.FormatInt(i2, 10) {
				t.Errorf("I2's key: %d %q, want 200 and %d", rec.Code, rec.Header().Get(tenantIncarnationHeader), i2)
			}
			if rec := f.get(t, f.held.Handler, key1); rec.Code != http.StatusUnauthorized {
				t.Errorf("I1's key after the drop = %d, want 401: the drop took the key with it", rec.Code)
			}
		})
	}
}

// executedKeyStatements counts the executions the plan cache holds for the key-resolution statement of this
// database: one over admin.tenant_api_keys that carries REPEATABLEREAD and joins the tenant's incarnation.
//
// The last predicate is not decoration. This query's OWN text contains all three LIKE patterns, so it is in the
// plan cache matching itself, and its execution count rose with every call: the first version passed with the
// hint deleted from the statement (found by that mutation, not by reading it).
func (f *incarnationHTTP) executedKeyStatements(t *testing.T) int64 {
	t.Helper()
	var n int64
	err := f.owner.QueryRow(`SELECT ISNULL(SUM(qs.execution_count), 0)
		FROM sys.dm_exec_query_stats qs
		CROSS APPLY sys.dm_exec_sql_text(qs.sql_handle) st
		CROSS APPLY sys.dm_exec_plan_attributes(qs.plan_handle) pa
		WHERE pa.attribute = N'dbid' AND CONVERT(int, pa.value) = DB_ID()
		  AND st.text LIKE N'%admin.tenant_api_keys%' AND st.text LIKE N'%REPEATABLEREAD%' AND st.text LIKE N'%t.incarnation%'
		  AND st.text NOT LIKE N'%dm_exec_query_stats%'`).Scan(&n)
	if err != nil {
		t.Fatalf("UNMEASURED: the plan cache could not be read (%v); this leg needs VIEW SERVER STATE", err)
	}
	return n
}
