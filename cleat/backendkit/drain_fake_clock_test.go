package backendkit

// The fake clock and the fake database clock of the S5 fake worker (index: drain_fake_test.go).
//
// fakeClock is virtual time. Sleep advances it and never waits, so no S5 case reads the wall clock
// (cleat#3552). Its method set is drainClock's, verbatim: Now() time.Time and
// Sleep(ctx context.Context, d time.Duration) error. When child cleat-3552-s5-1-drain-wire is on
// develop, add `var _ drainClock = (*fakeClock)(nil)`; until then child 3 adds it.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// errFakeClockBound is what fakeClock.Sleep returns once the virtual time elapsed since the clock was
// made passes its bound. It is not context.DeadlineExceeded, so a rule that hangs reads as "no outcome
// within the fake clock's bound" and not as a test timeout.
var errFakeClockBound = errors.New("fake clock: no outcome within the fake clock's bound")

// fakeClockBoundDefault is above every default wait the design names: AttemptTimeout 30 min (design
// 1057), SuspendDeadline 2 min (1058), ClockStepBackBound 30 s (1060, 2483), StallAfter 15 min (2560).
const fakeClockBoundDefault = 24 * time.Hour

// fakeClockEpoch is where every fakeClock starts: a fixed instant, so a failure reads the same on every run.
var fakeClockEpoch = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	start time.Time
	bound time.Duration
	hooks []func(time.Time)
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: fakeClockEpoch, start: fakeClockEpoch, bound: fakeClockBoundDefault}
}

// Now is the virtual time.
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// SetBound sets how much virtual time may elapse, from the clock's start, before Sleep returns
// errFakeClockBound.
func (c *fakeClock) SetBound(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bound = d
}

// OnTick registers a hook called after every Sleep or Advance that moved the clock, with the new time and
// outside the clock's lock. A case asserts an invariant at every tick with it (cases (o6), (p)).
func (c *fakeClock) OnTick(h func(time.Time)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hooks = append(c.hooks, h)
}

// Sleep advances the clock by d and runs the tick hooks once. A cancelled ctx returns ctx.Err() and does
// not advance. Past the bound the clock is moved up to the bound (never back from where an Advance put it) and errFakeClockBound is returned, then and
// on every later call. It never waits.
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d < 0 {
		d = 0
	}
	c.mu.Lock()
	if c.now.Add(d).Sub(c.start) > c.bound {
		// Never backward: an Advance past the bound has already moved the clock beyond it.
		if limit := c.start.Add(c.bound); c.now.Before(limit) {
			c.now = limit
		}
		c.mu.Unlock()
		return errFakeClockBound
	}
	c.now = c.now.Add(d)
	now := c.now
	hooks := slices.Clone(c.hooks)
	c.mu.Unlock()
	for _, h := range hooks {
		h(now)
	}
	return nil
}

// Advance moves the clock by d with ONE tick, skipping the bound. A test that needs "six minutes pass"
// without the drain sleeping them uses it.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	hooks := slices.Clone(c.hooks)
	c.mu.Unlock()
	for _, h := range hooks {
		h(now)
	}
}

// fakeDBClock is the fake DATABASE's clock: what drop-plan's `now` reports and what every not_after is
// compared against (auth/tenant_drained.go readDBClock, READ). It is the fake clock plus an offset, and it
// can be frozen, stepped forward and stepped back (cases (o6c), (o6d), (o6f)); fakeClock itself never
// moves back.
type fakeDBClock struct {
	clock    *fakeClock
	mu       sync.Mutex
	offset   time.Duration
	frozen   bool
	frozenAt time.Time
}

// Now is the database's time.
func (d *fakeDBClock) Now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.frozen {
		return d.frozenAt
	}
	return d.clock.Now().Add(d.offset)
}

// SetOffset sets the database clock's offset from the fake clock (negative: the database is behind).
func (d *fakeDBClock) SetOffset(off time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offset = off
}

// Freeze stops the database clock where it is, whatever the fake clock does.
func (d *fakeDBClock) Freeze() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.frozen {
		return
	}
	d.frozenAt = d.clock.Now().Add(d.offset)
	d.frozen = true
}

// Unfreeze lets the database clock run again from where it was frozen.
func (d *fakeDBClock) Unfreeze() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.frozen {
		return
	}
	d.offset = d.frozenAt.Sub(d.clock.Now())
	d.frozen = false
}

// Step moves the database clock by dur, which may be negative, without touching the fake clock.
func (d *fakeDBClock) Step(dur time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.frozen {
		d.frozenAt = d.frozenAt.Add(dur)
		return
	}
	d.offset += dur
}
