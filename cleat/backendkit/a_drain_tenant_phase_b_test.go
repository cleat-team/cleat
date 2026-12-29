package backendkit

import (
	"context"
	"errors"
	"testing"
	"time"
)

// (d): after the suspend, drop-plan counts a visible terminating run that never settles.
func TestDrainTenant_S5d_SuspendedVisibleTerminatingBlocked(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.Clock.SetBound(10 * time.Minute) // a stall rule that never fires reads errFakeClockBound, not a hang
	// Hold the read that follows the suspend (the 4th: preview, round 2, round 3's poll, then this) and add a run to it.
	g := e.fw.Gate(fwMatch{Route: "drop-plan", Nth: 4})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the gated read is not the one after the suspend")
	}
	e.fw.InsertRun(e.tid, fwRunSpec{Status: "terminating", OwesDefers: true})
	g.Release()
	b := dtTestAsBlocked(t, wait())
	if b.Phase != "suspended" || b.Unsettled != 1 || b.Visible != 1 || b.Incarnation != e.inc {
		t.Fatalf("blocked = %+v, want suspended, unsettled 1, visible 1, incarnation %d", b, e.inc)
	}
	suspend := e.firstSeq("suspend-drained")
	if n := e.after("cancel-guarded", suspend); n != 0 {
		t.Fatalf("%d cancels after the suspend", n)
	}
	if e.fw.Count("delete-tenant", fwOriginHelper) != 0 {
		t.Fatal("a DELETE was sent")
	}
	e.noUnguarded()
}

// (p): the suspend never lands while a run is unsettled: a second attempt's suspend is refused while this one's cancel
// is held.
func TestDrainTenant_S5p_SuspendRefusedWhileCancelHeld(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	g := e.fw.Gate(fwMatch{Route: "cancel-guarded", Nth: 1})
	e.onTick(func(int) {
		if s, _ := e.fw.Run(run); e.fw.Tenant(e.tid).Suspended && (s.Status == "running" || s.Status == "terminating") {
			t.Errorf("suspended while the run is %s", s.Status)
		}
	})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	plan := e.fw.plan(e.tid)
	fence, _ := plan.Obj["fence"].(float64)
	body := e.fw.drainedBody(time.Minute, int64(fence), e.inc)
	r := e.fw.suspendDrained(e.fw.HelperProvisionKey(), e.tid, body)
	if r.Status != 409 || r.str("detail") != "unsettled_runs" {
		t.Fatalf("B's suspend: %d %s, want 409 unsettled_runs", r.Status, r.Raw)
	}
	g.Release()
	if err := wait(); err != nil {
		t.Fatalf("DrainTenant: %v", err)
	}
	if s, _ := e.fw.Run(run); !s.DefersRan {
		t.Fatalf("run %+v: its defers did not run", s)
	}
	e.noUnguarded()
}

// (q): the default authorizes only with a fence.
func TestDrainTenant_S5q_DefaultFailsClosed(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PreS5d: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.NoFence < 1 {
		t.Fatalf("unsupported = %+v, want NoFence > 0", u)
	}
	if len(e.rec.writes()) != 0 {
		t.Fatalf("authorizing/other writes %v, want none", e.rec.writes())
	}
	if e.count("suspend-drained") != 0 {
		t.Fatal("a suspend-drained was sent")
	}
	e.noUnguarded()
}

func TestDrainTenant_S5q_ClockOnlyAuthorizesUnfenced(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PreS5d: true})
	e.opt.ClockOnly = true
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	rec := e.rec.mem(e.opt.DrainID).snapshot()
	if !rec.Unfenced || rec.Fenced || !rec.SuspendAuthorized {
		t.Fatalf("record = %+v, want Unfenced, not Fenced, SuspendAuthorized", rec)
	}
	if want := 2*time.Minute + 2*30*time.Second; rec.AuthorizedWait != want {
		t.Fatalf("AuthorizedWait = %v, want %v", rec.AuthorizedWait, want)
	}
	e.noUnguarded()
}

// A fenced plan is sent with its fence even under ClockOnly.
func TestDrainTenant_S5q_FencedPlanSendsFenceUnderClockOnly(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.opt.ClockOnly = true
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	rec := e.rec.mem(e.opt.DrainID).snapshot()
	if !rec.Fenced || rec.Unfenced {
		t.Fatalf("record = %+v, want Fenced and not Unfenced", rec)
	}
	e.noUnguarded()
}

// (f2): an older worker's allow-list refuses the drained route.
func TestDrainTenant_S5f2_GateRefusalOnSuspendDrained(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{Gate403: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.GateRefusals < 1 {
		t.Fatalf("unsupported = %+v, want GateRefusals > 0", u)
	}
	if n := e.count("suspend-drained"); n < 2 {
		t.Fatalf("%d suspend-drained sends, want one resent each round", n)
	}
	if e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the tenant was suspended")
	}
	e.noUnguarded()
}

func TestDrainTenant_S5f2_Other403BodyIsForbidden(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.Script(fwMatch{Route: "suspend-drained"}, fwReply{Status: 403, Body: map[string]any{"error": "no"}, Times: -1})
	if err := e.runDefault(); !errors.Is(err, ErrDrainForbidden) {
		t.Fatalf("err = %v, want ErrDrainForbidden", err)
	}
	if n := e.count("suspend-drained"); n != 1 {
		t.Fatalf("%d suspend-drained sends, want 1", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5f2_DropPlan403IsForbidden(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{DropPlan403: true})
	if err := e.runDefault(); !errors.Is(err, ErrDrainForbidden) {
		t.Fatalf("err = %v, want ErrDrainForbidden", err)
	}
	if last := e.fw.Log()[len(e.fw.Log())-1]; last.Route != "drop-plan" {
		t.Fatalf("the log ends with %s, want the drop-plan read", last.Route)
	}
	e.noUnguarded()
}

// A provisioner-gate 501 on the preview ends the call at once; one mid-drain is counted and the drain goes on.
func TestDrainTenant_S5f2_PreviewDropPlan501Stops(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{NoProvisioner: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.GateRefusals != 1 {
		t.Fatalf("GateRefusals = %d, want 1", u.GateRefusals)
	}
	if len(e.mutating()) != 0 {
		t.Fatalf("mutating requests %v", e.mutating())
	}
	e.noUnguarded()
}

func TestDrainTenant_S5f2_MidDrainDropPlan501IsCounted(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.FailNth(fwMatch{Route: "drop-plan", Nth: 3}, 501, map[string]any{"error": "not available"})
	if err := e.runDefault(); err != nil {
		t.Fatalf("a single mid-drain 501 ended the drain: %v", err)
	}
	e.noUnguarded()
}

// A persistent mid-drain 501 reaches a verdict (the stall timer runs through a round that read no count) and sends
// nothing after the first one.
func TestDrainTenant_S5f2_PersistentMidDrain501ReachesAVerdict(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.Clock.SetBound(10 * time.Minute)
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true, SettleAfter: fwNever})
	e.onTick(func(n int) {
		if n == 2 {
			e.fw.Set(func(o *fwOptions) { o.NoProvisioner = true })
		}
	})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.GateRefusals < 1 {
		t.Fatalf("unsupported = %+v, want GateRefusals > 0", u)
	}
	first501 := 0
	for _, r := range e.arrivals("drop-plan") {
		if r.Status == 501 {
			first501 = r.Seq
			break
		}
	}
	if first501 == 0 {
		t.Fatal("no 501 was ever answered")
	}
	for _, r := range e.mutating() {
		if r.Seq > first501 {
			t.Errorf("%s sent after the first 501", r.Route)
		}
	}
	e.noUnguarded()
}

// (s1): an incarnation that is not a positive integer is a legacy reply.
func TestDrainTenant_S5s1_BadIncarnationIsLegacy(t *testing.T) {
	for name, inc := range map[string]any{"zero": 0, "negative": -1, "string": "x"} {
		t.Run(name, func(t *testing.T) {
			e := dtTestNewEnv(t, fwOptions{})
			body := e.planBody(0, 0)
			body["incarnation"] = inc
			e.fw.Script(fwMatch{Route: "drop-plan"}, fwReply{Status: 200, Body: body, Times: -1})
			u := dtTestAsUnsupported(t, e.runDefault())
			if u.LegacyPlans < 1 || u.Incarnation != 0 {
				t.Fatalf("unsupported = %+v, want LegacyPlans > 0 and nothing bound", u)
			}
			if got := e.rec.mem(e.opt.DrainID).snapshot().Incarnation; got != 0 {
				t.Fatalf("the record is bound to %d", got)
			}
			if len(e.mutating()) != 0 {
				t.Fatalf("mutating requests %v", e.mutating())
			}
			e.noUnguarded()
		})
	}
}
