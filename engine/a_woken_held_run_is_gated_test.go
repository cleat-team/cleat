package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cleat#4684, the wake gate at the engine level: a held run whose wait ended with a wake calls ResidentRunInfo.HoldEnded before its limits restart, and a refusal from it
// sends the run back (parkRefused). These rows use a counting semaphore as the gate; the worker's own gate is tested in cmd/cleat-worker.

type gateCounts struct {
	admitted, ended, endedWoke atomic.Int32
}

func (g *gateCounts) info(gate func(ctx context.Context, woke bool) error) ResidentRunInfo {
	return ResidentRunInfo{
		Language:     "go",
		HoldAdmitted: func() { g.admitted.Add(1) },
		HoldEnded: func(ctx context.Context, woke bool) error {
			g.ended.Add(1)
			if woke {
				g.endedWoke.Add(1)
			}
			if gate == nil {
				return nil
			}
			return gate(ctx, woke)
		},
	}
}

func TestWokenHeldRunsPassTheGateAtMostItsCapacityAtATime(t *testing.T) {
	const capacity = 3
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.MaxRuns = 3 * capacity }))
	sem := make(chan struct{}, capacity)
	gate := func(ctx context.Context, woke bool) error {
		if !woke {
			return nil
		}
		select {
		case sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var gc gateCounts
	var active, maxActive, returned atomic.Int32
	finish := make([]chan struct{}, 3*capacity)
	var wg sync.WaitGroup
	outcomes := make([]parkOutcome, 3*capacity)
	for i := range finish {
		finish[i] = make(chan struct{})
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			outcomes[i] = set.ForRun(gc.info(gate)).Wait(context.Background(), timerReq(residentT+5000))
			n := active.Add(1)
			for {
				m := maxActive.Load()
				if n <= m || maxActive.CompareAndSwap(m, n) {
					break
				}
			}
			returned.Add(1)
			<-finish[i]
			active.Add(-1)
			<-sem
		}(i)
	}
	for i := 0; i < 3*capacity; i++ {
		awaitArmed(t, clock)
	}
	clock.fireAll()
	waitUntil(t, "exactly capacity runs returned from Wait while the rest are blocked in the gate", func() bool { return returned.Load() == capacity && gc.ended.Load() == 3*capacity })
	if got := returned.Load(); got != capacity {
		t.Fatalf("%d runs returned from Wait, want %d", got, capacity)
	}
	for i := range finish {
		close(finish[i])
	}
	wg.Wait()
	if got := maxActive.Load(); got > capacity {
		t.Fatalf("%d woken runs were past the gate at once, want at most %d", got, capacity)
	}
	for i, o := range outcomes {
		if o != parkDeadline {
			t.Errorf("run %d ended with %d, want parkDeadline", i, o)
		}
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
	}
}

func TestAGateRefusalOrACancelledContextSendsTheRunBackAndNeverResumesIt(t *testing.T) {
	t.Run("the gate returns an error", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, nil))
		var gc gateCounts
		out := park(set.ForRun(gc.info(func(context.Context, bool) error { return errors.New("no slot") })), context.Background(), timerReq(residentT+5000))
		awaitArmed(t, clock)
		clock.fireAll()
		mustOutcome(t, out, parkRefused, "a refused wake")
	})
	t.Run("the context is cancelled while the run waits at the gate", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, nil))
		entered := make(chan struct{})
		var gc gateCounts
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		out := park(set.ForRun(gc.info(func(ctx context.Context, woke bool) error {
			if !woke {
				return nil
			}
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		})), ctx, timerReq(residentT+5000))
		awaitArmed(t, clock)
		clock.fireAll()
		<-entered
		cancel()
		mustOutcome(t, out, parkRefused, "a cancelled wait at the gate")
	})
	t.Run("control: a gate that admits resumes", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, nil))
		var gc gateCounts
		out := park(set.ForRun(gc.info(nil)), context.Background(), timerReq(residentT+5000))
		awaitArmed(t, clock)
		clock.fireAll()
		mustOutcome(t, out, parkDeadline, "an admitted wake")
	})
}

// The wait for a slot is not charged to the limits that restart when the hold ends: the gate runs BEFORE resume(true).
func TestTheTimeAWokenRunWaitsAtTheGateIsNotChargedToItsLimits(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, nil))
	ctx, cancel := limitedSetCtx(t, 150*time.Millisecond)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var gc gateCounts
	out := park(set.ForRun(gc.info(func(ctx context.Context, woke bool) error {
		if woke {
			close(entered)
			<-release
		}
		return nil
	})), ctx, timerReq(residentT+5000))
	awaitArmed(t, clock)
	clock.fireAll()
	<-entered
	time.Sleep(450 * time.Millisecond) // three times the limit, in real time: this IS the interval measured, not a settle
	if ctx.Err() != nil {
		t.Fatalf("the limit expired while the run waited at the gate: %v", ctx.Err())
	}
	close(release)
	mustOutcome(t, out, parkDeadline, "the wake after the gate")
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) < 100*time.Millisecond {
		t.Errorf("after the gate the limit has %v left, want about its full 150ms", time.Until(dl))
	}
}

func TestEveryWayAHoldEndsCallsHoldAdmittedAndHoldEndedOnce(t *testing.T) {
	type row struct {
		name     string
		end      func(t *testing.T, set *ResidentSet, clock *fakeResidentClock, cancel context.CancelFunc)
		wantWoke int32
	}
	rows := []row{
		{"the timer is due", func(t *testing.T, _ *ResidentSet, c *fakeResidentClock, _ context.CancelFunc) { c.fireAll() }, 1},
		{"the context is cancelled", func(t *testing.T, _ *ResidentSet, _ *fakeResidentClock, cancel context.CancelFunc) { cancel() }, 0},
		{"EvictAll", func(t *testing.T, s *ResidentSet, _ *fakeResidentClock, _ context.CancelFunc) {
			s.EvictAll(ResidentEvictedPressure)
		}, 0},
		{"Drain", func(t *testing.T, s *ResidentSet, _ *fakeResidentClock, _ context.CancelFunc) { s.Drain() }, 0},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			clock := newFakeResidentClock(residentT)
			set := newTestResidentSet(t, residentTestConfig(clock, nil))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var gc gateCounts
			out := park(set.ForRun(gc.info(nil)), ctx, timerReq(residentT+5000))
			awaitArmed(t, clock)
			waitUntil(t, "the hold was admitted", func() bool { return gc.admitted.Load() == 1 })
			r.end(t, set, clock, cancel)
			select {
			case <-out:
			case <-time.After(10 * time.Second):
				t.Fatal("the wait never ended")
			}
			if gc.admitted.Load() != 1 || gc.ended.Load() != 1 || gc.endedWoke.Load() != r.wantWoke {
				t.Errorf("admitted=%d ended=%d endedWoke=%d, want 1, 1, %d", gc.admitted.Load(), gc.ended.Load(), gc.endedWoke.Load(), r.wantWoke)
			}
		})
	}
	t.Run("a refused admission calls neither", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.MaxRuns = 1 }))
		held := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), timerReq(residentT+5000))
		awaitArmed(t, clock)
		var gc gateCounts
		if got := set.ForRun(gc.info(nil)).Wait(context.Background(), timerReq(residentT+5000)); got != parkRefused {
			t.Fatalf("the second wait returned %d, want a refusal", got)
		}
		if gc.admitted.Load() != 0 || gc.ended.Load() != 0 {
			t.Errorf("a refused admission called admitted=%d ended=%d, want 0, 0", gc.admitted.Load(), gc.ended.Load())
		}
		set.Drain()
		<-held
	})
	t.Run("a handle with only one hook set calls neither", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, nil))
		var admitted atomic.Int32
		out := park(set.ForRun(ResidentRunInfo{Language: "go", HoldAdmitted: func() { admitted.Add(1) }}), context.Background(), timerReq(residentT+5000))
		awaitArmed(t, clock)
		clock.fireAll()
		mustOutcome(t, out, parkDeadline, "a handle with one hook")
		if admitted.Load() != 0 {
			t.Errorf("HoldAdmitted was called %d times with HoldEnded unset", admitted.Load())
		}
	})
	t.Run("a recheck that panics still calls HoldEnded once, not woken", func(t *testing.T) {
		clock := newFakeResidentClock(residentT)
		set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.RecheckInterval = time.Second }))
		var gc gateCounts
		done := make(chan any, 1)
		go func() {
			defer func() { done <- recover() }()
			req := parkRequest{Kind: wakeSignal, DeadlineMs: residentT + 5000, Until: time.UnixMilli(residentT + 5000), Recheck: func(context.Context) (bool, error) { panic("store code") }}
			set.ForRun(gc.info(nil)).Wait(context.Background(), req)
		}()
		select {
		case p := <-done:
			if p == nil {
				t.Fatal("the recheck's panic was swallowed")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the wait never ended")
		}
		if gc.admitted.Load() != 1 || gc.ended.Load() != 1 || gc.endedWoke.Load() != 0 {
			t.Errorf("admitted=%d ended=%d endedWoke=%d, want 1, 1, 0", gc.admitted.Load(), gc.ended.Load(), gc.endedWoke.Load())
		}
	})
}
