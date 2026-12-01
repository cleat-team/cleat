package main

import (
	"bytes"
	"context"
	"fmt"
	"runtime/pprof"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4684: a held run is in w.inflight (the heartbeat and the drain need it there) but does not count against --concurrency. These rows drive dispatchLoop itself on a
// mock store, with the same closures the worker wires into engine.ResidentRunInfo, and need no database.

func dumpGoroutines() string {
	var b bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&b, 2)
	return b.String()
}

func heldTestWorkflow(i int) *engine.WorkflowInstance {
	return &engine.WorkflowInstance{ID: fmt.Sprintf("wf-held-%d", i), DefName: "test", DefVersion: 1, Generation: 1}
}

// heldLoopFixture builds a worker with concurrency n, n runs in w.inflight, and a dispatch loop that records the limit of every claim and counts its passes.
type heldLoopFixture struct {
	w                  *Worker
	wfs                []*engine.WorkflowInstance
	claims, depthReads atomic.Int32
	lastLimit          atomic.Int32
	done               chan struct{}
}

func newHeldLoopFixture(t *testing.T, n int, poll time.Duration) *heldLoopFixture {
	t.Helper()
	f := &heldLoopFixture{done: make(chan struct{})}
	ms := &mockStore{}
	ms.claimStickyWorkflowsFn = func(_ context.Context, _ string, limit int) ([]*engine.WorkflowInstance, error) {
		f.lastLimit.Store(int32(limit))
		f.claims.Add(1)
		return nil, nil
	}
	ms.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
	ms.queueDepthFn = func(context.Context) (int64, error) { f.depthReads.Add(1); return 0, nil }
	f.w = newTestWorkerWithConcurrency(ms, n)
	f.w.pollInterval = poll
	f.w.memoryController.queueDepthEvery = 0 // Tick reads the depth on every pass, which is what passes() counts
	f.w.slotFreedCh = newSlotFreedChannel()
	for i := 0; i < n; i++ {
		wf := heldTestWorkflow(i)
		f.wfs = append(f.wfs, wf)
		f.w.inflight.Store(wf.ID, wf)
	}
	return f
}

func (f *heldLoopFixture) start(t *testing.T) {
	t.Helper()
	f.w.wg.Add(1)
	go func() { f.w.dispatchLoop(); close(f.done) }()
	t.Cleanup(func() {
		f.w.cancel()
		f.w.inflight.Range(func(k, _ any) bool { f.w.inflight.Delete(k); return true })
		select {
		case <-f.done:
		case <-time.After(10 * time.Second):
			t.Error("dispatchLoop did not stop within 10s of cancellation")
		}
	})
}

func (f *heldLoopFixture) passes(t *testing.T, n int32) {
	t.Helper()
	target := f.depthReads.Load() + n
	for deadline := time.Now().Add(10 * time.Second); f.depthReads.Load() < target; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("UNMEASURED: the dispatch loop made fewer than %d more passes in 10s\n%s", n, dumpGoroutines())
		}
	}
}

func (f *heldLoopFixture) awaitClaim(t *testing.T, what string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); f.claims.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("claimed 0 times in 10s: %s", what)
		}
	}
}

// T1(a): every slot is occupied by a held run, and the loop still claims, with a limit of the whole capacity. Without the change the loop counts the held runs and claims nothing.
func TestTheDispatchLoopClaimsWhileEverySlotIsOccupiedByAHeldRun(t *testing.T) {
	const n = 4
	f := newHeldLoopFixture(t, n, 10*time.Millisecond)
	for _, wf := range f.wfs {
		f.w.holdAdmittedFor(wf)()
	}
	f.start(t)
	f.awaitClaim(t, "all slots are held runs, so the loop has every slot free (the issue's behaviour: the held runs were counted)")
	if got := f.lastLimit.Load(); got != n {
		t.Errorf("claimed with limit %d, want %d (the capacity, which is below maxBatchSize)", got, n)
	}
}

// T1(b): the admit hook is what wakes a loop sitting at capacity. poll is an hour, so a loop that waits for its tick claims nothing within the bound.
func TestAHoldBeingAdmittedWakesTheDispatchLoopThatWasAtCapacity(t *testing.T) {
	const n = 3
	f := newHeldLoopFixture(t, n, time.Hour)
	f.start(t)
	f.passes(t, 1)
	if got := f.claims.Load(); got != 0 {
		t.Fatalf("the loop claimed %d times with every slot executing", got)
	}
	for _, wf := range f.wfs {
		f.w.holdAdmittedFor(wf)()
	}
	f.awaitClaim(t, "the admit hook did not wake the loop that was waiting for a slot with a 1h --poll")
}

// T1(c), the negative control: N runs all executing, and the loop claims nothing; and a hold that ends puts the run back in the count.
func TestExecutingRunsStillOccupyEverySlot(t *testing.T) {
	const n = 3
	f := newHeldLoopFixture(t, n, 10*time.Millisecond)
	f.start(t)
	f.passes(t, 5)
	if got := f.claims.Load(); got != 0 {
		t.Fatalf("claimed %d times with %d of %d slots executing", got, n, n)
	}
	// A hold that was admitted and ended (not woken) counts as executing again.
	for _, wf := range f.wfs {
		f.w.holdAdmittedFor(wf)()
	}
	for _, wf := range f.wfs {
		if err := f.w.holdEndedFor(wf)(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	// Claims made in the window between the two calls above are legitimate; what matters is that none follows once the count is back.
	f.passes(t, 2)
	before := f.claims.Load()
	f.passes(t, 5)
	if after := f.claims.Load(); after != before {
		t.Errorf("the loop kept claiming (%d -> %d) after every hold had ended", before, after)
	}
}

// T1(d): a woken run waiting at the gate keeps its slot against claims, and is served before them.
func TestAWokenRunWaitingForASlotKeepsItAgainstClaims(t *testing.T) {
	f := newHeldLoopFixture(t, 2, time.Hour) // executing entries A and B; W is added below, held
	a := f.wfs[0]
	wk := heldTestWorkflow(9)
	f.w.inflight.Store(wk.ID, wk)
	f.w.holdAdmittedFor(wk)()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- f.w.holdEndedFor(wk)(ctx, true) }()
	// W blocks: running = 3 - 0 - 1 = 2, which is not below the capacity of 2.
	waitHeldCond(t, "W is waiting at the gate", func() bool { h := &f.w.heldSlots; h.mu.Lock(); defer h.mu.Unlock(); return h.waiting == 1 })
	f.w.inflight.Delete(a.ID) // no signal, so W stays waiting; the claim count is B + W = 2 of 2
	f.start(t)
	for i := 0; i < 5; i++ {
		select {
		case f.w.slotFreedCh <- struct{}{}:
		default:
		}
		// A loop that wrongly claims backs off to the hour-long poll, so stop looking for passes as soon as it has claimed.
		for target, deadline := f.depthReads.Load()+1, time.Now().Add(10*time.Second); f.depthReads.Load() < target && f.claims.Load() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("UNMEASURED: the dispatch loop made no pass in 10s\n%s", dumpGoroutines())
			}
		}
	}
	if got := f.claims.Load(); got != 0 {
		t.Fatalf("claimed while a woken run was waiting for that slot (limit %d)", f.lastLimit.Load())
	}
	f.w.heldSlots.signal()
	select {
	case err := <-res:
		if err != nil {
			t.Fatalf("the waiter returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the waiter was not admitted after a signal\n%s", dumpGoroutines())
	}
}

func waitHeldCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s\n%s", what, dumpGoroutines())
		}
	}
}

// T1(e): a claim in flight holds its slots against the gate, so a woken run cannot take a slot the claim is about to fill.
func TestAClaimInFlightHoldsItsSlotsAgainstTheWakeGate(t *testing.T) {
	const n = 4
	ms := &mockStore{}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var limit atomic.Int32
	ms.claimStickyWorkflowsFn = func(_ context.Context, _ string, l int) ([]*engine.WorkflowInstance, error) {
		limit.Store(int32(l))
		once.Do(func() { close(entered) })
		<-release
		return nil, nil
	}
	ms.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
	ms.queueDepthFn = func(context.Context) (int64, error) { return 0, nil }
	w := newTestWorkerWithConcurrency(ms, n)
	w.pollInterval = time.Hour
	w.slotFreedCh = newSlotFreedChannel()
	var wfs []*engine.WorkflowInstance
	for i := 0; i < n; i++ {
		wf := heldTestWorkflow(i)
		wfs = append(wfs, wf)
		w.inflight.Store(wf.ID, wf)
		w.holdAdmittedFor(wf)()
	}
	done := make(chan struct{})
	w.wg.Add(1)
	go func() { w.dispatchLoop(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		w.cancel()
		w.inflight.Range(func(k, _ any) bool { w.inflight.Delete(k); return true })
		<-done
	})
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the loop never started its claim\n%s", dumpGoroutines())
	}
	if limit.Load() != n {
		t.Fatalf("claim limit %d, want %d", limit.Load(), n)
	}
	var returned atomic.Int32
	for _, wf := range wfs {
		go func(wf *engine.WorkflowInstance) {
			if err := w.holdEndedFor(wf)(context.Background(), true); err == nil {
				returned.Add(1)
			}
		}(wf)
	}
	waitHeldCond(t, "all four woken runs are at the gate", func() bool {
		h := &w.heldSlots
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.waiting+int(returned.Load()) == n
	})
	if got := returned.Load(); got != 0 {
		t.Fatalf("%d woken runs were admitted while a claim of %d was in flight: executing would reach %d of %d", got, n, n+int(got), n)
	}
	close(release)
	waitHeldCond(t, "all four woken runs pass once the claim ends", func() bool { return returned.Load() == n })
}

// T4: the heartbeat and the drain still see a held run.
func TestAHeldRunIsStillHeartbeatedAndStillHoldsUpADrain(t *testing.T) {
	var seen atomic.Int32
	ms := &mockStore{}
	ms.heartbeatBatchFencedFn = func(_ context.Context, _ string, runs []engine.GenerationKey) ([]string, error) {
		for _, r := range runs {
			if r.WorkflowID == "wf-held-0" {
				seen.Add(1)
			}
		}
		return nil, nil
	}
	ms.claimStickyWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
	ms.claimWorkflowsFn = func(context.Context, string, int) ([]*engine.WorkflowInstance, error) { return nil, nil }
	w := newTestWorkerWithConcurrency(ms, 2)
	w.slotFreedCh = newSlotFreedChannel()
	wf := heldTestWorkflow(0)
	w.inflight.Store(wf.ID, wf)
	w.holdAdmittedFor(wf)()

	t.Run("the heartbeat renews its lease", func(t *testing.T) {
		w.heartbeatAndFenceInFlight()
		if seen.Load() != 1 {
			t.Fatalf("the heartbeat named the held run %d times, want 1", seen.Load())
		}
	})
	t.Run("a drain waits for it", func(t *testing.T) {
		w.draining.Store(true)
		done := make(chan struct{})
		w.wg.Add(1)
		go func() { w.dispatchLoop(); close(done) }()
		// Each close of the gate's change channel is one pass of the drain branch, which signals on every pass.
		for i := 0; i < 5; i++ {
			w.heldSlots.mu.Lock()
			ch := w.heldSlots.waitChanLocked()
			w.heldSlots.mu.Unlock()
			select {
			case <-ch:
			case <-time.After(10 * time.Second):
				t.Fatalf("the drain loop made no pass in 10s\n%s", dumpGoroutines())
			}
		}
		select {
		case <-done:
			t.Fatal("the drain finished while a held run was still in flight")
		default:
		}
		if err := w.holdEndedFor(wf)(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		w.deregisterExecution(wf, nil)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("the drain did not finish once the run left\n%s", dumpGoroutines())
		}
	})
}
