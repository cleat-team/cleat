package backendkit

// Case (o): the restoration list across retries, overlaps and back-out. Five schedules (three core, two plugin), the
// in-memory record, real DrainTenant attempts. A subcase passes only if, at its end, all five are enabled at the fake after
// the back-out, or the saved set is all five when the drain proceeds.

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

// boTrap parks the Nth Checkpoint call that adds a reference, BEFORE it reaches the record, until released.
type boTrap struct {
	trapped chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
}

// boTrapAdd installs a hook on the environment's record that parks the nth add-Checkpoint.
func (e *boEnv) boTrapAdd(nth int) *boTrap {
	tr := &boTrap{trapped: make(chan struct{}), release: make(chan struct{})}
	var mu sync.Mutex
	adds := 0
	e.rec.hook = func(_ int, _ int64, add []ScheduleRef, _ []ScheduleAck, _ *Authorization) error {
		if len(add) == 0 {
			return nil
		}
		mu.Lock()
		adds++
		hit := adds == nth
		mu.Unlock()
		if hit {
			tr.once.Do(func() { close(tr.trapped) })
			<-tr.release
		}
		return nil
	}
	e.preJoin = append(e.preJoin, tr.Release)
	return tr
}

// Release delivers the parked call.
func (tr *boTrap) Release() { tr.rel.Do(func() { close(tr.release) }) }

// waitTrapped blocks until the call is parked, or fails if the attempt returned first.
func (e *boEnv) waitTrapped(tr *boTrap, a *boAttempt) {
	e.t.Helper()
	select {
	case <-tr.trapped:
	case <-a.done:
		e.t.Fatalf("the attempt returned (%v) before the Checkpoint was reached", a.err)
	case <-e.fw.waitCtx.Done():
		e.t.Fatal("the Checkpoint was never reached")
	}
}

// boO1 runs case (o1)'s first two calls: the 4th disable (the first plugin schedule's) answers 503 and ends the call, then a
// retry with the same DrainID goes through.
func boO1(t *testing.T) (*boEnv, []ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{})
	refs := e.boSchedules(3, 2)
	e.fw.FailNth(fwMatch{Route: "plugin-set-enabled-guarded", Nth: 1}, http.StatusServiceUnavailable, nil)

	// The call that meets the 503 returns: the app's attempt ends there (a context cancelled at the reply).
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	e.tap.setAfter(func(path string, status int) {
		if status == http.StatusServiceUnavailable {
			cancel()
		}
	})
	err := dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt)
	e.tap.setAfter(nil)
	if err == nil {
		t.Fatal("the first call returned nil, want the error of the 503")
	}
	if got := e.enabledCount(refs); got != 2 {
		t.Fatalf("after the failed call %d of 5 schedules are enabled, want 2 (three disabled)", got)
	}
	if n := len(e.record().Saved); n < 3 {
		t.Fatalf("saved %d, want at least the three disabled", n)
	}
	// The retry, same DrainID: it sees two enabled, checkpoints and disables them.
	if err := e.runDefault(); err != nil {
		t.Fatalf("the retry returned %v, want nil", err)
	}
	return e, refs
}

// (o1) serial: a failed disable, a retry with the same DrainID, then the back-out leaves all five enabled.
func TestBackOut_S5o1_SerialRetryThenBackOut(t *testing.T) {
	e, refs := boO1(t)
	if got := e.record().Saved; len(got) != 5 {
		t.Fatalf("saved %v, want five", got)
	}
	if e.enabledCount(refs) != 0 || !e.fw.Tenant(e.tid).Suspended {
		t.Fatalf("enabled %d, suspended %v: the retry should have disabled all five and suspended", e.enabledCount(refs), e.fw.Tenant(e.tid).Suspended)
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	if !e.allEnabled(refs) || !e.tenantLive() {
		t.Fatalf("enabled %d of 5, live %v", e.enabledCount(refs), e.tenantLive())
	}
	e.noUnguarded()
}

// (o1) a variant where the retry reaches the suspend shows the saved set still at five.
func TestBackOut_S5o1_RetryReachesSuspend(t *testing.T) {
	e, _ := boO1(t)
	rec := e.record()
	if len(rec.Saved) != 5 || len(rec.Gens) != 5 || !rec.SuspendAuthorized {
		t.Fatalf("record = %+v, want five saved and the suspend authorized", rec)
	}
	for _, g := range rec.Gens {
		if g.SettledGen != g.Gen {
			t.Fatalf("gens %+v: every reference should be settled once its disable is acknowledged", rec.Gens)
		}
	}
	e.noUnguarded()
}

// (o2) overlap, a delayed smaller write: attempt Y's Checkpoint, computed from an earlier listing, is delivered last. X
// disables all five. The saved set is still all five and the back-out restores all five.
func TestBackOut_S5o2_DelayedSmallerCheckpoint(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	refs := e.boSchedules(3, 2)
	tr := e.boTrapAdd(1)
	y := e.attempt(e.opt)
	e.waitTrapped(tr, y)
	// X checkpoints and disables 1-5 while Y's call is parked. The hook parks only the first add, which is Y's.
	x := e.attempt(e.opt)
	if err := x.wait(t, e.fw); err != nil {
		t.Fatalf("X returned %v, want nil", err)
	}
	if got := len(e.record().Saved); got != 5 {
		t.Fatalf("saved %d after X, want 5", got)
	}
	tr.Release() // Y's smaller add, delivered last
	_ = y.wait(t, e.fw)
	if got := len(e.record().Saved); got != 5 {
		t.Fatalf("saved %v after Y's late write, want all five", e.record().Saved)
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	if !e.allEnabled(refs) {
		t.Fatalf("%d of 5 schedules restored", e.enabledCount(refs))
	}
	e.noUnguarded()
}

// (o3) a stale attempt after the flip: the back-out flips while attempt Y is between two disables. Y's next Checkpoint is
// ErrDrainAbandoned, Y sends no further disable, suspend or DELETE, and all five end enabled.
func TestBackOut_S5o3_StaleAttemptAfterFlip(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	refs := e.boSchedules(3, 2)
	tr := e.boTrapAdd(3) // Y has disabled the first two and is about to checkpoint the third
	y := e.attempt(e.opt)
	e.waitTrapped(tr, y)
	before := len(e.disablesWritten())
	if before != 2 {
		t.Fatalf("%d disables before the flip, want 2", before)
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	tr.Release()
	if err := y.wait(t, e.fw); err == nil || !boIsAbandoned(err) {
		t.Fatalf("Y returned %v, want ErrDrainAbandoned", err)
	}
	if got := len(e.disablesWritten()); got != before {
		t.Fatalf("Y sent %d more disable(s) after the flip", got-before)
	}
	if n := e.count("suspend-drained") + e.count("cancel-guarded"); n != 0 {
		t.Fatalf("Y sent %d suspend/cancel request(s)", n)
	}
	if !e.allEnabled(refs) || !e.tenantLive() {
		t.Fatalf("%d of 5 enabled, live %v", e.enabledCount(refs), e.tenantLive())
	}
	e.noUnguarded()
}

// (o4) a disable in flight across the restore: Y's Checkpoint for the fifth schedule succeeded before the flip and the fake
// holds Y's disable until pass 5 is done. Pass 6's first enable is held too, so the test can apply Y's disable between the
// two passes; pass 6 re-enables it, and all five end enabled. The state is restored only after both passes returned.
func TestBackOut_S5o4_DisableInFlightAcrossRestore(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	refs := e.boSchedules(3, 2)
	disable5 := e.fw.Gate(fwMatch{Route: "plugin-set-enabled-guarded", BodyField: "enabled", Value: false, Nth: 2})
	pass6 := e.fw.Gate(fwMatch{Route: "core-set-enabled-guarded", BodyField: "enabled", Value: true, Nth: 4})
	y := e.attempt(e.opt)
	select {
	case <-disable5.arrived:
	case <-y.done:
		t.Fatalf("Y returned (%v) before its fifth disable arrived", y.err)
	case <-e.fw.waitCtx.Done():
		t.Fatal("the fifth disable never arrived")
	}
	if got := len(e.record().Saved); got != 5 {
		t.Fatalf("saved %d at the flip, want 5 (the fifth was checkpointed before its disable)", got)
	}
	type outcome struct {
		res BackOutResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := e.backOut()
		done <- outcome{res, err}
	}()
	var out outcome
	returned := false
	select {
	case <-pass6.arrived:
	case out = <-done:
		returned = true
	case <-e.fw.waitCtx.Done():
		t.Fatal("neither pass 6 nor the back-out's return was reached")
	}
	if len(e.finished()) != 0 {
		t.Fatalf("Finish %v called before pass 6 ran", e.finished())
	}
	disable5.Release() // Y's disable of #5 lands between pass 5 and pass 6
	if err := y.wait(t, e.fw); !boIsAbandoned(err) {
		t.Fatalf("Y returned %v, want ErrDrainAbandoned after its disable", err)
	}
	pass6.Release()
	if !returned {
		out = <-done
	}
	if returned {
		t.Fatalf("the back-out returned without a second restore pass: %d of 5 enabled", e.enabledCount(refs))
	}
	e.requireRestored(out.res, out.err)
	if !e.allEnabled(refs) {
		t.Fatalf("%d of 5 schedules enabled, want all", e.enabledCount(refs))
	}
	e.noUnguarded()
}

// disablesWritten are the guarded schedule writes that disabled something, helper origin.
func (e *boEnv) disablesWritten() []fwRequest {
	var out []fwRequest
	for _, r := range e.disables() {
		if boJSONField(r.Body, "enabled") == "false" {
			out = append(out, r)
		}
	}
	return out
}
