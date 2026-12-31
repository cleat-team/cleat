package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4684, T5: a run blocked at the wake gate waits only for EXECUTING runs, and an executing run leaves by finishing, suspending or entering a hold, none of which waits on
// a woken run. Every row uses the closures the worker wires, every wait is bounded, and a timeout prints the goroutines.

type gateFixture struct {
	w   *Worker
	wfs []*engine.WorkflowInstance
}

func newGateFixture(t *testing.T, capacity int) *gateFixture {
	t.Helper()
	w := newTestWorkerWithConcurrency(&mockStore{}, capacity)
	w.pollInterval = time.Hour // the gate's own ceiling is an hour: a row that passes did so on a signal
	w.slotFreedCh = newSlotFreedChannel()
	return &gateFixture{w: w}
}

func (g *gateFixture) add(id int) *engine.WorkflowInstance {
	wf := heldTestWorkflow(id)
	g.w.inflight.Store(wf.ID, wf)
	g.wfs = append(g.wfs, wf)
	return wf
}

func (g *gateFixture) waitingCount() int {
	h := &g.w.heldSlots
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.waiting
}

// wake admits the run's hold and then ends it with a wake on its own goroutine. A run the gate admits then finishes, as a resumed run does, which frees its slot for the next.
func (g *gateFixture) wake(ctx context.Context, wf *engine.WorkflowInstance, result chan<- error) {
	g.w.holdAdmittedFor(wf)()
	go func() {
		err := g.w.holdEndedFor(wf)(ctx, true)
		if err == nil {
			g.w.deregisterExecution(wf, nil)
		}
		result <- err
	}()
}

func collectGateResults(t *testing.T, ch <-chan error, n int) []error {
	t.Helper()
	var out []error
	for i := 0; i < n; i++ {
		select {
		case err := <-ch:
			out = append(out, err)
		case <-time.After(30 * time.Second):
			t.Fatalf("%d of %d woken runs returned in 30s: the gate is wedged\n%s", i, n, dumpGoroutines())
		}
	}
	return out
}

func TestWokenRunsProceedWhenTheExecutingRunsFinishOrEnterAHold(t *testing.T) {
	for _, how := range []string{"finish", "enter a hold"} {
		t.Run(how, func(t *testing.T) {
			const capacity, woken = 3, 6
			g := newGateFixture(t, capacity)
			var executing []*engine.WorkflowInstance
			for i := 0; i < capacity; i++ {
				executing = append(executing, g.add(i))
			}
			res := make(chan error, woken)
			for i := 0; i < woken; i++ {
				g.wake(context.Background(), g.add(100+i), res)
			}
			waitHeldCond(t, "every woken run is waiting at the gate", func() bool { return g.waitingCount() == woken })
			// The executing runs leave (or enter a hold) one by one, which frees the slots the woken runs wait for. This row asserts only that none is refused and none deadlocks; the
			// capacity bound is asserted in TestWokenRunsWithNoExecutingRunAllProceed.
			for _, wf := range executing {
				if how == "finish" {
					g.w.deregisterExecution(wf, nil)
				} else {
					g.w.holdAdmittedFor(wf)()
				}
			}
			for _, err := range collectGateResults(t, res, woken) {
				if err != nil {
					t.Fatalf("a woken run was refused: %v", err)
				}
			}
		})
	}
}

func TestWokenRunsWithNoExecutingRunAllProceed(t *testing.T) {
	const capacity, woken = 3, 6
	g := newGateFixture(t, capacity)
	res := make(chan error, woken)
	// Every run is in flight AND held before any is woken. Started inside the same loop, an early waiter's measurement could land between g.add and the run's
	// holdAdmittedFor, when the run being added is in flight but not yet held, and read it as a fourth executing run (a measurement artifact, not the gate).
	wfs := make([]*engine.WorkflowInstance, woken)
	for i := range wfs {
		wfs[i] = g.add(i)
		g.w.holdAdmittedFor(wfs[i])()
	}
	// An admitted run stays executing until release, so the count is taken at one settled instant: every run is either admitted and executing or blocked at the gate.
	// A gate that ignored the cap would admit all six and none would be waiting.
	release := make(chan struct{})
	var admitted atomic.Int32
	for _, wf := range wfs {
		go func() {
			err := g.w.holdEndedFor(wf)(context.Background(), true)
			if err == nil {
				admitted.Add(1)
				<-release
				g.w.deregisterExecution(wf, nil)
			}
			res <- err
		}()
	}
	deadline := time.Now().Add(30 * time.Second)
	for int(admitted.Load())+g.waitingCount() < woken {
		if time.Now().After(deadline) {
			t.Fatalf("%d admitted + %d waiting of %d woken runs after 30s: the gate is wedged\n%s", admitted.Load(), g.waitingCount(), woken, dumpGoroutines())
		}
		time.Sleep(time.Millisecond)
	}
	h := &g.w.heldSlots
	h.mu.Lock()
	running := g.w.inflightCount() - h.held - h.waiting
	h.mu.Unlock()
	close(release)
	if running > capacity {
		t.Errorf("%d runs were executing at once, want at most %d", running, capacity)
	}
	for _, err := range collectGateResults(t, res, woken) {
		if err != nil {
			t.Fatalf("a woken run was refused: %v", err)
		}
	}
}

func TestACancelledWaiterReturnsItsErrorAndTheOthersAreUnaffected(t *testing.T) {
	g := newGateFixture(t, 1)
	busy := g.add(0)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 2)
	cancelled := g.add(1)
	g.wake(ctx, cancelled, res)
	other := make(chan error, 1)
	g.wake(context.Background(), g.add(2), other)
	waitHeldCond(t, "both are waiting", func() bool { return g.waitingCount() == 2 })
	cancel()
	if errs := collectGateResults(t, res, 1); !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("the cancelled waiter returned %v, want context.Canceled", errs[0])
	}
	waitHeldCond(t, "the cancelled waiter left the count", func() bool { return g.waitingCount() == 1 })
	// The cancelled run counts as running until it deregisters, which is what the worker does when the suspension ends; the other waiter takes a slot only after both leave.
	g.w.deregisterExecution(cancelled, nil)
	g.w.deregisterExecution(busy, nil)
	if errs := collectGateResults(t, other, 1); errs[0] != nil {
		t.Fatalf("the other waiter returned %v", errs[0])
	}
}

// At the memory hard limit the cap is 0, and a waiter that waited for a slot would hold memory against the limit that is keeping the cap there.
func TestWaitersAreRefusedAtCapacityZero(t *testing.T) {
	g := newGateFixture(t, 3)
	res := make(chan error, 6)
	g.w.memoryController.mu.Lock()
	g.w.memoryController.dynamicConcurrency = 0
	g.w.memoryController.mu.Unlock()
	for i := 0; i < 6; i++ {
		g.wake(context.Background(), g.add(i), res)
	}
	for _, err := range collectGateResults(t, res, 6) {
		if !errors.Is(err, errHeldWakeRefused) {
			t.Fatalf("a waiter returned %v at capacity 0, want errHeldWakeRefused", err)
		}
	}
	h := &g.w.heldSlots
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting != 0 || h.held != 0 {
		t.Errorf("waiting=%d held=%d after every waiter was refused, want 0, 0", h.waiting, h.held)
	}
}

// A cordon drain must not wait behind waiters whose slots are full.
func TestWaitersAreRefusedWhileDraining(t *testing.T) {
	g := newGateFixture(t, 3)
	for i := 0; i < 3; i++ {
		g.add(i) // executing: the slots are full
	}
	res := make(chan error, 3)
	for i := 0; i < 3; i++ {
		g.wake(context.Background(), g.add(10+i), res)
	}
	waitHeldCond(t, "all three waiters are blocked", func() bool { return g.waitingCount() == 3 })
	g.w.draining.Store(true)
	g.w.heldSlots.signal()
	for _, err := range collectGateResults(t, res, 3) {
		if !errors.Is(err, errHeldWakeRefused) {
			t.Fatalf("a waiter returned %v while draining, want errHeldWakeRefused", err)
		}
	}
}
