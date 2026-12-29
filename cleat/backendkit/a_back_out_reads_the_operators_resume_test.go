package backendkit

// Case (o6d): what step 4 reads from the operator's resume-drained report. A Fenced record skips step 3 whatever the clock
// reads, so the fence is the only thing that settles the held suspend, and a report that does not prove the fence moved
// (an older worker's unguarded 404, a transport error, a guarded 200 without `fence`) settles nothing.

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

// boSuspendCommitted releases the held suspend so it commits.
func boSuspendCommitted(t *testing.T, e *boEnv, g *fwGate, a *boAttempt) {
	t.Helper()
	e.release(g, a)
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the held suspend did not commit")
	}
}

// boFencedHeld is boSuspended with the held suspend already committed (the tenant's flag is true).
func boFencedHeld(t *testing.T, fo fwOptions) (*boEnv, []ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fo)
	refs := e.boSchedules(1, 0)
	g, a := e.hold("suspend-drained", 1, e.opt)
	t.Cleanup(g.Release)
	boSuspendCommitted(t, e, g, a)
	e.fw.Clock.SetBound(time.Hour)
	if rec := e.record(); !rec.Fenced || rec.Unfenced || !rec.SuspendAuthorized {
		t.Fatalf("record = %+v, want a fenced, suspend-authorized drain", rec)
	}
	return e, refs
}

// (o6d) Fenced only, a clock that never reaches any threshold: the database clock is frozen at T0 through the back-out,
// then stepped back by ClockStepBackBound + 1 min. Back-out sends no step-3 poll, step 4's guarded 200 carries `fence`, and
// the state reaches restored; the held suspend, released after, answers fence_moved (the clock is inside its not_after).
func TestBackOut_S5o6d_FencedFrozenClock(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	e.fw.Clock.SetBound(time.Hour) // a step 3 that ran on this record would never end: no outcome within the bound
	g, a := e.hold("suspend-drained", 1, e.opt)
	e.fw.DB.Freeze()
	e.boTickGuard(nil)
	res, err := e.backOut()
	e.requireRestored(res, err)
	if n := e.plansBetween(e.flipSeq, e.op.callSeqs()[0]); n != 0 {
		t.Fatalf("%d drop-plan arrival(s) between the flip and the first Resume, want 0", n)
	}
	if reps := e.op.reports(); len(reps) != 1 || !reps[0].Guarded || reps[0].Status != http.StatusOK || reps[0].Fence == nil {
		t.Fatalf("reports = %+v, want one guarded 200 carrying fence", reps)
	}
	e.fw.DB.Step(-(drainDefaultClockStepBack + time.Minute))
	e.release(g, a)
	e.requireRefused(1, "fence_moved")
	e.settled(BackOutResult{Outcome: "restored"}, nil)
}

// (o6d) variant old worker first: the first report is an older worker's unguarded 404 (nothing written, the flag still
// true), the second a guarded 200 with fence. The outcome is not dropped, restored is written only after the second, and
// Resume received the record's incarnation both times.
func TestBackOut_S5o6d_OldWorkerFirst(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		if n == 1 {
			if !e.fw.Tenant(e.tid).Suspended {
				t.Error("the flag was not true before the first report")
			}
			return ResumeReport{Status: http.StatusNotFound}, nil // an older worker's tail miss: no `guarded`, nothing written
		}
		if got := e.finished(); len(got) != 0 {
			t.Errorf("Finish %v called before the second report", got)
		}
		if !e.fw.Tenant(e.tid).Suspended {
			t.Error("the first (unguarded) report changed the flag")
		}
		return forward(), nil
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	if got := e.op.calls(); len(got) != 2 || got[0] != e.inc || got[1] != e.inc {
		t.Fatalf("Resume calls = %v, want the record's incarnation %d twice", got, e.inc)
	}
	if !e.allEnabled(refs) || !e.tenantLive() || res.Drop != (DropResult{}) {
		t.Fatalf("enabled %v, live %v, drop %+v", e.allEnabled(refs), e.tenantLive(), res.Drop)
	}
	e.noUnguarded()
}

// boNeverCapable runs the three-report variants: every report is unresolved for the whole bound, then a guarded 200 with
// fence given to a second BackOutDrain ends restored.
func boNeverCapable(t *testing.T, e *boEnv, refs []ScheduleRef, check func(reports []ResumeReport)) {
	t.Helper()
	res, err := e.backOut()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "resume" || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutUnsupported{resume}", res, err)
	}
	if len(u.Reports) != 3 || len(e.op.calls()) != 3 {
		t.Fatalf("%d report(s), %d Resume call(s), want exactly 3 and no fourth", len(u.Reports), len(e.op.calls()))
	}
	check(u.Reports)
	e.requireRestoring()
	e.fw.Clock.Advance(time.Minute)
	if e.state() != "restoring" || !e.fw.Tenant(e.tid).Suspended {
		t.Fatalf("state %q, suspended %v: the flag must be unchanged and the state restoring", e.state(), e.fw.Tenant(e.tid).Suspended)
	}
	if n := rsWrites(e.fw) - len(e.disablesWritten()); n != 0 {
		t.Fatalf("%d restore request(s) sent after an unresolved step 4", n)
	}
	// A second call served by a worker that can resume ends restored.
	e.op.script = nil
	e.fw.Set(func(o *fwOptions) { o.OlderResume = false })
	res, err = e.backOut()
	e.requireRestored(res, err)
	if !e.allEnabled(refs) || !e.tenantLive() {
		t.Fatalf("enabled %v, live %v", e.allEnabled(refs), e.tenantLive())
	}
	e.noUnguarded()
}

// (o6d) variant never capable: every report is the unguarded 404 for the whole bound: ErrBackOutUnsupported{resume} with three
// reports marked unguarded, the state restoring, the tenant's flag unchanged, no fourth Resume.
func TestBackOut_S5o6d_NeverCapable(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{OlderResume: true})
	boNeverCapable(t, e, refs, func(reports []ResumeReport) {
		for i, r := range reports {
			if r.Guarded || r.Status != http.StatusNotFound || r.Err != "" {
				t.Fatalf("report %d = %+v, want an unguarded 404", i, r)
			}
		}
	})
}

// (o6d) third variant: three transport errors end the same, the Reports carrying Err instead.
func TestBackOut_S5o6d_NeverCapableTransport(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		return ResumeReport{}, errors.New("connection refused")
	}
	boNeverCapable(t, e, refs, func(reports []ResumeReport) {
		for i, r := range reports {
			if r.Err == "" || r.Guarded {
				t.Fatalf("report %d = %+v, want a transport error", i, r)
			}
		}
	})
}

// (o6d) variant fenceless: every report is a guarded 200 without `fence` on the Fenced record (the flag cleared, the bump
// unproven: an S5d binary rolled back after the drain began) for the whole bound: ErrBackOutUnsupported{resume}, three reports
// each Guarded with Fence nil, restored never written, no restore request, no fourth Resume; a guarded 200 with fence given
// to a second call ends restored.
func TestBackOut_S5o6d_Fenceless(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		rep := forward()
		rep.Fence = nil
		return rep, nil
	}
	res, err := e.backOut()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "resume" || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutUnsupported{resume}", res, err)
	}
	if len(u.Reports) != 3 || len(e.op.calls()) != 3 {
		t.Fatalf("%d report(s), %d Resume call(s), want exactly 3 and no fourth", len(u.Reports), len(e.op.calls()))
	}
	for i, r := range u.Reports {
		if !r.Guarded || r.Fence != nil || r.Status != http.StatusOK {
			t.Fatalf("report %d = %+v, want a guarded 200 with no fence", i, r)
		}
	}
	e.requireRestoring()
	if n := rsWrites(e.fw) - len(e.disablesWritten()); n != 0 {
		t.Fatalf("%d restore request(s) sent: a guarded 200 without fence settles nothing", n)
	}
	e.op.script = nil
	res, err = e.backOut()
	e.requireRestored(res, err)
	if !e.allEnabled(refs) || !e.tenantLive() {
		t.Fatalf("enabled %v, live %v", e.allEnabled(refs), e.tenantLive())
	}
	e.noUnguarded()
}

// The bound counts unresolved reports IN A ROW: two unresolved reports and then a guarded 200 with fence end restored, with
// no ErrBackOutUnsupported.
func TestBackOut_S5o6d_TwoUnresolvedThenSettled(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		if n <= 2 {
			return ResumeReport{Status: http.StatusBadGateway, Err: ""}, nil
		}
		return forward(), nil
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	if len(e.op.calls()) != 3 || !e.allEnabled(refs) {
		t.Fatalf("Resume calls %v, enabled %v", e.op.calls(), e.allEnabled(refs))
	}
	e.noUnguarded()
}

// (o6d) variant 5xx with an error: Resume returns the status it saw beside the error. The Reports keep both, so a 5xx and
// a refused connection stay apart; three of them still end ErrBackOutUnsupported{resume}.
func TestBackOut_S5o6d_StatusKeptBesideError(t *testing.T) {
	e, refs := boFencedHeld(t, fwOptions{})
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		return ResumeReport{Status: http.StatusBadGateway}, errors.New("upstream 502")
	}
	boNeverCapable(t, e, refs, func(reports []ResumeReport) {
		for i, r := range reports {
			if r.Status != http.StatusBadGateway || r.Err != "upstream 502" || r.Guarded {
				t.Fatalf("report %d = %+v, want status 502 kept beside the error", i, r)
			}
		}
	})
}
