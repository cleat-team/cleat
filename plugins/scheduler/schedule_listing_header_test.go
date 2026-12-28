package scheduler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// coverageDouble is a plugin.ScheduleCoverage that counts what the listing asks of it.
type coverageDouble struct {
	eligible, recheck            bool
	acquires, rechecks, releases int
}

func (c *coverageDouble) acquire(context.Context) plugin.ScheduleCoverage {
	c.acquires++
	return c
}
func (c *coverageDouble) Eligible() bool               { return c.eligible }
func (c *coverageDouble) Recheck(context.Context) bool { c.rechecks++; return c.recheck }
func (c *coverageDouble) Release(context.Context)      { c.releases++ }

func serveScheduleList(t *testing.T, env *plugin.Environment) *httptest.ResponseRecorder {
	t.Helper()
	p := &Plugin{}
	if err := p.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/schedules", nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestThePluginListingMarksOnlyUnderAllThreeConditions: the header is the conjunction of the host's wiring verdict, a
// complete enumeration and the gate's two looks. The first row is the known-positive; each row after it removes exactly one
// input, so a row that withholds is attributable to that input and to nothing else.
func TestThePluginListingMarksOnlyUnderAllThreeConditions(t *testing.T) {
	complete := func() plugin.Rows { return &listErrorRows{} }
	for _, c := range []struct {
		name                                string
		wired, noAcquire, eligible, recheck bool
		queryErr                            error
		wantMark                            bool
		wantCode                            int
		acquires, rechecks, releases        int
	}{
		{name: "all three hold", wired: true, eligible: true, recheck: true, wantMark: true, wantCode: 200, acquires: 1, rechecks: 1, releases: 1},
		{name: "wiring false, gate eligible", wired: false, eligible: true, recheck: true, wantCode: 200},
		{name: "no acquire func", wired: true, noAcquire: true, eligible: true, recheck: true, wantCode: 200},
		{name: "ineligible at the acquire", wired: true, eligible: false, recheck: true, wantCode: 200, acquires: 1, releases: 1},
		{name: "the recheck fails", wired: true, eligible: true, recheck: false, wantCode: 200, acquires: 1, rechecks: 1, releases: 1},
		{name: "the query fails", wired: true, eligible: true, recheck: true, queryErr: errors.New("boom"), wantCode: 500, acquires: 1, releases: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			cov := &coverageDouble{eligible: c.eligible, recheck: c.recheck}
			env := &plugin.Environment{DB: listQueryDB{rows: complete(), err: c.queryErr}, GuardedWriteLockColocated: c.wired}
			if !c.noAcquire {
				env.AcquireScheduleCoverage = cov.acquire
			}
			rec := serveScheduleList(t, env)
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
	// A nil environment field is the zero value of a host that sets nothing: no header, no panic.
	rec := serveScheduleList(t, &plugin.Environment{DB: listQueryDB{rows: complete()}})
	if rec.Code != 200 || strings.Contains(rec.Result().Header.Get(plugin.SchedulesGuardedHeader), "true") {
		t.Fatalf("an unset environment: %d %q", rec.Code, rec.Result().Header.Values(plugin.SchedulesGuardedHeader))
	}
}
