package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// listingCoverageDouble is a plugin.ScheduleCoverage that counts what the listing asks of it.
type listingCoverageDouble struct {
	eligible, recheck            bool
	acquires, rechecks, releases int
}

func (c *listingCoverageDouble) acquire(context.Context) plugin.ScheduleCoverage {
	c.acquires++
	return c
}
func (c *listingCoverageDouble) Eligible() bool               { return c.eligible }
func (c *listingCoverageDouble) Recheck(context.Context) bool { c.rechecks++; return c.recheck }
func (c *listingCoverageDouble) Release(context.Context)      { c.releases++ }

func coreScheduleListing(t *testing.T, api *apiServer) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/schedules", nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), exposureTestTenant))
	rec := httptest.NewRecorder()
	api.handleSchedulesList(rec, req)
	return rec
}

// TestTheCoreListingMarksOnlyUnderAllThreeConditions: the header is the conjunction of the worker's wiring verdict, a
// complete enumeration and the gate's two looks. The first row is the known-positive; each row after it removes exactly one
// input, so a row that withholds is attributable to that input and to nothing else. In every shipped topology where the
// verdict is false the gate is already withheld or absent, so condition 1 never decides anything end to end: the "wiring
// false, gate eligible" row is the only place it can be seen to.
func TestTheCoreListingMarksOnlyUnderAllThreeConditions(t *testing.T) {
	// MySQL: the verdict function itself says false, before it touches any database.
	mysqlCore, _ := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: "mysql", Log: slog.New(slog.DiscardHandler)})
	if mysqlCore {
		t.Fatal("the core verdict is true on MySQL")
	}
	for _, c := range []struct {
		name                                string
		wired, noAcquire, eligible, recheck bool
		storeErr, internalNamesErr          bool
		wantMark                            bool
		wantCode                            int
		acquires, rechecks, releases        int
	}{
		{name: "all three hold", wired: true, eligible: true, recheck: true, wantMark: true, wantCode: 200, acquires: 1, rechecks: 1, releases: 1},
		{name: "wiring false, gate eligible", wired: false, eligible: true, recheck: true, wantCode: 200},
		{name: "MySQL verdict, gate eligible", wired: mysqlCore, eligible: true, recheck: true, wantCode: 200},
		{name: "no acquire func", wired: true, noAcquire: true, eligible: true, recheck: true, wantCode: 200},
		{name: "ineligible at the acquire", wired: true, eligible: false, recheck: true, wantCode: 200, acquires: 1, releases: 1},
		{name: "the recheck fails", wired: true, eligible: true, recheck: false, wantCode: 200, acquires: 1, rechecks: 1, releases: 1},
		{name: "the store fails", wired: true, eligible: true, recheck: true, storeErr: true, wantCode: 500, acquires: 1, releases: 1},
		{name: "which definitions are internal is unreadable", wired: true, eligible: true, recheck: true, internalNamesErr: true, wantCode: 503, acquires: 1, releases: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ms := scheduleListingFor(engine.ExposureAuth, "wfd")
			if c.storeErr {
				ms.listSchedulesFn = func(context.Context) ([]engine.Schedule, error) { return nil, errors.New("store down") }
			}
			if c.internalNamesErr {
				ms.listWorkflowDefsFn = func(context.Context, string) ([]engine.WorkflowDef, error) { return nil, errors.New("defs down") }
			}
			cov := &listingCoverageDouble{eligible: c.eligible, recheck: c.recheck}
			api := newTestAPIServer(ms)
			api.guardedLockColocated = c.wired
			if !c.noAcquire {
				api.acquireScheduleCoverage = cov.acquire
			}
			rec := coreScheduleListing(t, api)
			if rec.Code != c.wantCode {
				t.Fatalf("status %d %s, want %d", rec.Code, rec.Body, c.wantCode)
			}
			got := rec.Result().Header.Values(plugin.SchedulesGuardedHeader)
			if c.wantMark != (len(got) == 1 && got[0] == "true") || (!c.wantMark && len(got) != 0) {
				t.Fatalf("header %q, want marked=%t", got, c.wantMark)
			}
			if cov.acquires != c.acquires || cov.rechecks != c.rechecks || cov.releases != c.releases {
				t.Fatalf("acquire/recheck/release = %d/%d/%d, want %d/%d/%d", cov.acquires, cov.rechecks, cov.releases, c.acquires, c.rechecks, c.releases)
			}
		})
	}
}

// TestTheScheduleListingDeclaresTheGuardedHeader: the OpenAPI document declares the header on GET /api/schedules as an
// optional string beside the 2xx slot, and the handler serves exactly what is declared, present or absent. The key listing's
// twin is TestTheKeyListingDeclaresTheIncarnationHeader.
func TestTheScheduleListingDeclaresTheGuardedHeader(t *testing.T) {
	doc := fixtureDocument(t)
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths["/api/schedules"].(map[string]any)
	op, _ := item["get"].(map[string]any)
	responses, _ := op["responses"].(map[string]any)
	var headers map[string]any
	for code, r := range responses {
		if len(code) > 0 && code[0] == '2' {
			slot, _ := r.(map[string]any)
			headers, _ = slot["headers"].(map[string]any)
		}
	}
	h, ok := headers[plugin.SchedulesGuardedHeader].(map[string]any)
	if !ok {
		t.Fatalf("%s is not declared on GET /api/schedules: %v", plugin.SchedulesGuardedHeader, headers)
	}
	if schema, _ := h["schema"].(map[string]any); schema["type"] != "string" {
		t.Errorf("%s schema = %v, want string", plugin.SchedulesGuardedHeader, h["schema"])
	}
	if req, _ := h["required"].(bool); req {
		t.Errorf("%s is declared required, but it is absent on MySQL, on a sharded worker and on a worker with no gate", plugin.SchedulesGuardedHeader)
	}
	if !strings.Contains(h["description"].(string), "never proof of co-location for a deletion") {
		t.Errorf("the declaration does not say what the header is not: %q", h["description"])
	}
	// The handler serves what is declared: present when all three hold, absent (and still declared optional) when not.
	for _, wired := range []bool{true, false} {
		cov := &listingCoverageDouble{eligible: true, recheck: true}
		api := newTestAPIServer(scheduleListingFor(engine.ExposureAuth, "wfd"))
		api.guardedLockColocated, api.acquireScheduleCoverage = wired, cov.acquire
		got := coreScheduleListing(t, api).Result().Header.Values(plugin.SchedulesGuardedHeader)
		if wired && (len(got) != 1 || got[0] != "true") || !wired && len(got) != 0 {
			t.Errorf("wired=%t served %q", wired, got)
		}
	}
}
