package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4712: the minimum gap between continued chunks of a pass, and a by-pass period proportional to the
// tenant count. Every test here drives dispatchLoop through Worker.idleAfter, a fake clock: the loop asks
// for a sleep, the clock writes the duration down and advances itself by it, and the loop goes on at once.
// Nothing in these tests waits for a duration the loop asked for.

// idleCall is one request for an idle wait: how long, when on the fake clock (before the wait), and what the
// loop had issued by then. claims are per-tenant claims; total adds the tenant listing and the sticky claim.
type idleCall struct {
	d      time.Duration
	at     time.Duration
	claims int
	total  int
}

// fakeIdleClock is Worker.idleAfter. It fires every wait at once until stopWhen says a call is the last one;
// that call, and every one after it, gets a channel that never fires, so the loop parks and the test reads a
// settled record. blockOn (1-based, 0 = none) also parks that call, for a test that sends a wake into it.
type fakeIdleClock struct {
	mu       sync.Mutex
	elapsed  time.Duration
	calls    []idleCall
	frozen   bool
	stopped  chan struct{}
	snap     func() (claims, total int)
	stopWhen func(calls []idleCall) bool
	blockOn  int
	onBlock  func()
	onCall   func(c idleCall)
}

func newFakeIdleClock(snap func() (int, int), stopWhen func([]idleCall) bool) *fakeIdleClock {
	return &fakeIdleClock{stopped: make(chan struct{}), snap: snap, stopWhen: stopWhen}
}

func (c *fakeIdleClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	if c.frozen {
		c.mu.Unlock()
		return nil
	}
	claims, total := c.snap()
	call := idleCall{d: d, at: c.elapsed, claims: claims, total: total}
	c.calls = append(c.calls, call)
	n := len(c.calls)
	if c.stopWhen != nil && c.stopWhen(c.calls) {
		c.frozen = true
		close(c.stopped)
		c.mu.Unlock()
		return nil
	}
	onCall, onBlock, blocked := c.onCall, c.onBlock, c.blockOn == n
	c.elapsed += d
	c.mu.Unlock()
	if onCall != nil {
		onCall(call)
	}
	if blocked {
		if onBlock != nil {
			onBlock()
		}
		return nil
	}
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

// freeze parks every later call without recording it. The claim hooks call it so that a test reads its
// records at the claim and not after the loop has spun on.
func (c *fakeIdleClock) freeze() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.frozen {
		c.frozen = true
		close(c.stopped)
	}
}

func (c *fakeIdleClock) now() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

// wait blocks until the clock froze and returns what it recorded. The wait is real time and only a bound on
// a loop that never reaches the freeze: a failing test reports it instead of hanging.
func (c *fakeIdleClock) wait(t *testing.T, what string) []idleCall {
	t.Helper()
	select {
	case <-c.stopped:
	case <-time.After(20 * time.Second):
		c.mu.Lock()
		got := slices.Clone(c.calls)
		c.mu.Unlock()
		t.Fatalf("timed out waiting for %s; the loop asked for %v", what, durations(got))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func durations(calls []idleCall) []time.Duration {
	out := make([]time.Duration, len(calls))
	for i, c := range calls {
		out[i] = c.d
	}
	return out
}

// passRig is a rotating worker over n idle tenants with the fake clock installed. Its counters are read by
// the clock on the loop's own goroutine, so they need no lock of their own.
type passRig struct {
	w      *Worker
	f      *tenantStoreFactory
	ls     *listingStore
	sticky atomic.Int64
	clock  *fakeIdleClock
}

func tenantName(i int) string { return fmt.Sprintf("t%04d", i) }

func newPassRig(t *testing.T, n, perTick int, poll, period time.Duration, stopWhen func([]idleCall) bool) *passRig {
	t.Helper()
	backlog := make(map[string]int, n)
	for i := 0; i < n; i++ {
		backlog[tenantName(i)] = 0
	}
	w, f, ls := newRotatingWorker(t, backlog)
	r := &passRig{w: w, f: f, ls: ls}
	w.claimTenantsPerTick = perTick
	w.pollInterval = poll
	w.idlePassPeriod = period
	ls.mockStore.claimStickyWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) {
		r.sticky.Add(1)
		return nil, nil
	}
	r.clock = newFakeIdleClock(func() (int, int) {
		c := tenantClaims(f)
		return c, c + ls.lists + int(r.sticky.Load())
	}, stopWhen)
	w.idleAfter = r.clock.after
	return r
}

func stopAfter(n int) func([]idleCall) bool {
	return func(calls []idleCall) bool { return len(calls) >= n }
}

// sequence runs an idle worker over n tenants and returns the first count waits it asked for.
func sequence(t *testing.T, n, perTick int, gap, poll, period time.Duration, count int) []time.Duration {
	t.Helper()
	r := newPassRig(t, n, perTick, poll, period, stopAfter(count))
	r.w.idlePassChunkGap = gap
	startPassLoop(t, r.w)
	return durations(r.clock.wait(t, fmt.Sprintf("%d idle waits", count)))
}

func TestTheGapIsHonouredBetweenContinuedChunks(t *testing.T) {
	const gap = 7 * time.Millisecond
	r := newPassRig(t, 6, 2, time.Hour, 30*time.Second, stopAfter(3))
	r.w.idlePassChunkGap = gap
	startPassLoop(t, r.w)
	calls := r.clock.wait(t, "the first pass to end in its idle sleep")

	if want := []time.Duration{gap, gap, time.Hour}; !slices.Equal(durations(calls), want) {
		t.Fatalf("waits = %v, want %v: one gap after each of the first two chunks of the pass, then the ladder's first rung", durations(calls), want)
	}
	if got := []int{calls[0].claims, calls[1].claims, calls[2].claims}; !slices.Equal(got, []int{2, 4, 6}) {
		t.Errorf("per-tenant claims at each wait = %v, want [2 4 6]: a gap follows each chunk, and the pass is not cut short", got)
	}
	for id, s := range r.f.stores {
		s.mu.Lock()
		n := len(s.asked)
		s.mu.Unlock()
		if n != 1 {
			t.Errorf("tenant %s was claimed %d times in the pass, want 1", id, n)
		}
	}
}

func TestAOneChunkPassSleepsAsBefore(t *testing.T) {
	const poll = 3 * time.Millisecond
	want := []time.Duration{poll, 2 * poll, 3 * poll, 4 * poll, 5 * poll, 30 * time.Second, 30 * time.Second}
	for _, c := range []struct{ tenants, perTick int }{{1, 2}, {2, 2}} {
		withGap := sequence(t, c.tenants, c.perTick, 7*time.Millisecond, poll, 30*time.Second, len(want))
		noGap := sequence(t, c.tenants, c.perTick, 0, poll, 30*time.Second, len(want))
		if !slices.Equal(withGap, want) {
			t.Errorf("%d tenants, k=%d, gap 7ms: waits = %v, want %v", c.tenants, c.perTick, withGap, want)
		}
		if !slices.Equal(withGap, noGap) {
			t.Errorf("%d tenants, k=%d: a one-chunk pass waited %v with the gap set and %v without it", c.tenants, c.perTick, withGap, noGap)
		}
	}
}

func TestGapZeroIsTodaysBurst(t *testing.T) {
	r := newPassRig(t, 6, 2, time.Hour, 30*time.Second, stopAfter(1))
	startPassLoop(t, r.w)
	calls := r.clock.wait(t, "the first idle wait")
	if calls[0].d != time.Hour || calls[0].claims != 6 {
		t.Errorf("first wait = %v after %d claims, want 1h after 6: gap 0 goes straight through all three chunks", calls[0].d, calls[0].claims)
	}
}

func TestAWakeCutsTheGapShortAndResetsTheLadder(t *testing.T) {
	const (
		gap  = 7 * time.Millisecond
		poll = 3 * time.Millisecond
	)
	wakes := map[string]func(w *Worker) func(){
		"parentWakeCh": func(w *Worker) func() {
			ch := make(chan struct{}, 1)
			w.parentWakeCh = ch
			return func() { ch <- struct{}{} }
		},
		"notifyCh": func(w *Worker) func() {
			ch := make(chan struct{}, 1)
			w.notifyCh = ch
			return func() { ch <- struct{}{} }
		},
		"timerWakeCh": func(w *Worker) func() {
			ch := make(chan struct{}, 1)
			w.timerWakeCh = ch
			return func() { ch <- struct{}{} }
		},
		"reclaimWakeCh": func(w *Worker) func() {
			ch := make(chan struct{}, 1)
			w.reclaimWakeCh = ch
			return func() { ch <- struct{}{} }
		},
	}
	for name, install := range wakes {
		t.Run(name, func(t *testing.T) {
			// Two empty passes first, so the ladder is at rung 2 and a reset to rung 1 is visible. Call 7
			// is the first gap of the third pass: it never fires, only the wake can end it.
			r := newPassRig(t, 6, 2, poll, 30*time.Second, stopAfter(9))
			r.w.idlePassChunkGap = gap
			send := install(r.w)
			r.clock.blockOn, r.clock.onBlock = 7, send
			startPassLoop(t, r.w)
			calls := r.clock.wait(t, "the pass after the wake")
			want := []time.Duration{gap, gap, poll, gap, gap, 2 * poll, gap, gap, poll}
			if !slices.Equal(durations(calls), want) {
				t.Fatalf("waits = %v, want %v: after the wake in the first gap of pass 3 the pass goes on, and its end is rung 1 again (3ms), not rung 3 (9ms)", durations(calls), want)
			}
		})
	}
}

// claimSignalFactory wraps a tenantStoreFactory so a test learns of the first claim that returns a run, on the
// loop's goroutine, before the loop sees it.
type claimSignalFactory struct {
	*tenantStoreFactory
	onClaim func(tenant string)
	once    sync.Once
}

type claimSignalStore struct {
	engine.WorkflowStore
	f      *claimSignalFactory
	tenant string
}

func (f *claimSignalFactory) OpenStore(ctx context.Context, tenantID string, o ...string) (engine.WorkflowStore, io.Closer, error) {
	st, c, err := f.tenantStoreFactory.OpenStore(ctx, tenantID, o...)
	if err != nil {
		return nil, nil, err
	}
	return &claimSignalStore{WorkflowStore: st, f: f, tenant: tenantID}, c, nil
}

func (s *claimSignalStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*engine.WorkflowInstance, error) {
	wfs, err := s.WorkflowStore.ClaimWorkflows(ctx, workerID, limit)
	if len(wfs) > 0 {
		s.f.once.Do(func() { s.f.onClaim(s.tenant) })
	}
	return wfs, err
}

// queue puts one claimable run on a tenant.
func (r *passRig) queue(tenant string) {
	s := r.f.stores[tenant]
	s.mu.Lock()
	s.remaining++
	s.mu.Unlock()
}

// freezeOnClaim makes the rig's clock freeze at the first claim that returns a run, recording when.
func (r *passRig) freezeOnClaim() (claimedAt *atomic.Int64, claimedTenant *atomic.Value) {
	claimedAt, claimedTenant = new(atomic.Int64), new(atomic.Value)
	r.w.storeFactory = &claimSignalFactory{tenantStoreFactory: r.f, onClaim: func(tenant string) {
		claimedAt.Store(int64(r.clock.now()))
		claimedTenant.Store(tenant)
		r.clock.freeze()
	}}
	return claimedAt, claimedTenant
}

func TestALoneBusyTenantIsReachedThroughTheGaps(t *testing.T) {
	const gap = 7 * time.Millisecond
	// A small poll: the loop's drain branch sleeps one poll interval uninterruptibly, and the test's
	// cleanup cancels while the claimed run may still be registered.
	r := newPassRig(t, 6, 2, time.Millisecond, 30*time.Second, nil)
	r.w.idlePassChunkGap = gap
	r.queue("t0005") // the last tenant, so the last chunk
	_, tenant := r.freezeOnClaim()
	startPassLoop(t, r.w)
	calls := r.clock.wait(t, "the claim of the lone busy tenant")

	if got := tenant.Load(); got != "t0005" {
		t.Fatalf("the first run claimed was tenant %v's, want t0005", got)
	}
	if want := []time.Duration{gap, gap}; !slices.Equal(durations(calls), want) {
		t.Errorf("waits before the claim = %v, want %v: the lone tenant in the last of three chunks is reached after exactly two gaps, with no ladder or period sleep before it, and the iteration that found it asks for none", durations(calls), want)
	}
}

func TestIdlePassPeriodForLiteralRows(t *testing.T) {
	const half = time.Duration(math.MaxInt64 / 2)
	for _, r := range []struct {
		period, perTenant time.Duration
		tenants           int
		want              time.Duration
	}{
		{30 * time.Second, 0, 1000, 30 * time.Second},
		{30 * time.Second, 189 * time.Millisecond, 1, 30 * time.Second},
		{30 * time.Second, 189 * time.Millisecond, 1000, 189 * time.Second},
		{30 * time.Second, 189 * time.Millisecond, 10000, 1890 * time.Second},
		{30 * time.Second, 189 * time.Millisecond, 0, 30 * time.Second},
		{0, 189 * time.Millisecond, 1000, 0},
		{30 * time.Second, -time.Second, 1000, 30 * time.Second},
		{time.Second, time.Hour, 1 << 40, half},
	} {
		if got := idlePassPeriodFor(r.period, r.perTenant, r.tenants); got != r.want {
			t.Errorf("idlePassPeriodFor(%v, %v, %d) = %v, want %v", r.period, r.perTenant, r.tenants, got, r.want)
		}
	}
}

// rates runs an idle worker over n idle tenants with the fake clock and reports, between the first wait of
// the full period and the first wait at least window later, per-tenant claims and counted store calls per
// fake second. Both ends are at the end of a completed pass, so there is no off-by-one pass.
func rates(t *testing.T, n int, perTenant, period, window time.Duration) (claimsPerS, totalPerS float64) {
	t.Helper()
	eff := idlePassPeriodFor(period, perTenant, n)
	var first *idleCall
	r := newPassRig(t, n, 16, time.Microsecond, period, func(calls []idleCall) bool {
		c := calls[len(calls)-1]
		if first == nil {
			if c.d >= eff {
				first = &c
			}
			return false
		}
		return c.at-first.at >= window
	})
	r.w.idlePassPeriodPerTenant = perTenant
	startPassLoop(t, r.w)
	calls := r.clock.wait(t, fmt.Sprintf("a %v window at N=%d", window, n))
	a, b := *first, calls[len(calls)-1]
	secs := (b.at - a.at).Seconds()
	return float64(b.claims-a.claims) / secs, float64(b.total-a.total) / secs
}

func within(got, want, tol float64) bool { return math.Abs(got-want) <= tol*want }

func TestTheProportionalPeriodHoldsPerTenantClaimsFlat(t *testing.T) {
	const tenPerTenant = 10 * time.Millisecond
	c1, tot1 := rates(t, 1, tenPerTenant, tenPerTenant, 30*time.Second)
	c1k, tot1k := rates(t, 1000, tenPerTenant, tenPerTenant, 30*time.Second)
	if !within(c1, 100, 0.02) || !within(c1k, 100, 0.02) {
		t.Errorf("per-tenant claims per fake second = %.1f at N=1 and %.1f at N=1,000, want 100 and 100 (one claim per tenant per 10 ms, whatever N is)", c1, c1k)
	}
	// D8: each tick also lists the tenants and claims sticky runs, so total calls fall more slowly than
	// the per-tenant claims are held. N=1: (1+2)/10ms; N=1,000: (1,000 + 2x63)/10s.
	if !within(tot1, 300, 0.02) || !within(tot1k, 112.6, 0.02) {
		t.Errorf("counted calls per fake second = %.1f at N=1 and %.1f at N=1,000, want 300 and 112.6 (N + 2*ceil(N/16) per pass)", tot1, tot1k)
	}

	// The known-positive: with no per-tenant period the flat period makes the per-tenant rate grow with N.
	f1, _ := rates(t, 1, 0, tenPerTenant, time.Second)
	f1k, _ := rates(t, 1000, 0, tenPerTenant, time.Second)
	if !within(f1, 100, 0.02) || !within(f1k/f1, 1000, 0.02) {
		t.Errorf("flat 10ms period: %.1f claims/s at N=1 and %.1f at N=1,000, want 100 and a ratio of 1000: the control must see the growth the option removes", f1, f1k)
	}

	// The floor: one tenant never goes below the flat period, however small N x per-tenant is.
	fl, _ := rates(t, 1, 189*time.Millisecond, 30*time.Second, 90*time.Second)
	if !within(fl, 1.0/30, 0.02) {
		t.Errorf("N=1, period 30s, per-tenant 189ms: %.4f claims/s, want 1 per 30 s", fl)
	}
}

func TestALoneBusyTenantIsClaimedWithinTheProportionalPeriod(t *testing.T) {
	const (
		n         = 1000
		perTenant = 189 * time.Millisecond
		bound     = n * perTenant // 189 s
	)
	r := newPassRig(t, n, 16, time.Millisecond, 30*time.Second, nil)
	r.w.idlePassPeriodPerTenant = perTenant
	claimedAt, tenant := r.freezeOnClaim()
	var queuedAt atomic.Int64
	queuedAt.Store(-1)
	var firstPeriod atomic.Int64
	r.clock.onCall = func(c idleCall) {
		// At the first by-pass period sleep, one tenant gets a run.
		if c.d >= 30*time.Second && queuedAt.Load() < 0 {
			firstPeriod.Store(int64(c.d))
			queuedAt.Store(int64(c.at))
			r.queue(tenantName(500))
		}
	}
	startPassLoop(t, r.w)
	r.clock.wait(t, "the lone busy tenant's claim")

	if got := time.Duration(firstPeriod.Load()); got != bound {
		t.Fatalf("the first period sleep was %v, want %v (189ms x 1,000 tenants)", got, bound)
	}
	if got := tenant.Load(); got != tenantName(500) {
		t.Fatalf("the first run claimed was tenant %v's, want %s", got, tenantName(500))
	}
	if wait := time.Duration(claimedAt.Load() - queuedAt.Load()); wait > bound {
		t.Errorf("the lone busy tenant waited %v for its claim, want within %v", wait, bound)
	}
}

func TestTheHealthIntervalFollowsTheEffectivePeriod(t *testing.T) {
	const (
		n         = 1000
		perTenant = 189 * time.Millisecond
		poll      = time.Millisecond
		eff       = n * perTenant
	)
	r := newPassRig(t, n, 16, poll, 30*time.Second, func(calls []idleCall) bool {
		return calls[len(calls)-1].d >= 30*time.Second
	})
	r.w.idlePassPeriodPerTenant = perTenant
	t0 := time.Now().UnixNano()
	var fake atomic.Int64
	fake.Store(t0)
	r.w.healthTracker.now = func() time.Time { return time.Unix(0, fake.Load()) }
	startPassLoop(t, r.w)
	calls := r.clock.wait(t, "the first by-pass period sleep")
	if got := calls[len(calls)-1].d; got != eff {
		t.Fatalf("the first period sleep was %v, want %v", got, eff)
	}

	fake.Store(t0 + int64(eff-time.Millisecond))
	if r.w.healthTracker.isStale("dispatch") {
		t.Error("dispatch reported stale 1ms before the end of a 189 s by-pass sleep: the watchdog would restart a healthy idle loop")
	}
	fake.Store(t0 + 6*int64(dispatchHealthInterval(poll, eff, true)) + int64(time.Millisecond))
	if !r.w.healthTracker.isStale("dispatch") {
		t.Error("a wedged dispatch loop is not reported stale: the widened interval lost wedge detection")
	}
}

func TestTheNewFlagsDoNothingWithoutByPass(t *testing.T) {
	const poll = 3 * time.Millisecond
	want := []time.Duration{poll, 2 * poll, 3 * poll, 4 * poll, 5 * poll, 6 * poll, 6 * poll, 6 * poll}
	shapes := map[string]func(r *passRig){
		"no store factory": func(r *passRig) { r.w.storeFactory = nil },
		"claim across tenants off": func(r *passRig) {
			r.w.claimAcrossTenants = false
		},
		"a store that cannot list tenants (the MySQL shape)": func(r *passRig) {
			r.w.store = r.ls.mockStore
		},
	}
	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			r := newPassRig(t, 6, 2, poll, 30*time.Second, stopAfter(len(want)))
			r.ls.mockStore.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
			shape(r)
			r.w.idlePassChunkGap = 7 * time.Millisecond
			r.w.idlePassPeriodPerTenant = 189 * time.Millisecond
			startPassLoop(t, r.w)
			calls := r.clock.wait(t, "eight idle waits")
			if !slices.Equal(durations(calls), want) {
				t.Errorf("waits = %v, want %v: the per-tick ladder, capped at 6x --poll, with no gap, no 30s period and no 189s period", durations(calls), want)
			}
			if r.w.idleByPass() {
				t.Error("idleByPass() is true on a worker that cannot rotate")
			}
		})
	}
}

func TestTenantRotationRemembersTheCount(t *testing.T) {
	var r tenantRotation
	if got := r.count(); got != 0 {
		t.Fatalf("count() before any tick = %d, want 0 (unknown)", got)
	}
	r.recordTick(16, 1000, false)
	if got := r.count(); got != 1000 {
		t.Errorf("count() after an empty tick over 1,000 tenants = %d, want 1000", got)
	}
	r.recordTick(16, 1200, true)
	if got := r.count(); got != 1200 {
		t.Errorf("count() after a tick that found work = %d, want 1200: the list length is stored on both branches", got)
	}
	r.recordTick(0, 0, false)
	if got := r.count(); got != 0 {
		t.Errorf("count() after an empty list = %d, want 0", got)
	}
	r.recordTick(0, -3, false)
	if got := r.count(); got != 0 {
		t.Errorf("count() after a negative total = %d, want 0", got)
	}
}
