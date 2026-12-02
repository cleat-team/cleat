package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#3552: the idle backoff counts completed passes over the tenant list, not ticks.

// awaitWithin polls cond every millisecond for up to within. On timeout it fails naming what it waited for.
func awaitWithin(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", within, what)
		}
		time.Sleep(time.Millisecond)
	}
}

// stillFor fails if get() moves off want within d: the control that the loop really sleeps.
func stillFor(t *testing.T, what string, d time.Duration, get func() int, want int) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if got := get(); got != want {
			t.Fatalf("%s: %d, want it to stay at %d: the loop did not sleep", what, got, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// startPassLoop runs dispatchLoop until the test ends.
func startPassLoop(t *testing.T, w *Worker) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w.ctx, w.cancel = ctx, cancel
	done := make(chan struct{})
	w.wg.Add(1)
	go func() { w.dispatchLoop(); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func tenantClaims(f *tenantStoreFactory) int {
	n := 0
	for _, s := range f.stores {
		s.mu.Lock()
		n += len(s.asked)
		s.mu.Unlock()
	}
	return n
}

func TestTheTenantRotationCountsCompletedPasses(t *testing.T) {
	type tick struct {
		visited, total int
		found          bool
	}
	cases := []struct {
		name       string
		ticks      []tick
		incomplete bool
	}{
		{"work resets", []tick{{2, 6, false}, {2, 6, true}}, false},
		{"one empty chunk", []tick{{2, 6, false}}, true},
		{"three empty chunks complete", []tick{{2, 6, false}, {2, 6, false}, {2, 6, false}}, false},
		{"a fourth starts a new pass", []tick{{2, 6, false}, {2, 6, false}, {2, 6, false}, {2, 6, false}}, true},
		{"shrinking total", []tick{{2, 6, false}, {2, 3, false}}, false},
		{"growing total", []tick{{2, 4, false}, {2, 8, false}}, true},
		{"total 0", []tick{{2, 6, false}, {0, 0, false}}, false},
		{"one tenant", []tick{{1, 1, false}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var r tenantRotation
			if r.active() {
				t.Fatal("active() before any recordTick")
			}
			for _, k := range c.ticks {
				r.recordTick(k.visited, k.total, k.found)
			}
			if !r.active() {
				t.Errorf("active() false after recordTick")
			}
			if got := r.passIncomplete(); got != c.incomplete {
				t.Errorf("passIncomplete() = %v, want %v after %+v", got, c.incomplete, c.ticks)
			}
		})
	}
}

func TestAnEmptyTenantListEndsAPassInProgress(t *testing.T) {
	w, _, _ := newRotatingWorker(t, map[string]int{})
	w.tenantRotation.recordTick(2, 6, false)
	if !w.tenantRotation.passIncomplete() {
		t.Fatal("precondition: a pass should be open after 2 of 6 visits")
	}
	got, err := w.claimRotating(5)
	if err != nil || got != nil {
		t.Fatalf("claimRotating on an empty list = %v, %v; want nil, nil", got, err)
	}
	if w.tenantRotation.passIncomplete() {
		t.Fatal("an empty tenant list left a pass in progress: the loop would continue with no sleep")
	}
}

func TestAPassThatFindsWorkIsNotLeftOpen(t *testing.T) {
	w, _, _ := newRotatingWorker(t, map[string]int{"a": 0, "b": 0, "c": 2, "d": 0, "e": 0, "f": 0})
	w.claimTenantsPerTick = 2
	got, err := w.claimRotating(5)
	if err != nil || len(got) != 0 {
		t.Fatalf("first tick (a, b) = %d runs, err %v; want none", len(got), err)
	}
	if !w.tenantRotation.passIncomplete() {
		t.Fatal("precondition: a pass should be open after 2 of 6 visits")
	}
	got, err = w.claimRotating(5)
	if err != nil || claimedByTenant(got)["c"] != 2 {
		t.Fatalf("second tick (c, d) = %v, err %v; want 2 runs from c", claimedByTenant(got), err)
	}
	if w.tenantRotation.passIncomplete() {
		t.Fatal("a tick that claimed 2 runs left the pass open: an idle worker would sleep the period after this pass even while a tenant is being served")
	}
}

func TestTheIdleBackoffCountsPassesInTheLoop(t *testing.T) {
	six := map[string]int{"a": 0, "b": 0, "c": 0, "d": 0, "e": 0, "f": 0}
	newWorker := func(t *testing.T, backlog map[string]int, poll, period time.Duration) (*Worker, *tenantStoreFactory, *atomic.Int64) {
		w, f, ls := newRotatingWorker(t, backlog)
		w.claimTenantsPerTick = 2
		w.pollInterval = poll
		w.idlePassPeriod = period
		var runnable atomic.Int64
		ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { runnable.Add(1); return 0, nil }
		return w, f, &runnable
	}
	claims := func(f *tenantStoreFactory) func() int { return func() int { return tenantClaims(f) } }

	t.Run("six tenants, by-pass on, one-hour poll", func(t *testing.T) {
		w, f, _ := newWorker(t, six, time.Hour, 30*time.Second)
		startPassLoop(t, w)
		awaitWithin(t, "6 tenant claims (3 ticks)", 5*time.Second, func() bool { return tenantClaims(f) >= 6 })
		for id, s := range f.stores {
			s.mu.Lock()
			n := len(s.asked)
			s.mu.Unlock()
			if n != 1 {
				t.Errorf("tenant %s claimed %d times before the first sleep, want 1", id, n)
			}
		}
		stillFor(t, "claims after the pass", 300*time.Millisecond, claims(f), 6)
	})
	t.Run("six tenants, period 0, one-hour poll", func(t *testing.T) {
		w, f, _ := newWorker(t, six, time.Hour, 0)
		startPassLoop(t, w)
		awaitWithin(t, "2 tenant claims (1 tick)", 5*time.Second, func() bool { return tenantClaims(f) >= 2 })
		stillFor(t, "claims after one tick", 300*time.Millisecond, claims(f), 2)
	})
	t.Run("one tenant, one-hour poll", func(t *testing.T) {
		for _, period := range []time.Duration{30 * time.Second, 0} {
			w, f, _ := newWorker(t, map[string]int{"a": 0}, time.Hour, period)
			startPassLoop(t, w)
			awaitWithin(t, "1 tenant claim", 5*time.Second, func() bool { return tenantClaims(f) >= 1 })
			stillFor(t, "claims after one tick (period "+period.String()+")", 300*time.Millisecond, claims(f), 1)
		}
	})
	t.Run("no store factory, one-hour poll", func(t *testing.T) {
		w, _, ls := newRotatingWorker(t, six)
		w.storeFactory = nil
		w.pollInterval = time.Hour
		w.idlePassPeriod = 30 * time.Second
		var fb atomic.Int64
		ls.mockStore.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { fb.Add(1); return nil, nil }
		ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { return 0, nil }
		startPassLoop(t, w)
		awaitWithin(t, "1 fallback claim", 5*time.Second, func() bool { return fb.Load() >= 1 })
		stillFor(t, "fallback claims", 300*time.Millisecond, func() int { return int(fb.Load()) }, 1)
		if w.tenantRotation.passIncomplete() || w.idleByPass() {
			t.Error("a worker that cannot rotate must stay off the by-pass path")
		}
	})
	t.Run("six tenants, by-pass on, the ladder then the period", func(t *testing.T) {
		w, f, runnable := newWorker(t, six, time.Millisecond, time.Hour)
		startPassLoop(t, w)
		awaitWithin(t, "36 tenant claims (6 passes x 3 ticks x 2)", 5*time.Second, func() bool { return tenantClaims(f) >= 36 })
		stillFor(t, "claims after the sixth pass", 300*time.Millisecond, claims(f), 36)
		for id, s := range f.stores {
			s.mu.Lock()
			n := len(s.asked)
			s.mu.Unlock()
			if n != 6 {
				t.Errorf("tenant %s claimed %d times, want 6", id, n)
			}
		}
		if got := runnable.Load(); got != 1 {
			t.Errorf("CountRunnableWorkflows asked %d times, want once per streak", got)
		}
	})
	t.Run("one tenant, by-pass on, the ladder then the period", func(t *testing.T) {
		w, f, runnable := newWorker(t, map[string]int{"a": 0}, time.Millisecond, time.Hour)
		startPassLoop(t, w)
		awaitWithin(t, "6 tenant claims", 5*time.Second, func() bool { return tenantClaims(f) >= 6 })
		stillFor(t, "claims after the sixth pass", 300*time.Millisecond, claims(f), 6)
		if got := runnable.Load(); got != 1 {
			t.Errorf("CountRunnableWorkflows asked %d times, want once per streak", got)
		}
	})
	t.Run("no store factory, the period is never slept", func(t *testing.T) {
		w, _, ls := newRotatingWorker(t, six)
		w.storeFactory = nil
		w.pollInterval = time.Millisecond
		w.idlePassPeriod = time.Hour
		var fb atomic.Int64
		ls.mockStore.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { fb.Add(1); return nil, nil }
		ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { return 0, nil }
		startPassLoop(t, w)
		awaitWithin(t, "13 fallback claims: more than 6 means the 1h period was never slept", 5*time.Second, func() bool { return fb.Load() >= 13 })
	})
}

func TestIdleSleepIsTheLadderThenThePeriod(t *testing.T) {
	for _, poll := range []time.Duration{500 * time.Millisecond, 3 * time.Second} {
		for _, period := range []time.Duration{0, 30 * time.Second} {
			for _, byPass := range []bool{false, true} {
				for rung := 1; rung <= 8; rung++ {
					want := time.Duration(min(rung, maxIdleTicks)) * poll
					if byPass && period > 0 && rung >= maxIdleTicks {
						want = period
					}
					if got := idleSleep(rung, poll, period, byPass); got != want {
						t.Errorf("idleSleep(%d, %v, %v, %v) = %v, want %v", rung, poll, period, byPass, got, want)
					}
				}
			}
		}
	}
}

// The literal rows are an oracle that does not share the implementation's condition.
func TestIdleSleepLiteralRows(t *testing.T) {
	for _, r := range []struct {
		rung   int
		poll   time.Duration
		period time.Duration
		byPass bool
		want   time.Duration
	}{
		{1, 500 * time.Millisecond, 30 * time.Second, true, 500 * time.Millisecond},
		{5, 500 * time.Millisecond, 30 * time.Second, true, 2500 * time.Millisecond},
		{6, 500 * time.Millisecond, 30 * time.Second, true, 30 * time.Second},
		{7, 3 * time.Second, 0, true, 18 * time.Second},
		{3, 500 * time.Millisecond, 30 * time.Second, false, 1500 * time.Millisecond},
		{9, 500 * time.Millisecond, 30 * time.Second, false, 3 * time.Second},
	} {
		if got := idleSleep(r.rung, r.poll, r.period, r.byPass); got != r.want {
			t.Errorf("idleSleep(%d, %v, %v, %v) = %v, want %v", r.rung, r.poll, r.period, r.byPass, got, r.want)
		}
	}
}

func TestAByPassDispatchLoopIsNotStaleWhileItSleepsThePeriod(t *testing.T) {
	if got := dispatchHealthInterval(500*time.Millisecond, 30*time.Second, true); got != 5500*time.Millisecond {
		t.Errorf("by-pass interval = %v, want 5.5s", got)
	}
	if got := dispatchHealthInterval(500*time.Millisecond, 30*time.Second, false); got != 500*time.Millisecond {
		t.Errorf("per-tick interval = %v, want 500ms", got)
	}
	if got := dispatchHealthInterval(500*time.Millisecond, 0, true); got != 500*time.Millisecond {
		t.Errorf("period 0 interval = %v, want 500ms", got)
	}
	for _, poll := range []time.Duration{time.Millisecond, 500 * time.Millisecond, 3 * time.Second} {
		for _, period := range []time.Duration{time.Second, 30 * time.Second, 5 * time.Minute} {
			if iv := dispatchHealthInterval(poll, period, true); 6*iv <= period+poll {
				t.Errorf("poll %v period %v: 6x interval %v does not cover the period plus a poll", poll, period, 6*iv)
			}
		}
	}

	t.Run("the loop, with a fake clock", func(t *testing.T) {
		w, _, ls := newRotatingWorker(t, map[string]int{"a": 0})
		w.pollInterval = time.Millisecond
		w.idlePassPeriod = time.Hour
		var runnable atomic.Int64
		ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { runnable.Add(1); return 0, nil }
		t0 := time.Now().UnixNano()
		var fake atomic.Int64
		fake.Store(t0)
		w.healthTracker.now = func() time.Time { return time.Unix(0, fake.Load()) }
		startPassLoop(t, w)
		awaitWithin(t, "the loop to reach rung 6 (CountRunnableWorkflows)", 5*time.Second, func() bool { return runnable.Load() >= 1 })

		fake.Store(t0 + int64(time.Hour-time.Millisecond))
		if w.healthTracker.isStale("dispatch") {
			t.Error("dispatch reported stale 1h-1ms into an idle pass-period sleep: the watchdog would restart it and /livez would answer 503")
		}
		for _, l := range w.healthTracker.staleLoopDetails() {
			if l.Name == "dispatch" {
				t.Error("staleLoopDetails lists dispatch during an idle period sleep")
			}
		}
		fake.Store(t0 + 6*int64(dispatchHealthInterval(time.Millisecond, time.Hour, true)) + int64(time.Millisecond))
		if !w.healthTracker.isStale("dispatch") {
			t.Error("a wedged dispatch loop is not reported stale: the widened interval lost wedge detection")
		}
	})
	t.Run("the control: a worker that cannot rotate keeps --poll", func(t *testing.T) {
		w, _, ls := newRotatingWorker(t, map[string]int{"a": 0})
		w.storeFactory = nil
		w.pollInterval = time.Millisecond
		w.idlePassPeriod = time.Hour
		var fb atomic.Int64
		ls.mockStore.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { fb.Add(1); return nil, nil }
		ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { return 0, nil }
		startPassLoop(t, w)
		awaitWithin(t, "13 fallback claims", 5*time.Second, func() bool { return fb.Load() >= 13 })
		w.healthTracker.mu.Lock()
		got := w.healthTracker.intervals["dispatch"]
		w.healthTracker.mu.Unlock()
		if got != time.Millisecond {
			t.Errorf("dispatch interval = %v on a worker that is not in by-pass mode, want 1ms", got)
		}
	})
}
