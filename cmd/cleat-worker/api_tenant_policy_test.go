package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

type policyRouteFixture struct {
	api           *apiServer
	handler       http.Handler
	key, operator string
}

func policyRoute(t *testing.T, stores map[string]engine.WorkflowStore) policyRouteFixture {
	t.Helper()
	key, operator := auth.GenerateAPIKey(), auth.GenerateOperatorKey()
	keys := &keyTable{tenants: map[[32]byte]uuid.UUID{sha256.Sum256([]byte(key)): uuid.MustParse(engine.DefaultTenantUUID)}, operators: map[[32]byte]auth.Operator{sha256.Sum256([]byte(operator)): {KeyID: uuid.NewString(), Scopes: auth.ScopeAdmin}}}
	api := &apiServer{store: &mockStore{}, factory: &fakeStoreFactory{byTenant: stores}, requireAuth: true}
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	return policyRouteFixture{api, composeRequestChain(mux, mux, &authChain{Tenants: keys, Operators: keys}, "header:X-Tenant", api), key, operator}
}
func policyCall(t *testing.T, handler http.Handler, key, method string, body any, header string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/api/tenant/policy", strings.NewReader(string(raw)))
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if header != "" {
		req.Header.Set("X-Tenant", header)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}
func policyObject(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func policyStore(db *sql.DB, d testutil.Dialect, tid string) engine.WorkflowStore {
	switch d {
	case testutil.DialectMySQL:
		return engine.NewMySQLStore(db)
	case testutil.DialectMSSQL:
		return engine.NewMSSQLStore(db).WithTenant(tid)
	default:
		return engine.NewPostgresStore(db).WithTenant(tid)
	}
}
func resetPolicyBounds(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`UPDATE tenant_policy_bounds SET audit_read_floor = 'writes_only', retention_events_floor_days = NULL, retention_events_ceiling_days = NULL, retention_completed_floor_days = NULL, retention_completed_ceiling_days = NULL, retention_dead_letter_floor_days = NULL, retention_dead_letter_ceiling_days = NULL`)
	if err != nil {
		t.Fatal(err)
	}
}
func TestTenantPolicyRouteOnEveryDialect(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			db := testutil.TestDB(t, d)
			resetPolicyBounds(t, db)
			t.Cleanup(func() { resetPolicyBounds(t, db); resetDefaultTenantPolicy(t, db, d) })
			st := policyStore(db, d, engine.DefaultTenantUUID)
			f := policyRoute(t, map[string]engine.WorkflowStore{engine.DefaultTenantUUID: st})
			get := func() map[string]any { return policyObject(t, policyCall(t, f.handler, f.key, "GET", nil, "")) }
			put := func(values map[string]any) *httptest.ResponseRecorder {
				values["revision"] = get()["revision"]
				return policyCall(t, f.handler, f.key, "PUT", values, "")
			}
			t.Run("round_trip", func(t *testing.T) {
				first := get()
				if first["in_effect"] != false || first["effect_notice"] == "" {
					t.Fatalf("missing effect notice: %v", first)
				}
				for _, arm := range []string{"events", "completed", "dead_letter"} {
					out := policyObject(t, put(map[string]any{"audit_read_logging": "writes_only", "retention_" + arm + "_days": 14}))
					if out["retention_"+arm+"_days"] != float64(14) || out["audit_read_logging"] != "writes_only" {
						t.Fatal(out)
					}
					out = policyObject(t, put(map[string]any{"retention_" + arm + "_forever": true}))
					if out["retention_"+arm+"_days"] != nil || out["retention_"+arm+"_forever"] != true {
						t.Fatal(out)
					}
					out = policyObject(t, put(map[string]any{"retention_" + arm + "_days": nil}))
					if out["retention_"+arm+"_days"] != nil || out["retention_"+arm+"_forever"] != nil {
						t.Fatal(out)
					}
				}
				policyObject(t, put(map[string]any{"retention_events_days": 14}))
				partial := policyObject(t, put(map[string]any{"audit_read_logging": "all"}))
				if partial["retention_events_days"] != float64(14) {
					t.Fatal("absent retention field changed", partial)
				}
				cleared := policyObject(t, put(map[string]any{"audit_read_logging": nil, "retention_events_days": nil}))
				if cleared["audit_read_logging"] != nil || cleared["retention_events_days"] != nil {
					t.Fatal("null did not clear", cleared)
				}

			})
			t.Run("operator", func(t *testing.T) {
				get()
				for _, method := range []string{"GET", "PUT"} {
					rec := policyCall(t, f.handler, f.operator, method, map[string]any{}, "")
					if rec.Code != 403 {
						t.Fatalf("operator %s: %d %s", method, rec.Code, rec.Body.String())
					}
				}
			})
			t.Run("auth_off", func(t *testing.T) {
				revision := get()["revision"]
				f.api.requireAuth = false
				defer func() { f.api.requireAuth = true }()
				mux := http.NewServeMux()
				registerRoutes(mux, f.api)
				h := composeRequestChain(mux, mux, nil, "header:X-Tenant", f.api)
				rec := policyCall(t, h, "", "PUT", map[string]any{"revision": revision, "audit_read_logging": "all"}, engine.DefaultTenantUUID)
				if rec.Code != 403 {
					t.Fatalf("auth off: %d %s", rec.Code, rec.Body.String())
				}
			})
			t.Run("floor", func(t *testing.T) {
				resetPolicyBounds(t, db)
				policyObject(t, put(map[string]any{"audit_read_logging": "writes_only"}))
				switch d {
				case testutil.DialectPostgres:
					_, err := db.Exec(`SELECT admin.tenant_policy_set_bounds('public','all',NULL,NULL,NULL,NULL,NULL,NULL)`)
					if err != nil {
						t.Fatal(err)
					}
				case testutil.DialectMSSQL:
					_, err := db.Exec(`EXEC admin.tenant_policy_set_bounds 'all',NULL,NULL,NULL,NULL,NULL,NULL`)
					if err != nil {
						t.Fatal(err)
					}
				default:
					_, err := db.Exec(`UPDATE tenant_policy_bounds SET audit_read_floor = 'all'`)
					if err != nil {
						t.Fatal(err)
					}
				}
				before := get()
				rec := put(map[string]any{"audit_read_logging": "writes_only"})
				if rec.Code != 400 || !strings.Contains(rec.Body.String(), "audit_read_floor all") {
					t.Fatalf("floor: %d %s", rec.Code, rec.Body.String())
				}
				if after := get(); !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal changed policy: %v -> %v", before, after)
				}
				resetPolicyBounds(t, db)
			})
			t.Run("retention", func(t *testing.T) {
				for _, arm := range []string{"events", "completed", "dead_letter"} {
					if _, err := db.Exec(`UPDATE tenant_policy_bounds SET retention_` + arm + `_floor_days = 7, retention_` + arm + `_ceiling_days = 30`); err != nil {
						t.Fatal(err)
					}
					policyObject(t, put(map[string]any{"retention_" + arm + "_days": 14}))
					for _, value := range []map[string]any{{"retention_" + arm + "_days": 3}, {"retention_" + arm + "_days": 31}, {"retention_" + arm + "_forever": true}} {
						before := get()
						rec := put(value)
						if rec.Code != 400 || !strings.Contains(rec.Body.String(), "retention_"+arm+"_") {
							t.Fatalf("bound: %d %s", rec.Code, rec.Body.String())
						}
						if !reflect.DeepEqual(before, get()) {
							t.Fatal("refusal changed row")
						}
					}
					resetPolicyBounds(t, db)
					policyObject(t, put(map[string]any{"retention_" + arm + "_forever": true}))
				}
			})
			t.Run("stale", func(t *testing.T) {
				old := get()["revision"]
				policyObject(t, put(map[string]any{"audit_read_logging": "all"}))
				rec := policyCall(t, f.handler, f.key, "PUT", map[string]any{"revision": old, "audit_read_logging": "writes_only"}, "")
				if rec.Code != 409 {
					t.Fatalf("stale: %d %s", rec.Code, rec.Body.String())
				}
			})
			t.Run("body", func(t *testing.T) {
				for _, body := range []any{map[string]any{"audit_read_logging": "all"}, nil, "not an object"} {
					rec := policyCall(t, f.handler, f.key, "PUT", body, "")
					if rec.Code != 400 {
						t.Fatalf("invalid object or missing revision: %d %s", rec.Code, rec.Body.String())
					}
				}

				for _, body := range []map[string]any{{"bounds": map[string]any{}}, {"revision": 12}, {"audit_read_logging": "louder"}, {"retention_events_days": 0}, {"retention_events_days": -2}, {"retention_events_days": 1.5}, {"retention_events_days": 30, "retention_events_forever": false}} {
					if _, ok := body["revision"]; !ok {
						body["revision"] = get()["revision"]
					}
					rec := policyCall(t, f.handler, f.key, "PUT", body, "")
					if rec.Code != 400 {
						t.Fatalf("body %v: %d %s", body, rec.Code, rec.Body.String())
					}
				}
			})
		})
	}
}

func TestTenantPolicyCrossTenantKnownPositive(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			db := testutil.TestDB(t, d)
			resetPolicyBounds(t, db)
			t.Cleanup(func() { resetPolicyBounds(t, db); resetDefaultTenantPolicy(t, db, d) })
			id := uuid.NewString()
			var err error
			if d == testutil.DialectPostgres {
				_, err = db.Exec(`INSERT INTO admin.tenants (tenant_id,name) VALUES ($1,$2)`, id, "policy-"+id)
			} else {
				_, err = db.Exec(`INSERT INTO admin.tenants (tenant_id,name) VALUES (@p1,@p2)`, id, "policy-"+id)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				q := `DELETE FROM admin.tenants WHERE tenant_id = $1`
				if d == testutil.DialectMSSQL {
					q = `DELETE FROM admin.tenants WHERE tenant_id = @p1`
				}
				if _, err := db.Exec(q, id); err != nil {
					t.Error(err)
				}
			})
			a, b := policyStore(db, d, engine.DefaultTenantUUID), policyStore(db, d, id)
			f := policyRoute(t, map[string]engine.WorkflowStore{engine.DefaultTenantUUID: a, id: b})
			get := func() map[string]any { return policyObject(t, policyCall(t, f.handler, f.key, "GET", nil, id)) }
			first := get()
			policyObject(t, policyCall(t, f.handler, f.key, "PUT", map[string]any{"revision": first["revision"], "audit_read_logging": "all"}, id))
			// READ: a second key proves B's route works, rather than merely refusing A.
			keyB := auth.GenerateAPIKey()
			keys := &keyTable{tenants: map[[32]byte]uuid.UUID{sha256.Sum256([]byte(keyB)): uuid.MustParse(id)}}
			mux := http.NewServeMux()
			registerRoutes(mux, f.api)
			h := composeRequestChain(mux, mux, &authChain{Tenants: keys, Operators: keys}, "header:X-Tenant", f.api)
			fresh := policyObject(t, policyCall(t, h, keyB, "GET", nil, engine.DefaultTenantUUID))
			if fresh["revision"] != nil || fresh["audit_read_logging"] != nil {
				t.Fatalf("fresh B: %v", fresh)
			}
			out := policyObject(t, policyCall(t, h, keyB, "PUT", map[string]any{"revision": nil, "audit_read_logging": "writes_only"}, engine.DefaultTenantUUID))
			if out["audit_read_logging"] != "writes_only" {
				t.Fatal(out)
			}
			if get()["audit_read_logging"] != "all" {
				t.Fatal("A redirected to B")
			}
			if policyObject(t, policyCall(t, h, keyB, "GET", nil, engine.DefaultTenantUUID))["audit_read_logging"] != "writes_only" {
				t.Fatal("B read A")
			}
		})
	}
}

type policyBoundsOnly struct{ *mockStore }

func (policyBoundsOnly) GetTenantPolicyBounds(context.Context) (engine.TenantPolicyBounds, error) {
	return engine.TenantPolicyBounds{ReadFloor: engine.ReadLoggingWritesOnly}, nil
}

type policyWriterOnly struct{ *mockStore }

func (policyWriterOnly) ReadTenantPolicyForUpdate(context.Context) (engine.TenantPolicy, engine.TenantPolicyRevision, error) {
	return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, nil
}
func (policyWriterOnly) WriteTenantPolicy(context.Context, engine.TenantPolicy, engine.TenantPolicyRevision) error {
	return engine.ErrTenantSettingsConflict
}

type policyFullCapability struct{ policyWriterOnly }

func (policyFullCapability) GetTenantPolicyBounds(context.Context) (engine.TenantPolicyBounds, error) {
	return engine.TenantPolicyBounds{ReadFloor: engine.ReadLoggingWritesOnly}, nil
}
func TestTenantPolicyMissingCapabilitiesAnswer501(t *testing.T) {
	for _, tc := range []struct {
		name   string
		store  engine.WorkflowStore
		status int
	}{
		{"neither", &mockStore{}, 501}, {"bounds_only", policyBoundsOnly{&mockStore{}}, 501},
		{"writer_only", policyWriterOnly{&mockStore{}}, 501}, {"both", policyFullCapability{policyWriterOnly{&mockStore{}}}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := policyRoute(t, map[string]engine.WorkflowStore{engine.DefaultTenantUUID: tc.store})
			rec := policyCall(t, f.handler, f.key, "GET", nil, "")
			if rec.Code != tc.status {
				t.Fatalf("capabilities: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
func TestTenantPolicyConcurrentStoreConflictIs409(t *testing.T) {
	f := policyRoute(t, map[string]engine.WorkflowStore{engine.DefaultTenantUUID: policyFullCapability{policyWriterOnly{&mockStore{}}}})
	rec := policyCall(t, f.handler, f.key, "PUT", map[string]any{"revision": nil, "audit_read_logging": "all"}, "")
	if rec.Code != 409 {
		t.Fatalf("concurrent conflict: %d %s", rec.Code, rec.Body.String())
	}
}

func resetDefaultTenantPolicy(t *testing.T, db *sql.DB, d testutil.Dialect) {
	t.Helper()
	placeholder := "$1"
	switch d {
	case testutil.DialectMySQL:
		placeholder = "?"
	case testutil.DialectMSSQL:
		placeholder = "@p1"
	}
	if _, err := db.Exec("DELETE FROM tenant_settings WHERE tenant_id = "+placeholder, engine.DefaultTenantUUID); err != nil {
		t.Error(err)
	}
}
