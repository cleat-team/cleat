package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// cleat#4665: cleat_concurrency_slots_in_use is the runs occupying a concurrency slot: in flight minus held, the executing count reserveClaim subtracts from the cap.
// A woken run waiting at the wake gate counts; a held run does not. These rows drive the real dispatchLoop on a mock store (the fixture of cleat#4684) and read the
// gauge from /metrics, so they need no database.

const slotsInUseName = "cleat_concurrency_slots_in_use"

// slotsInUseSeries is how many samples the exposition carries for the gauge. gauge() sums every sample, so a tick value and a startup zero on two different
// series would add up to the right number; every assertion below also requires exactly one series.
func slotsInUseSeries(text string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "#") && (strings.HasPrefix(line, slotsInUseName+" ") || strings.HasPrefix(line, slotsInUseName+"{")) {
			n++
		}
	}
	return n
}

// readSlotsInUse scrapes the worker and returns the gauge, failing on anything but exactly one series. A value is read as "absent" or as a number, never as 0 by default.
func readSlotsInUse(t *testing.T, f *heldLoopFixture) float64 {
	t.Helper()
	text := scrape(t, f.w)
	v, ok := gauge(text, slotsInUseName)
	if !ok {
		t.Fatalf("%s is absent from the exposition", slotsInUseName)
	}
	if n := slotsInUseSeries(text); n != 1 {
		t.Fatalf("%s has %d series, want exactly 1", slotsInUseName, n)
	}
	return v
}

// afterAChange waits for the pass after the next one to finish: passes() counts the queue-depth read in memoryController.Tick, which runs before the tick's record in
// the same pass, so read k+2 comes after pass k+1's record, and pass k+1 started after the change.
func (f *heldLoopFixture) afterAChange(t *testing.T) { f.passes(t, 2) }

// Two executing and one held run: the gauge reads 2 beside a limit of 3. Counting in flight alone reads 3.
func TestTheSlotsInUseGaugeCountsExecutingRunsNotHeldOnes(t *testing.T) {
	f := newHeldLoopFixture(t, 3, 10*time.Millisecond)
	f.w.holdAdmittedFor(f.wfs[2])()
	f.start(t)
	f.afterAChange(t)

	text := scrape(t, f.w)
	got, ok := gauge(text, slotsInUseName)
	if !ok {
		t.Fatalf("%s is absent from the exposition", slotsInUseName)
	}
	if n := slotsInUseSeries(text); n != 1 {
		t.Fatalf("%s has %d series, want exactly 1", slotsInUseName, n)
	}
	if got != 2 {
		t.Errorf("%s = %v with two executing runs and one held, want 2", slotsInUseName, got)
	}
	// The three series side by side in one scrape: the limit is the ceiling, in use is what occupies it.
	if limit, ok := gauge(text, "cleat_concurrency_limit"); !ok || limit != 3 {
		t.Errorf("cleat_concurrency_limit = %v (present %v), want 3 beside the in-use gauge", limit, ok)
	}
}

// A held run that becomes executing moves the gauge by exactly one on the next tick. Both ways a hold ends: woken (the run takes a slot back, through the wake gate)
// and sent back (the host returns the stop it would have returned anyway).
func TestAHeldRunThatResumesMovesTheSlotsInUseGaugeByExactlyOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		woke bool
	}{{"woken", true}, {"sent back", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHeldLoopFixture(t, 3, 10*time.Millisecond)
			f.w.holdAdmittedFor(f.wfs[2])()
			f.start(t)
			f.afterAChange(t)
			before := readSlotsInUse(t, f)
			if before != 2 {
				t.Fatalf("before the hold ends: %s = %v, want 2", slotsInUseName, before)
			}

			ended := make(chan error, 1)
			go func() { ended <- f.w.holdEndedFor(f.wfs[2])(context.Background(), tc.woke) }()
			select {
			case err := <-ended:
				if err != nil {
					t.Fatalf("holdEnded(woke=%v) = %v, want nil", tc.woke, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("holdEnded(woke=%v) did not return within 10s\n%s", tc.woke, dumpGoroutines())
			}
			f.afterAChange(t)

			after := readSlotsInUse(t, f)
			if after != 3 || after-before != 1 {
				t.Errorf("after the hold ends: %s = %v (was %v), want 3, one more", slotsInUseName, after, before)
			}
		})
	}
}

// A cordon drains without exiting the process, and the drain branch skips the tick. A gauge not recorded there would report the last pre-drain value for good.
func TestTheSlotsInUseGaugeReadsZeroOnceACordonedWorkerHasDrained(t *testing.T) {
	f := newHeldLoopFixture(t, 2, 10*time.Millisecond)
	// The value the last tick before the cordon would have left behind.
	f.w.Metrics.SetConcurrencySlotsInUse(context.Background(), 2)
	if seeded := readSlotsInUse(t, f); seeded != 2 {
		t.Fatalf("seeding the pre-drain value: %s = %v, want 2", slotsInUseName, seeded)
	}

	// Cordoned, and both runs have finished, before the loop starts: its first pass is the drain branch and it returns there, so nothing races it.
	f.w.draining.Store(true)
	f.w.inflight.Range(func(k, _ any) bool { f.w.inflight.Delete(k); return true })
	f.start(t)
	select {
	case <-f.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the drained dispatch loop did not return within 10s\n%s", dumpGoroutines())
	}

	if got := readSlotsInUse(t, f); got != 0 {
		t.Errorf("%s = %v after the worker drained to zero runs, want 0 (the pre-drain value was left in place)", slotsInUseName, got)
	}
}

// slotsInUse pins the definition without a loop: a woken run waiting at the gate keeps its slot, so it is NOT subtracted the way the gate's own running subtracts it.
func TestSlotsInUseCountsAWokenRunWaitingForItsSlot(t *testing.T) {
	w := newTestWorkerWithConcurrency(&mockStore{}, 2)
	t.Cleanup(w.cancel)
	for _, wf := range []*struct{ id string }{{"a"}, {"b"}} {
		w.inflight.Store(wf.id, wf)
	}
	for _, tc := range []struct {
		held, waiting, want int
	}{
		{0, 0, 2},
		{0, 1, 2}, // a waiter keeps its slot against claims
		{1, 1, 1},
		{2, 0, 0},
	} {
		w.heldSlots.mu.Lock()
		w.heldSlots.held, w.heldSlots.waiting = tc.held, tc.waiting
		w.heldSlots.mu.Unlock()
		if got := w.slotsInUse(); got != tc.want {
			t.Errorf("slotsInUse() with 2 in flight, held %d, waiting %d = %d, want %d", tc.held, tc.waiting, got, tc.want)
		}
	}
}
