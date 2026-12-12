package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A HELD PROMISE WAIT (cleat#4301). A promise wait is woken by a store write exactly as a signal wait is, so it reuses the same hold: the call's Recheck
// (promiseRecheckFor) asks the promise store once straight after admission and then every RecheckInterval, all inside ONE hold. These rows pin that with no
// database and no real clock, and they drive the PRODUCTION promiseRecheckFor rather than a scripted closure. What they do NOT show is that the read finds a
// real settlement on a real store, or that a promise resolved after the last recheck and before the send-back is not lost: those are the real-store rows
// (a_held_promise_wait_is_woken_by_a_real_store_test.go).

// promiseRecheckSession is the session promiseRecheckFor reads through: the store and the workflow id, no history and no guest.
func promiseRecheckSession(w *promiseWorld) *execSession {
	return &execSession{
		engine:     NewEngine(nil, &mockCaller{}, WithPromiseStore(w), WithWorkflowID("wf-promise")),
		workflowID: "wf-promise",
	}
}

// promiseWaitReq is a promise wait on p1 due remainingMs from the fake clock's now, with the production recheck.
func promiseWaitReq(w *promiseWorld, remainingMs int64) parkRequest {
	return parkRequest{
		Kind: wakePromise, Key: "p1", DeadlineMs: residentT + remainingMs, Reason: "await_promise(p1)",
		Until: time.UnixMilli(residentT + remainingMs), Recheck: promiseRecheckFor(promiseRecheckSession(w), "p1"),
	}
}

func promiseHoldSet(t *testing.T, mut func(*ResidencyConfig)) (*ResidentSet, *fakeResidentClock) {
	t.Helper()
	clock := newFakeResidentClock(residentT)
	return newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) {
		c.RecheckInterval = 500 * time.Millisecond // far below the 5 s these waits are due in, so fireShorterThan(time.Second) fires the ticks and not the deadline
		if mut != nil {
			mut(c)
		}
	})), clock
}

// A promise wait is HELD and rechecks inside the one hold: a no-op read does not return, and the tick that finds the settlement ends it as parkWoke.
func TestAHeldPromiseWaitRechecksTheStoreInsideOneHold(t *testing.T) {
	m := newReplayMetrics(t)
	w := &promiseWorld{status: "pending"}
	set, clock := promiseHoldSet(t, func(c *ResidencyConfig) { c.Metrics = m })
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), promiseWaitReq(w, 5000))
	waitTimers(t, clock, 2) // the deadline and the first tick
	notYet(t, out, "before the first tick")
	for i := 0; i < 3; i++ {
		clock.fireShorterThan(time.Second)
		waitTimers(t, clock, 3+i)
		notYet(t, out, "after a tick that found nothing")
		if reads := w.readCount(); reads < i+2 {
			t.Fatalf("after tick %d the recheck had read the store %d times, want at least %d", i+1, reads, i+2)
		}
	}
	w.settle("v")
	clock.fireShorterThan(time.Second)
	mustOutcome(t, out, parkWoke, "the tick that found the settlement")
	// ONE hold, however many rechecks: one park counted, one run charged and given back.
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="promise"`, `outcome="woke"`); n != 1 {
		t.Errorf("counted %d promise holds ending woke, want 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="promise"`); n != 1 {
		t.Errorf("%d promise holds counted for a wait that rechecked repeatedly, want 1: a no-op recheck must not end the hold", n)
	}
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="promise"`, `result="found"`); n != 1 {
		t.Errorf("counted %d found promise recheck(s), want 1", n)
	}
	if n := chargedBytes(set); n != 0 {
		t.Errorf("the set is still charged %d bytes after the run left", n)
	}
}

// A REJECTED promise ends the hold exactly as a resolved one does. It is a separate row because the settle test is a disjunction
// (`resolved` || `rejected`) and every other row here drives only the first half: without this one, dropping the `rejected` arm keeps the
// whole suite green, and the cost is that a declined approval — the commonest settlement an approval workflow sees — holds until the
// await's own deadline instead of waking, which is the latency regression the hold exists to remove. The two statuses are exactly the two
// the call's own read (deliver) answers, so the recheck cannot settle the hold on something the call would then not deliver.
func TestAHeldPromiseWaitWakesWhenThePromiseIsRejected(t *testing.T) {
	m := newReplayMetrics(t)
	w := &promiseWorld{status: "pending"}
	set, clock := promiseHoldSet(t, func(c *ResidencyConfig) { c.Metrics = m })
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), promiseWaitReq(w, 5000))
	waitTimers(t, clock, 2) // the deadline and the first tick
	notYet(t, out, "before the first tick")
	clock.fireShorterThan(time.Second) // a tick that reads "pending": a no-op, so the hold continues
	waitTimers(t, clock, 3)
	notYet(t, out, "after a tick that found the promise still pending")
	w.reject("declined")
	clock.fireShorterThan(time.Second)
	mustOutcome(t, out, parkWoke, "the tick that found the rejection")
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="promise"`, `result="found"`); n != 1 {
		t.Errorf("counted %d found promise recheck(s), want 1: a rejected promise settles the hold exactly as a resolved one does", n)
	}
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="promise"`, `result="none"`); n != 2 {
		t.Errorf("counted %d none promise recheck(s), want 2 (the immediate recheck at admission and the tick before the rejection)", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="promise"`); n != 1 {
		t.Errorf("%d promise holds counted for a wait that rechecked twice, want 1: the pending tick must not end the hold", n)
	}
}

// The ordering that closes the lost-wakeup window: the call read the store, then asked to be held, and a settlement committed in between is found by the recheck
// that runs straight after admission. A settlement already there never waits an interval, so no timer is armed at all.
func TestAPromiseSettledBeforeAdmissionEndsTheHoldWithoutWaitingATick(t *testing.T) {
	m := newReplayMetrics(t)
	w := &promiseWorld{status: "resolved", result: "v"}
	set, clock := promiseHoldSet(t, func(c *ResidencyConfig) { c.Metrics = m })
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), promiseWaitReq(w, 5000))
	mustOutcome(t, out, parkWoke, "a settlement that was already there")
	if n := clock.timerCount(); n != 0 {
		t.Errorf("%d timer(s) were armed: the settlement was found only after the hold began waiting, i.e. it waited for a tick", n)
	}
	if reads := w.readCount(); reads != 1 {
		t.Errorf("the recheck read the store %d times, want exactly 1", reads)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="promise"`, `outcome="woke"`); n != 1 {
		t.Errorf("counted %d promise holds ending woke, want 1", n)
	}
}

// A NO-OP PROMISE RECHECK MUST NOT RESTART THE LIMITS SEGMENT, for the same reason as a signal wait's: a return from Wait that is not a refusal restarts the
// run's wall-clock ceiling, workflow deadline and fence. The limit below is 150 ms and the hold lasts about 750 ms of real time across no-op ticks; if any tick
// restarted it, it would be running and would expire mid-hold. Then it must come back in FULL at the end, once.
func TestANoOpPromiseRecheckDoesNotRestartTheLimitsSegmentButTheEndOfTheHoldDoes(t *testing.T) {
	w := &promiseWorld{status: "pending"}
	set, clock := promiseHoldSet(t, nil)
	ctx, cancel := limitedSetCtx(t, 150*time.Millisecond)
	defer cancel()
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), ctx, promiseWaitReq(w, 5000))
	waitTimers(t, clock, 2)
	for i := 0; i < 4; i++ {
		time.Sleep(150 * time.Millisecond) // real time passes inside the hold; the limit must not run
		clock.fireShorterThan(time.Second)
		waitTimers(t, clock, 3+i)
		if ctx.Err() != nil {
			t.Fatalf("the limit expired during the hold, after %d no-op recheck(s): a recheck restarted the segment instead of leaving it paused (%v)", i+1, ctx.Err())
		}
	}
	notYet(t, out, "after four no-op rechecks")
	w.settle("v")
	clock.fireShorterThan(time.Second)
	mustOutcome(t, out, parkWoke, "the recheck that found the settlement")
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) < 100*time.Millisecond {
		t.Errorf("after the hold the limit has %v left, want about its full 150ms: the end of the hold restarts it", time.Until(dl))
	}
}

// A recheck that cannot tell must not hold the run: the store error ends the hold as a refusal, the charge comes back, and the run suspends so a later claim
// replays it and reads the store itself. Reading the error as "not settled" would hold a run for its whole deadline against a store that is down.
func TestAPromiseRecheckThatErrorsEndsTheHoldAsARefusal(t *testing.T) {
	m := newReplayMetrics(t)
	w := &promiseWorld{status: "pending"}
	set, clock := promiseHoldSet(t, func(c *ResidencyConfig) { c.Metrics = m })
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), promiseWaitReq(w, 5000))
	waitTimers(t, clock, 2)
	notYet(t, out, "before the store fails")
	w.fail(errors.New("the promise store is down"))
	clock.fireShorterThan(time.Second)
	mustOutcome(t, out, parkRefused, "the recheck that could not tell")
	if n := residentCounter(t, m, "cleat_resident_rechecks_total", `kind="promise"`, `result="error"`); n != 1 {
		t.Errorf("counted %d error promise recheck(s), want 1", n)
	}
	if n := residentCounter(t, m, "cleat_resident_parks_total", `kind="promise"`, `outcome="recheck_failed"`); n != 1 {
		t.Errorf("counted %d promise holds ending recheck_failed, want 1", n)
	}
	if n := chargedBytes(set); n != 0 {
		t.Errorf("the set is still charged %d bytes after the refusal", n)
	}
}
