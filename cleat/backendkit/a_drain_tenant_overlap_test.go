package backendkit

// The two schedule legs where two attempts of DrainTenant overlap on one DrainID (design, Schedule legs, "Rediscovery
// before the earlier acknowledgment" and "Paused observer, same backend"). Attempt X runs on its own goroutine and is
// held inside the app's Checkpoint, at one named call; attempt Y is the other. Holds are keyed on a call's CONTENT, never
// on its position, so the order does not depend on how the goroutines are scheduled.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// dtTestHold blocks the Checkpoint call it is asked about until Release, and says when one arrived.
type dtTestHold struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
	passed  atomic.Bool
}

// dtTestNewHold: the caller registers t.Cleanup(h.Release) AFTER starting the goroutine that may park, so that it runs before
// dtTestGo's join (cleanups run last-in first-out), and an early failure does not leave that goroutine parked.
func dtTestNewHold(t *testing.T) *dtTestHold {
	h := &dtTestHold{arrived: make(chan struct{}), release: make(chan struct{})}
	return h
}

// Hold parks the first call that reaches it, and lets every later one through.
func (h *dtTestHold) Hold() {
	first := false
	h.once.Do(func() { first = true })
	if !first {
		return
	}
	close(h.arrived)
	<-h.release
	h.passed.Store(true)
}

func (h *dtTestHold) Release() { h.rel.Do(func() { close(h.release) }) }

func (h *dtTestHold) wait(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.arrived:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s never reached the hold", what)
	}
}

// Rediscovery before the earlier acknowledgment: S is pending at Gen 1. X's disable gets a guarded 404 (the old S was
// deleted) and X's settle {S, Gen 1} is held. A new enabled S appears. Y's listing shows it, Y's add makes Gen 2 and
// Y's disable fails. X's held acknowledgment is released: Gen 2, SettledGen 0. The next round's listing still shows S,
// so its add makes Gen 3, its disable settles Gen 3, and the quiet round after cancels.
func TestDrainTenant_Sched_RediscoveryBeforeEarlierAck(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	ctx := context.Background()
	m := e.rec.mem(e.opt.DrainID)
	ref := dtTestCoreRef("s")
	if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, []ScheduleRef{ref}, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.scriptGuarded("core-set-enabled-guarded", 1, 404, "")                                                // X: the old S is gone
	e.fw.FailNth(fwMatch{Route: "core-set-enabled-guarded", Nth: 2}, 503, map[string]any{"error": "down"}) // Y: not applied

	held := dtTestNewHold(t)
	var afterAck DrainRecord
	var snap sync.Once
	e.rec.hook = func(_ int, _ int64, _ []ScheduleRef, settle []ScheduleAck, _ *Authorization) error {
		if held.passed.Load() {
			snap.Do(func() { afterAck = m.snapshot() }) // X's next call: the record right after the acknowledgment
		}
		if len(settle) == 1 && settle[0].Ref == ref && settle[0].Gen == 1 {
			held.Hold()
		}
		return nil
	}
	waitX := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	t.Cleanup(held.Release)
	held.wait(t, "X's settle of {s, Gen 1}")

	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true}) // the new S
	yCtx, cancelY := context.WithCancel(ctx)
	defer cancelY()
	var yOn atomic.Bool
	var yTicks atomic.Int32
	e.onTick(func(int) {
		if yOn.Load() && yTicks.Add(1) == 2 { // round 1 is the preview, round 2 is step 1
			cancelY()
		}
	})
	yOn.Store(true)
	if err := dtDrain(yCtx, e.fw.Clock, e.tid, e.ks, e.base, e.opt); !errors.Is(err, context.Canceled) {
		t.Fatalf("Y: err = %v, want its cancelled context", err)
	}
	yOn.Store(false)
	if g := m.snapshot().Gens; len(g) != 1 || g[0].Gen != 2 || g[0].SettledGen != 0 {
		t.Fatalf("Gens after Y = %v, want Gen 2 pending (X's acknowledgment is still held)", g)
	}
	if n := len(e.disables()); n != 2 || !e.scheduleEnabled("s") {
		t.Fatalf("%d disables, s enabled %v: want X's 404 and Y's failed one, s still enabled", n, e.scheduleEnabled("s"))
	}

	held.Release()
	if err := waitX(); err != nil {
		t.Fatalf("X: err = %v, want nil", err)
	}
	if g := afterAck.Gens; len(g) != 1 || g[0].Gen != 2 || g[0].SettledGen != 0 {
		t.Fatalf("Gens right after X's acknowledgment = %v, want Gen 2, SettledGen 0 (Gen 1's acknowledgment is stale)", g)
	}
	if g := m.snapshot().Gens; len(g) != 1 || g[0].Gen != 3 || g[0].SettledGen != 3 {
		t.Fatalf("final Gens = %v, want Gen 3 settled at 3", g)
	}
	if e.scheduleEnabled("s") {
		t.Fatal("s is still enabled")
	}
	d, c := e.disables(), e.arrivals("cancel-guarded")
	if len(c) == 0 || c[0].Seq < d[len(d)-1].Seq {
		t.Fatalf("s was not disabled before the first cancel (%d disables, %d cancels)", len(d), len(c))
	}
	e.noUnguarded()
}

// Paused observer, same backend: X re-sends a pending S, gets a guarded 404 and its settle is held. A new enabled S' is
// created; Y lists, sees S' and is paused before its add. X goes on: round k+1 adds, disables and settles S', the quiet
// round after cancels, and S' is disabled before the first cancel. Y then resumes: its add reopens S' (Gen + 1), its
// disable is idempotent, and Saved holds S' once.
func TestDrainTenant_Sched_PausedObserverSameBackend(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	ctx := context.Background()
	m := e.rec.mem(e.opt.DrainID)
	s, s2 := dtTestCoreRef("s"), dtTestCoreRef("s2")
	if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Checkpoint(ctx, e.opt.DrainID, e.inc, []ScheduleRef{s}, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.scriptGuarded("core-set-enabled-guarded", 1, 404, "") // X: the old S is gone

	xHold, yHold := dtTestNewHold(t), dtTestNewHold(t)
	e.rec.hook = func(_ int, _ int64, add []ScheduleRef, settle []ScheduleAck, _ *Authorization) error {
		if len(settle) == 1 && settle[0].Ref == s && settle[0].Gen == 1 {
			xHold.Hold()
		}
		if len(add) == 1 && add[0] == s2 {
			yHold.Hold() // the first add of S' is Y's: X is parked until Y is
		}
		return nil
	}
	waitX := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	t.Cleanup(xHold.Release)
	xHold.wait(t, "X's settle of {s, Gen 1}")
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s2", Enabled: true})
	waitY := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	t.Cleanup(yHold.Release)
	yHold.wait(t, "Y's add of s2")

	xHold.Release()
	if err := waitX(); err != nil {
		t.Fatalf("X: err = %v, want nil", err)
	}
	if e.scheduleEnabled("s2") {
		t.Fatal("s2 is still enabled after X finished")
	}
	d, c := e.disables(), e.arrivals("cancel-guarded")
	if len(c) == 0 || c[0].Seq < d[len(d)-1].Seq {
		t.Fatalf("s2 was not disabled before the first cancel (%d disables, %d cancels)", len(d), len(c))
	}
	before := len(d)

	yHold.Release()
	if err := waitY(); err != nil {
		t.Fatalf("Y: err = %v, want nil", err)
	}
	d = e.disables()
	if len(d) != before+1 || d[len(d)-1].Status != 200 || !d[len(d)-1].Guarded {
		t.Fatalf("Y's disable: %d disables (was %d), last %+v: want one more, a guarded 200 (idempotent)", len(d), before, d[len(d)-1])
	}
	rec := m.snapshot()
	n := 0
	for _, x := range rec.Saved {
		if x == s2 {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Saved = %v: s2 appears %d times, want once", rec.Saved, n)
	}
	var g ScheduleGen
	for _, x := range rec.Gens {
		if x.Ref == s2 {
			g = x
		}
	}
	if g.Gen != 2 || g.SettledGen != 2 {
		t.Fatalf("s2 Gens = %+v, want Gen 2 settled at 2 (X's add, then Y's reopening add)", g)
	}
	e.noUnguarded()
}
