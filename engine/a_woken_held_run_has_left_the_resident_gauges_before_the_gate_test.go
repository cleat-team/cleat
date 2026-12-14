package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

// cleat#4684, the part of the wake gate's design no other test pins: a held run whose wait ended with a wake leaves the resident gauges BEFORE it waits at the gate. While it
// is blocked there it is no longer counted by cleat_resident_runs and holds no part of the memory budget, though its instance is still live (a risk the worker's docs name, not
// something these gauges say). The gate here is a channel the test holds shut, so the run is observed while it is blocked and not after it has passed.

func TestAWokenRunWaitingAtTheGateIsNoLongerCountedOrChargedByTheResidentGauges(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m; c.MemoryBudgetBytes = 100 << 20 }))
	entered, release := make(chan struct{}), make(chan struct{})
	var gc gateCounts
	var once sync.Once
	releaseGate := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseGate)
	out := park(set.ForRun(gc.info(func(ctx context.Context, woke bool) error {
		if !woke {
			return nil
		}
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})), context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)

	// Control: while the run is held, the gauges do count it, so a 0 below is the run leaving and not a gauge that never moved.
	// the table's figure: this request carries no measured size (cleat#4426)
	wantCharge := int(defaultResidentInstanceBytes["go"])
	if got := residentCounter(t, m, "cleat_resident_runs"); got != 1 {
		t.Fatalf("cleat_resident_runs reads %d while one run is held, want 1", got)
	}
	if got := residentCounter(t, m, "cleat_resident_memory_charged_bytes"); got != wantCharge {
		t.Fatalf("cleat_resident_memory_charged_bytes reads %d while one run is held, want %d", got, wantCharge)
	}
	if got := set.Len(); got != 1 {
		t.Fatalf("the set holds %d runs while one is held, want 1", got)
	}

	clock.fireAll()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the woken run never reached the gate")
	}

	// The run is now blocked at the gate.
	select {
	case o := <-out:
		t.Fatalf("Wait returned %d while the gate was shut", o)
	default:
	}
	if got := residentCounter(t, m, "cleat_resident_runs"); got != 0 {
		t.Errorf("cleat_resident_runs reads %d while the woken run waits at the gate, want 0: the gauges come down after the gate", got)
	}
	if got := residentCounter(t, m, "cleat_resident_memory_charged_bytes"); got != 0 {
		t.Errorf("cleat_resident_memory_charged_bytes reads %d while the woken run waits at the gate, want 0: the gauges come down after the gate", got)
	}
	if got := set.Len(); got != 0 {
		t.Errorf("the set holds %d runs while the woken run waits at the gate, want 0", got)
	}
	if ended, woke := gc.ended.Load(), gc.endedWoke.Load(); ended != 1 || woke != 1 {
		t.Errorf("HoldEnded was called %d times (%d with a wake) while the run waited at the gate, want 1 and 1", ended, woke)
	}

	releaseGate()
	mustOutcome(t, out, parkDeadline, "the wake after the gate")
	if got := residentCounter(t, m, "cleat_resident_runs"); got != 0 {
		t.Errorf("cleat_resident_runs reads %d after the run passed the gate, want exactly 0 (not -1: the gauge must come down once)", got)
	}
	if got := residentCounter(t, m, "cleat_resident_memory_charged_bytes"); got != 0 {
		t.Errorf("cleat_resident_memory_charged_bytes reads %d after the run passed the gate, want exactly 0", got)
	}
}
