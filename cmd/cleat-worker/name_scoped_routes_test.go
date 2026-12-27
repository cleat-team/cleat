package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// nameScopedMux serves the real route inventory over ms, so a request goes
// through the mux's own path matching, as the worker's does.
func nameScopedMux(ms *mockStore) *http.ServeMux {
	mux := http.NewServeMux()
	registerRoutes(mux, newTestAPIServer(ms))
	return mux
}

func serveNameScoped(mux *http.ServeMux, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, asTenant(httptest.NewRequest(method, target, nil), tenantA))
	return rec
}

// W1 (cleat#5032): a name containing "/" reaches the store whole on every
// name-scoped worker family. On develop the decoded path was split on "/", so the
// %2F became a separator and each of these was a 404 or addressed another name.
func TestNameScopedRoutesAddressASlashThroughTheMux(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	note := func(what, name string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, what+" "+name)
	}
	ms := &mockStore{
		deleteScheduleFn: func(_ context.Context, name string) error { note("delete", name); return nil },
		setScheduleEnabledFn: func(_ context.Context, name string, on bool) error {
			if on {
				note("enable", name)
			} else {
				note("disable", name)
			}
			return nil
		},
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			note("defs", name)
			return []engine.WorkflowDef{{Name: name, Version: 1}}, nil
		},
		getWorkflowTagsFn: func(_ context.Context, name string) (map[string]int, error) {
			note("tags", name)
			return map[string]int{"stable": 1}, nil
		},
		getRoutingRulesFn: func(_ context.Context, name string) ([]engine.RoutingRule, error) {
			note("routing", name)
			return nil, nil
		},
	}
	mux := nameScopedMux(ms)
	for _, c := range []struct {
		method, target, want string
	}{
		{http.MethodDelete, "/api/schedules/team%2Fx", "delete team/x"},
		{http.MethodPost, "/api/schedules/team%2Fx/enable", "enable team/x"},
		{http.MethodPost, "/api/schedules/team%2Fx/disable", "disable team/x"},
		{http.MethodGet, "/api/workflows/a%2Fb/tags", "tags a/b"},
		{http.MethodGet, "/api/workflows/a%2Fb/routing", "routing a/b"},
		{http.MethodGet, "/api/versions/by-name/a%2Fb", "defs a/b"},
		{http.MethodGet, "/api/versions/by-name/a%2Fb/tags", "tags a/b"},
		// An encoded static prefix is matched decoded by the mux, and is served.
		{http.MethodDelete, "/api/%73chedules/team%2Fx", "delete team/x"},
		{http.MethodGet, "/api/workflows/a%2Fb/t%61gs", "tags a/b"},
	} {
		t.Run(c.method+" "+c.target, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			rec := serveNameScoped(mux, c.method, c.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d %s, want 200", c.method, c.target, rec.Code, rec.Body.String())
			}
			mu.Lock()
			defer mu.Unlock()
			found := false
			for _, s := range seen {
				if s == c.want {
					found = true
				}
			}
			if !found {
				t.Errorf("store calls were %q, want one of %q", seen, c.want)
			}
		})
	}
}

// W1b (cleat#5032): the start route is the one openapi.go writes as
// /api/workflows/a%2Fb/start, so a slash name must reach handleStartWorkflow
// whole through the mux -- without a database, unlike the Python-client test.
func TestStartRouteAddressesASlashNameThroughTheMux(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	ms := &mockStore{
		listVersionsFn: func(_ context.Context, name string) ([]int, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, name)
			return nil, nil // undeployed: the handler stops here with a 404
		},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/a%2Fb/start", strings.NewReader(`{"input":{}}`))
	req.Header.Set("Content-Type", "application/json")
	nameScopedMux(ms).ServeHTTP(rec, asTenant(req, tenantA))
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "a/b" {
		t.Fatalf("ListVersions was asked for %q, want [\"a/b\"]; response %d %s", asked, rec.Code, rec.Body.String())
	}
}

// W2 (cleat#5030): the read an internal definition's tags needs is separate from
// the exposure-gated one, which keeps answering 404 for it.
func TestTheInternalTagsReadIsSeparateFromTheExposureGatedRoute(t *testing.T) {
	ms := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			if name != "child" {
				return nil, nil
			}
			return []engine.WorkflowDef{{Name: "child", Version: 1, Exposure: engine.ExposureInternal}}, nil
		},
		getWorkflowTagsFn: func(context.Context, string) (map[string]int, error) {
			return map[string]int{"stable": 1}, nil
		},
	}
	mux := nameScopedMux(ms)

	rec := serveNameScoped(mux, http.MethodGet, "/api/workflows/child/tags")
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/workflows/child/tags = %d %s, want the exposure-gated 404 kept", rec.Code, rec.Body.String())
	}
	rec = serveNameScoped(mux, http.MethodGet, "/api/versions/by-name/child/tags")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"stable":1}` {
		t.Errorf("GET /api/versions/by-name/child/tags = %d %s, want 200 {\"stable\":1}", rec.Code, rec.Body.String())
	}
}

// W3: a literal trailing slash, an encoded one and a schedule named "/" are three
// different requests. Develop read the last as the collection and answered 405.
func TestATrailingSlashAndAnEncodedTrailingSlashDiffer(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	ms := &mockStore{
		deleteScheduleFn: func(_ context.Context, name string) error {
			mu.Lock()
			defer mu.Unlock()
			deleted = append(deleted, name)
			return nil
		},
	}
	mux := nameScopedMux(ms)
	for _, c := range []struct{ target, want string }{
		{"/api/schedules/x/", "x"},
		{"/api/schedules/x%2F", "x/"},
		{"/api/schedules/%2F", "/"},
	} {
		mu.Lock()
		deleted = nil
		mu.Unlock()
		rec := serveNameScoped(mux, http.MethodDelete, c.target)
		mu.Lock()
		got := append([]string(nil), deleted...)
		mu.Unlock()
		if rec.Code != http.StatusOK || len(got) != 1 || got[0] != c.want {
			t.Errorf("DELETE %s = %d %s, store deleted %q, want one delete of %q", c.target, rec.Code, rec.Body.String(), got, c.want)
		}
	}
	// The collection itself is still the list handler, not a delete of "".
	mu.Lock()
	deleted = nil
	mu.Unlock()
	rec := serveNameScoped(mux, http.MethodDelete, "/api/schedules/")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /api/schedules/ = %d, want the list handler's 405", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 0 {
		t.Errorf("DELETE /api/schedules/ reached DeleteSchedule(%q)", deleted)
	}
}
