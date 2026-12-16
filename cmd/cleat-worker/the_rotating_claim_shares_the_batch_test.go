package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// queuedTenantStore is a mockStore holding a fixed backlog of claimable
// workflows for ONE tenant, so a claim that asks for n gets min(n, backlog).
type queuedTenantStore struct {
	*mockStore
	tenantID string

	mu         sync.Mutex
	remaining  int
	asked      []int         // limits this tenant was asked for, in call order
	claimErrAt map[int]error // one-based call number

	// Schedule fixtures, used by the due-schedule tests in the sibling file.
	scheduleReads int
	scheduleErr   error
}

func (s *queuedTenantStore) ClaimWorkflows(_ context.Context, _ string, limit int) ([]*engine.WorkflowInstance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, limit)
	if err := s.claimErrAt[len(s.asked)]; err != nil {
		return nil, err
	}
	n := limit
	if n > s.remaining {
		n = s.remaining
	}
	s.remaining -= n
	out := make([]*engine.WorkflowInstance, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, &engine.WorkflowInstance{ID: s.tenantID, TenantID: s.tenantID})
	}
	return out, nil
}

// listingStore is the worker's own store: it enumerates tenants and nothing
// else, which is exactly what the rotating claim asks of it.
type listingStore struct {
	*mockStore
	tenants []string
	listErr error
	lists   int
}

func (s *listingStore) ListTenantIDs(context.Context) ([]string, error) {
	s.lists++
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.tenants, nil
}

// tenantStoreFactory hands out one queuedTenantStore per tenant.
type tenantStoreFactory struct {
	mu      sync.Mutex
	stores  map[string]*queuedTenantStore
	openErr map[string]error
}

func (f *tenantStoreFactory) OpenStore(_ context.Context, tenantID string, _ ...string) (engine.WorkflowStore, io.Closer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.openErr[tenantID]; err != nil {
		return nil, nil, err
	}
	st, ok := f.stores[tenantID]
	if !ok {
		return nil, nil, errors.New("no such tenant")
	}
	return st, io.NopCloser(strings.NewReader("")), nil
}

func (f *tenantStoreFactory) DriverName() string      { return "tenant-fixture" }
func (f *tenantStoreFactory) Dialect() engine.Dialect { return engine.DialectPostgres }

// newRotatingWorker wires a worker whose tenants each hold `backlog[i]`
// claimable workflows.
func newRotatingWorker(t *testing.T, backlog map[string]int) (*Worker, *tenantStoreFactory, *listingStore) {
	t.Helper()
	tenants := make([]string, 0, len(backlog))
	factory := &tenantStoreFactory{stores: map[string]*queuedTenantStore{}, openErr: map[string]error{}}
	// Sorted by construction below so the rotation order is the test's to
	// reason about rather than a map's.
	for _, id := range sortedKeys(backlog) {
		tenants = append(tenants, id)
		factory.stores[id] = &queuedTenantStore{
			mockStore: &mockStore{}, tenantID: id, remaining: backlog[id],
		}
	}
	ls := &listingStore{mockStore: &mockStore{}, tenants: tenants}
	w := newTestWorker(ls.mockStore)
	t.Cleanup(w.cancel)
	w.store = ls
	w.storeFactory = factory
	// Empty, so storeForTenant routes EVERY tenant through the factory rather
	// than short-circuiting one of them to the worker's own store.
	w.storeTenantID = ""
	w.claimAcrossTenants = true
	return w, factory, ls
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func claimedByTenant(wfs []*engine.WorkflowInstance) map[string]int {
	out := map[string]int{}
	for _, wf := range wfs {
		out[wf.TenantID]++
	}
	return out
}

func checkClaimRequests(t *testing.T, factory *tenantStoreFactory, wants map[string][]int) {
	t.Helper()
	for id, store := range factory.stores {
		if want := wants[id]; !slices.Equal(store.asked, want) {
			t.Errorf("tenant %s requests = %v, want %v", id, store.asked, want)
		}
	}
}

// Each tenant gets its first-round visit before the hot tenant uses spare slots.
func TestTheRotatingClaimDoesNotLetABacklogTakeTheBatch(t *testing.T) {
	w, factory, listing := newRotatingWorker(t, map[string]int{"a": 1000, "b": 1, "c": 1, "d": 1})

	wfs, err := w.claimRotating(8)
	if err != nil {
		t.Fatalf("claimRotating: %v", err)
	}
	var order []string
	for _, wf := range wfs {
		order = append(order, wf.TenantID)
	}
	if want := []string{"a", "a", "b", "c", "d", "a", "a", "a"}; !slices.Equal(order, want) {
		t.Errorf("claim order = %v, want %v", order, want)
	}
	checkClaimRequests(t, factory, map[string][]int{"a": {2, 3}, "b": {2}, "c": {2}, "d": {2}})
	if cursor := w.tenantRotation.lastServed; cursor != "d" {
		t.Errorf("cursor = %q, want d (last first-round visit)", cursor)
	}
	if listing.lists != 1 {
		t.Errorf("tenant listings = %d, want 1", listing.lists)
	}
}

func TestTheRotatingClaimMakesOneExtraRound(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 100, "b": 4, "c": 0, "d": 0})
	wfs, err := w.claimRotating(12)
	if err != nil || len(wfs) != 10 {
		t.Errorf("claimRotating returned %d workflows and %v, want 10 workflows and nil", len(wfs), err)
	}
	checkClaimRequests(t, factory, map[string][]int{"a": {3, 3}, "b": {3, 3}, "c": {3}, "d": {3}})
}

func TestTheRotatingClaimDividesLiveSpareCapacity(t *testing.T) {
	t.Run("fewer slots than eligible tenants", func(t *testing.T) {
		w, factory, _ := newRotatingWorker(t, map[string]int{"a": 10, "b": 10, "c": 10})
		wfs, err := w.claimRotating(5)
		if err != nil || len(wfs) != 5 {
			t.Errorf("claimRotating returned %d workflows and %v, want 5 workflows and nil", len(wfs), err)
		}
		checkClaimRequests(t, factory, map[string][]int{"a": {1, 1}, "b": {1, 1}, "c": {1}})
	})
	t.Run("three eligible tenants", func(t *testing.T) {
		w, factory, _ := newRotatingWorker(t, map[string]int{"a": 10, "b": 10, "c": 10, "d": 0, "e": 0})
		wfs, err := w.claimRotating(12)
		if err != nil || len(wfs) != 12 {
			t.Errorf("claimRotating returned %d workflows and %v, want 12 workflows and nil", len(wfs), err)
		}
		checkClaimRequests(t, factory, map[string][]int{"a": {2, 2}, "b": {2, 2}, "c": {2, 2}, "d": {2}, "e": {2}})
	})
}

func TestTheRotatingClaimSkipsRedistributionWhenIdle(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 0, "b": 0, "c": 0})
	w.claimTenantsPerTick = 2
	wfs, err := w.claimRotating(8)
	if err != nil || len(wfs) != 0 {
		t.Errorf("claimRotating returned %d workflows and %v, want no workflows and nil", len(wfs), err)
	}
	checkClaimRequests(t, factory, map[string][]int{"a": {4}, "b": {4}})
	if !w.tenantRotation.passIncomplete() || w.tenantRotation.visited != 2 {
		t.Errorf("expected an incomplete empty pass after two visits, got incomplete=%t visits=%d",
			w.tenantRotation.passIncomplete(), w.tenantRotation.visited)
	}
}

func TestTheRotatingClaimStopsAtCapacity(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 10, "b": 10, "c": 10, "d": 10})
	for _, wants := range []map[string][]int{
		{"a": {1}, "b": {1}},
		{"a": {1}, "b": {1}, "c": {1}, "d": {1}},
	} {
		wfs, err := w.claimRotating(2)
		if err != nil || len(wfs) != 2 {
			t.Errorf("claimRotating returned %d workflows and %v, want 2 workflows and nil", len(wfs), err)
		}
		checkClaimRequests(t, factory, wants)
	}
}

func TestTheRotatingClaimContinuesAfterAnExtraClaimFails(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 100, "b": 100, "c": 0, "d": 0})
	failure := errors.New("second claim on tenant a failed")
	factory.stores["a"].claimErrAt = map[int]error{2: failure}
	var logs bytes.Buffer
	w.logger = slog.New(slog.NewTextHandler(&logs, nil))

	wfs, err := w.claimRotating(12)
	if got := claimedByTenant(wfs); err != nil || len(wfs) != 12 || got["a"] != 3 || got["b"] != 9 {
		t.Errorf("claimRotating returned %v by tenant and %v, want a:3 b:9 and nil", got, err)
	}
	checkClaimRequests(t, factory, map[string][]int{"a": {3, 3}, "b": {3, 6}, "c": {3}, "d": {3}})
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, failure.Error()) {
		t.Errorf("expected a warning carrying the extra claim error, got %q", log)
	}
}

// The rotation resumes where it stopped, so tenants that did not fit in one
// tick are served by the next one.
//
// Without the cursor this is not round robin: every tick would start at the
// front of the list and the tail would never be reached, which is the same
// starvation in a different shape.
func TestTheRotationResumesWhereItStopped(t *testing.T) {
	w, _, _ := newRotatingWorker(t, map[string]int{"a": 10, "b": 10, "c": 10, "d": 10})
	// Two tenants per tick, so two ticks are needed to cover four tenants.
	w.claimTenantsPerTick = 2

	first, err := w.claimRotating(4)
	if err != nil {
		t.Fatalf("first claimRotating: %v", err)
	}
	second, err := w.claimRotating(4)
	if err != nil {
		t.Fatalf("second claimRotating: %v", err)
	}

	firstTenants := claimedByTenant(first)
	secondTenants := claimedByTenant(second)
	for id := range firstTenants {
		if secondTenants[id] > 0 {
			t.Errorf("tenant %s was served on both ticks while others waited; "+
				"the cursor did not advance", id)
		}
	}
	covered := map[string]bool{}
	for id := range firstTenants {
		covered[id] = true
	}
	for id := range secondTenants {
		covered[id] = true
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		if !covered[id] {
			t.Errorf("tenant %s was not served by either tick; the rotation does not cover its range", id)
		}
	}
}

// One tenant whose store will not open does not stop the tick for the others.
//
// A worker that claims nothing because a single tenant is misconfigured is a
// worse outcome than one that serves the rest and says so -- and the failure
// must not stall the cursor on the broken tenant either, or every later tick
// starts by failing on the same one.
func TestABrokenTenantDoesNotStopTheTick(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 5, "b": 5, "c": 5})
	factory.openErr["c"] = errors.New("tenant c is unreachable")

	wfs, err := w.claimRotating(6)
	if err != nil {
		t.Fatalf("claimRotating returned an error while other tenants were servable: %v", err)
	}
	got := claimedByTenant(wfs)
	if got["a"] == 0 || got["b"] == 0 {
		t.Errorf("a broken tenant stopped the tick: claimed %v", got)
	}
	if got["c"] != 0 {
		t.Errorf("tenant c claimed %d despite its store failing to open", got["c"])
	}
	if cursor := w.tenantRotation.lastServed; cursor != "c" {
		t.Errorf("cursor = %q, want c (failed final visit)", cursor)
	}
}

// With every tenant failing and nothing claimed, the error is returned.
//
// The complement of the test above, and the reason it is not enough to always
// swallow the error: a total failure that returns (nil, nil) reads to the
// dispatch loop as an idle queue, so a database outage looks like quiet.
func TestARotatingClaimThatServedNobodyReportsWhy(t *testing.T) {
	w, factory, _ := newRotatingWorker(t, map[string]int{"a": 5, "b": 5})
	factory.openErr["a"] = errors.New("down")
	factory.openErr["b"] = errors.New("down")

	if _, err := w.claimRotating(4); err == nil {
		t.Fatal("claimRotating claimed nothing and reported success; the dispatch loop " +
			"cannot tell that from an empty queue")
	}
}

// A worker with no store factory, or a store that cannot enumerate tenants,
// reports that it cannot rotate rather than claiming one tenant repeatedly.
//
// storeForTenant returns the worker's OWN store when there is no factory, so a
// rotation built on it would claim the same tenant k times and call it fair.
func TestARotatingClaimRefusesWhatItCannotDo(t *testing.T) {
	t.Run("no factory", func(t *testing.T) {
		w, _, _ := newRotatingWorker(t, map[string]int{"a": 5})
		w.storeFactory = nil
		if _, err := w.claimRotating(4); !errors.Is(err, errRotatingClaimUnavailable) {
			t.Fatalf("err = %v; want errRotatingClaimUnavailable", err)
		}
	})
	t.Run("store cannot list tenants", func(t *testing.T) {
		w, _, _ := newRotatingWorker(t, map[string]int{"a": 5})
		w.store = &mockStore{} // no ListTenantIDs
		if _, err := w.claimRotating(4); !errors.Is(err, errRotatingClaimUnavailable) {
			t.Fatalf("err = %v; want errRotatingClaimUnavailable", err)
		}
	})
}

// Cross-tenant dispatch is ON by default.
//
// The doc guard ties the documented default to the code, and would not notice
// the pair being flipped back together. This names the decision instead: a
// worker that executes only its own tenant's work, on a deployment that never
// asked for that, is a non-default tenant's workflows sitting unexecuted with
// nothing to say why.
//
// The reason it was ever off was the grant. admin.claim_workflows needed a
// BYPASSRLS owner, which only a superuser can grant and managed PostgreSQL
// cannot grant at all, so enabling it had to be deliberate. The per-tenant
// mechanism that replaced it asks nothing of the deployment, so that reason is
// gone -- along with the mechanism itself.
func TestCrossTenantDispatchIsOnByDefault(t *testing.T) {
	f := flag.Lookup("claim-across-tenants")
	if f == nil {
		t.Fatal("--claim-across-tenants no longer exists")
	}
	if f.DefValue != "true" {
		t.Errorf("--claim-across-tenants defaults to %q, want \"true\". If this was "+
			"deliberate, the reason belongs here: the flag was off only because the "+
			"cross-tenant claim needed a BYPASSRLS grant, and the per-tenant rotation "+
			"that replaced it needs none.", f.DefValue)
	}

	// --claim-strategy is GONE, and its absence is asserted rather than
	// assumed. It existed to keep the widened query reachable while the
	// rotation proved itself; leaving the flag behind after retiring one of
	// its two values would leave an operator a knob with one position, and a
	// `global` that silently did something else.
	if flag.Lookup("claim-strategy") != nil {
		t.Error("--claim-strategy still exists; the widened query it selected is retired, " +
			"so the flag has nothing left to choose between")
	}
}

// Both loops go through the rotation when --claim-across-tenants is on, and
// through the worker's own store when it is off.
//
// This replaces two tests that asserted a CHOICE between mechanisms --
// "prefers the rotation", "honours claim-strategy=global". There is one
// mechanism now, so what is left to assert is that the flag still decides
// whether other tenants are served at all, which is the half of those tests
// that outlived --claim-strategy.
func TestBothLoopsUseTheRotationOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		wantLists int
	}{
		{"flag on: the tenant list is read", true, 1},
		{"flag off: it is not", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("claim", func(t *testing.T) {
				w, _, ls := newRotatingWorker(t, map[string]int{"a": 5, "b": 5})
				w.claimAcrossTenants = tc.enabled
				if _, err := w.claimGeneral(4); err != nil {
					t.Fatalf("claimGeneral: %v", err)
				}
				if ls.lists != tc.wantLists {
					t.Errorf("tenant list read %d times, want %d", ls.lists, tc.wantLists)
				}
			})
			t.Run("schedules", func(t *testing.T) {
				w, _, ls := newRotatingWorker(t, map[string]int{"a": 0, "b": 0})
				w.claimAcrossTenants = tc.enabled
				if _, err := w.dueSchedules(); err != nil {
					t.Fatalf("dueSchedules: %v", err)
				}
				if ls.lists != tc.wantLists {
					t.Errorf("tenant list read %d times, want %d", ls.lists, tc.wantLists)
				}
			})
		})
	}
}

// The startup report says which mode the worker is actually in, for both loops.
//
// It used to report on two mechanisms and the grants one of them needed. With
// the widened query retired there is one question left -- can this worker serve
// other tenants at all -- and it is a property of the worker rather than of a
// migration. The half that mattered is preserved: silence is not the only
// evidence, and a narrowed worker says so before its loops begin.
func TestTheStartupReportSaysWhetherOtherTenantsAreServed(t *testing.T) {
	report := func(t *testing.T, withFactory bool) string {
		t.Helper()
		var buf bytes.Buffer
		w, _, _ := newRotatingWorker(t, map[string]int{"a": 0})
		if !withFactory {
			w.storeFactory = nil
		}
		// ReplaceAttr drops the timestamp before it reaches buf: slog stamps
		// every line with millisecond precision (e.g. "023" for a line logged
		// at 18:58:52.023Z), and the assertions below check the report text
		// for a bare "023" (a retired migration number). Without this, the
		// check fails about 1 in 1,000 runs on the wall clock rather than on
		// anything the code under test did (cleat#2104).
		w.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
			Level: slog.LevelDebug,
			ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey && len(groups) == 0 {
					return slog.Attr{}
				}
				return a
			},
		}))
		w.reportCrossTenantCapability()
		return buf.String()
	}

	t.Run("able: both loops reported available", func(t *testing.T) {
		out := report(t, true)
		for _, want := range []string{
			"workflow claim is available by tenant rotation",
			"due-schedule read is available by tenant rotation",
			"no database grant is required",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("the report does not mention %q:\n%s", want, out)
			}
		}
		// The grant warnings went with the mechanism that needed them. On
		// managed PostgreSQL the 024 warning fired on every healthy worker
		// forever, pointing at a migration nobody there can apply.
		for _, unwanted := range []string{"apply 024", "BYPASSRLS", "023"} {
			if strings.Contains(out, unwanted) {
				t.Errorf("the report still mentions %q, which no loop needs now:\n%s", unwanted, out)
			}
		}
	})

	t.Run("unable: said once, with the reason", func(t *testing.T) {
		out := report(t, false)
		if !strings.Contains(out, "cannot serve other tenants") {
			t.Errorf("a worker that cannot rotate was not told so:\n%s", out)
		}
		if !strings.Contains(out, "no store factory") {
			t.Errorf("the report does not carry the reason:\n%s", out)
		}
	})
}
