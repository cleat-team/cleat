package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sync"
	"testing"
	"time"
)

// cleat#4719: a reclaim wakes the dispatch loop of the worker whose reaper reclaimed. READ (develop 2e073edf, reapOnce and the idle select in dispatchLoop, setup.go):
// before it, the reaper signaled none of the channels the idle backoff reads, so an idle worker claimed the run its own reaper had just made ready up to one
// --idle-pass-period later. The test below fails on that code: drop the send in reapOnce and "the claim of the reclaimed run" times out (MEASURED 2026-12-02: with the send replaced by a no-op, `go test ./cmd/cleat-worker/ -run TestAReclaimWakes -count=1` failed "timed out after 2s waiting for the claim of the reclaimed run"; reclaim to claim with the send was 1.6 ms).

// reclaimWakeBound is how long the loop may take from the reclaim to the claim. The claim is the next loop iteration, so the expected
// latency is a few milliseconds (READ: the loop is parked on a select, so the claim is the next iteration; the measured value is the "reclaim to claim" line T1 logs,
// MEASURED by `go test ./cmd/cleat-worker/ -run TestAReclaimWakes -v -count=1`, date and value in the PR body). 2 s leaves more than
// 100x margin for a loaded runner and is still 15x under the 30 s period that a loop with no wake sleeps out.
const reclaimWakeBound = 2 * time.Second

// lockedLister is the worker's own store for these tests: it lists tenants under a mutex, because here the reaper and the dispatch
// loop list them from two goroutines (listingStore counts lists without one).
type lockedLister struct {
	*listingStore
	mu sync.Mutex
}

func (s *lockedLister) ListTenantIDs(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listingStore.ListTenantIDs(ctx)
}

// reclaimFixture is a worker that claims across one tenant "a" at the shipped idle-pass period, with the reaper's gate open.
func reclaimFixture(t *testing.T) (*Worker, *tenantStoreFactory, *listingStore) {
	t.Helper()
	w, f, ls := newRotatingWorker(t, map[string]int{"a": 0})
	w.store = &lockedLister{listingStore: ls}
	w.pollInterval = time.Millisecond
	w.idlePassPeriod = *idlePassPeriod // the flag's shipped default, not a literal
	if w.idlePassPeriod < 10*time.Second {
		t.Fatalf("the shipped --idle-pass-period is %v: this test needs a period far above reclaimWakeBound", w.idlePassPeriod)
	}
	w.reclaimWakeCh = make(chan struct{}, 1)
	ls.mockStore.countRunnableWorkflowsFn = func(context.Context) (int, error) { return 0, nil }
	withDBCallDeadlineFloor(t, time.Millisecond)
	w.reclaimTimeout = 100 * time.Millisecond
	return w, f, ls
}

// reapNow runs one reaper tick with the gate freshly open: READ: cmd/cleat-worker/setup.go reapingIsSafe admits a tick only if the worker confirmed database contact
// within a few heartbeats (seedRecentlyConfirmedHealthy, reaper_recovery_grace_period_test.go:43, sets that), and this fixture waits far longer than that between ticks.
func reapNow(w *Worker) {
	seedRecentlyConfirmedHealthy(w)
	w.reapOnce()
}

func remainingOf(f *tenantStoreFactory, tenant string) int {
	s := f.stores[tenant]
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remaining
}

func TestAReclaimWakesTheIdleDispatchLoopOfTheWorkerThatReclaimed(t *testing.T) {
	for _, source := range []string{"own tenant", "another tenant"} {
		t.Run(source, func(t *testing.T) {
			w, f, ls := reclaimFixture(t)
			reclaim := func() { // one run becomes claimable in tenant "a"
				s := f.stores["a"]
				s.mu.Lock()
				s.remaining++
				s.mu.Unlock()
			}
			reaper := func(context.Context, time.Duration) (int, error) { reclaim(); return 1, nil }
			if source == "own tenant" {
				// the own store is the one the reaper asks first; the tenant store is asked only through reapOtherTenants
				ls.mockStore.reapStaleInstancesFn = reaper
			} else {
				f.stores["a"].mockStore.reapStaleInstancesFn = reaper
			}
			startPassLoop(t, w)
			awaitWithin(t, "six claims: the ladder up to the period", 5*time.Second, func() bool { return tenantClaims(f) >= 6 })
			// The control: the loop really is asleep on the period.
			stillFor(t, "claims while asleep on the period", 300*time.Millisecond, func() int { return tenantClaims(f) }, tenantClaims(f))
			before := tenantClaims(f)

			t0 := time.Now()
			reapNow(w)
			awaitWithin(t, "the claim of the reclaimed run: the reaper woke no loop, so it waits for the idle-pass period ("+w.idlePassPeriod.String()+")",
				reclaimWakeBound, func() bool { return remainingOf(f, "a") == 0 && tenantClaims(f) > before })
			t.Logf("reclaim to claim: %v (idle-pass period %v)", time.Since(t0), w.idlePassPeriod)
		})
	}
}

func TestAReaperTickThatReclaimsNothingWakesNoLoop(t *testing.T) {
	t.Run("a running loop stays asleep", func(t *testing.T) {
		w, f, _ := reclaimFixture(t)
		startPassLoop(t, w)
		awaitWithin(t, "six claims: the ladder up to the period", 5*time.Second, func() bool { return tenantClaims(f) >= 6 })
		stillFor(t, "claims while asleep on the period", 300*time.Millisecond, func() int { return tenantClaims(f) }, tenantClaims(f))
		n := tenantClaims(f)
		for i := 0; i < 3; i++ {
			reapNow(w)
		}
		stillFor(t, "claims after reaper ticks that reclaimed nothing", 300*time.Millisecond, func() int { return tenantClaims(f) }, n)
	})
	// These two have no loop, so the token, if sent, is still in the channel to be counted.
	t.Run("nothing stale, no loop", func(t *testing.T) {
		w, _, _ := reclaimFixture(t)
		reapNow(w)
		if got := len(w.reclaimWakeCh); got != 0 {
			t.Fatalf("a tick that reclaimed nothing left %d wake token(s)", got)
		}
	})
	t.Run("gate closed, no loop", func(t *testing.T) {
		w, _, ls := reclaimFixture(t)
		ls.mockStore.reapStaleInstancesFn = func(context.Context, time.Duration) (int, error) { return 5, nil }
		seedRecentlyConfirmedHealthy(w)
		w.lastDBTrouble.Store(time.Now().UnixNano()) // recent trouble: reapingIsSafe is false
		w.reapOnce()
		if got := len(w.reclaimWakeCh); got != 0 {
			t.Fatalf("a tick the grace gate skipped left %d wake token(s)", got)
		}
	})
}

func TestTheReclaimWakeIsOneTokenAndNeverBlocksTheReaper(t *testing.T) {
	for _, withChannel := range []bool{true, false} {
		name := "channel present"
		if !withChannel {
			name = "a worker built without the channel"
		}
		t.Run(name, func(t *testing.T) {
			w, _, ls := reclaimFixture(t)
			if !withChannel {
				w.reclaimWakeCh = nil
			}
			ls.mockStore.reapStaleInstancesFn = func(context.Context, time.Duration) (int, error) { return 5, nil }
			done := make(chan struct{})
			go func() {
				defer close(done)
				for i := 0; i < 3; i++ {
					reapNow(w)
				}
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("reapOnce blocked on the wake send: three ticks that each reclaimed runs did not return in 5s")
			}
			want := 0
			if withChannel {
				want = 1
			}
			if got := len(w.reclaimWakeCh); got != want {
				t.Fatalf("three reclaiming ticks left %d token(s), want %d", got, want)
			}
		})
	}
}

// TestMainBuildsTheWorkerWithAReclaimWakeChannel pins the wiring the tests above bypass: they set reclaimWakeCh themselves, and a nil channel makes the send a
// no-op, so deleting the line in main() would leave every other test green and production would silently stop waking (cleat#4719). READ: the same go/ast scan of main()
// as an_idle_pass_period_is_configured_test.go. The negative control first: the scan must find nothing in a main that does not build the channel.
func TestMainBuildsTheWorkerWithAReclaimWakeChannel(t *testing.T) {
	scan := func(src string) bool {
		f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name != "main" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				kv, ok := n.(*ast.KeyValueExpr)
				if !ok {
					return true
				}
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "reclaimWakeCh" {
					if v, ok := kv.Value.(*ast.Ident); !ok || v.Name != "nil" {
						found = true
					}
				}
				return true
			})
		}
		return found
	}
	if scan("package main\nfunc main(){ _ = &Worker{reclaimWakeCh: nil} }\n") {
		t.Fatal("negative control: the scan accepted a nil reclaimWakeCh")
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !scan(string(src)) {
		t.Error("main() does not set the Worker's reclaimWakeCh: a reclaim would wake no idle dispatch loop in production")
	}
}
