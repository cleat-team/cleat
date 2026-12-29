package backendkit

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// S5 (a): phase A cancels each visible run once, never one already terminating, and suspends only after a poll reads 0.
func TestDrainTenant_S5a_PhaseACancelsOnceThenSuspends(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	r1 := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	r2 := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant: %v", err)
	}
	cancels := e.arrivals("cancel-guarded")
	if len(cancels) != 2 {
		t.Fatalf("%d cancel-guarded sends, want 2 (one per run, none for a terminating one)", len(cancels))
	}
	for _, id := range []string{r1, r2} {
		snap, _ := e.fw.Run(id)
		if snap.Status != "cancelled" || !snap.DefersRan {
			t.Errorf("run %s = %+v, want cancelled with its defers run", id, snap)
		}
	}
	if !e.fw.Tenant(e.tid).Suspended {
		t.Error("the tenant is not suspended")
	}
	suspends := e.arrivals("suspend-drained")
	if len(suspends) != 1 || suspends[0].Seq < cancels[len(cancels)-1].Seq {
		t.Fatalf("suspend-drained arrivals %+v, want exactly one after the last cancel", suspends)
	}
	polls := 0
	for _, p := range e.arrivals("drop-plan") {
		if p.Seq > cancels[len(cancels)-1].Seq && p.Seq < suspends[0].Seq {
			polls++
		}
	}
	if polls == 0 {
		t.Error("no drop-plan read between the last cancel and the suspend")
	}
	e.noUnguarded()
}

func TestDrainTenant_S5a_LockUnavailableStops(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{LockUnavailable: true})
	e.fw.InsertRun(e.tid, fwRunSpec{})
	e.fw.InsertRun(e.tid, fwRunSpec{})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable != 1 {
		t.Fatalf("LockUnavailable = %d, want 1", u.LockUnavailable)
	}
	cancels := e.arrivals("cancel-guarded")
	if len(cancels) != 1 {
		t.Fatalf("%d cancels, want exactly 1", len(cancels))
	}
	if n := e.fw.Log()[len(e.fw.Log())-1]; n.Seq != cancels[0].Seq {
		t.Fatalf("a request (%s) followed the refused cancel", n.Route)
	}
	e.noUnguarded()
}

// (b): a run listed `running` enters its defer phase before the cancel arrives.
func TestDrainTenant_S5b_ListThenMoveRace(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true, SettleAfter: 6})
	g := e.fw.Gate(fwMatch{Route: "cancel-guarded", Nth: 1})
	var markerLost []string
	e.onTick(func(int) {
		s, _ := e.fw.Run(run)
		if s.Status == "terminating" && s.PendingTerminal == "" {
			markerLost = append(markerLost, s.Status)
		}
	})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	e.fw.OpEnterDeferPhase(run)
	g.Release()
	if err := wait(); err != nil {
		t.Fatalf("DrainTenant: %v", err)
	}
	if len(markerLost) != 0 {
		t.Fatalf("the owed-phase marker was cleared %d time(s)", len(markerLost))
	}
	s, _ := e.fw.Run(run)
	if s.Status != "cancelled" || !s.DefersRan || s.PollsSinceMark < 6 {
		t.Fatalf("run = %+v, want cancelled with its defers run after at least 6 polls", s)
	}
	if n := e.fw.Count("cancel", fwOriginHelper); n != 0 {
		t.Fatalf("%d unguarded /cancel", n)
	}
	e.noUnguarded()
}

// (c): the cancel applied and its reply was lost.
func TestDrainTenant_S5c_AmbiguousCancelReply(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.DropReply(fwMatch{Route: "cancel-guarded", Nth: 1})
	claimed := false
	e.onTick(func(int) {
		// The dropped reply's cancel marked the run; a worker then claims its defer segment, so the next listing shows it
		// `running` again and the helper resends.
		if !claimed && e.count("cancel-guarded") == 1 {
			claimed = true
			e.fw.OpClaimDeferSegment(run)
		}
	})
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant: %v", err)
	}
	cancels := e.arrivals("cancel-guarded")
	if len(cancels) < 2 {
		t.Fatalf("%d cancels, want the send and its resend", len(cancels))
	}
	for _, c := range cancels[1:] {
		if c.Status != 409 || !c.Guarded {
			t.Fatalf("a resend got %d (guarded %v), want guarded 409 defer_phase_in_progress", c.Status, c.Guarded)
		}
	}
	s, _ := e.fw.Run(run)
	if s.Status != "cancelled" || !s.DefersRan {
		t.Fatalf("run = %+v, want cancelled with its defers run", s)
	}
	e.noUnguarded()
}

// (e): an internal run that owes defers: no listing shows it, drop-plan counts it.
func TestDrainTenant_S5e_InternalRunBlocked(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run := e.fw.InsertRun(e.tid, fwRunSpec{Internal: true, OwesDefers: true})
	err := e.runDefault()
	b := dtTestAsBlocked(t, err)
	if b.Phase != "live" || b.Visible != 0 || b.Internal != 1 || b.Unsettled != 1 {
		t.Fatalf("blocked = %+v, want live, visible 0, internal 1, unsettled 1", b)
	}
	if got := e.elapsed(); got < e.opt.StallAfter || got > e.opt.StallAfter+2*dtPollInterval {
		t.Fatalf("fired after %v, want ~%v: not sooner, not much later", got, e.opt.StallAfter)
	}
	if e.count("suspend-drained") != 0 {
		t.Fatal("a suspend was sent")
	}
	// The operator force-fails it; a re-run with the same DrainID reaches the suspend.
	e.fw.OpForceFail(run)
	if err := e.runDefault(); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("not suspended after the re-run")
	}
	e.noUnguarded()
}

func TestDrainTenant_S5e_InternalSettlesEarly(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run := e.fw.InsertRun(e.tid, fwRunSpec{Internal: true, OwesDefers: true})
	e.onTick(func(n int) {
		if n == 4 {
			e.fw.OpForceFail(run)
		}
	})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	e.noUnguarded()
}

// (e) under a worker without S5d: the internal run's wait is a fleet that cannot fence, not a stuck run.
func TestDrainTenant_S5e_PreS5dStallIsNoFence(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PreS5d: true})
	e.fw.InsertRun(e.tid, fwRunSpec{Internal: true, OwesDefers: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.NoFence < 1 || u.Unguarded != 0 {
		t.Fatalf("unsupported = %+v, want NoFence >= 1 only", u)
	}
	e.noUnguarded()
}

// (f): every worker is an old worker: every cancel comes back unguarded and changes nothing.
func TestDrainTenant_S5f_OldWorkerUnsupported(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{OldWorker: true})
	run := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.Unguarded < 1 {
		t.Fatalf("Unguarded = %d, want >= 1", u.Unguarded)
	}
	if s, _ := e.fw.Run(run); s.Status != "running" || s.PendingTerminal != "" {
		t.Fatalf("run = %+v, an old worker's reply changed something", s)
	}
	e.noUnguarded()
}

// (f)'s (e) variant: no cancel was sent in the last round, so the verdict is Blocked, never Unsupported.
func TestDrainTenant_S5f_EVariantIsBlocked(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{OldWorker: true})
	e.fw.InsertRun(e.tid, fwRunSpec{Internal: true, OwesDefers: true})
	err := e.runDefault()
	dtTestAsBlocked(t, err)
	var u *ErrDrainUnsupported
	if errors.As(err, &u) {
		t.Fatalf("err = %v, an unsupported verdict where no cancel was sent", err)
	}
	if n := e.count("cancel-guarded"); n != 0 {
		t.Fatalf("%d cancels", n)
	}
	e.noUnguarded()
}

// (j): old and new workers alternate: old replies change nothing, the helper resends, every run settles with defers.
func TestDrainTenant_S5j_MixedWorkers(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{Mixed: true})
	var runs []string
	for i := 0; i < 4; i++ {
		runs = append(runs, e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true}))
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	for _, id := range runs {
		if s, _ := e.fw.Run(id); s.Status != "cancelled" || !s.DefersRan {
			t.Errorf("run %s = %+v, want cancelled with defers run", id, s)
		}
	}
	if n := e.fw.Count("cancel", fwOriginHelper); n != 0 {
		t.Fatalf("%d unguarded /cancel", n)
	}
	e.noUnguarded()
}

// (k): an unknown source starts a run every round.
func TestDrainTenant_S5k_UnknownSourceNewRuns(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.StartRunEveryRound(e.tid)
	b := dtTestAsBlocked(t, e.runDefault())
	if b.Phase != "live" || b.NewRuns < 1 {
		t.Fatalf("blocked = %+v, want live with NewRuns > 0", b)
	}
	if e.count("suspend-drained") != 0 {
		t.Fatal("a suspend was sent")
	}
	e.noUnguarded()
}

// (l): 250 runs at a page cap of 100.
func TestDrainTenant_S5l_Paging250AtCap100(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{PageCap: 100})
	for i := 0; i < 250; i++ {
		e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true, SettleAfter: fwNever})
	}
	b := dtTestAsBlocked(t, e.runDefault())
	if b.Visible != 250 || len(b.Runs) != 100 {
		t.Fatalf("Visible = %d, len(Runs) = %d, want 250 and 100", b.Visible, len(b.Runs))
	}
	cancels := e.arrivals("cancel-guarded")
	if len(cancels) != 250 {
		t.Fatalf("%d cancels, want 250 (all in one round, none repeated)", len(cancels))
	}
	// One round: no drop-plan poll falls between the first cancel and the last.
	for _, p := range e.arrivals("drop-plan") {
		if p.Seq > cancels[0].Seq && p.Seq < cancels[len(cancels)-1].Seq {
			t.Fatalf("a drop-plan read (Seq %d) between the first and last cancel: the 250 were not cancelled in one round", p.Seq)
		}
	}
	e.noUnguarded()
}

// (p2): the tenant is suspended outside the drain while a cancel is held.
func TestDrainTenant_S5p2_OutOfDrainSuspendThenTenantSuspended(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	g := e.fw.Gate(fwMatch{Route: "cancel-guarded", Nth: 1})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	e.fw.OpSuspend(e.tid)
	g.Release()
	b := dtTestAsBlocked(t, wait())
	if b.Phase != "suspended" {
		t.Fatalf("blocked = %+v, want phase suspended", b)
	}
	if n := e.count("cancel-guarded"); n != 1 {
		t.Fatalf("%d cancels, want 1: none after the 409 tenant_suspended", n)
	}
	for _, c := range e.rec.writes() {
		if c.Auth != nil {
			t.Errorf("an authorizing Checkpoint %+v on the transition", c)
		}
	}
	e.noUnguarded()
}

// (p3): another attempt's held suspend commits, then a run starts; this attempt's cancel meets the suspended tenant.
func TestDrainTenant_S5p3_LateSuspendThenNewRun(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	r1 := e.fw.InsertRun(e.tid, fwRunSpec{})
	r1b := e.fw.InsertRun(e.tid, fwRunSpec{})
	g := e.fw.Gate(fwMatch{Route: "cancel-guarded", Nth: 1})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	// Attempt B: its count reads 0 (the run settled another way), and its suspend commits before A's cancel applies.
	e.fw.OpForceFail(r1)
	e.fw.OpForceFail(r1b)
	plan := e.fw.plan(e.tid)
	fence := int64(0)
	if f, ok := plan.Obj["fence"].(float64); ok {
		fence = int64(f)
	}
	body := e.fw.drainedBody(time.Minute, fence, e.inc)
	if r := e.fw.suspendDrained(e.fw.HelperProvisionKey(), e.tid, body); r.Status != 200 {
		t.Fatalf("B's suspend: %d %s", r.Status, r.Raw)
	}
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	g.Release()
	b := dtTestAsBlocked(t, wait())
	if b.Phase != "suspended" || b.Unsettled != 1 {
		t.Fatalf("blocked = %+v, want suspended with 1 unsettled", b)
	}
	cancels := e.arrivals("cancel-guarded")
	if len(cancels) != 1 || cancels[0].Status != 409 {
		t.Fatalf("cancels %+v, want exactly one, answered 409 tenant_suspended", cancels)
	}
	for _, c := range e.rec.writes() {
		if c.Auth != nil && c.FwSeq >= cancels[0].Seq {
			t.Errorf("an authorizing Checkpoint %+v after the 409", c)
		}
	}
	e.noUnguarded()
}

// dtThreeRunsGuardedMoved sets three runs and a guarded 409 incarnation_moved on the first cancel.
func dtTestThreeRuns(e *dtTestEnv) {
	for i := 0; i < 3; i++ {
		e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	}
}

// (p4): the refusal names another incarnation: the batch stops, one drop-plan read decides.
func TestDrainTenant_S5p4_CancelRefusedIncarnationMoved(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestThreeRuns(e)
	e.scriptGuarded("cancel-guarded", 1, 409, "incarnation_moved")
	// The resolver's read is the third drop-plan read: the preview, round 2's poll, then it.
	e.fw.Script(fwMatch{Route: "drop-plan", Nth: 3}, fwReply{Status: 200, Body: e.planBody(e.inc+1, 3)})
	err := e.runDefault()
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v, want ErrTenantReplaced", err)
	}
	if n := e.count("cancel-guarded"); n != 1 {
		t.Fatalf("%d cancels, want 1 (the batch stops)", n)
	}
	var body struct {
		Incarnation int64 `json:"incarnation"`
	}
	if err := json.Unmarshal(e.arrivals("cancel-guarded")[0].Body, &body); err != nil || body.Incarnation != e.inc {
		t.Fatalf("cancel-guarded body %q (%v), want \"incarnation\": %d", e.arrivals("cancel-guarded")[0].Body, err, e.inc)
	}
	if n := e.count("drop-plan"); n != 3 {
		t.Fatalf("%d drop-plan reads, want 3 (one extra)", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5p4_Variant404(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestThreeRuns(e)
	e.scriptGuarded("cancel-guarded", 1, 409, "incarnation_moved")
	e.fw.Script(fwMatch{Route: "drop-plan", Nth: 3}, fwReply{Status: 404, Body: map[string]any{"error": "not found"}})
	if err := e.runDefault(); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("err = %v, want ErrTenantNotFound", err)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5p4_VariantSameIncarnation(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestThreeRuns(e)
	e.scriptGuarded("cancel-guarded", 1, 409, "incarnation_moved")
	if err := e.runDefault(); !errors.Is(err, ErrIncarnationConflict) {
		t.Fatalf("err = %v, want ErrIncarnationConflict", err)
	}
	if n := e.count("cancel-guarded"); n != 1 {
		t.Fatalf("%d cancels, want 1", n)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5p4_VariantUnauthenticated(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestThreeRuns(e)
	e.scriptGuarded("cancel-guarded", 1, 403, "incarnation_unauthenticated")
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LegacyPlans != 1 {
		t.Fatalf("LegacyPlans = %d, want 1", u.LegacyPlans)
	}
	if n := e.count("drop-plan"); n != 2 {
		t.Fatalf("%d drop-plan reads, want 2 (no read after an unauthenticated refusal)", n)
	}
	if n := e.count("cancel-guarded"); n != 1 {
		t.Fatalf("%d cancels, want 1", n)
	}
	e.noUnguarded()
}
