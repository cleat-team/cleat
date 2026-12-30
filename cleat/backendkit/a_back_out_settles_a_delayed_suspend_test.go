package backendkit

// Case (o6) and its siblings: a suspend-drained request held on the wire while the back-out runs. Attempt Y reads 0 with the
// fake's database clock at N, its authorizing Checkpoint succeeds, and the fake holds Y's suspend-drained on a gate. The
// back-out flips, waits out Y (AttemptsDone returns at once), and settles the request by the clock (step 3) and the
// fence (step 4). Every test asserts that the record is never "restored" while a held request is unresolved and never
// beside a suspended tenant, at every fake-clock tick including the ones after the call returned.

import (
	"net/http"
	"testing"
	"time"
)

// boHeldSuspend is the (o6) setup. unfenced: the worker has no fence (S5d) and the attempt is ClockOnly, so the record is
// Unfenced; otherwise the drop-plan carries the fence and the record is Fenced. The suspend is held on a gate.
func boHeldSuspend(t *testing.T, unfenced bool) (*boEnv, *fwGate, *boAttempt) {
	t.Helper()
	e := boNewEnv(t, fwOptions{PreS5d: unfenced})
	e.opt.ClockOnly = unfenced
	g, a := e.hold("suspend-drained", 1, e.opt)
	t.Cleanup(g.Release)
	rec := e.record()
	if !rec.SuspendAuthorized || rec.Unfenced != unfenced || rec.Fenced == unfenced || rec.Incarnation != e.inc {
		t.Fatalf("record = %+v, want a bound, suspend-authorized, %s drain", rec, map[bool]string{true: "unfenced", false: "fenced"}[unfenced])
	}
	return e, g, a
}

// reply is the status and `detail` of the nth reply to a suspend-drained request (1-based).
func (e *boEnv) suspendReply(n int) (int, string) { return e.replyAt("/suspend-drained", n) }

// dropReply is the status and `detail` of the nth reply to a drop-drained request (1-based).
func (e *boEnv) dropReply(n int) (int, string) { return e.replyAt("/drop-drained", n) }

func (e *boEnv) replyAt(suffix string, n int) (int, string) {
	e.t.Helper()
	r := e.tap.replies(suffix)
	if len(r) < n {
		e.t.Fatalf("%d %s replies recorded, want at least %d", len(r), suffix, n)
	}
	return r[n-1].Status, r[n-1].detail()
}

// requireRefused asserts the held suspend was refused with detail and wrote nothing.
func (e *boEnv) requireRefused(n int, detail string) {
	e.t.Helper()
	st, d := e.suspendReply(n)
	if st != http.StatusConflict || d != detail {
		e.t.Fatalf("held suspend reply = %d %q, want 409 %q", st, d, detail)
	}
}

// requireDropRefused asserts the nth drop-drained request was refused with detail.
func (e *boEnv) requireDropRefused(n int, detail string) {
	e.t.Helper()
	st, d := e.dropReply(n)
	if st != http.StatusConflict || d != detail {
		e.t.Fatalf("held drop reply = %d %q, want 409 %q", st, d, detail)
	}
}

// settled asserts the end state of a leg whose tenant must be live at every later tick.
func (e *boEnv) settled(res BackOutResult, err error) {
	e.t.Helper()
	e.requireRestored(res, err)
	for i := 0; i < 5; i++ {
		e.fw.Clock.Advance(time.Minute)
		if !e.tenantLive() {
			e.t.Fatalf("the tenant is suspended %d minute(s) after the back-out returned", i+1)
		}
	}
	e.noUnguarded()
}

// (o6) variant a, Unfenced: the gate opens after step 3's wait. The fake answers 409 request_expired, the flag never
// changes, step 4's resume-drained answers 200, and the state ends restored with the tenant live.
func TestBackOut_S5o6_DelayedSuspend_A(t *testing.T) {
	for _, mode := range []string{"Unfenced", "Fenced"} {
		t.Run(mode, func(t *testing.T) {
			e, g, a := boHeldSuspend(t, mode == "Unfenced")
			var released boFlag
			e.boTickGuard(released.open)
			e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
				// Unfenced: after step 3's wait, so the held request is past its not_after. Fenced: no step 3, and after
				// step 4's 200 the fence has moved. Either way after the resume: a request that is not yet refused lands
				// after it.
				rep := forward()
				e.release(g, a)
				released.set()
				return rep, nil
			}
			res, err := e.backOut()
			// The end state first: a late suspend that lands after the resume ends the call at step 7's refusal, or (with step
			// 7 skipped too) restored beside a suspended tenant, which the next tick shows.
			e.requireRestored(res, err)
			e.ticks(1)
			if mode == "Unfenced" {
				e.requireRefused(1, "request_expired")
				if got := e.fw.Clock.Now().Sub(e.flipAt); got <= 3*time.Minute {
					t.Fatalf("step 3 ended %v after the flip, want past AuthorizedWait (3m)", got)
				}
			} else {
				// Fenced only: the clock is inside not_after, so the fence decides.
				e.requireRefused(1, "fence_moved")
				if n := e.plansBetween(e.flipSeq, e.op.callSeqs()[0]); n != 0 {
					t.Fatalf("%d drop-plan poll(s) between the flip and the first Resume, want 0: a Fenced-only record skips step 3", n)
				}
			}
			e.settled(BackOutResult{Outcome: "restored"}, nil)
			if got := e.op.calls(); len(got) != 1 || got[0] != e.inc {
				t.Fatalf("Resume calls = %v, want one with incarnation %d", got, e.inc)
			}
		})
	}
}

// (o6) variant b: the gate opens during step 3's wait (Unfenced) or before step 4 (Fenced). The suspend commits and step 4's
// resume-drained lifts it, and the state ends restored with the tenant live.
func TestBackOut_S5o6_DelayedSuspend_B(t *testing.T) {
	for _, mode := range []string{"Unfenced", "Fenced"} {
		t.Run(mode, func(t *testing.T) {
			e, g, a := boHeldSuspend(t, mode == "Unfenced")
			var released boFlag
			e.boTickGuard(released.open)
			var committed bool
			release := func() {
				e.release(g, a)
				released.set()
				committed = e.fw.Tenant(e.tid).Suspended
			}
			if mode == "Unfenced" {
				// During step 3: at the third tick, inside not_after.
				n := 0
				e.fw.Clock.OnTick(func(time.Time) {
					if n++; n == 3 {
						release()
					}
				})
			} else {
				e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
					release()
					return forward(), nil
				}
			}
			res, err := e.backOut()
			st, _ := e.suspendReply(1)
			if st != http.StatusOK || !committed {
				t.Fatalf("held suspend reply %d, suspended after release %v: it should have committed", st, committed)
			}
			e.settled(res, err)
			if len(e.op.calls()) != 1 {
				t.Fatalf("Resume calls = %v, want exactly one", e.op.calls())
			}
		})
	}
}

// (o6c) Unfenced: the gate opens after step 4's 200 and step 7's read; the database clock passed step 3's wait and is then
// stepped back by ClockStepBackBound − 1 s. The held suspend still answers request_expired, and the state stays restored
// with the tenant live at every later tick.
func TestBackOut_S5o6c_ClockStepsBackWithinBound(t *testing.T) {
	e, g, a := boHeldSuspend(t, true)
	// The held request is released AFTER restored, on purpose: the wait made that safe. Only "beside a suspended tenant" is
	// asserted here.
	e.boTickGuard(nil)
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		rep := forward()
		e.fw.DB.Step(-(drainDefaultClockStepBack - time.Second))
		return rep, nil
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	e.release(g, a)
	e.requireRefused(1, "request_expired")
	e.settled(BackOutResult{Outcome: "restored"}, nil)
}

// (o6f) Unfenced, the second bound: the clock steps back B − 1 s between the attempt's N read and the back-out's T0 read,
// and B − 1 s again after the wait. The held suspend answers request_expired.
func TestBackOut_S5o6f_SecondBound(t *testing.T) {
	e, g, a := boHeldSuspend(t, true)
	e.boTickGuard(nil)
	back := drainDefaultClockStepBack - time.Second
	e.fw.DB.Step(-back) // between N and T0
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		rep := forward()
		e.fw.DB.Step(-back) // after the wait
		return rep, nil
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	e.release(g, a)
	e.requireRefused(1, "request_expired")
	e.settled(BackOutResult{Outcome: "restored"}, nil)
}

// (o6e) Unfenced, attempts with different options: X authorizes with SuspendDeadline 10 min, then Y with 2 min, both held.
// X, released inside its not_after while step 3 still waits (it waits past T0 + 10 min + 2B), commits; step 4's
// resume-drained lifts it, and restored is never written while it is unresolved. Y, released after the wait, answers
// request_expired.
func TestBackOut_S5o6e_MaxWaitAcrossAttempts(t *testing.T) {
	e := boNewEnv(t, fwOptions{PreS5d: true})
	optX, optY := e.opt, e.opt
	optX.ClockOnly, optX.SuspendDeadline = true, 10*time.Minute
	optY.ClockOnly, optY.SuspendDeadline = true, 2*time.Minute
	gx, x := e.hold("suspend-drained", 1, optX)
	gy, y := e.hold("suspend-drained", 1, optY)
	t.Cleanup(gx.Release)
	t.Cleanup(gy.Release)
	rec := e.record()
	if want := 10*time.Minute + 2*drainDefaultClockStepBack; rec.AuthorizedWait != want {
		t.Fatalf("AuthorizedWait = %v, want the larger attempt's %v", rec.AuthorizedWait, want)
	}
	var xDone, yDone boFlag
	e.boTickGuard(func() bool { return xDone.open() || yDone.open() })
	// X is released ten seconds after the first reading past T0 + 2 min + 2B, which is where a wait of "the last Wait" ends.
	released := false
	e.fw.Clock.OnTick(func(time.Time) {
		if released || e.fw.Clock.Now().Sub(e.flipAt) < 2*time.Minute+2*drainDefaultClockStepBack+10*time.Second {
			return
		}
		released = true
		e.release(gx, x)
		xDone.set()
	})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		// After step 3's wait: Y's not_after is long past.
		e.release(gy, y)
		yDone.set()
		return forward(), nil
	}
	res, err := e.backOut()
	for i := 0; i < 3 && !released; i++ { // a back-out that did not wait for X is released here, after "restored"
		e.fw.Clock.Advance(5 * time.Second)
	}
	if st, _ := e.suspendReply(1); st != http.StatusOK {
		t.Fatalf("X's suspend reply = %d, want 200 (it was released inside its not_after)", st)
	}
	e.requireRefused(2, "request_expired")
	e.settled(res, err)
	if got := e.fw.Clock.Now().Sub(e.flipAt); got <= 10*time.Minute+2*drainDefaultClockStepBack {
		t.Fatalf("step 3 ended %v after the flip, want past the larger AuthorizedWait", got)
	}
}

// (o6g)(1) mixed authorizations: attempt X runs ClockOnly while the drop-plan carries no fence and sends an unfenced
// suspend-drained, held in the pre-S5d worker; the fake then gains the fence, and attempt Y, fenced, authorizes and is held
// too. The record is Fenced and Unfenced. Asserted whichever refusal comes back: the back-out polled drop-plan past
// T0 + AuthorizedWait (step 3 ran, on the record's Unfenced), step 4 accepted only a 200 carrying fence, the fake's
// drain_fence moved, and X and Y, released after restored, are refused with nothing written.
func TestBackOut_S5o6g_1_MixedUnfencedThenFenced(t *testing.T) {
	e := boNewEnv(t, fwOptions{PreS5d: true})
	optX := e.opt
	optX.ClockOnly = true
	gx, x := e.hold("suspend-drained", 1, optX)
	e.fw.Set(func(o *fwOptions) { o.PreS5d = false })
	gy, y := e.hold("suspend-drained", 1, e.opt)
	t.Cleanup(gx.Release)
	t.Cleanup(gy.Release)
	boMixedLeg(t, e, gx, x, gy, y, 0)
}

// (o6g)(2): the reverse order: X fenced, then Y ClockOnly against a worker that now omits the fence. The same assertions.
func TestBackOut_S5o6g_2_FencedThenUnfenced(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	gx, x := e.hold("suspend-drained", 1, e.opt)
	e.fw.Set(func(o *fwOptions) { o.PreS5d = true })
	optY := e.opt
	optY.ClockOnly = true
	gy, y := e.hold("suspend-drained", 1, optY)
	t.Cleanup(gx.Release)
	t.Cleanup(gy.Release)
	boMixedLeg(t, e, gx, x, gy, y, 0)
}

// boMixedLeg runs the back-out of a record that is both Fenced and Unfenced and checks what (o6g) (1) and (2) assert. At is
// when, after the flip, the two held requests are released; 0 means right after the back-out returns.
func boMixedLeg(t *testing.T, e *boEnv, gx *fwGate, x *boAttempt, gy *fwGate, y *boAttempt, at time.Duration) {
	t.Helper()
	rec := e.record()
	if !rec.Fenced || !rec.Unfenced {
		t.Fatalf("record = %+v, want Fenced and Unfenced", rec)
	}
	e.boTickGuard(nil) // released after restored: step 3's wait and the fence settle both requests
	fenceBefore := e.fw.Tenant(e.tid).Fence
	res, err := e.backOut()
	e.requireRestored(res, err)
	if got := e.fw.Clock.Now().Sub(e.flipAt); got <= rec.AuthorizedWait {
		t.Fatalf("step 3 ended %v after the flip, want past AuthorizedWait %v: it must run on the record's Unfenced", got, rec.AuthorizedWait)
	}
	reps := e.op.reports()
	if len(reps) != 1 || reps[0].Fence == nil || e.fw.Tenant(e.tid).Fence <= fenceBefore {
		t.Fatalf("resume reports %+v, fence %d -> %d: the fence must have moved and been reported", reps, fenceBefore, e.fw.Tenant(e.tid).Fence)
	}
	e.release(gx, x)
	e.release(gy, y)
	for n := 1; n <= 2; n++ {
		if st, _ := e.suspendReply(n); st != http.StatusConflict {
			t.Fatalf("held suspend %d answered %d, want a 409 refusal with nothing written", n, st)
		}
	}
	e.settled(BackOutResult{Outcome: "restored"}, nil)
}

// (o6g)(1b) the fence decides: X unfenced with SuspendDeadline 2 min, Y fenced with 30 min. AuthorizedWait is X's
// 2 min + 2B (Y's wait is fenced and not in it), so step 3 ends near T0 + 3 min. Both are released after restored, at
// T0 + 5 min: X answers request_expired (the deadline is checked first), Y, inside its not_after, fence_moved.
func TestBackOut_S5o6g_1b_FenceDecides(t *testing.T) {
	e := boNewEnv(t, fwOptions{PreS5d: true})
	optX := e.opt
	optX.ClockOnly, optX.SuspendDeadline = true, 2*time.Minute
	gx, x := e.hold("suspend-drained", 1, optX)
	e.fw.Set(func(o *fwOptions) { o.PreS5d = false })
	optY := e.opt
	optY.SuspendDeadline = 30 * time.Minute
	gy, y := e.hold("suspend-drained", 1, optY)
	t.Cleanup(gx.Release)
	t.Cleanup(gy.Release)
	rec := e.record()
	if want := 2*time.Minute + 2*drainDefaultClockStepBack; rec.AuthorizedWait != want {
		t.Fatalf("AuthorizedWait = %v, want X's %v alone (Y is fenced)", rec.AuthorizedWait, want)
	}
	e.boTickGuard(nil)
	res, err := e.backOut()
	e.requireRestored(res, err)
	if got := e.fw.Clock.Now().Sub(e.flipAt); got < rec.AuthorizedWait || got > rec.AuthorizedWait+30*time.Second {
		t.Fatalf("step 3 ended %v after the flip, want near %v", got, rec.AuthorizedWait)
	}
	e.fw.Clock.Advance(5*time.Minute - e.fw.Clock.Now().Sub(e.flipAt))
	e.release(gx, x)
	e.release(gy, y)
	e.requireRefused(1, "request_expired")
	e.requireRefused(2, "fence_moved")
	e.settled(BackOutResult{Outcome: "restored"}, nil)
}

// (o6g)(3), on the attempt side: a fenced send that reaches a worker without S5d (strict decode) gets 400, nothing is written,
// and the attempt polls again. It drives a DrainTenant attempt: there is no back-out in this leg.
func TestBackOut_S5o6g_3_FencedSendToPreS5d(t *testing.T) {
	e := boNewEnv(t, fwOptions{PreS5d: true})
	// The drop-plan side is an upgraded worker (it carries the fence); the drained route is served by an old one.
	e.fw.Script(fwMatch{Route: "drop-plan"}, fwReply{Status: http.StatusOK, Body: e.planBody(e.inc, 0), Times: -1})
	err := e.runDefault()
	if err == nil {
		t.Fatal("the attempt returned nil, want the stall rule's error: every send was refused")
	}
	replies := e.tap.replies("/suspend-drained")
	if len(replies) < 2 {
		t.Fatalf("%d suspend-drained send(s), want the attempt to poll and send again", len(replies))
	}
	for _, r := range replies {
		if r.Status != http.StatusBadRequest {
			t.Fatalf("a fenced send to a pre-S5d worker answered %d, want 400", r.Status)
		}
	}
	if e.fw.Tenant(e.tid).Suspended {
		t.Fatal("a refused send suspended the tenant")
	}
	e.noUnguarded()
}
