package backendkit

// The cases where the drain's drop is, or may be, on the wire when the back-out runs: (o7) an ambiguous drop-drained, (o7c) a
// delayed one, the back-out variants of S5's (o9) (a lost drop-drained reply, and a replaced id), and (o11)(a) end to end.
// The outcome "dropped" is not an error: the back-out records it with Finish("dropped") and returns the DropResult
// droppedResult gave, with no Resume of a tenant that no longer exists and no restore of schedules that went with it.

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// boDrained is the setup every drop case shares: one schedule, the drain run to suspended (fenced, or Unfenced on a worker with
// no fence under ClockOnly), and the next step's drop-drained request authorized and held.
func boDrained(t *testing.T, unfenced bool) (*boEnv, []ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{PreS5d: unfenced})
	e.opt.ClockOnly = unfenced
	refs := e.boSchedules(1, 0)
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant = %v, want ready", err)
	}
	return e, refs
}

// boHoldDrop holds the drop. The record then holds a LastDrop.
func boHoldDrop(t *testing.T, e *boEnv) (*fwGate, *boAttempt) {
	t.Helper()
	g, a := e.holdDrop(e.opt)
	t.Cleanup(g.Release)
	if rec := e.record(); rec.LastDrop == nil || rec.LastDrop.Route != drainRouteDrop {
		t.Fatalf("record = %+v, want a recorded drop-drained authorization", rec)
	}
	return g, a
}

// boLoseDropReply commits the drop and loses its reply: the attempt dies at the resend, as one past its AttemptTimeout does.
func boLoseDropReply(t *testing.T, e *boEnv) {
	t.Helper()
	e.fw.DropReply(fwMatch{Route: "drop-drained"})
	a := e.dropAttempt(boDiesOnSleep{e.fw.Clock}, e.opt)
	if err := a.wait(t, e.fw); err == nil {
		t.Fatal("the attempt returned nil, want the lost reply's error")
	}
	if e.fw.Tenant(e.tid).Exists {
		t.Fatal("the drop did not commit")
	}
	if n := e.authorizingDrops(); n != 1 {
		t.Fatalf("%d authorizing drop Checkpoint(s), want exactly 1", n)
	}
}

// authorizingDrops counts the record's Checkpoint calls that authorized a drop.
func (e *boEnv) authorizingDrops() int {
	n := 0
	for _, c := range e.rec.calls() {
		if c.Auth != nil && c.Auth.Route == drainRouteDrop {
			n++
		}
	}
	return n
}

// restoreRequests counts the schedule enables the helper sent.
func (e *boEnv) restoreRequests() int {
	n := 0
	for _, r := range e.disables() {
		if boJSONField(r.Body, "enabled") == "true" {
			n++
		}
	}
	return n
}

// requireDroppedWithHeads asserts the dropped outcome carries the tombstone's heads, as droppedResult's resend returns them.
func requireDroppedWithHeads(t *testing.T, res BackOutResult, want *AuditHeads) {
	t.Helper()
	if res.Outcome != "dropped" || !res.Drop.AlreadyDropped || res.Drop.Heads == nil || res.Drop.Replaced {
		t.Fatalf("result = %+v, want dropped, already_dropped, with the heads", res)
	}
	if want != nil && !reflect.DeepEqual(res.Drop.Heads, want) {
		t.Fatalf("heads = %+v, want the tombstone's %+v", res.Drop.Heads, want)
	}
}

// (o7) variant a: the drop commits and the back-out finds it. Unfenced: the gate opens during step 3's wait, and the next
// step-3 poll reads 404; droppedResult resends LastDrop once, gets 200 already_dropped, and the outcome is dropped WITH the
// heads. No resume request is made, restored is never written, and no restore request is sent. Fenced (no step 3): the gate
// opens before step 4, resume-drained reports the guarded 404, and the same droppedResult returns the same DropResult.
func TestBackOut_S5o7_A(t *testing.T) {
	for _, mode := range []string{"Unfenced", "Fenced"} {
		t.Run(mode, func(t *testing.T) {
			e, _ := boDrained(t, mode == "Unfenced")
			g, a := boHoldDrop(t, e)
			var done boFlag
			e.boTickGuard(done.open)
			if mode == "Unfenced" {
				n := 0
				e.fw.Clock.OnTick(func(time.Time) {
					if n++; n == 3 {
						e.release(g, a)
						done.set()
					}
				})
			} else {
				e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
					e.release(g, a)
					done.set()
					return forward(), nil
				}
			}
			res, err := e.backOut()
			e.requireDropped(res, err)
			if a.err != nil {
				t.Fatalf("the held drop returned %v, want nil: it committed", a.err)
			}
			requireDroppedWithHeads(t, res, a.drop.Heads)
			wantResumes := 1
			if mode == "Unfenced" {
				wantResumes = 0
			}
			if got := e.op.calls(); len(got) != wantResumes {
				t.Fatalf("Resume calls = %v, want %d", got, wantResumes)
			}
			if n := e.restoreRequests(); n != 0 {
				t.Fatalf("%d restore request(s) sent for a dropped tenant", n)
			}
			if mode == "Unfenced" {
				if p := e.fw.Arrivals(fwMatch{Route: "drop-plan"}); p[len(p)-1].Status != http.StatusNotFound {
					t.Fatalf("the last drop-plan read answered %d, want the 404 step 3 found", p[len(p)-1].Status)
				}
			}
			e.ticks(3)
			if e.state() != "dropped" {
				t.Fatalf("state %q, want dropped at every later tick", e.state())
			}
			e.noUnguarded()
		})
	}
}

// (o7) variant b: the gate opens after step 4's 200: the drop is refused with nothing written, the tenant is intact and live,
// and the state is restored. The reply is the order's for the fake's clock: Unfenced, past not_after, request_expired;
// Fenced, the clock inside it, fence_moved.
func TestBackOut_S5o7_B(t *testing.T) {
	for _, mode := range []string{"Unfenced", "Fenced"} {
		t.Run(mode, func(t *testing.T) {
			e, refs := boDrained(t, mode == "Unfenced")
			g, a := boHoldDrop(t, e)
			var done boFlag
			e.boTickGuard(done.open)
			e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
				rep := forward()
				e.release(g, a)
				done.set()
				return rep, nil
			}
			res, err := e.backOut()
			e.requireRestored(res, err)
			want := map[string]string{"Unfenced": "request_expired", "Fenced": "fence_moved"}[mode]
			e.requireDropRefused(1, want)
			if !e.fw.Tenant(e.tid).Exists || !e.allEnabled(refs) {
				t.Fatalf("tenant exists %v, schedules enabled %v: the refused drop must have written nothing", e.fw.Tenant(e.tid).Exists, e.allEnabled(refs))
			}
			e.settled(BackOutResult{Outcome: "restored"}, nil)
		})
	}
}

// (o7c) the delayed drop-drained: the app's drop-drained, authorized before the flip and held on a gate, is released after a
// later legitimate suspension (the fake's operator's plain /suspend once restored is written). Unfenced: 409 request_expired;
// Fenced: 409 fence_moved. The tenant survives.
func TestBackOut_S5o7c_DelayedDropAfterLaterSuspend(t *testing.T) {
	for _, mode := range []string{"Unfenced", "Fenced"} {
		t.Run(mode, func(t *testing.T) {
			e, _ := boDrained(t, mode == "Unfenced")
			g, a := boHoldDrop(t, e)
			e.boTickGuard(nil)
			res, err := e.backOut()
			e.requireRestored(res, err)
			if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
				t.Fatalf("operator suspend: %d %s", st, b)
			}
			e.release(g, a)
			want := map[string]string{"Unfenced": "request_expired", "Fenced": "fence_moved"}[mode]
			e.requireDropRefused(1, want)
			if got := e.fw.Tenant(e.tid); !got.Exists || got.Incarnation != e.inc || !got.Suspended {
				t.Fatalf("tenant = %+v: it must survive, suspended by the operator", got)
			}
			e.noUnguarded()
		})
	}
}

// (o9) variant back-out: the drop commits and its reply is lost; the flip comes after. The fenced record's step 4 reads
// resume-drained's guarded 404 and ends dropped, with the heads.
func TestBackOut_S5o9_BackOut(t *testing.T) {
	e, _ := boDrained(t, false)
	boLoseDropReply(t, e)
	res, err := e.backOut()
	e.requireDropped(res, err)
	requireDroppedWithHeads(t, res, nil)
	if got := e.op.calls(); len(got) != 1 || got[0] != e.inc {
		t.Fatalf("Resume calls = %v, want one with the record's incarnation", got)
	}
	if reps := e.op.reports(); !reps[0].Guarded || reps[0].Status != http.StatusNotFound {
		t.Fatalf("report = %+v, want the guarded 404", reps[0])
	}
	if e.authorizingDrops() != 1 || e.restoreRequests() != 0 {
		t.Fatalf("authorizing drops %d, restore requests %d", e.authorizingDrops(), e.restoreRequests())
	}
	e.noUnguarded()
}

// (o9) variant clock-only: the same, the fake without the fence and the record Unfenced; the back-out finds the drop in
// step 3's polls (404), not in step 4.
func TestBackOut_S5o9_ClockOnlyBackOut(t *testing.T) {
	e, _ := boDrained(t, true)
	boLoseDropReply(t, e)
	res, err := e.backOut()
	e.requireDropped(res, err)
	requireDroppedWithHeads(t, res, nil)
	if got := e.op.calls(); len(got) != 0 {
		t.Fatalf("Resume calls = %v, want none: step 3 found the drop", got)
	}
	if p := e.fw.Arrivals(fwMatch{Route: "drop-plan"}); p[len(p)-1].Status != http.StatusNotFound {
		t.Fatalf("the last drop-plan read answered %d, want 404", p[len(p)-1].Status)
	}
	if e.authorizingDrops() != 1 {
		t.Fatalf("%d authorizing drops, want 1", e.authorizingDrops())
	}
	e.noUnguarded()
}

// boReplaced is the (o9) *replaced* setup: the drop commits and its reply is lost, the fake's admin deletes the tombstone, and
// the same creator recreates the id (I2), which is then suspended. It returns I2 and the fake's request count at that point.
func boReplaced(t *testing.T, e *boEnv) (i2 int64, seq int) {
	t.Helper()
	boLoseDropReply(t, e)
	if st, b := e.fw.OpDeleteTombstone(e.tid); st != http.StatusOK && st != http.StatusNoContent {
		t.Fatalf("delete tombstone: %d %s", st, b)
	}
	i2 = e.fw.OpRecreate(e.tid)
	if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
		t.Fatalf("suspend I2: %d %s", st, b)
	}
	return i2, len(e.fw.Log())
}

// requireNoWriteToReplacement asserts the replacement was read and nothing else: no helper request after seq but drop-plan,
// and its flag and fence are as the setup left them.
func (e *boEnv) requireNoWriteToReplacement(seq int, i2 int64, fence int64, suspended bool) {
	e.t.Helper()
	for _, r := range e.fw.Log() {
		if r.Seq > seq && r.Origin == fwOriginHelper && r.Route != "drop-plan" {
			e.t.Fatalf("a helper request reached the replacement: %s %s", r.Method, r.Path)
		}
	}
	if got := e.fw.Tenant(e.tid); got.Incarnation != i2 || got.Suspended != suspended || got.Fence != fence {
		e.t.Fatalf("the replacement changed: %+v, want incarnation %d, suspended %v, fence %d", got, i2, suspended, fence)
	}
}

// (o9) variant replaced back-out, in fenced mode and ClockOnly: the drop commits, the reply is lost, the id is recreated. The
// back-out's step 4 (fenced: guarded 409 incarnation_moved, one read) or step 3's poll (ClockOnly: another incarnation) ends
// in droppedResult: outcome dropped, DropResult{Replaced: true}, and the new tenant's flag is unchanged.
func TestBackOut_S5o9_ReplacedBackOut(t *testing.T) {
	for _, mode := range []string{"Fenced", "ClockOnly"} {
		t.Run(mode, func(t *testing.T) {
			e, _ := boDrained(t, mode == "ClockOnly")
			i2, seq := boReplaced(t, e)
			fence := e.fw.Tenant(e.tid).Fence
			res, err := e.backOut()
			e.requireDropped(res, err)
			if !res.Drop.Replaced || res.Drop.Heads != nil {
				t.Fatalf("Drop = %+v, want Replaced with no heads", res.Drop)
			}
			e.ticks(3)
			e.requireNoWriteToReplacement(seq, i2, fence, true)
			wantResumes := 1
			if mode == "ClockOnly" {
				wantResumes = 0
			}
			if got := e.op.calls(); len(got) != wantResumes || (wantResumes == 1 && got[0] != e.inc) {
				t.Fatalf("Resume calls = %v, want %d carrying incarnation %d", got, wantResumes, e.inc)
			}
			if wantResumes == 1 {
				if reps := e.op.reports(); reps[0].Status != http.StatusConflict || reps[0].Detail != "incarnation_moved" {
					t.Fatalf("report = %+v, want the guarded 409 incarnation_moved", reps[0])
				}
			}
			e.noUnguarded()
		})
	}
}

// (o9) *replaced, old resume*: the same, fenced, with the fake's resume served by an older worker (no resume-drained: an
// unguarded 404, nothing written). Step 4 stays unresolved: ErrBackOutUnsupported{resume}, and the replacement's flag is
// true at every tick.
func TestBackOut_S5o9_ReplacedOldResume(t *testing.T) {
	e, _ := boDrained(t, false)
	i2, seq := boReplaced(t, e)
	fence := e.fw.Tenant(e.tid).Fence
	e.fw.Set(func(o *fwOptions) { o.OlderResume = true })
	e.fw.Clock.OnTick(func(time.Time) {
		if !e.fw.Tenant(e.tid).Suspended {
			t.Errorf("the replacement's flag was cleared")
		}
	})
	res, err := e.backOut()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "resume" || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutUnsupported{resume}", res, err)
	}
	e.requireRestoring()
	e.ticks(3)
	e.requireNoWriteToReplacement(seq, i2, fence, true)
	e.noUnguarded()
}

// (o9) *replaced, old resume*, known-positive: the fake modelling that older worker as executing a plain /resume by id (today's
// handler) turns the same setup red: the replacement's flag is cleared. That is the end state, and why the helper never
// names /resume. The plain resume is counted under the REQUESTING (operator) key's origin, so the helper's own count of
// unguarded writes stays 0.
func TestBackOut_S5o9_ReplacedOldResume_KnownPositive(t *testing.T) {
	e, _ := boDrained(t, false)
	boReplaced(t, e)
	e.fw.Set(func(o *fwOptions) { o.OlderResume, o.OlderResumeExecutesPlain = true, true })
	_, _ = e.backOut()
	if e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the known-positive did not clear the replacement's flag: the fake cannot see the write the leg guards against")
	}
	if n := e.fw.UnguardedWrites(fwOriginHelper); n != 0 {
		t.Fatalf("the helper sent %d unguarded write(s), want 0: the plain resume is the operator's", n)
	}
	if n := e.fw.UnguardedWrites(fwOriginOperator); n == 0 {
		t.Fatal("the plain resume was not counted under the operator's origin")
	}
}

// (o11)(a) end to end: T (I1) suspended before the drain, no unsettled run. DrainTenant makes the bind-only Checkpoint first,
// sends no cancel, schedule write or suspend, and returns ready; a NEW DropTenantDrained, holding only the DrainID and the
// record, sends drop-drained with I1 and its fence, and T is dropped.
func TestBackOut_S5o11a_EndToEnd(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
		t.Fatalf("suspend: %d %s", st, b)
	}
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant = %v, want ready", err)
	}
	if got := e.mutating(); len(got) != 0 {
		t.Fatalf("DrainTenant sent mutating requests %v on an already suspended tenant", got)
	}
	var bound bool
	for _, c := range e.rec.calls() {
		if c.Inc == e.inc && len(c.Add) == 0 && len(c.Settle) == 0 && c.Auth == nil {
			bound = true
		}
		if c.Auth != nil {
			t.Fatalf("an authorizing Checkpoint %+v on an already suspended tenant", c)
		}
	}
	if !bound || e.record().Incarnation != e.inc {
		t.Fatalf("record = %+v, bound-only call seen %v: step 0 must bind", e.record(), bound)
	}
	ctx, cancel := fwWaitContext(t)
	defer cancel()
	dr, err := ddDrop(ctx, e.fw.Clock, e.tid, e.base, e.opt)
	if err != nil || dr.Heads == nil {
		t.Fatalf("DropTenantDrained = %+v, %v; want the drop's heads", dr, err)
	}
	if e.fw.Tenant(e.tid).Exists || !e.fw.Tenant(e.tid).Tombstoned {
		t.Fatalf("tenant = %+v, want dropped with a tombstone", e.fw.Tenant(e.tid))
	}
	if r := e.arrivals("drop-drained"); len(r) != 1 || boJSONField(r[0].Body, "incarnation") != fmt.Sprint(e.inc) || boJSONField(r[0].Body, "fence") == "" {
		t.Fatalf("drop-drained arrivals = %+v, want one carrying the incarnation and the fence", r)
	}
	e.noUnguarded()
}
