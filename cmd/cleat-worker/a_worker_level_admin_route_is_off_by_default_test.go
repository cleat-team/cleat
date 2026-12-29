package main

// Every /api/admin/ route is absent until --enable-admin-api is set (cleat#2267).
//
// Measured by cleat-review on a live worker while reviewing #2263: POST /api/admin/drain answered 202 to
// an ordinary tenant's key, so any tenant could take workers out of rotation, and GET /api/admin/health
// returned other plugins' messages. The flag that gated force-complete, force-fail and re-replay did not
// gate them, because the gate lived inside two handlers and the others were registered bare. A handler
// added later inherits nothing by omission, so the guard reads the route inventory rather than a list.
//
// WHY THIS NO LONGER PARSES app.go FOR REGISTRATIONS. Its first form scanned app.go's syntax tree for
// mux registrations whose first argument was a string literal. Once registerRoutes iterates the
// inventory, every pattern is a variable, so that scan reads ZERO registrations and its own vacuity
// check fires. Relaxing the required-pattern list would have made it the vacuous guard the vacuity check
// exists to prevent, so the property is re-derived from the inventory's metadata instead:
//
//	(a) every route whose path is under /api/admin is gated through adminAPIOnly;
//	(b) every gated route is under /api/admin;
//	(c) every operation on a gated route is admin-flagged, and no operation elsewhere is;
//	(d) every defined handleAdmin… function is reached by a gated route's serve or one of its
//	    operations, or is recorded in unreachableHandlers with its why.
//
// The predicates are stated as predicates, not as a census of today's set: the tree registers seven
// /api/admin patterns at this base, and a fourth route added tomorrow has to satisfy (a) without anyone
// editing this file.
//
// Three checks, each with the case that could make it pass while measuring nothing beside it:
//
//   - the inventory's admin set is read through the predicates above, and the four routes known to
//     exist must be among them, or the inventory read nothing;
//   - with the flag off, every admin operation's worked example answers the 404 an unregistered /api/
//     path gets, for a request carrying a tenant, and it never reaches the SPA;
//   - with the flag on the same routes are reached, so the 404 above is the gate and not a missing route.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
)

func adminMux(api *apiServer) *http.ServeMux {
	return registerRoutes(http.NewServeMux(), api)
}

func adminTestServer() *apiServer {
	w := newTestWorker(&mockStore{})
	w.drainCh = make(chan struct{}) // a drain that completes closes it
	return &apiServer{
		store:  &mockStore{},
		worker: w,
		spa: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(spaMarker))
		}),
	}
}

func withAdminAPI(t *testing.T, on bool) {
	t.Helper()
	old := enableAdminAPI
	enableAdminAPI = &on
	t.Cleanup(func() { enableAdminAPI = old })
}

// routePath is a route's registration pattern with any method prefix removed, so
// a future `POST /api/admin/...` registration is not missed by either direction
// of the predicate (the way the old scan stripped "POST " at :83).
func routePath(pattern string) string {
	if i := strings.Index(pattern, " "); i >= 0 {
		return pattern[i+1:]
	}
	return pattern
}

func TestEveryAdminRouteIsAbsentUntilTheAdminAPIIsEnabled(t *testing.T) {
	var gated []*apiRoute
	seen := map[string]bool{}
	for _, rt := range apiRouteInventory {
		if rt.external {
			continue
		}
		p := routePath(rt.pattern)
		isAdmin := strings.HasPrefix(p, "/api/admin")
		if isAdmin {
			seen[p] = true
		}

		// (a) an /api/admin route is gated; (b) a gated route is /api/admin.
		if isAdmin && rt.gate != gateAdminAPIOnly {
			t.Errorf("%s is an /api/admin route but is not gated through adminAPIOnly: it would answer any "+
				"tenant's key with --enable-admin-api off (cleat#2267)", rt.pattern)
		}
		if rt.gate == gateAdminAPIOnly && !isAdmin {
			t.Errorf("%s is gated through adminAPIOnly but is not an /api/admin route", rt.pattern)
		}
		if rt.gate == gateAdminAPIOnly {
			gated = append(gated, rt)
		}

		// (c) the admin flag on operations follows the route's gate.
		for _, op := range rt.ops {
			if isAdmin != op.admin {
				t.Errorf("operation %s %s has admin=%v on a route that is%s under /api/admin",
					op.method, op.template, op.admin, map[bool]string{true: "", false: " not"}[isAdmin])
			}
		}
	}

	// Vacuity floor: four routes known to exist at this base. They are the floor,
	// not the whole admin set -- the set is whatever the predicates above accept.
	for _, want := range []string{"/api/admin/drain", "/api/admin/retention/sweep", "/api/admin/instances/", "/api/admin/health"} {
		if !seen[want] {
			t.Fatalf("the inventory did not yield %s: it read nothing, or the route moved (found %v)", want, seen)
		}
	}
	if len(gated) == 0 {
		t.Fatal("no gated routes: every assertion below would pass vacuously")
	}

	// (d) every handleAdmin… handler is reached by a gated route.
	reached := map[string]bool{}
	for _, rt := range gated {
		reached[rt.handlerName] = true
		for _, op := range rt.ops {
			reached[op.handlerName] = true
		}
	}
	for name := range definedHandlers(t) {
		if !strings.HasPrefix(name, "handleAdmin") || reached[name] {
			continue
		}
		if _, ok := unreachableHandlers[name]; ok {
			continue
		}
		t.Errorf("%s is defined but no gated route reaches it, and it is not in unreachableHandlers with a "+
			"reason: an admin surface the gate does not cover, or dead code", name)
	}

	// Behaviour, with the flag off. The comparison body is what an unregistered /api/ path answers.
	withAdminAPI(t, false)
	api := adminTestServer()
	mux := adminMux(api)
	tenant := uuid.New()
	do := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	missing := do(http.MethodGet, "/api/no/such/endpoint")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("the control: an unregistered /api/ path answered %d, want 404", missing.Code)
	}
	for _, rt := range gated {
		for _, op := range rt.ops {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				rec := do(method, op.examplePath)
				if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), spaMarker) {
					t.Errorf("[flag off, tenant key] %s %s = %d %q, want 404 as if the route did not exist",
						method, op.examplePath, rec.Code, rec.Body.String())
					continue
				}
				if strings.TrimSpace(rec.Body.String()) != strings.TrimSpace(missing.Body.String()) {
					t.Errorf("[flag off] %s %s answered %q, an unregistered path answers %q: the gate is "+
						"distinguishable from a missing route", method, op.examplePath, rec.Body.String(), missing.Body.String())
				}
			}
		}
	}

	// The known-positive: the same requests with the flag on reach the handlers, so the 404s above were the
	// gate and not routes that were never registered. adminTestServer runs auth OFF, so a tenant context
	// is not refused here (cleat#5297 pins that refusal, with auth on, in
	// drain_and_sweep_need_an_operator_test.go).
	withAdminAPI(t, true)
	if rec := do(http.MethodPost, "/api/admin/drain"); rec.Code != http.StatusAccepted {
		t.Errorf("[flag on, auth off] POST /api/admin/drain = %d %q, want 202: the route is not reachable when enabled", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/admin/drain"); rec.Code != http.StatusOK {
		t.Errorf("[flag on, auth off] GET /api/admin/drain = %d, want 200", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/retention/sweep", strings.NewReader(`{"older_than":"-1h"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		body, _ := io.ReadAll(rec.Body)
		t.Errorf("[flag on, auth off] POST /api/admin/retention/sweep with a bad window = %d %q, want 400 from the handler", rec.Code, body)
	}
}

// The warning that goes with the flag says what turning it on means, and is silent when it is off.
func TestTheAdminAPIWarningNamesTheExposure(t *testing.T) {
	if got := adminAPIExposure(false, true); got != "" {
		t.Errorf("with the flag off there is nothing to warn about, got %q", got)
	}
	on := adminAPIExposure(true, true)
	for _, want := range []string{"operator credential", "drain", "403"} {
		if !strings.Contains(on, want) {
			t.Errorf("the warning %q does not mention %q", on, want)
		}
	}
	open := adminAPIExposure(true, false)
	if !strings.Contains(open, "EVERYONE") || open == on {
		t.Errorf("with --require-auth=false the warning must say it is open to everyone, got %q", open)
	}
}
