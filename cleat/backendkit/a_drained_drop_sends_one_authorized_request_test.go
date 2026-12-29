package backendkit

// DropTenantDrained's own behaviour (cleat#3552 S5-4): polling to suspended and settled, the authorization, the fence,
// and the reply table. Every test runs the wire assertions: only drop-plan and drop-drained, headers on every send, no
// unguarded write.

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestDropTenantDrained_g_UnsettledRunsReturnsToPollingWithNoCancel is design (g), the DELETE read as drop-drained: a
// 409 unsettled_runs goes back to polling, sends no cancel, and the drop lands once the run is settled.
func TestDropTenantDrained_g_UnsettledRunsReturnsToPollingWithNoCancel(t *testing.T) {
	e := ddSeed(t, ddFenced)
	g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
	var run atomic.Value
	e.fw.Clock.OnTick(func(time.Time) {
		if id, ok := run.Load().(string); ok {
			e.fw.OpForceFail(id)
		}
	})
	wait := e.runAsync()
	e.fw.WaitArrived(g)
	run.Store(e.fw.InsertRun(e.tid, fwRunSpec{}))
	g.Release()
	r := wait()
	if r.err != nil || r.res.Heads == nil || r.res.AlreadyDropped {
		t.Fatalf("got %+v, want the drop's heads", r)
	}
	if n := len(e.drops()); n != 2 {
		t.Errorf("drop-drained sends = %d, want 2 (the refused one and the drop)", n)
	}
	if n := e.dropAuths(); n != 2 {
		t.Errorf("authorizing calls = %d, want 2 (a refusal for unsettled runs writes nothing, so the next round authorizes afresh)", n)
	}
	if n := e.fw.Count("cancel", fwOriginHelper) + e.fw.Count("cancel-guarded", fwOriginHelper); n != 0 {
		t.Errorf("the helper cancelled %d run(s), want none", n)
	}
	if !e.fw.Tenant(e.tid).Tombstoned {
		t.Errorf("no tombstone: the tenant was not dropped")
	}
	e.assertWire()
}

// TestDropTenantDrained_g_UnsettledRunThatNeverSettlesStalls is (g)'s other end: the run never settles, so the stall rule
// ends the call with ErrDrainBlocked in phase suspended, carrying the incarnation, and the tenant is untouched.
func TestDropTenantDrained_g_UnsettledRunThatNeverSettlesStalls(t *testing.T) {
	e := ddSeed(t, ddFenced)
	g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
	wait := e.runAsync()
	e.fw.WaitArrived(g)
	e.fw.InsertRun(e.tid, fwRunSpec{})
	g.Release()
	r := wait()
	b := ddAs[*ErrDrainBlocked](t, r.err)
	if b.Phase != "suspended" || b.Unsettled != 1 || b.Incarnation != e.inc {
		t.Errorf("blocked = %+v, want phase suspended, 1 unsettled, incarnation %d", *b, e.inc)
	}
	if n := len(e.drops()); n != 1 {
		t.Errorf("drop-drained sends = %d, want 1: later rounds read the unsettled run and send nothing", n)
	}
	if !e.fw.Tenant(e.tid).Exists {
		t.Errorf("the tenant was dropped")
	}
	e.assertWire()
}

// TestDropTenantDrained_NotSuspendedAtTheReadPollsThenStalls: a drop-plan that says the tenant is live is not a reason to
// stop; the helper polls, authorizes and sends nothing, and the stall rule ends the call in phase suspended.
func TestDropTenantDrained_NotSuspendedAtTheReadPollsThenStalls(t *testing.T) {
	e := ddSeed(t, ddFenced, ddLive)
	_, err := e.run()
	b := ddAs[*ErrDrainBlocked](t, err)
	if b.Phase != "suspended" || b.Incarnation != e.inc {
		t.Errorf("blocked = %+v, want phase suspended, incarnation %d", *b, e.inc)
	}
	if errors.Is(err, ErrNotSuspended) {
		t.Errorf("a live tenant at the read is not ErrNotSuspended")
	}
	if n := len(e.helperArrivals("drop-plan")); n < 12 {
		t.Errorf("drop-plan reads = %d, want one per poll over StallAfter (at least 12)", n)
	}
	if n := len(e.drops()) + e.dropAuths(); n != 0 {
		t.Errorf("drop-drained sends and authorizations = %d, want 0", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_NotSuspendedThenSuspendedDrops: the tenant becomes suspended while the helper polls, and the
// next read authorizes and drops it.
func TestDropTenantDrained_NotSuspendedThenSuspendedDrops(t *testing.T) {
	e := ddSeed(t, ddFenced, ddLive)
	e.fw.Clock.OnTick(func(time.Time) { e.fw.OpSuspend(e.tid) })
	res, err := e.run()
	if err != nil || res.Heads == nil {
		t.Fatalf("got %+v, %v, want the drop's heads", res, err)
	}
	if n := e.dropAuths(); n != 1 {
		t.Errorf("authorizing calls = %d, want 1", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_FenceReportedIsSentEvenUnderClockOnly: ClockOnly is send-side permission to go without a fence,
// never a reason to drop one the plan reports.
func TestDropTenantDrained_FenceReportedIsSentEvenUnderClockOnly(t *testing.T) {
	e := ddSeed(t, ddFencedClockOnly)
	res, err := e.run()
	if err != nil || res.Heads == nil {
		t.Fatalf("got %+v, %v, want the drop's heads", res, err)
	}
	drops := e.drops()
	if len(drops) != 1 {
		t.Fatalf("drop-drained sends = %d, want 1", len(drops))
	}
	body := ddParseBody(t, drops[0])
	if body.Fence == nil || *body.Fence != e.fence {
		t.Errorf("body fence = %v, want the plan's %d", body.Fence, e.fence)
	}
	if rec := e.mem.snapshot(); !rec.Fenced || rec.LastDrop == nil || rec.LastDrop.Fence == nil {
		t.Errorf("record = %+v, want the fenced authorization recorded", rec)
	}
	e.assertWire()
}

// TestDropTenantDrained_FencelessPlanWithoutClockOnlySendsNothing is the default failing closed (D-G): a plan with no
// fence authorizes nothing unless the caller opted in, and the stall rule says the fleet cannot do this drain.
func TestDropTenantDrained_FencelessPlanWithoutClockOnlySendsNothing(t *testing.T) {
	e := ddSeed(t, ddFencelessStrict, ddNoAuth)
	_, err := e.run()
	u := ddAs[*ErrDrainUnsupported](t, err)
	if u.NoFence == 0 {
		t.Errorf("unsupported = %+v, want NoFence > 0", *u)
	}
	if n := len(e.drops()) + e.dropAuths(); n != 0 {
		t.Errorf("drop-drained sends and authorizations = %d, want 0", n)
	}
	if !e.fw.Tenant(e.tid).Exists {
		t.Errorf("the tenant was dropped")
	}
	e.assertWire()
}

// TestDropTenantDrained_ClockOnlyFencelessSendsNoFence: under ClockOnly a fenceless plan authorizes without one, the body
// has no fence key, and the record says Unfenced.
func TestDropTenantDrained_ClockOnlyFencelessSendsNoFence(t *testing.T) {
	e := ddSeed(t, ddClockOnly)
	res, err := e.run()
	if err != nil || res.Heads == nil {
		t.Fatalf("got %+v, %v, want the drop's heads", res, err)
	}
	drops := e.drops()
	if len(drops) != 1 {
		t.Fatalf("drop-drained sends = %d, want 1", len(drops))
	}
	if body := ddParseBody(t, drops[0]); body.HasFence || body.Incarnation != e.inc {
		t.Errorf("body = %s, want no fence key and incarnation %d", drops[0].Body, e.inc)
	}
	if rec := e.mem.snapshot(); !rec.Unfenced || rec.LastDrop == nil || rec.LastDrop.Fence != nil {
		t.Errorf("record = %+v, want an unfenced LastDrop", rec)
	}
	e.assertWire()
}

// TestDropTenantDrained_RequestExpiredRepeatsFromTheRead: a drop held past its not_after is refused request_expired,
// which wrote nothing, so the next round reads again and authorizes afresh.
func TestDropTenantDrained_RequestExpiredRepeatsFromTheRead(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
		wait := e.runAsync()
		e.fw.WaitArrived(g)
		e.fw.DB.Step(3 * time.Minute)
		g.Release()
		r := wait()
		if r.err != nil || r.res.Heads == nil {
			t.Fatalf("got %+v, want the drop's heads", r)
		}
		drops := e.drops()
		if len(drops) != 2 || e.dropAuths() != 2 {
			t.Fatalf("drop-drained sends = %d, authorizing calls = %d, want 2 and 2", len(drops), e.dropAuths())
		}
		if first, second := ddParseBody(t, drops[0]), ddParseBody(t, drops[1]); first.NotAfter == second.NotAfter {
			t.Errorf("the second send reused not_after %s: it must come from a new read", first.NotAfter)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_ResumedBetweenReadAndSendStops: the tenant is resumed between the read and the send. The fenced
// request is refused fence_moved, the clock-only one not_suspended; neither is retried and the tenant stays live.
func TestDropTenantDrained_ResumedBetweenReadAndSendStops(t *testing.T) {
	for _, c := range []struct {
		mode ddMode
		want error
	}{{ddFenced, ErrFenceMoved}, {ddClockOnly, ErrNotSuspended}} {
		t.Run(string(c.mode), func(t *testing.T) {
			e := ddSeed(t, c.mode)
			g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
			wait := e.runAsync()
			e.fw.WaitArrived(g)
			if st, b := e.fw.OpResumeDrained(e.tid, e.inc); st != http.StatusOK {
				t.Fatalf("operator resume: %d %s", st, b)
			}
			g.Release()
			r := wait()
			if !errors.Is(r.err, c.want) {
				t.Errorf("err = %v, want %v", r.err, c.want)
			}
			if n := len(e.drops()); n != 1 {
				t.Errorf("drop-drained sends = %d, want 1", n)
			}
			if snap := e.fw.Tenant(e.tid); !snap.Exists || snap.Suspended {
				t.Errorf("tenant = %+v, want live", snap)
			}
			e.assertWire()
		})
	}
}

// TestDropTenantDrained_Guarded5xxResendsTheSameBytes: a guarded 503 does not say whether the drop happened, so the
// helper resends the recorded request byte for byte and never authorizes again.
func TestDropTenantDrained_Guarded5xxResendsTheSameBytes(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.Script(fwMatch{Route: "drop-drained", Nth: 1}, fwReply{Status: http.StatusServiceUnavailable, Guarded: true})
	res, err := e.run()
	if err != nil || res.Heads == nil || res.AlreadyDropped {
		t.Fatalf("got %+v, %v, want the drop's heads", res, err)
	}
	drops := e.drops()
	if len(drops) != 2 {
		t.Fatalf("drop-drained sends = %d, want 2", len(drops))
	}
	e.assertIdentical(drops)
	if n := e.dropAuths(); n != 1 {
		t.Errorf("authorizing calls = %d, want 1", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_AttemptTimeoutEndsTheResendLoop: a worker that never answers the drop ends the call at
// AttemptTimeout, on the virtual clock too, with the deadline error; every send was the same one.
func TestDropTenantDrained_AttemptTimeoutEndsTheResendLoop(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.opt.AttemptTimeout = time.Minute
	e.fw.Script(fwMatch{Route: "drop-drained"}, fwReply{Status: http.StatusServiceUnavailable, Guarded: true, Times: -1})
	_, err := e.run()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	drops := e.drops()
	if len(drops) < 2 {
		t.Fatalf("drop-drained sends = %d, want a resend loop", len(drops))
	}
	e.assertIdentical(drops)
	if n := e.dropAuths(); n != 1 {
		t.Errorf("authorizing calls = %d, want 1", n)
	}
	if !e.fw.Tenant(e.tid).Exists {
		t.Errorf("the tenant was dropped")
	}
	e.assertWire()
}

// TestDropTenantDrained_DropPlan5xxIsRetriedNotObserved: a drop-plan that answers 5xx says nothing about the tenant, so
// it feeds the stall rule nothing: the call ends at AttemptTimeout with the deadline error, not ErrDrainBlocked at
// StallAfter (which is shorter here).
func TestDropTenantDrained_DropPlan5xxIsRetriedNotObserved(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.opt.AttemptTimeout = 3 * time.Minute
	e.fw.Script(fwMatch{Route: "drop-plan"}, fwReply{Status: http.StatusServiceUnavailable, Times: -1})
	_, err := e.run()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	var blocked *ErrDrainBlocked
	if errors.As(err, &blocked) {
		t.Errorf("err = %+v: a failed read must not be observed as zero unsettled runs", *blocked)
	}
	if n := len(e.drops()); n != 0 {
		t.Errorf("drop-drained sends = %d, want 0", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_GuardedNotFoundOnFirstSendIsReadThenDropped: a guarded 404 from the drop is a route-level "gone".
// It is resolved by one drop-plan read, and a tenant that read shows gone is dropped: the recorded request is resent and
// the outcome is DropResult{}, nil, as a restart in that state gives.
func TestDropTenantDrained_GuardedNotFoundOnFirstSendIsReadThenDropped(t *testing.T) {
	e := ddSeed(t, ddFenced)
	g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
	wait := e.runAsync()
	e.fw.WaitArrived(g)
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		t.Fatalf("operator drop: %d %s", st, b)
	}
	if st, b := e.fw.OpDeleteTombstone(e.tid); st != http.StatusOK {
		t.Fatalf("operator delete tombstone: %d %s", st, b)
	}
	g.Release()
	r := wait()
	if r.err != nil || r.res.Heads != nil || r.res.Replaced {
		t.Fatalf("got %+v, want DropResult{} and no error", r)
	}
	drops := e.drops()
	if len(drops) != 2 {
		t.Fatalf("drop-drained sends = %d, want 2 (the first and the resend)", len(drops))
	}
	e.assertIdentical(drops)
	if n := e.dropAuths(); n != 1 {
		t.Errorf("authorizing calls = %d, want 1", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_GuardedNotFoundAfterLostReplyIsDropped: the drop committed and its reply was lost, then the
// tombstone was deleted before the resend. The resend's guarded 404 is "gone", not "not found": the drop happened.
func TestDropTenantDrained_GuardedNotFoundAfterLostReplyIsDropped(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.DropReply(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
	e.fw.Clock.OnTick(func(time.Time) { e.fw.OpDeleteTombstone(e.tid) })
	res, err := e.run()
	if err != nil || res.Heads != nil || res.Replaced {
		t.Fatalf("got %+v, %v, want DropResult{} and no error, not ErrTenantNotFound", res, err)
	}
	if n := e.dropAuths(); n != 1 {
		t.Errorf("authorizing calls = %d, want 1", n)
	}
	e.assertIdentical(e.drops())
	e.assertWire()
}

// TestDropTenantDrained_ReplyTableRows is the reply table's rows that end a round or the call, one script each.
func TestDropTenantDrained_ReplyTableRows(t *testing.T) {
	first := fwMatch{Route: "drop-drained", Nth: 1}
	t.Run("gate501IsCounted", func(t *testing.T) {
		e := ddSeed(t, ddFenced)
		e.fw.Script(fwMatch{Route: "drop-drained"}, fwReply{Status: http.StatusNotImplemented, Guarded: true, Times: -1})
		_, err := e.run()
		if u := ddAs[*ErrDrainUnsupported](t, err); u.GateRefusals == 0 {
			t.Errorf("unsupported = %+v, want GateRefusals > 0", *u)
		}
		if !e.fw.Tenant(e.tid).Exists {
			t.Errorf("the tenant was dropped")
		}
		e.assertWire()
	})
	t.Run("lockUnavailable501Stops", func(t *testing.T) {
		e := ddSeed(t, ddFenced)
		e.fw.Script(first, fwReply{Status: http.StatusNotImplemented, Guarded: true, Body: map[string]any{"detail": "incarnation_lock_unavailable"}})
		_, err := e.run()
		if u := ddAs[*ErrDrainUnsupported](t, err); u.LockUnavailable != 1 || u.GateRefusals != 0 {
			t.Errorf("unsupported = %+v, want LockUnavailable 1", *u)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained sends = %d, want 1: a stopping refusal sends nothing more", n)
		}
		e.assertWire()
	})
	t.Run("unauthenticated403Stops", func(t *testing.T) {
		e := ddSeed(t, ddFenced)
		e.fw.Script(first, fwReply{Status: http.StatusForbidden, Guarded: true, Body: map[string]any{"detail": "incarnation_unauthenticated"}})
		_, err := e.run()
		if u := ddAs[*ErrDrainUnsupported](t, err); u.LegacyPlans != 1 {
			t.Errorf("unsupported = %+v, want LegacyPlans 1", *u)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained sends = %d, want 1", n)
		}
		e.assertWire()
	})
	for _, c := range []struct {
		name  string
		reply fwReply
	}{
		{"400GoesToTheNextRound", fwReply{Status: http.StatusBadRequest, Body: map[string]any{"error": "invalid request body"}}},
		{"fenceRequiredGoesToTheNextRound", fwReply{Status: http.StatusConflict, Guarded: true, Body: map[string]any{"detail": "fence_required"}}},
		{"unknownGuardedDetailGoesToTheNextRound", fwReply{Status: http.StatusConflict, Guarded: true, Body: map[string]any{"detail": "something_new"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := ddSeed(t, ddFenced)
			e.fw.Script(first, c.reply)
			res, err := e.run()
			if err != nil || res.Heads == nil {
				t.Fatalf("got %+v, %v, want the drop's heads", res, err)
			}
			if n, a := len(e.drops()), e.dropAuths(); n != 2 || a != 2 {
				t.Errorf("sends = %d, authorizing calls = %d, want 2 and 2: a refusal that wrote nothing is read again", n, a)
			}
			e.assertWire()
		})
	}
	t.Run("undecodableGuarded200IsDroppedWithoutHeads", func(t *testing.T) {
		e := ddSeed(t, ddFenced)
		e.fw.Script(first, fwReply{Status: http.StatusOK, Guarded: true, Body: map[string]any{"audit_chain": "unreadable"}})
		res, err := e.run()
		if err != nil || res.Heads != nil || res.AlreadyDropped {
			t.Errorf("got %+v, %v, want DropResult{} and no error", res, err)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained sends = %d, want 1", n)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_AbandonedRecordSendsNothing: a record flipped to restoring refuses the read, and the helper sends
// nothing.
func TestDropTenantDrained_AbandonedRecordSendsNothing(t *testing.T) {
	e := ddSeed(t, ddFenced)
	if _, err := e.mem.Flip(context.Background(), ddDrainID); err != nil {
		t.Fatal(err)
	}
	_, err := e.run()
	if !errors.Is(err, ErrDrainAbandoned) {
		t.Fatalf("err = %v, want ErrDrainAbandoned", err)
	}
	if n := e.helperCount(); n != 0 {
		t.Errorf("arrivals = %d, want 0", n)
	}
}

// TestDropTenantDrained_InvalidOptionsSendNothing: what the helper cannot send is refused before any request.
func TestDropTenantDrained_InvalidOptionsSendNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		f    func(e *ddEnv) (DropResult, error)
	}{
		{"emptyDrainID", func(e *ddEnv) (DropResult, error) { e.opt.DrainID = ""; return e.run() }},
		{"nilCheckpoint", func(e *ddEnv) (DropResult, error) { e.opt.Checkpoint = nil; return e.run() }},
		{"nilBase", func(e *ddEnv) (DropResult, error) { e.base = nil; return e.run() }},
		{"emptyID", func(e *ddEnv) (DropResult, error) { e.tid = ""; return e.run() }},
		{"upperCaseID", func(e *ddEnv) (DropResult, error) { e.tid = "ABCDEFAB-0000-4000-8000-000000000001"; return e.run() }},
		{"bracedID", func(e *ddEnv) (DropResult, error) { e.tid = "{" + e.tid + "}"; return e.run() }},
		{"nonHexID", func(e *ddEnv) (DropResult, error) { e.tid = e.tid[:35] + "g"; return e.run() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := ddSeed(t, ddFenced)
			_, err := c.f(e)
			if !errors.Is(err, ErrInvalidDrainOptions) {
				t.Errorf("err = %v, want ErrInvalidDrainOptions", err)
			}
			if n := e.helperCount(); n != 0 {
				t.Errorf("arrivals = %d, want 0", n)
			}
		})
	}
}

// TestDropTenantDrained_TheExportedMethodDrops runs the exported method, on the real clock, against a tenant that is
// already suspended and settled, so no poll waits.
func TestDropTenantDrained_TheExportedMethodDrops(t *testing.T) {
	e := ddSeed(t, ddFenced)
	res, err := NewProvisioner(e.base).DropTenantDrained(context.Background(), e.tid, e.base, e.opt)
	if err != nil || res.Heads == nil {
		t.Fatalf("got %+v, %v, want the drop's heads", res, err)
	}
	e.assertWire()
}
