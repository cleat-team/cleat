package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5390. An idle tenant -- no running lease, no pending terminal status --
// used to cost the reaper three transactions per tick through its own store: the
// stale-set shape, ReapStaleInstances and ExpireDeferPhases (four with the veto
// channel on: ListStaleHolders and ReapStaleInstancesExcept replace the reap).
// The shape already says whether any of the other two could change a row
// (StaleSetShape.NothingToSweep), so the pass skips them for another tenant that
// reads idle. These are the routing half, against counting doubles: which store
// is asked for what on one reapOnce. The half that needs a real database and the
// role the policy applies to is engine/stale_set_shape_integration_test.go (the
// predicate) and a_crashed_tenants_run_is_reclaimed_under_rls_test.go /
// a_tenants_defer_phase_deadline_is_swept_under_rls_test.go (the sweeps through
// the gate).
//
// The "before" row of the table these tests print is not produced by this file:
// it does not compile at the base commit, where NothingToSweep does not exist.
// It is the same file run against the mutants named in the PR (the skip removed
// from reapStore, and from the expire pass).

// callCounts is what one store was asked, one counter per statement the reaper
// can issue against it.
type callCounts struct {
	Shape, Reap, List, ReapExcept, Expire int
}

// countingStore records every call a reaper tick can make to a store and
// answers the shape it was given. The value types the reaper type-asserts for
// (DBStallDetector, DeferPhaseStore, StaleHolderReaper) are all here, so a
// store of this type takes every branch a real PostgreSQL or SQL Server store
// takes.
type countingStore struct {
	*mockStore
	mu       sync.Mutex
	counts   callCounts
	shape    engine.StaleSetShape
	shapeErr error
}

func newCountingStore(shape engine.StaleSetShape) *countingStore {
	return &countingStore{mockStore: &mockStore{}, shape: shape}
}

func (s *countingStore) snapshot() callCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts
}

func (s *countingStore) StaleSetShape(context.Context, time.Duration, time.Duration) (engine.StaleSetShape, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts.Shape++
	return s.shape, s.shapeErr
}

func (s *countingStore) ReapStaleInstances(context.Context, time.Duration, int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts.Reap++
	return 0, nil
}

func (s *countingStore) ListStaleHolders(context.Context, time.Duration, int) ([]engine.StaleHold, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts.List++
	return nil, nil
}

func (s *countingStore) ReapStaleInstancesExcept(context.Context, time.Duration, int, []engine.GenerationKey) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts.ReapExcept++
	return 0, nil
}

func (s *countingStore) ExpireDeferPhases(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts.Expire++
	return 0, nil
}

func (s *countingStore) FinalizeDeferPhase(context.Context, string, string, int64, []engine.EventRecord) error {
	return nil
}

// countingOwn is the worker's own store: a countingStore that also lists tenants.
type countingOwn struct {
	*countingStore
	tenants []string
}

func (s *countingOwn) ListTenantIDs(context.Context) ([]string, error) { return s.tenants, nil }

// idleShape is what a store with nothing running and nothing pending reports.
func idleShape() engine.StaleSetShape { return engine.StaleSetShape{NothingToSweep: true} }

// busyShape is a tenant with one live, healthy lease: it has work.
func busyShape() engine.StaleSetShape {
	return engine.StaleSetShape{Running: 1, DistinctAssignedTo: 1, NothingToSweep: false}
}

// idleWorld is a worker over its own store and the given tenants, with the stall
// gate seeded so reapOnce reaches the sweeps (reapingIsSafe is false for a fresh
// test worker; see seedRecentlyConfirmedHealthy).
func idleWorld(t *testing.T, own *countingOwn, stores map[string]engine.WorkflowStore) *Worker {
	t.Helper()
	tenants := []string{tenantSelf}
	for id := range stores {
		tenants = append(tenants, id)
	}
	own.tenants = tenants
	w := newTestWorkerFromStore(own)
	w.storeTenantID = tenantSelf
	w.reclaimTimeout = 50 * time.Millisecond
	w.claimAcrossTenants = true
	w.storeFactory = &perTenantFactory{stores: stores}
	seedRecentlyConfirmedHealthy(w)
	t.Cleanup(w.cancel)
	return w
}

// U1: the counts the PR quotes. One reapOnce, no veto channel.
func TestAnIdleTenantCostsOneShapeReadPerReaperTick(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	idle, busy := newCountingStore(idleShape()), newCountingStore(busyShape())
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: idle, "tenant-busy": busy})

	w.reapOnce()

	gotIdle, gotBusy := idle.snapshot(), busy.snapshot()
	t.Logf("per reapOnce, no veto channel: idle tenant %+v; busy tenant %+v; own store %+v", gotIdle, gotBusy, own.snapshot())
	if want := (callCounts{Shape: 1}); gotIdle != want {
		t.Errorf("idle tenant was asked %+v, want %+v: the shape read is its whole cost (cleat#5390)", gotIdle, want)
	}
	if want := (callCounts{Shape: 1, Reap: 1, Expire: 1}); gotBusy != want {
		t.Errorf("busy tenant was asked %+v, want %+v: a tenant with a lease must still be reaped and swept", gotBusy, want)
	}
}

// U2: the same with the veto channel on, where the reap is a listing plus a
// reclaim-except.
func TestAnIdleTenantCostsOneShapeReadPerReaperTickWithTheVetoChannelOn(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	idle, busy := newCountingStore(idleShape()), newCountingStore(busyShape())
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: idle, "tenant-busy": busy})
	w.internalAuthSecret = "test-secret-not-a-credential"

	w.reapOnce()

	gotIdle, gotBusy := idle.snapshot(), busy.snapshot()
	t.Logf("per reapOnce, veto channel on: idle tenant %+v; busy tenant %+v", gotIdle, gotBusy)
	if want := (callCounts{Shape: 1}); gotIdle != want {
		t.Errorf("idle tenant was asked %+v, want %+v", gotIdle, want)
	}
	if want := (callCounts{Shape: 1, List: 1, ReapExcept: 1, Expire: 1}); gotBusy != want {
		t.Errorf("busy tenant was asked %+v, want %+v", gotBusy, want)
	}
}

// U3: a shape that errors proves nothing about the tenant, so nothing is skipped
// for it beyond what the existing fail-closed path already skips (the reap), and
// the defer-phase sweep -- which needs no stall guard -- still runs.
func TestATenantWhoseShapeReadFailedIsStillSweptForDeferPhases(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	bad := newCountingStore(idleShape())
	bad.shapeErr = errors.New("simulated: aggregate timed out")
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: bad})

	w.reapOnce()

	got := bad.snapshot()
	if got.Reap != 0 {
		t.Errorf("reap was called %d times after a failed shape read, want 0 (fail closed, cleat#2006)", got.Reap)
	}
	if got.Expire != 1 {
		t.Errorf("ExpireDeferPhases was called %d times after a failed shape read, want 1: an unread shape is not an idle one", got.Expire)
	}
}

// U4: when the own store suppresses, no tenant's shape was read this tick, so no
// tenant can be called idle and every one is still swept.
func TestAnOwnStoreThatSuppressedLeavesEveryTenantSwept(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(stallShapedShape())}
	a, b := newCountingStore(idleShape()), newCountingStore(idleShape())
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: a, "tenant-c": b})

	w.reapOnce()

	if got := a.snapshot(); got != (callCounts{Expire: 1}) {
		t.Errorf("tenant a was asked %+v, want only an expire: the own store suppressed, so its shape was never read", got)
	}
	if got := b.snapshot(); got != (callCounts{Expire: 1}) {
		t.Errorf("tenant c was asked %+v, want only an expire", got)
	}
}

// U5: the own store is never skipped, whatever its shape says.
func TestTheOwnStoreIsReapedEvenWhenItsShapeSaysIdle(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	w := idleWorld(t, own, map[string]engine.WorkflowStore{})

	w.reapOnce()

	if got := own.snapshot(); got.Reap != 1 || got.Expire != 1 || got.Shape != 1 {
		t.Errorf("own store was asked %+v, want one shape, one reap and one expire: the own pass is this worker's database-contact evidence", got)
	}
}

// U6: a tenant with a pending terminal phase and nothing running is not idle:
// the shape says NothingToSweep=false, so both the reap and the sweep run.
func TestATenantWithOnlyAPendingPhaseIsNotIdle(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	pending := newCountingStore(engine.StaleSetShape{Running: 0, NothingToSweep: false})
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: pending})

	w.reapOnce()

	if got, want := pending.snapshot(), (callCounts{Shape: 1, Reap: 1, Expire: 1}); got != want {
		t.Errorf("a pending-phase tenant was asked %+v, want %+v", got, want)
	}
}

// U8: a store whose shape never claims NothingToSweep (MySQL, every older test
// double) keeps today's behaviour: the zero value is fail-open.
func TestAStoreThatNeverClaimsIdleIsSweptAsBefore(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	zero := newCountingStore(engine.StaleSetShape{})
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: zero})

	w.reapOnce()

	if got, want := zero.snapshot(), (callCounts{Shape: 1, Reap: 1, Expire: 1}); got != want {
		t.Errorf("a store reporting the zero shape was asked %+v, want %+v", got, want)
	}
}

// shardedCounting is a MultiShard tenant store that also counts the
// whole-store ExpireDeferPhases a ShardedStore would fan out.
type shardedCounting struct {
	*multiShardStallMockStore
	mu      sync.Mutex
	expired int
}

func (s *shardedCounting) ExpireDeferPhases(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expired++
	return 0, nil
}

func (s *shardedCounting) FinalizeDeferPhase(context.Context, string, string, int64, []engine.EventRecord) error {
	return nil
}

// U7: a sharded tenant is idle only if every unit seen this tick is. One busy
// shard keeps the whole tenant's sweep; the idle shard's reap is still skipped.
func TestAShardedTenantIsIdleOnlyWhenEveryShardIs(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	quiet, busy := newCountingStore(idleShape()), newCountingStore(busyShape())
	sharded := &shardedCounting{multiShardStallMockStore: &multiShardStallMockStore{
		mockStore: &mockStore{},
		names:     []string{"s0", "s1"},
		shards:    map[string]engine.WorkflowStore{"s0": quiet, "s1": busy},
	}}
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: sharded})

	w.reapOnce()

	if got := quiet.snapshot(); got.Shape != 1 || got.Reap != 0 {
		t.Errorf("idle shard was asked %+v, want its shape read and no reap", got)
	}
	if got := busy.snapshot(); got.Shape != 1 || got.Reap != 1 {
		t.Errorf("busy shard was asked %+v, want its shape read and a reap", got)
	}
	if sharded.expired != 1 {
		t.Errorf("sharded tenant was expired %d times, want 1: one busy shard keeps the tenant's sweep", sharded.expired)
	}

	// And with both shards idle the tenant's sweep is skipped too.
	q0, q1 := newCountingStore(idleShape()), newCountingStore(idleShape())
	allIdle := &shardedCounting{multiShardStallMockStore: &multiShardStallMockStore{
		mockStore: &mockStore{},
		names:     []string{"s0", "s1"},
		shards:    map[string]engine.WorkflowStore{"s0": q0, "s1": q1},
	}}
	w2 := idleWorld(t, &countingOwn{countingStore: newCountingStore(idleShape())}, map[string]engine.WorkflowStore{tenantOther: allIdle})
	w2.reapOnce()
	if q0.snapshot().Reap != 0 || q1.snapshot().Reap != 0 || allIdle.expired != 0 {
		t.Errorf("an all-idle sharded tenant was reaped %d/%d times and expired %d times, want 0/0/0",
			q0.snapshot().Reap, q1.snapshot().Reap, allIdle.expired)
	}
}

// U9: a direct expireDeferPhasesSkipping(nil) call (no reap pass ran) still sweeps every
// tenant -- the nil set means "nothing is known idle".
func TestADirectDeferPhaseSweepVisitsEveryTenantRegardlessOfShape(t *testing.T) {
	own := &countingOwn{countingStore: newCountingStore(idleShape())}
	idle := newCountingStore(idleShape())
	w := idleWorld(t, own, map[string]engine.WorkflowStore{tenantOther: idle})

	w.expireDeferPhasesSkipping(nil)

	if got := idle.snapshot(); got.Expire != 1 || got.Shape != 0 {
		t.Errorf("a direct sweep asked an idle-shaped tenant %+v, want one expire and no shape read", got)
	}
}
