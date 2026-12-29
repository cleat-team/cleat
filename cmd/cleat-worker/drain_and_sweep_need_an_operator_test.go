package main

// cleat#5297: POST /api/admin/drain, POST /api/admin/retention/sweep and GET /api/admin/capabilities
// require an operator credential, and GET /api/admin/health answers anything else with the five facts
// /livez and /readyz already publish. Before this, --enable-admin-api let ANY tenant's key stop the
// shared worker.
//
// Every test calls enableAdminRoutes first: the sweep re-checks the flag itself and would answer 404.
// A server with requireAuth false is the control that pins the --require-auth=false rule.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

const operatorOnlyRefusal = `{"error":"this route requires an operator credential"}`

func asAdminOperator(req *http.Request) *http.Request {
	return req.WithContext(auth.WithOperator(req.Context(),
		auth.Operator{KeyID: "8d264f39-9c52-4623-aa1d-258c7bcc34d7", Scopes: auth.ScopeAdmin}))
}

func asTenantKey(req *http.Request) *http.Request {
	return req.WithContext(auth.WithTenantID(req.Context(), uuid.MustParse(tenantA)))
}

func serveAdmin(api *apiServer, req *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func authOnServer(t *testing.T, requireAuth bool) *apiServer {
	t.Helper()
	enableAdminRoutes(t)
	api, _, _, _ := twoTenantServer(t, requireAuth)
	return api
}

// T1, T1b: a tenant key is refused with the provision routes' own 403 and the worker is not touched.
func TestATenantKeyCannotDrainTheWorker(t *testing.T) {
	api := authOnServer(t, true)
	rec := serveAdmin(api, asTenantKey(httptest.NewRequest(http.MethodPost, "/api/admin/drain", nil)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a tenant key on POST /api/admin/drain = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != operatorOnlyRefusal {
		t.Errorf("refusal body = %s, want %s", got, operatorOnlyRefusal)
	}
	if api.worker.draining.Load() {
		t.Fatal("the refused request still set the worker draining")
	}

	// Known positive: the same server, an admin operator, drains.
	rec = serveAdmin(api, asAdminOperator(httptest.NewRequest(http.MethodPost, "/api/admin/drain", nil)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("an admin operator on POST /api/admin/drain = %d %s, want 202", rec.Code, rec.Body.String())
	}
	if !api.worker.draining.Load() {
		t.Error("the operator's drain did not set the worker draining")
	}
}

// T2, T2b: the refusal comes before the body is read. A negative window is the handler's own 400, so a 403
// here proves nothing was decoded or run.
func TestATenantKeyCannotRunARetentionSweep(t *testing.T) {
	api := authOnServer(t, true)
	body := `{"older_than":"-1h"}`
	rec := serveAdmin(api, asTenantKey(httptest.NewRequest(http.MethodPost, "/api/admin/retention/sweep", strings.NewReader(body))))
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != operatorOnlyRefusal {
		t.Fatalf("a tenant key on POST /api/admin/retention/sweep = %d %s, want the 403 refusal", rec.Code, rec.Body.String())
	}
	rec = serveAdmin(api, asAdminOperator(httptest.NewRequest(http.MethodPost, "/api/admin/retention/sweep", strings.NewReader(body))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an admin operator with the same body = %d %s, want the handler's 400, which proves it was reached", rec.Code, rec.Body.String())
	}
}

// T3: with --require-auth=false there is no credential to present, so the routes stay open (the startup
// warning says EVERYONE).
func TestWithAuthOffNoCredentialStillDrains(t *testing.T) {
	api := authOnServer(t, false)
	rec := serveAdmin(api, httptest.NewRequest(http.MethodPost, "/api/admin/drain", nil))
	if rec.Code != http.StatusAccepted || !api.worker.draining.Load() {
		t.Fatalf("auth off, no credential: POST /api/admin/drain = %d %s draining=%v, want 202 and draining",
			rec.Code, rec.Body.String(), api.worker.draining.Load())
	}
}

func seedHealthDetail(api *apiServer) []string {
	w := api.worker
	w.observeDBProbe(w.dbReach.now(), time.Second, errors.New("dial tcp db-prod-3.internal:5432: password authentication failed for user cleat_app"))
	now := time.Now()
	w.healthTracker.now = func() time.Time { return now }
	w.healthTracker.registerLoop("reaper_of_secrets")
	now = now.Add(10 * time.Minute)
	w.memoryController = &MemoryController{pressure: 0.73}
	w.plugList = []*plugin.LoadedPlugin{{Plugin: &healthPlugin{name: "pagerduty-alert", err: errors.New("no enabled configs")}, Healthy: true}}
	w.refreshPluginHealth()
	return []string{"reaper_of_secrets", "pagerduty-alert", "no enabled configs", "db-prod-3", "5432", "cleat_app", "0.73", "password"}
}

func jsonKeysOf(t *testing.T, raw string) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, raw)
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// T4, T4b: a tenant key reads exactly the five public facts; the operator reads the detail, which is the
// known positive that makes the tenant body's absence of it evidence.
func TestATenantKeyReadsOnlyTheFivePublicHealthFacts(t *testing.T) {
	api := authOnServer(t, true)
	leaks := seedHealthDetail(api)

	rec := serveAdmin(api, asTenantKey(httptest.NewRequest(http.MethodGet, "/api/admin/health", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("a tenant key on GET /api/admin/health = %d %s, want 200", rec.Code, rec.Body.String())
	}
	got := jsonKeysOf(t, rec.Body.String())
	want := []string{"degraded", "draining", "live", "not_ready", "ready"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tenant health keys = %v, want exactly %v", got, want)
	}
	for _, leak := range leaks {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("tenant health body contains %q: %s", leak, rec.Body.String())
		}
	}

	rec = serveAdmin(api, asAdminOperator(httptest.NewRequest(http.MethodGet, "/api/admin/health", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("an admin operator on GET /api/admin/health = %d %s, want 200", rec.Code, rec.Body.String())
	}
	for _, key := range []string{"stale_loops", "loops_blocked_on_database", "plugins", "memory_pressure", "database", "schema"} {
		if !strings.Contains(rec.Body.String(), `"`+key+`"`) {
			t.Errorf("operator health lacks %q, so the tenant check above has nothing to compare against: %s", key, rec.Body.String())
		}
	}
	for _, leak := range []string{"reaper_of_secrets", "pagerduty-alert", "no enabled configs", "db-prod-3", "0.73"} {
		if !strings.Contains(rec.Body.String(), leak) {
			t.Errorf("operator health does not show %q: %s", leak, rec.Body.String())
		}
	}
}

// T5, T5b: capabilities refuse a tenant key before the change-feed switch is read.
func TestATenantKeyCannotReadTheCapabilityAdvertisement(t *testing.T) {
	api, mux, reads := capabilitiesServer(t, engine.DialectPostgres, false, false, nil, false)
	api.requireAuth = true
	do := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := do(asTenantKey(httptest.NewRequest(http.MethodGet, "/api/admin/capabilities", nil)))
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != operatorOnlyRefusal {
		t.Fatalf("a tenant key on GET /api/admin/capabilities = %d %s, want the 403 refusal", rec.Code, rec.Body.String())
	}
	if *reads != 0 {
		t.Errorf("the change-feed switch was read %d times for a refused caller, want 0", *reads)
	}
	rec = do(asAdminOperator(httptest.NewRequest(http.MethodGet, "/api/admin/capabilities", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("an admin operator on GET /api/admin/capabilities = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if _, err := contract.ParseServed(rec.Body.Bytes()); err != nil {
		t.Errorf("the operator's body does not parse as a served advertisement: %v", err)
	}
	if *reads != 1 {
		t.Errorf("the change-feed switch was read %d times for the operator, want 1", *reads)
	}
}

// T6: the composed chain as main builds it, with real keys. A tenant key and a provision-scoped operator
// key are both refused; only the admin-scoped operator key drains.
func TestOnARealChainOnlyAnAdminOperatorKeyDrainsSweepsOrReadsCapabilities(t *testing.T) {
	f := buildChain(t, false)
	f.api.readChangeFeedSwitch = func(context.Context) (bool, error) { return false, nil }

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/admin/drain"},
		{http.MethodPost, "/api/admin/retention/sweep"},
		{http.MethodGet, "/api/admin/capabilities"},
	} {
		for name, key := range map[string]string{"tenant": f.tenantAKey, "provision operator": f.provisionKey} {
			if w := f.do(tc.method, tc.path, key); w.Code != http.StatusForbidden {
				t.Errorf("%s key on %s %s = %d %s, want 403", name, tc.method, tc.path, w.Code, strings.TrimSpace(w.Body.String()))
			}
		}
	}
	if f.api.worker.draining.Load() {
		t.Fatal("a refused key set the worker draining")
	}
	if w := f.do(http.MethodGet, "/api/admin/capabilities", f.adminKey); w.Code != http.StatusOK {
		t.Errorf("admin operator on capabilities = %d %s, want 200 (known positive)", w.Code, strings.TrimSpace(w.Body.String()))
	}
	if w := f.do(http.MethodPost, "/api/admin/drain", f.adminKey); w.Code != http.StatusAccepted || !f.api.worker.draining.Load() {
		t.Errorf("admin operator on drain = %d %s draining=%v, want 202 and draining", w.Code, strings.TrimSpace(w.Body.String()), f.api.worker.draining.Load())
	}
	w := f.do(http.MethodGet, "/api/admin/health", f.tenantAKey)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant key on health = %d %s, want 200", w.Code, w.Body.String())
	}
	if got := jsonKeysOf(t, w.Body.String()); len(got) != 5 {
		t.Errorf("tenant key on health got keys %v, want the five public facts", got)
	}
}
