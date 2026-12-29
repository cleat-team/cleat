package backendkit

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// dtTestDieAfterSuspend is case (n)'s set-up: phase A reaches 0 and the suspend is sent; a run the fake then reports holds
// a lease whose worker died. The tenant has one schedule, so the saved set is not empty. It returns the run and the
// drain's error.
func dtTestDieAfterSuspend(t *testing.T, e *dtTestEnv) (string, error) {
	t.Helper()
	e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "kept", Enabled: true})
	// The read after the suspend: preview, three schedule/live polls (round 2 disables, round 3 admits, round 4 reads 0),
	// then this one.
	g := e.fw.Gate(fwMatch{Route: "drop-plan", Nth: 5})
	wait := dtTestGo(t, func(ctx context.Context) error { return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt) })
	e.fw.WaitArrived(g)
	if !e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the gated read is not the one after the suspend")
	}
	run := e.fw.InsertRun(e.tid, fwRunSpec{Status: "running", AssignedTo: "dead-worker", HeartbeatAt: e.fw.DB.Now().Add(-10 * time.Minute)})
	g.Release()
	return run, wait()
}

func dtTestSavedSet(e *dtTestEnv) []ScheduleRef { return e.record().Saved }

// (n): a worker dies holding a run after the suspend; the operator resumes with the error's incarnation; a re-run with
// the same DrainID reaches step 4 with the saved set unchanged.
func TestDrainTenant_S5n_WorkerDiesAfterSuspend(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	run, err := dtTestDieAfterSuspend(t, e)
	b := dtTestAsBlocked(t, err)
	if b.Phase != "suspended" || b.Unsettled != 1 || b.Incarnation != e.inc {
		t.Fatalf("blocked = %+v, want suspended, unsettled 1, incarnation %d", b, e.inc)
	}
	cancelsBefore := e.count("cancel-guarded")
	saved0 := dtTestSavedSet(e)
	if len(saved0) != 1 {
		t.Fatalf("Saved = %v, want the one schedule", saved0)
	}
	if st, body := e.fw.OpResumeDrained(e.tid, b.Incarnation); st != 200 {
		t.Fatalf("resume-drained: %d %s", st, body)
	}
	saved1 := dtTestSavedSet(e)
	e.fw.Clock.Advance(e.fw.o.ReapEvery + time.Second) // the reaper ticks after the window
	if s, _ := e.fw.Run(run); s.Status != "ready" || s.AssignedTo != "" {
		t.Fatalf("run = %+v, want reaped to ready", s)
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if !e.fw.Tenant(e.tid).Suspended || e.count("cancel-guarded") <= cancelsBefore {
		t.Fatalf("re-run: suspended %v, cancels %d (was %d): it must cancel the reclaimed run and suspend", e.fw.Tenant(e.tid).Suspended, e.count("cancel-guarded"), cancelsBefore)
	}
	if saved2 := dtTestSavedSet(e); !reflect.DeepEqual(saved0, saved1) || !reflect.DeepEqual(saved1, saved2) {
		t.Fatalf("Saved differs: before %v, after the resume %v, after the re-run %v", saved0, saved1, saved2)
	}
	for _, c := range e.rec.calls() {
		if c.DrainID != e.opt.DrainID {
			t.Errorf("a Checkpoint call carried DrainID %q, want %q", c.DrainID, e.opt.DrainID)
		}
	}
	if n := len(e.rec.recs); n != 1 {
		t.Errorf("%d drain records, want 1", n)
	}
	e.noUnguarded()
}

// (n2): a worker whose own tenant this is reaps the lease while the tenant is suspended: the run reads ready, unclaimed.
func TestDrainTenant_S5n2_OwnTenantWorker(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.opt.StallAfter = 10 * time.Minute
	e.fw.OpStartOwnTenantWorker(e.tid)
	run, err := dtTestDieAfterSuspend(t, e)
	b := dtTestAsBlocked(t, err)
	if b.Phase != "suspended" || b.Unsettled != 1 {
		t.Fatalf("blocked = %+v", b)
	}
	if s, _ := e.fw.Run(run); s.Status != "ready" || s.AssignedTo != "" || !e.fw.Tenant(e.tid).Suspended {
		t.Fatalf("run = %+v, suspended %v, want ready unclaimed on a suspended tenant", s, e.fw.Tenant(e.tid).Suspended)
	}
	e.fw.OpForceFail(run) // rule 5
	if err := e.runDefault(); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	e.noUnguarded()
}

// (n3): no eligible reaper even after the resume.
func TestDrainTenant_S5n3_NotReclaimed(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{NoEligibleWorker: true})
	run, err := dtTestDieAfterSuspend(t, e)
	b := dtTestAsBlocked(t, err)
	saved0, calls0 := dtTestSavedSet(e), len(e.rec.calls())
	if st, body := e.fw.OpResumeDrained(e.tid, b.Incarnation); st != 200 {
		t.Fatalf("resume-drained: %d %s", st, body)
	}
	// The operator re-reads the row over 3 x (window + reaper interval) and finds the lease held.
	for i := 0; i < 3; i++ {
		e.fw.Clock.Advance(e.fw.o.ReclaimWindow + e.fw.o.ReapEvery)
	}
	if s, _ := e.fw.Run(run); s.Status != "running" || s.AssignedTo != "dead-worker" {
		t.Fatalf("run = %+v, want the lease still held (not-reclaimed)", s)
	}
	if rec := e.record(); rec.State != "draining" || !reflect.DeepEqual(rec.Saved, saved0) || len(e.rec.calls()) != calls0 {
		t.Fatalf("the record moved: %+v", rec)
	}
	e.fw.OpStartEligibleWorker()
	e.fw.Clock.Advance(e.fw.o.ReapEvery + time.Second)
	if s, _ := e.fw.Run(run); s.Status != "ready" {
		t.Fatalf("run = %+v, want reaped once an eligible worker runs", s)
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	e.noUnguarded()
}

// (n3) known-positive: an operator who skips a row with assigned_to set never gets the drain to step 4.
func TestDrainTenant_S5n3_KnownPositive_SkipAssigned(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{NoEligibleWorker: true})
	_, err := dtTestDieAfterSuspend(t, e)
	dtTestAsBlocked(t, err)
	e.fw.Clock.SetBound(e.elapsed() + 10*time.Minute)
	e.opt.StallAfter = time.Hour
	err = e.runDefault()
	if !errors.Is(err, errFakeClockBound) {
		t.Fatalf("err = %v, want errFakeClockBound: with the row skipped, step 4 is never reached", err)
	}
	e.noUnguarded()
}

// (n4): the id was dropped and recreated before the operator acted.
func dtTestReuseAfterBlocked(t *testing.T, e *dtTestEnv) (inc1, inc2 int64) {
	t.Helper()
	run, err := dtTestDieAfterSuspend(t, e)
	b := dtTestAsBlocked(t, err)
	e.fw.OpForceFail(run)
	if st, body := e.fw.OpSuspendAndDrop(e.tid); st != 200 {
		t.Fatalf("drop: %d %s", st, body)
	}
	e.fw.OpDeleteTombstone(e.tid)
	inc2 = e.fw.OpRecreate(e.tid)
	e.fw.OpSuspend(e.tid)
	return b.Incarnation, inc2
}

func TestDrainTenant_S5n4_ReuseBeforeOperator(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	i1, i2 := dtTestReuseAfterBlocked(t, e)
	st, body := e.fw.OpResumeDrained(e.tid, i1)
	if st != 409 {
		t.Fatalf("resume-drained with I1: %d %s, want 409 incarnation_moved", st, body)
	}
	if !e.fw.Tenant(e.tid).Suspended || e.fw.Tenant(e.tid).Incarnation != i2 {
		t.Fatalf("I2 was touched: %+v", e.fw.Tenant(e.tid))
	}
	e.noUnguarded()
}

func TestDrainTenant_S5n4_KnownPositive_LookupById(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	_, i2 := dtTestReuseAfterBlocked(t, e)
	if st, body := e.fw.OpResumeDrained(e.tid, i2); st != 200 {
		t.Fatalf("resume-drained with the id's current incarnation: %d %s", st, body)
	}
	if e.fw.Tenant(e.tid).Suspended {
		t.Fatal("I2 is still suspended: the operator who looks the incarnation up by id resumes the replacement")
	}
	e.noUnguarded()
}

// (n4) with the re-run: a helper re-run after the drop sees the replacement and refuses.
func TestDrainTenant_S5n4_RerunAfterReuseIsReplaced(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestReuseAfterBlocked(t, e)
	e.fw.MintTenantKey(e.tid, e.ks) // an I2 key, so the key check does not stop first
	err := e.runDefault()
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v, want ErrTenantReplaced", err)
	}
	e.noUnguarded()
}
