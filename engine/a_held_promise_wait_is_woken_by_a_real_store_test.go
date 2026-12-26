package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A HELD PROMISE WAIT ON A REAL STORE (cleat#4301). Two things the fake-clock rows cannot show, on every dialect that is configured:
//
//  1. the Recheck the call supplies (the PRODUCTION promiseRecheckFor, not a scripted closure) finds a settlement a real ResolvePromise wrote, WITHOUT
//     consuming it, so the hold ends and the call's own read then delivers it;
//  2. a promise RESOLVED after the last recheck and before the hold is sent back is not lost: the release (finalize_workflow_status, the 'ready' branch, on
//     each dialect) compares promise_seq with its value at claim and wakes the run NOW instead of at the wait's deadline.
//
// Each row has a control that can fail: a resolution that does not exist, and a settlement of a DIFFERENT promise, both leave the hold running.

func realPromiseSession(t *testing.T, store WorkflowStore, wf string) *execSession {
	t.Helper()
	return &execSession{engine: NewEngine(nil, &mockCaller{}, WithPromiseStore(store), WithWorkflowID(wf)), workflowID: wf}
}

func realPromiseSet(t *testing.T, interval time.Duration) (*ResidentSet, func(string) int) {
	t.Helper()
	m := newReplayMetrics(t)
	cfg := DefaultResidencyConfig()
	cfg.MaxRuns = 2
	cfg.RecheckInterval = interval
	cfg.Metrics = m
	set, err := NewResidentSet(cfg)
	if err != nil {
		t.Fatalf("NewResidentSet: %v", err)
	}
	return set, func(result string) int {
		return residentCounter(t, m, "cleat_resident_rechecks_total", `kind="promise"`, `result="`+result+`"`)
	}
}

func promiseWaitRequest(recheck func(context.Context) (bool, error)) parkRequest {
	deadline := time.Now().Add(8 * time.Second)
	return parkRequest{Kind: wakePromise, Key: "p1", DeadlineMs: deadline.UnixMilli(), Reason: "await_promise(p1)", Until: deadline, Recheck: recheck}
}

func TestAHeldPromiseWaitIsWokenByARealResolutionAndTheRecheckDoesNotConsumeIt(t *testing.T) {
	if testing.Short() {
		t.Skip("no database in -short mode; every per-dialect subtest would skip")
	}
	var ran []string
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()
			wf := startRealRun(t, store, "promise-wake-"+backend.Name())
			if err := store.CreatePromise(ctx, wf, "approval", "p1"); err != nil {
				t.Fatalf("CreatePromise: %v", err)
			}

			var calls atomic.Int64
			production := promiseRecheckFor(realPromiseSession(t, store, wf), "p1")
			recheck := func(c context.Context) (bool, error) { calls.Add(1); return production(c) }
			set, rechecks := realPromiseSet(t, 40*time.Millisecond)
			out := make(chan parkOutcome, 1)
			go func() { out <- set.ForRun(ResidentRunInfo{Language: "go"}).Wait(ctx, promiseWaitRequest(recheck)) }()

			// CONTROL 1: with nothing settled the hold keeps rechecking and does not return.
			waitForCalls(t, &calls, 4)
			select {
			case got := <-out:
				t.Fatalf("the hold ended with %d before any settlement", got)
			default:
			}
			// CONTROL 2: settling a DIFFERENT promise must not wake it. GetPromise is keyed on the awaited id.
			if err := store.CreatePromise(ctx, wf, "other", "p2"); err != nil {
				t.Fatalf("CreatePromise(p2): %v", err)
			}
			if err := store.ResolvePromise(ctx, "p2", `{"not":"for you"}`); err != nil {
				t.Fatalf("ResolvePromise(p2): %v", err)
			}
			waitForCalls(t, &calls, int(calls.Load())+3)
			select {
			case got := <-out:
				t.Fatalf("the hold ended with %d on a settlement of a different promise", got)
			default:
			}

			resolved := time.Now()
			if err := store.ResolvePromise(ctx, "p1", `{"approved":true}`); err != nil {
				t.Fatalf("ResolvePromise(p1): %v", err)
			}
			select {
			case got := <-out:
				if got != parkWoke {
					t.Fatalf("the hold ended with %d, want parkWoke", got)
				}
				// An upper bound, not a measurement: one interval plus a generous allowance for a database round trip. The number is LOGGED because the
				// operator docs quote a measured figure and it has to come from a run.
				if lat := time.Since(resolved); lat > 3*time.Second {
					t.Errorf("the wake came %s after the resolve, against a 40ms recheck interval: it was not the next recheck", lat)
				} else {
					t.Logf("%s: woke %s after the resolve (interval 40ms)", backend.Name(), lat.Round(time.Millisecond))
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the hold never saw a real settlement")
			}
			if rechecks("found") != 1 {
				t.Errorf("counted %d found promise recheck(s), want 1", rechecks("found"))
			}
			// THE RECHECK IS PURE: it saw the settlement and left it. The call's own read, after the wake, is what delivers it, so the guest still gets it
			// through the one path replay uses.
			status, result, _, err := store.GetPromise(ctx, wf, "p1")
			if err != nil || status != "resolved" || result != `{"approved":true}` {
				t.Fatalf("after the wake GetPromise = (%q, %q, %v), want the resolution still there: the recheck consumed it", status, result, err)
			}
			ran = append(ran, backend.Name())
		})
	}
	if len(ran) == 0 {
		t.Fatal("no backend ran, so this test measured nothing")
	}
}

// A REJECTED promise, on a real store, on every configured dialect. The settle test is a disjunction (`resolved` || `rejected`) and this is
// the arm the resolved rows cannot exercise: without it, dropping that arm keeps every test green while a declined approval — the commonest
// settlement an approval workflow sees — holds until the await's own deadline. It is also the settlement whose write does NOT send a
// PostgreSQL NOTIFY (`RejectPromise` bumps promise_seq and commits without pgNotify), so on every dialect this row can only be woken by the
// interval recheck, which is what it asserts.
func TestAHeldPromiseWaitIsWokenByARealRejectionAndTheRecheckDoesNotConsumeIt(t *testing.T) {
	if testing.Short() {
		t.Skip("no database in -short mode; every per-dialect subtest would skip")
	}
	const why = "declined by the approver"
	var ran []string
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()
			wf := startRealRun(t, store, "promise-reject-"+backend.Name())
			if err := store.CreatePromise(ctx, wf, "approval", "p1"); err != nil {
				t.Fatalf("CreatePromise: %v", err)
			}

			var calls atomic.Int64
			production := promiseRecheckFor(realPromiseSession(t, store, wf), "p1")
			recheck := func(c context.Context) (bool, error) { calls.Add(1); return production(c) }
			set, rechecks := realPromiseSet(t, 40*time.Millisecond)
			out := make(chan parkOutcome, 1)
			go func() { out <- set.ForRun(ResidentRunInfo{Language: "go"}).Wait(ctx, promiseWaitRequest(recheck)) }()

			// CONTROL: a pending promise leaves the hold running, so a parkWoke below can only be the rejection.
			waitForCalls(t, &calls, 4)
			select {
			case got := <-out:
				t.Fatalf("the hold ended with %d before any settlement", got)
			default:
			}

			rejected := time.Now()
			if err := store.RejectPromise(ctx, "p1", why); err != nil {
				t.Fatalf("RejectPromise: %v", err)
			}
			select {
			case got := <-out:
				if got != parkWoke {
					t.Fatalf("the hold ended with %d, want parkWoke", got)
				}
				if lat := time.Since(rejected); lat > 3*time.Second {
					t.Errorf("the wake came %s after the rejection, against a 40ms recheck interval: it was not the next recheck", lat)
				} else {
					t.Logf("%s: woke %s after the rejection (interval 40ms)", backend.Name(), lat.Round(time.Millisecond))
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the hold never saw a real rejection")
			}
			if rechecks("found") != 1 {
				t.Errorf("counted %d found promise recheck(s), want 1", rechecks("found"))
			}
			// THE RECHECK IS PURE: it saw the rejection and left it, message and all, for the call's own read.
			status, _, errMsg, err := store.GetPromise(ctx, wf, "p1")
			if err != nil || status != "rejected" || errMsg != why {
				t.Fatalf("after the wake GetPromise = (%q, %q, %v), want the rejection (%q) still there: the recheck consumed it", status, errMsg, err, why)
			}
			ran = append(ran, backend.Name())
		})
	}
	if len(ran) == 0 {
		t.Fatal("no backend ran, so this test measured nothing")
	}
}

// promiseLateMode says when, relative to the claim and the hold, the promise under test is resolved.
type promiseLateMode int

const (
	promiseLateNone         promiseLateMode = iota // CONTROL: nothing is settled
	promiseLateBeforeClaim                         // CONTROL: settled before the claim, so the claim's snapshot already includes it
	promiseLateAfterRecheck                        // the case: settled after the hold's last recheck and before it is sent back
)

func (m promiseLateMode) String() string {
	return [...]string{"nothing settles", "a promise settled BEFORE the claim", "a promise settles after the last recheck"}[m]
}

// A promise resolved after the last recheck and before the hold is sent back (an eviction, shutdown, memory pressure) must not be lost. The recheck is FROZEN to
// model exactly that window: it last looked before the resolve, and will not look again. The hold is then sent back and the run is released the way the worker
// releases a suspension. Because ResolvePromise bumped promise_seq after the claim stamped promise_seq_at_claim, the release wakes the run now; a release that
// ignored it would leave it asleep until the wait's own wake time, an hour out.
//
// The two controls make the row able to fail in both directions: with nothing settled the release must LEAVE the wake time alone, and with a promise settled
// BEFORE the claim it must also leave it alone (that settlement is in the claim's snapshot, and the run's own first read finds it). A release that always woke
// at once, or that woke whenever any promise was settled, would pass the delivery case and fail one of these.
func latePromiseCase(t *testing.T, store WorkflowStore, backend string, mode promiseLateMode) {
	t.Helper()
	ctx := context.Background()
	wf := startRealRun(t, store, "promise-late-"+backend+"-"+boolWord(mode == promiseLateAfterRecheck)+mode.String())
	if err := store.CreatePromise(ctx, wf, "approval", "p1"); err != nil {
		t.Fatalf("%s: %s: CreatePromise: %v", backend, mode, err)
	}
	if mode == promiseLateBeforeClaim {
		if err := store.ResolvePromise(ctx, "p1", `{"early":true}`); err != nil {
			t.Fatalf("%s: %s: ResolvePromise: %v", backend, mode, err)
		}
	}
	claimed, err := store.ClaimWorkflow(ctx, "worker-promise-1")
	if err != nil || claimed == nil || claimed.ID != wf {
		t.Fatalf("%s: %s: ClaimWorkflow = %+v, %v, want the run we started", backend, mode, claimed, err)
	}

	var frozen atomic.Bool
	var mu sync.Mutex
	calls := 0
	production := promiseRecheckFor(realPromiseSession(t, store, wf), "p1")
	recheck := func(c context.Context) (bool, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if frozen.Load() || mode == promiseLateBeforeClaim {
			return false, nil // it looked before the resolve and will not look again (and the early settlement is the run's own first read, not the hold's business)
		}
		return production(c)
	}
	set, _ := realPromiseSet(t, 30*time.Millisecond)
	out := make(chan parkOutcome, 1)
	go func() { out <- set.ForRun(ResidentRunInfo{Language: "go"}).Wait(ctx, promiseWaitRequest(recheck)) }()
	for {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	frozen.Store(true)
	if mode == promiseLateAfterRecheck {
		if err := store.ResolvePromise(ctx, "p1", `{"late":true}`); err != nil {
			t.Fatalf("%s: %s: ResolvePromise: %v", backend, mode, err)
		}
	}
	// Several intervals pass with the recheck frozen: the hold must STILL be held, or the row measured a wake and not a send-back.
	time.Sleep(150 * time.Millisecond)
	select {
	case got := <-out:
		t.Fatalf("%s: %s: the hold ended with %d before it was sent back", backend, mode, got)
	default:
	}
	set.EvictAll(ResidentEvictedShutdown)
	select {
	case got := <-out:
		if got != parkRefused {
			t.Fatalf("%s: %s: the sent-back hold ended with %d, want parkRefused (a suspension)", backend, mode, got)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: %s: the hold was never sent back", backend, mode)
	}

	// The release, exactly as the worker makes it for a suspension: 'ready', with the wait's own wake time an hour out.
	wake := time.Now().Add(time.Hour)
	if err := store.FinalizeWorkflowSegment(ctx, wf, "worker-promise-1", claimed.Generation, nil, "ready", "", "", "", nil, wake); err != nil {
		t.Fatalf("%s: %s: FinalizeWorkflowSegment: %v", backend, mode, err)
	}
	got, err := store.GetWorkflowByID(ctx, wf)
	if err != nil || got == nil {
		t.Fatalf("%s: %s: GetWorkflowByID: %v", backend, mode, err)
	}
	until := time.Until(got.NextWakeAt)
	if mode == promiseLateAfterRecheck {
		if until > 5*time.Minute {
			t.Errorf("%s: %s: the run will wake in %s: the promise that settled after the last recheck was NOT noticed by the release, and the run would sleep until its deadline", backend, mode, until.Round(time.Second))
		}
		reclaimed, err := store.ClaimWorkflow(ctx, "worker-promise-2")
		if err != nil || reclaimed == nil || reclaimed.ID != wf {
			t.Errorf("%s: %s: the run is not claimable right after the release (%+v, %v), so the late settlement waits for the deadline", backend, mode, reclaimed, err)
		}
		// And the settlement itself is still there for the replay to find and deliver, exactly once: the hold's recheck never consumed it.
		status, result, _, err := store.GetPromise(ctx, wf, "p1")
		if err != nil || status != "resolved" || result != `{"late":true}` {
			t.Errorf("%s: %s: after the release GetPromise = (%q, %q, %v), want the resolution still there", backend, mode, status, result, err)
		}
		return
	}
	if until < 50*time.Minute {
		t.Errorf("%s: %s: the run wakes in %s, want about an hour: the row cannot tell a noticed settlement from a release that wakes at once or whenever any promise is settled", backend, mode, until.Round(time.Second))
	}
	if reclaimed, err := store.ClaimWorkflow(ctx, "worker-promise-2"); err != nil || reclaimed != nil {
		t.Errorf("%s: %s: the run was claimable at once (%+v, %v)", backend, mode, reclaimed, err)
	}
}

func TestAPromiseSettledAfterTheLastRecheckIsNotLostWhenTheHoldIsSentBack(t *testing.T) {
	if testing.Short() {
		t.Skip("no database in -short mode; every per-dialect subtest would skip")
	}
	var ran []string
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			for _, mode := range []promiseLateMode{promiseLateAfterRecheck, promiseLateNone, promiseLateBeforeClaim} {
				store, teardown := backend.Setup(t)
				setupTestData(t, store)
				truncateAll(t, store)
				latePromiseCase(t, store, backend.Name(), mode)
				teardown()
			}
			ran = append(ran, backend.Name())
		})
	}
	if len(ran) == 0 {
		t.Fatal("no backend ran, so this test measured nothing")
	}
}
