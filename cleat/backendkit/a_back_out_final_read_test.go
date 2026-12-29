package backendkit

// Back-out step 7 (the final read), the legacy rule (s2), the refusals made before the flip and the repeat of a finished
// record. Test names carry the design's case label as _S5<label>_ so the label audit finds them.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// bind makes the record's bind-only Checkpoint, as step 0 does: the drain is bound to the tenant's incarnation and has
// authorized and saved nothing.
func (e *boEnv) bind() {
	e.t.Helper()
	if _, err := e.rec.mem(e.opt.DrainID).Checkpoint(context.Background(), e.opt.DrainID, e.inc, nil, nil, nil); err != nil {
		e.t.Fatalf("bind: %v", err)
	}
}

// replaceTenant drops the tenant, clears its tombstone and recreates the id: it is now I2, live.
func (e *boEnv) replaceTenant() int64 {
	e.t.Helper()
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		e.t.Fatalf("suspend and drop: %d %s", st, b)
	}
	if st, b := e.fw.OpDeleteTombstone(e.tid); st != http.StatusOK && st != http.StatusNoContent {
		e.t.Fatalf("delete tombstone: %d %s", st, b)
	}
	return e.fw.OpRecreate(e.tid)
}

// (o8): a drain that never authorized a suspend: no resume, no step-3 poll, and the state ends restored. The one drop-plan
// read is step 7's.
func TestBackOut_S5o8_NeverAuthorized(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	e.bind()
	res, err := e.backOut()
	e.requireRestored(res, err)
	if n := len(e.op.calls()); n != 0 {
		t.Fatalf("Resume called %d time(s), want 0", n)
	}
	if n := e.count("drop-plan"); n != 1 {
		t.Fatalf("%d drop-plan read(s), want exactly step 7's one", n)
	}
	if len(e.mutating()) != 0 || !e.tenantLive() {
		t.Fatalf("mutating requests %v, live %v", e.mutating(), e.tenantLive())
	}
	e.noUnguarded()
}

// (o8): an operator suspended the tenant meanwhile: step 7 reads suspended: true, and the back-out neither resumes it nor
// finishes.
func TestBackOut_S5o8_OperatorSuspended(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	e.bind()
	if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
		t.Fatalf("operator suspend: %d %s", st, b)
	}
	res, err := e.backOut()
	if !errors.Is(err, ErrBackOutSuspended) || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutSuspended", res, err)
	}
	e.requireRestoring()
	if n := len(e.op.calls()); n != 0 {
		t.Fatalf("Resume called %d time(s), want 0", n)
	}
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the back-out lifted a suspension it did not make")
	}
	e.noUnguarded()
}

// (o8) unbound, live: a drain that read no current preview sent nothing; step 7 takes any current reply.
func TestBackOut_S5o8_Unbound_Live(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	res, err := e.backOut()
	e.requireRestored(res, err)
	if res.Gone {
		t.Fatal("Gone set on a live tenant")
	}
	if e.count("drop-plan") != 1 || len(e.mutating()) != 0 {
		t.Fatalf("drop-plan reads %d, mutating %v", e.count("drop-plan"), e.mutating())
	}
	e.noUnguarded()
}

// (o8) unbound, replaced id: the id now names I2, live. It is restored and NEVER dropped, and the replacement gets no
// request but that one read.
func TestBackOut_S5o8_Unbound_Replaced(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	i2 := e.replaceTenant()
	res, err := e.backOut()
	e.requireRestored(res, err)
	if res.Outcome == "dropped" || res.Drop != (DropResult{}) {
		t.Fatalf("result = %+v", res)
	}
	if e.count("drop-plan") != 1 || e.count("keys-list") != 0 || len(e.mutating()) != 0 || len(e.op.calls()) != 0 {
		t.Fatalf("requests to the replacement: plan %d, keys %d, mutating %v, resumes %v", e.count("drop-plan"), e.count("keys-list"), e.mutating(), e.op.calls())
	}
	if got := e.fw.Tenant(e.tid); got.Incarnation != i2 || got.Suspended {
		t.Fatalf("the replacement changed: %+v", got)
	}
	e.noUnguarded()
}

// (o8) unbound, gone: a 404 is restored with Gone.
func TestBackOut_S5o8_Unbound_Gone(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		t.Fatalf("suspend and drop: %d %s", st, b)
	}
	res, err := e.backOut()
	e.requireRestored(res, err)
	if !res.Gone {
		t.Fatalf("result = %+v, want Gone", res)
	}
	if e.count("drop-plan") != 1 || len(e.mutating()) != 0 {
		t.Fatalf("drop-plan reads %d, mutating %v", e.count("drop-plan"), e.mutating())
	}
	e.noUnguarded()
}

// (o8) a BOUND record whose tenant is gone is dropped, not restored: the same read, the other record.
func TestBackOut_S5o8_Bound_GoneIsDropped(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	e.bind()
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		t.Fatalf("suspend and drop: %d %s", st, b)
	}
	res, err := e.backOut()
	e.requireDropped(res, err)
	if res.Drop != (DropResult{}) {
		t.Fatalf("Drop = %+v, want the zero value (LastDrop nil: the drop was not this drain's)", res.Drop)
	}
	e.noUnguarded()
}

// (s2): the drain is bound and authorized an unfenced suspend, the tenant is live, and every drop-plan reply is legacy (no
// `now`, `fence` or `incarnation`). Step 3's polls end ErrBackOutUnsupported{wait}, NEVER dropped; then step 3 is served
// current and step 7 is legacy: {final}; then everything is current and the second call ends restored with the schedule
// enabled.
func TestBackOut_S5s2_LegacyAfterBind(t *testing.T) {
	e := boNewEnv(t, fwOptions{PreS5d: true})
	refs := e.boSchedules(1, 0)
	e.opt.ClockOnly = true
	g, a := e.hold("suspend-drained", 1, e.opt)
	released := false
	defer func() {
		if !released {
			g.Release()
		}
	}()
	if rec := e.record(); !rec.SuspendAuthorized || !rec.Unfenced || rec.Fenced || rec.Incarnation != e.inc {
		t.Fatalf("record = %+v, want a bound, unfenced, suspend-authorized drain", rec)
	}
	e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = true })

	// Call 1: step 3 reads only legacy plans.
	res, err := e.backOut()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "wait" || len(u.Reports) != 3 || res.Outcome != "" {
		t.Fatalf("call 1 = %+v, %v; want ErrBackOutUnsupported{wait} with 3 reports", res, err)
	}
	for _, r := range u.Reports {
		if r.Detail != "legacy" {
			t.Fatalf("report %+v, want legacy", r)
		}
	}
	e.requireRestoring()
	if len(e.op.calls()) != 0 || !e.fw.Tenant(e.tid).Exists {
		t.Fatalf("resumes %v, tenant exists %v: a legacy plan must not read as dropped", e.op.calls(), e.fw.Tenant(e.tid).Exists)
	}

	// Call 2: step 3 current, step 4 served, restores sent, step 7 legacy.
	e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = false })
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		if n == 1 {
			released = true
			if err := e.release(g, a); !errors.Is(err, ErrDrainAbandoned) {
				t.Errorf("the held attempt returned %v, want ErrDrainAbandoned", err)
			}
			e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = true })
		}
		return forward(), nil
	}
	res, err = e.backOut()
	if !errors.As(err, &u) || u.Phase != "final" || len(u.Reports) != 3 || res.Outcome != "" {
		t.Fatalf("call 2 = %+v, %v; want ErrBackOutUnsupported{final} with 3 reports", res, err)
	}
	e.requireRestoring()
	if !e.allEnabled(refs) {
		t.Fatal("the schedule was not restored before step 7")
	}

	// Call 3: all current.
	e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = false })
	res, err = e.backOut()
	e.requireRestored(res, err)
	if !e.tenantLive() || !e.allEnabled(refs) {
		t.Fatalf("live %v, enabled %v", e.tenantLive(), e.allEnabled(refs))
	}
	e.noUnguarded()
}

// An undecodable 200 is neither a plan nor a refusal: it is unresolved, counted, and bounded like a legacy reply.
func TestBackOut_UndecodablePlanIsUnresolved(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	e.bind()
	e.fw.Script(fwMatch{Route: "drop-plan"}, fwReply{Status: http.StatusOK, Body: `<html>`, Times: -1})
	res, err := e.backOut()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "final" || len(u.Reports) != 3 || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutUnsupported{final} with 3 reports", res, err)
	}
	if u.Reports[0].Err == "" {
		t.Fatalf("report %+v carries no error text", u.Reports[0])
	}
	e.requireRestoring()
	e.noUnguarded()
}

// The gate's 501 and a 403 on drop-plan are not unresolved: they are the refusals DrainTenant makes, returned as they are.
func TestBackOut_DropPlan501And403(t *testing.T) {
	e := boNewEnv(t, fwOptions{NoProvisioner: true})
	e.bind()
	_, err := e.backOut()
	u := dtTestAsUnsupported(t, err)
	if u.GateRefusals != 1 || u.Phase != "final" || u.Incarnation != e.inc {
		t.Fatalf("unsupported = %+v, want GateRefusals 1, phase final, incarnation %d", u, e.inc)
	}
	e.requireRestoring()

	e2 := boNewEnv(t, fwOptions{DropPlan403: true})
	e2.bind()
	if _, err := e2.backOut(); !errors.Is(err, ErrDrainForbidden) {
		t.Fatalf("err = %v, want ErrDrainForbidden", err)
	}
	e2.requireRestoring()
	e.noUnguarded()
	e2.noUnguarded()
}

// Every refusal made before the flip leaves the record alone and sends nothing.
func TestBackOut_Options_RefusedBeforeFlip(t *testing.T) {
	cases := map[string]func(e *boEnv, o *BackOutOptions) (ctxNoDeadline, nilKS, nilBase bool){
		"empty DrainID":       func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { o.DrainID = ""; return false, false, false },
		"nil Flip":            func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { o.Flip = nil; return false, false, false },
		"nil AttemptsDone":    func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { o.AttemptsDone = nil; return false, false, false },
		"nil Resume":          func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { o.Resume = nil; return false, false, false },
		"nil Finish":          func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { o.Finish = nil; return false, false, false },
		"nil key store":       func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { return false, true, false },
		"nil base client":     func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { return false, false, true },
		"no context deadline": func(e *boEnv, o *BackOutOptions) (bool, bool, bool) { return true, false, false },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := boNewEnv(t, fwOptions{})
			opt := e.opts()
			noDeadline, nilKS, nilBase := mutate(e, &opt)
			ctx := context.Background()
			if !noDeadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 1e12)
				defer cancel()
			}
			var ks KeyStore = e.ks
			if nilKS {
				ks = nil
			}
			base := e.base
			if nilBase {
				base = nil
			}
			_, err := boBackOut(ctx, e.fw.Clock, e.tid, ks, base, opt)
			if !errors.Is(err, ErrInvalidDrainOptions) {
				t.Fatalf("err = %v, want ErrInvalidDrainOptions", err)
			}
			if e.flips != 0 || len(e.fw.Log()) != 0 || e.state() != "draining" {
				t.Fatalf("flips %d, requests %d, state %q: a refused call must touch nothing", e.flips, len(e.fw.Log()), e.state())
			}
		})
	}
}

// A Flip that returns a state a flip cannot return is refused with nothing sent: a broken Flip is not read as restoring.
func TestBackOut_Options_BrokenFlip(t *testing.T) {
	for _, state := range []string{"draining", "", "weird"} {
		e := boNewEnv(t, fwOptions{})
		opt := e.opts()
		opt.Flip = func(context.Context, string) (DrainRecord, error) { return DrainRecord{State: state}, nil }
		if _, err := e.backOutWith(opt); !errors.Is(err, ErrInvalidDrainOptions) {
			t.Fatalf("state %q: err = %v, want ErrInvalidDrainOptions", state, err)
		}
		if len(e.fw.Log()) != 0 || len(e.finished()) != 0 {
			t.Fatalf("state %q: requests %d, finishes %v", state, len(e.fw.Log()), e.finished())
		}
	}
}

// A record that names no incarnation cannot have authorized a suspend or saved a schedule: Checkpoint refuses both. A Flip
// that says otherwise is broken, and nothing is sent to a tenant with it.
func TestBackOut_Options_UnboundRecordThatAuthorized(t *testing.T) {
	at := time.Now()
	for name, rec := range map[string]DrainRecord{
		"suspend authorized": {SuspendAuthorized: true, Fenced: true},
		"unfenced":           {Unfenced: true},
		"fenced":             {Fenced: true},
		"authorized wait":    {AuthorizedWait: time.Minute},
		"last drop":          {LastDrop: &Authorization{NotAfter: at}},
		"saved":              {Saved: []ScheduleRef{{Kind: ScheduleKindCore, ID: "c"}}},
		"negative inc":       {Incarnation: -1},
	} {
		t.Run(name, func(t *testing.T) {
			e := boNewEnv(t, fwOptions{})
			rec.State = "restoring"
			opt := e.opts()
			opt.Flip = func(context.Context, string) (DrainRecord, error) { return rec, nil }
			if _, err := e.backOutWith(opt); !errors.Is(err, ErrInvalidDrainOptions) {
				t.Fatalf("err = %v, want ErrInvalidDrainOptions", err)
			}
			if len(e.fw.Log()) != 0 || len(e.op.calls()) != 0 {
				t.Fatalf("requests %d, resumes %v", len(e.fw.Log()), e.op.calls())
			}
		})
	}
}

// A record already restored or dropped returns that outcome, sends nothing and calls no Finish: the repeat of a finished
// back-out.
func TestBackOut_RepeatAfterFinish(t *testing.T) {
	for _, state := range []string{"restored", "dropped"} {
		e := boNewEnv(t, fwOptions{})
		e.bind()
		if err := e.rec.mem(e.opt.DrainID).Finish(context.Background(), e.opt.DrainID, state); err != nil {
			t.Fatal(err)
		}
		res, err := e.backOut()
		if err != nil || res.Outcome != state {
			t.Fatalf("%s: BackOutDrain = %+v, %v", state, res, err)
		}
		if len(e.fw.Log()) != 0 || len(e.finished()) != 0 || e.flips != 1 {
			t.Fatalf("%s: requests %d, finishes %v, flips %d", state, len(e.fw.Log()), e.finished(), e.flips)
		}
	}
}

// A Flip error is returned as it is, before anything is sent.
func TestBackOut_FlipErrorIsReturned(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	boom := errors.New("the app's store is down")
	opt := e.opts()
	opt.Flip = func(context.Context, string) (DrainRecord, error) { return DrainRecord{}, boom }
	if _, err := e.backOutWith(opt); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the Flip's error", err)
	}
	if len(e.fw.Log()) != 0 {
		t.Fatalf("%d request(s) after a failed flip", len(e.fw.Log()))
	}
}

// Finish is the app's write and its failure is the call's: the outcome is then not recorded, and a repeat can finish it.
func TestBackOut_FinishFailureIsReturned(t *testing.T) {
	boom := errors.New("the app's store is down")
	t.Run("restored", func(t *testing.T) {
		e := boNewEnv(t, fwOptions{})
		e.bind()
		opt := e.opts()
		opt.Finish = func(context.Context, string, string) error { return boom }
		if res, err := e.backOutWith(opt); !errors.Is(err, boom) || res.Outcome != "" {
			t.Fatalf("BackOutDrain = %+v, %v; want the Finish error and no outcome", res, err)
		}
		if e.state() != "restoring" {
			t.Fatalf("state %q, want restoring", e.state())
		}
	})
	t.Run("dropped", func(t *testing.T) {
		e := boNewEnv(t, fwOptions{})
		e.bind()
		if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
			t.Fatalf("suspend and drop: %d %s", st, b)
		}
		opt := e.opts()
		opt.Finish = func(context.Context, string, string) error { return boom }
		if res, err := e.backOutWith(opt); !errors.Is(err, boom) || res.Outcome != "" {
			t.Fatalf("BackOutDrain = %+v, %v; want the Finish error and no outcome", res, err)
		}
		if e.state() != "restoring" {
			t.Fatalf("state %q, want restoring", e.state())
		}
	})
}

// step 3 reads a 404 on an unbound record: that reply carries no clock. BackOutDrain refuses such a record before step 3, so
// this drives wait directly: the reply is unresolved and bounded, never a nil dereference.
func TestBackOut_S5o8_WaitReadWithNoClockIsUnresolved(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		t.Fatalf("drop = %d %s", st, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	opt := e.opts().withDefaults()
	b := &boRun{ctx: ctx, clk: e.fw.Clock, id: e.tid, ks: e.ks, base: e.base, opt: opt, rec: DrainRecord{State: "restoring", Unfenced: true}}
	_, err := b.wait()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "wait" || len(u.Reports) != opt.UnresolvedReports {
		t.Fatalf("wait = %v, want ErrBackOutUnsupported{wait} with %d reports", err, opt.UnresolvedReports)
	}
}
