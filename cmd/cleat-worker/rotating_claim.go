package main

import (
	"errors"
	"fmt"
	"sync"

	"github.com/cleat-team/cleat/engine"
)

// errRotatingClaimUnavailable reports that this worker cannot claim by rotation
// -- no store factory to open per-tenant stores with, or a store that cannot
// enumerate tenants. It is a static property of the configuration, so the
// caller reports it once rather than every tick.
var errRotatingClaimUnavailable = errors.New("rotating claim unavailable")

// defaultClaimTenantsPerTick bounds how many tenants one dispatch tick will
// poll.
//
// The ceiling exists because the rotating claim trades one query per tick for
// one enumeration plus up to k first-round claims and up to k extra claims
// on a productive tick. The cap keeps that cost independent of the tenant
// count. The cursor resumes after the last first-round visit.
//
// 16 is a starting point rather than a measurement. It is above the batch sizes
// a dispatch tick usually asks for, so in the common case the limit fills
// before the ceiling is reached and the ceiling costs nothing.
const defaultClaimTenantsPerTick = 16

// tenantRotation is the worker-local cursor over tenants.
//
// WORKER-LOCAL ON PURPOSE. The obvious alternative is a shared table of
// per-tenant service counters, which is the only way to implement weighted fair
// queueing -- and it puts contended mutable state on the hot path of every
// dispatch tick in the fleet. Round robin does not need it: each worker
// resumes where it stopped, and with several workers the rotations interleave.
// Nothing is persisted, so a restarted worker begins at the front of the list
// and converges again within a few ticks.
//
// The cursor is a tenant ID rather than an index. The list is re-read each
// tick and a tenant can be created or dropped between two of them, so an index
// would silently point at a different tenant; an ID that is no longer present
// is recognisable, and restarts the rotation rather than skipping an arbitrary
// distance into it.
type tenantRotation struct {
	mu         sync.Mutex
	lastServed string

	// Pass accounting (cleat#3552): visits made by empty ticks since the last tick that found
	// work or completed a pass, and whether a pass is now part-way through.
	visited    int
	incomplete bool
	// ticked is set once recordTick has run: the rotating claim really ran, not the fallback.
	ticked bool
	// total is the tenant-list length the last recordTick was given, 0 until one has run (cleat#4712).
	total int
}

// recordTick accounts one rotating tick. A tick that found work resets the streak. An empty tick
// adds its visits, and reaching the list length (>=, so a shrinking list still completes) completes
// the pass. total <= 0 is a complete pass.
func (r *tenantRotation) recordTick(visited, total int, foundWork bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ticked = true
	r.total = max(total, 0)
	if foundWork {
		r.visited, r.incomplete = 0, false
		return
	}
	r.visited += visited
	if total <= 0 || r.visited >= total {
		r.visited, r.incomplete = 0, false
		return
	}
	r.incomplete = true
}

// passIncomplete reports whether the last rotating ticks left a pass over the tenant list
// unfinished. READ: dispatchLoop's idle branch (setup.go) skips its sleep while this is true.
func (r *tenantRotation) passIncomplete() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.incomplete
}

// count is the tenant-list length the last rotating tick saw; 0 means unknown (no tick yet, or an empty
// list). READ: Worker.effectiveIdlePassPeriod, which scales --idle-pass-period-per-tenant by it.
func (r *tenantRotation) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

// active reports whether the rotating claim has run at least once.
func (r *tenantRotation) active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ticked
}

// next returns tenants in rotation order, starting after the last one served.
//
// Returns at most `max` of them. The caller may stop early -- it usually will,
// because it stops once the claim limit is filled -- and reports back through
// advance() how far it actually got.
func (r *tenantRotation) next(tenants []string, max int) []string {
	if len(tenants) == 0 || max <= 0 {
		return nil
	}
	r.mu.Lock()
	last := r.lastServed
	r.mu.Unlock()

	// Start after the last tenant served. A cursor naming a tenant that is no
	// longer in the list -- dropped, or renamed out from under us -- starts
	// over rather than guessing: the alternative is to keep a position in a
	// list that has changed shape, which is how a rotation quietly stops
	// covering part of its range.
	start := 0
	if last != "" {
		for i, t := range tenants {
			if t == last {
				start = (i + 1) % len(tenants)
				break
			}
		}
	}

	if max > len(tenants) {
		max = len(tenants)
	}
	out := make([]string, 0, max)
	for i := 0; i < max; i++ {
		out = append(out, tenants[(start+i)%len(tenants)])
	}
	return out
}

// advance records the last tenant this tick actually visited.
//
// VISITED, not "returned work". A tenant that was polled and had nothing still
// had its turn, and leaving the cursor behind it would make the next tick poll
// the same idle tenants first -- which is the starvation this replaces, with
// the roles reversed.
func (r *tenantRotation) advance(tenantID string) {
	if tenantID == "" {
		return
	}
	r.mu.Lock()
	r.lastServed = tenantID
	r.mu.Unlock()
}

// claimRotating claims up to limit workflows, spread across tenants in rotation
// order. After the first round, tenants that filled their share can use spare
// capacity in one extra round.
//
// Claims use two steps:
//
//  1. enumerate tenants through the ordinary connection (`admin.tenants` has no
//     RLS -- see engine.TenantLister), and
//  2. claim within each chosen tenant using the SAME statement the
//     single-tenant path runs, through a store scoped to that tenant, so the
//     claim executes under that tenant's own RLS context.
//
// Each attempt uses `storeForTenant(t).ClaimWorkflows(...)`. That is
// the point of the design rather than a convenience: the per-tenant claim is
// already the tested, single-statement `FOR UPDATE SKIP LOCKED` query whose
// locking properties the comments in store_lifecycle.go establish at length,
// and this adds no SQL to it.
//
// # Why not one query with a window function
//
// `ROW_NUMBER() OVER (PARTITION BY tenant_id ...)` is the obvious way to cap
// each tenant's share in a single statement, and PostgreSQL does not permit
// `FOR UPDATE` in a query that uses window functions. Ranking would have to
// move to a CTE and locking to a second step keyed by id, which reopens the
// race the current statement closes in one. Syntax is not a good enough reason
// to give that up.
func (w *Worker) claimRotating(limit int) ([]*engine.WorkflowInstance, error) {
	tenants, err := w.listTenantsToServe()
	if errors.Is(err, errRotatingClaimUnavailable) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("rotating claim: %w", err)
	}
	if len(tenants) == 0 {
		// Clears a pass left part-way by a list that shrank to empty, so the loop does not
		// continue with no sleep forever.
		w.tenantRotation.recordTick(0, 0, false)
		return nil, nil
	}

	perTick := w.claimTenantsPerTick
	if perTick <= 0 {
		perTick = defaultClaimTenantsPerTick
	}
	chosen := w.tenantRotation.next(tenants, perTick)
	if len(chosen) == 0 {
		return nil, nil
	}

	// The share is what makes this FAIR rather than merely per-tenant: without
	// it the first tenant in the rotation would fill the whole batch and the
	// rest would wait for the next tick, which is the original complaint moved
	// one level down. At least 1, so a batch smaller than the tenant count
	// still makes progress rather than asking every tenant for nothing.
	share := limit / len(chosen)
	if share < 1 {
		share = 1
	}

	var (
		claimed  []*engine.WorkflowInstance
		firstErr error
		lastSeen string
		visitedN int
	)
	claim := func(tenantID string, want int) int {
		wfs, err := w.claimRotatingTenant(tenantID, want)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return 0
		}
		claimed = append(claimed, wfs...)
		return len(wfs)
	}

	var eligible []string
	for _, tenantID := range chosen {
		remaining := limit - len(claimed)
		if remaining <= 0 {
			break
		}
		visitedN++
		lastSeen = tenantID
		if claim(tenantID, min(share, remaining)) == share {
			eligible = append(eligible, tenantID)
		}
	}
	// Divide the live remainder among the candidates still to try. Round up
	// so an earlier candidate can use a slot even when slots are scarce.
	for i, tenantID := range eligible {
		remaining := limit - len(claimed)
		if remaining <= 0 {
			break
		}
		left := len(eligible) - i
		claim(tenantID, 1+(remaining-1)/left)
	}
	w.tenantRotation.advance(lastSeen)
	w.tenantRotation.recordTick(visitedN, len(tenants), len(claimed) > 0)

	// An error is returned only when it is the whole story. With work in hand
	// the tick succeeded for the tenants it reached, and returning the error
	// instead would send the dispatch loop into its connection backoff while
	// holding workflows it had just claimed.
	if len(claimed) == 0 && firstErr != nil {
		return nil, firstErr
	}
	if firstErr != nil {
		w.logger.WarnContext(w.ctx, "rotating claim: some tenants could not be served this tick",
			"worker_id", w.id, "claimed", len(claimed), "error", firstErr)
	}
	return claimed, nil
}

func (w *Worker) claimRotatingTenant(tenantID string, want int) ([]*engine.WorkflowInstance, error) {
	st, release, err := w.storeForTenant(tenantID)
	if err != nil {
		return nil, fmt.Errorf("rotating claim: tenant %s: %w", tenantID, err)
	}
	// Release the lease at the end of this attempt so the tick does not pin
	// every visited tenant's store. Execution obtains its own lease.
	defer release()
	wfs, err := st.ClaimWorkflows(w.ctx, w.id, want)
	if err != nil {
		return nil, fmt.Errorf("rotating claim: tenant %s: %w", tenantID, err)
	}
	return wfs, nil
}

// listTenantsToServe is the one place a worker learns which tenants it serves
// beyond its own: the claim's rotation and every other loop that must visit each
// tenant's store (the reaper, cleat#3570) read it here, so there is not a second
// list to drift from the first. It wraps errRotatingClaimUnavailable when the
// worker cannot serve other tenants at all, which is a static property.
func (w *Worker) listTenantsToServe() ([]string, error) {
	if w.storeFactory == nil {
		// Without a factory, storeForTenant returns the worker's own store for
		// every tenant -- so visiting each would visit the same tenant k times
		// and call it fair. Refusing is the only honest answer.
		return nil, fmt.Errorf("%w: no store factory to open per-tenant stores with", errRotatingClaimUnavailable)
	}
	lister, ok := w.store.(engine.TenantLister)
	if !ok {
		return nil, fmt.Errorf("%w: this store cannot enumerate tenants", errRotatingClaimUnavailable)
	}
	return lister.ListTenantIDs(w.ctx)
}

// otherTenantSweep is what forEachOtherTenantStore did.
type otherTenantSweep struct {
	Visited    int   // tenants whose store was opened and handed to fn
	OpenFailed int   // tenants whose store would not open
	FirstErr   error // the first open failure, for the caller's log
}

// forEachOtherTenantStore hands fn the store of every tenant the worker serves
// other than its own, one at a time, releasing each as soon as fn returns, as the
// claim does and for the same reason: a deferred release would pin every
// tenant's pool until the last had been tried. It is the shape cleat#3566's
// heartbeat and #3570's reaper both need, and the one the remaining own-store
// loops (cleat#3572) should reuse rather than enumerate tenants again.
//
// A tenant whose store will not open is counted and skipped; the rest are still
// visited. A listing failure, or a worker that cannot serve other tenants, is
// returned and nothing is visited; check errors.Is(err, errRotatingClaimUnavailable)
// to tell "this worker serves its own tenant only" from a listing that failed.
func (w *Worker) forEachOtherTenantStore(fn func(tenantID string, st engine.WorkflowStore)) (otherTenantSweep, error) {
	var sweep otherTenantSweep
	tenants, err := w.listTenantsToServe()
	if err != nil {
		return sweep, err
	}
	for _, tenantID := range tenants {
		if w.ctx.Err() != nil {
			break
		}
		if tenantID == "" || tenantID == w.storeTenantID {
			continue
		}
		st, release, serr := w.storeForTenant(tenantID)
		if serr != nil {
			sweep.OpenFailed++
			if sweep.FirstErr == nil {
				sweep.FirstErr = fmt.Errorf("tenant %s: %w", tenantID, serr)
			}
			continue
		}
		fn(tenantID, st)
		release()
		sweep.Visited++
	}
	return sweep, nil
}
