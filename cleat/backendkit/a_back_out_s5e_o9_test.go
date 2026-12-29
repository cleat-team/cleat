package backendkit

// The S5e entry's helper-level (o9) block (design :3514-3577): a guarded 501 on a restore settles nothing. The S5 entry has a
// different (o9), so these tests carry _S5eO9_ in their names. They exercise BackOutDrain and RestoreSchedules and nothing
// else; the server-side halves of these legs are S5e's own.

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
)

// boLock sets both guarded schedule routes to answer 501 incarnation_lock_unavailable, or to serve them again.
func (e *boEnv) boLock(on bool) {
	e.fw.Set(func(o *fwOptions) { o.LockUnavailable, o.PluginLockUnavailable = on, on })
}

// boS5eOne is the one-schedule setup: the step-1 disable answers guarded 501, ending ErrDrainUnsupported{LockUnavailable: 1}.
// The reference is in Saved with its Gens entry unsettled, and no suspend was authorized.
func boS5eOne(t *testing.T) (*boEnv, ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{LockUnavailable: true})
	c := e.boSchedules(1, 0)[0]
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable < 1 {
		t.Fatalf("unsupported = %+v, want LockUnavailable", u)
	}
	rec := e.record()
	if len(rec.Saved) != 1 || rec.Saved[0] != c || len(rec.Gens) != 1 || rec.Gens[0].Gen != 1 || rec.Gens[0].SettledGen != 0 || rec.SuspendAuthorized {
		t.Fatalf("record = %+v, want the reference saved, unsettled, nothing authorized", rec)
	}
	return e, c
}

// boS5eTwo is the two-reference setup (a core C and a plugin P): C's disable is acknowledged by a guarded 200, then P's answers
// 501 and ends the call. Both are saved; no suspend was authorized.
func boS5eTwo(t *testing.T) (*boEnv, []ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{PluginLockUnavailable: true})
	refs := e.boSchedules(1, 1)
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable < 1 {
		t.Fatalf("unsupported = %+v, want LockUnavailable", u)
	}
	if rec := e.record(); len(rec.Saved) != 2 || rec.SuspendAuthorized {
		t.Fatalf("record = %+v, want two saved, nothing authorized", rec)
	}
	return e, refs
}

// requireUnproven asserts the result every 501 leg shares: ErrBackOutUnsupported{restore, Unproven: want}, the record
// restoring, Finish never called, and every reference still in Saved with its Gens unchanged.
func (e *boEnv) requireUnproven(res BackOutResult, err error, want []ScheduleRef, gens []ScheduleGen) {
	e.t.Helper()
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "restore" || res.Outcome != "" {
		e.t.Fatalf("BackOutDrain = %+v, %v; want ErrBackOutUnsupported{restore}", res, err)
	}
	if !reflect.DeepEqual(u.Unproven, want) {
		e.t.Fatalf("Unproven = %v, want %v", u.Unproven, want)
	}
	e.requireRestoring()
	if gens != nil && !reflect.DeepEqual(e.record().Gens, gens) {
		e.t.Fatalf("Gens = %+v, want %+v unchanged", e.record().Gens, gens)
	}
}

// (o9) *back-out, 501*: BackOutDrain sends exactly one enable, answered 501: ErrBackOutUnsupported{restore, Unproven: [ref]},
// the reference in Saved with its Gens entry unchanged, Finish never called. *Then served*: a second call to a fake now
// answering guarded 200 sends exactly two enables (the two passes) and ends restored.
func TestBackOut_S5eO9_501(t *testing.T) {
	e, c := boS5eOne(t)
	gens := e.record().Gens
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, gens)
	if n := e.restoreRequests(); n != 1 {
		t.Fatalf("%d enable(s), want exactly 1: a 501 is not retried and pass 6 does not run", n)
	}
	e.noUnguarded()
}

func TestBackOut_S5eO9_501_ThenServed(t *testing.T) {
	e, c := boS5eOne(t)
	if res, err := e.backOut(); err == nil {
		t.Fatalf("first call = %+v, nil; want the 501 outcome", res)
	}
	before := e.restoreRequests()
	e.boLock(false)
	e.fw.Set(func(o *fwOptions) { o.LockUnavailable = false })
	res, err := e.backOut()
	e.requireRestored(res, err)
	if n := e.restoreRequests() - before; n != 2 {
		t.Fatalf("%d enable(s) in the second call, want exactly 2 (both passes)", n)
	}
	if !e.scheduleEnabled(c.ID) {
		t.Fatal("the schedule is not enabled")
	}
	e.noUnguarded()
}

// boLoseDisableReply runs a DrainTenant attempt whose first disable commits at the fake and whose reply is lost, and which
// ends there (an attempt past its timeout). The schedule is disabled at the fake and its Gens entry is unsettled.
func boLoseDisableReply(t *testing.T) (*boEnv, ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{})
	c := e.boSchedules(1, 0)[0]
	e.fw.DropReply(fwMatch{Route: "core-set-enabled-guarded"})
	a := e.async(func(ctx context.Context) error {
		// The attempt ends at its first wait after the disable has been sent.
		clk := boDiesWhen{e.fw.Clock, func() bool { return len(e.fw.Arrivals(fwMatch{Route: "core-set-enabled-guarded"})) > 0 }}
		return dtDrain(ctx, clk, e.tid, e.ks, e.base, e.opt)
	})
	if err := a.wait(t, e.fw); err == nil {
		t.Fatal("the attempt returned nil, want the lost reply's end")
	}
	if e.scheduleEnabled(c.ID) {
		t.Fatal("the disable did not commit")
	}
	if g := e.record().Gens; len(g) != 1 || g[0].SettledGen != 0 {
		t.Fatalf("gens = %+v, want the reference added and unsettled", g)
	}
	return e, c
}

// (o9) *committed, reply lost, restore 501*: worker A commits the disable and the reply is dropped; restore pass 5 hits a
// worker answering guarded 501. Exactly one enable, Unproven [ref], restoring, no Finish, and the fake shows the schedule
// still disabled. *Crash variant*: the helper is discarded after the committed disable and before any acknowledgment; a fresh
// BackOutDrain built from the record alone gives the same result.
func TestBackOut_S5eO9_CommittedReplyLost(t *testing.T) {
	e, c := boLoseDisableReply(t)
	e.boLock(true)
	gens := e.record().Gens
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, gens)
	if n := e.restoreRequests(); n != 1 || e.scheduleEnabled(c.ID) {
		t.Fatalf("%d enable(s), enabled %v: want 1 and the schedule still disabled", n, e.scheduleEnabled(c.ID))
	}
	e.noUnguarded()
}

func TestBackOut_S5eO9_CommittedReplyLost_Crash(t *testing.T) {
	e, c := boLoseDisableReply(t)
	e.boLock(true)
	gens := e.record().Gens
	for call := 1; call <= 2; call++ {
		// A fresh back-out each time: nothing but the record carries over.
		res, err := e.backOutWith(e.opts())
		e.requireUnproven(res, err, []ScheduleRef{c}, gens)
		if n := e.restoreRequests(); n != call || e.scheduleEnabled(c.ID) {
			t.Fatalf("call %d: %d enable(s), enabled %v", call, n, e.scheduleEnabled(c.ID))
		}
	}
	e.noUnguarded()
}

// (o9) *replayed disable*: one logical disable commits at worker A; a fake intermediary drops A's reply and returns worker B's
// guarded 501 for the same request. The drain ends ErrDrainUnsupported{LockUnavailable}, back-out gives the result above, and
// the schedule stays disabled.
func TestBackOut_S5eO9_ReplayedDisable(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	c := e.boSchedules(1, 0)[0]
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", BodyField: "enabled", Value: false}, fwReply{
		Status: http.StatusNotImplemented, Guarded: true, Apply: true, Body: map[string]any{"detail": "incarnation_lock_unavailable"},
	})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LockUnavailable < 1 {
		t.Fatalf("unsupported = %+v, want LockUnavailable", u)
	}
	if e.scheduleEnabled(c.ID) {
		t.Fatal("the disable did not commit at worker A")
	}
	e.boLock(true)
	gens := e.record().Gens
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, gens)
	if e.scheduleEnabled(c.ID) || e.restoreRequests() != 1 {
		t.Fatalf("enabled %v, enables %d: want still disabled and exactly 1", e.scheduleEnabled(c.ID), e.restoreRequests())
	}
	e.noUnguarded()
}

// scriptEnabledListing makes the fake's merged listing show the schedule enabled, as a write this design does not prescribe
// leaves it on shard 1 while shard 2's copy stays disabled. The helper never lists, and the legs assert zero listings.
func (e *boEnv) scriptEnabledListing(route string, ref ScheduleRef) {
	body := `[{"name":"` + ref.ID + `","id":"` + ref.ID + `","enabled":true}]`
	e.fw.Script(fwMatch{Route: route}, fwReply{Status: http.StatusOK, Body: body, Times: -1})
}

// (o9) *enabled out of band, two shards*: after the first back-out a write this design does not prescribe enables the schedule
// on shard 1 only, so the fake's merged listing shows it enabled while shard 2's copy is disabled. A second BackOutDrain holding
// [ref] sends exactly one enable (501), returns Unproven [ref], stays restoring and never calls Finish. The helper lists
// nothing.
func TestBackOut_S5eO9_EnabledOutOfBandTwoShards(t *testing.T) {
	e, c := boS5eOne(t)
	if _, err := e.backOut(); err == nil {
		t.Fatal("first call returned nil")
	}
	e.scriptEnabledListing("core-schedules", c)
	before, listings := e.restoreRequests(), e.count("core-schedules")+e.count("plugin-schedules")
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, nil)
	if n := e.restoreRequests() - before; n != 1 {
		t.Fatalf("%d enable(s) in the second call, want exactly 1", n)
	}
	if n := e.count("core-schedules") + e.count("plugin-schedules") - listings; n != 0 {
		t.Fatalf("the back-out listed schedules %d time(s): a listing cannot settle a reference", n)
	}
	e.noUnguarded()
}

// (o9) *both shards variant*: both enabled out of band, the same result; the record closes only through *then served*.
func TestBackOut_S5eO9_EnabledOutOfBandBothShards(t *testing.T) {
	e, refs := boS5eTwo(t)
	e.boLock(true)
	if _, err := e.backOut(); err == nil {
		t.Fatal("first call returned nil")
	}
	e.scriptEnabledListing("core-schedules", refs[0])
	e.scriptEnabledListing("plugin-schedules", refs[1])
	before, listings := e.restoreRequests(), e.count("core-schedules")+e.count("plugin-schedules")
	res, err := e.backOut()
	e.requireUnproven(res, err, refs, nil)
	if n := e.restoreRequests() - before; n != 2 {
		t.Fatalf("%d enable(s) in the second call, want exactly 2 (one per reference)", n)
	}
	if n := e.count("core-schedules") + e.count("plugin-schedules") - listings; n != 0 {
		t.Fatalf("the back-out listed schedules %d time(s)", n)
	}
	e.boLock(false)
	res, err = e.backOut()
	e.requireRestored(res, err)
	e.noUnguarded()
}

// (o9) *no caller input*: a reflection test fails if BackOutOptions, or any argument of BackOutDrain or RestoreSchedules, has a
// field or parameter of type []ScheduleRef other than RestoreSchedules' `saved`. The count of RestoreSchedules' own is the
// known-positive: the scan can see one.
func TestBackOut_S5eO9_NoCallerInput(t *testing.T) {
	refs := reflect.TypeOf([]ScheduleRef(nil))
	carries := func(t reflect.Type) bool {
		if t == refs {
			return true
		}
		if t.Kind() == reflect.Struct {
			for i := 0; i < t.NumField(); i++ {
				if carriesRefs(t.Field(i).Type, refs, 0) {
					return true
				}
			}
		}
		return carriesRefs(t, refs, 0)
	}
	if carries(reflect.TypeOf(BackOutOptions{})) {
		t.Fatal("BackOutOptions carries a []ScheduleRef")
	}
	// carriesRefs reads only a func's inputs, so a callback's RESULT (design :2864-2866 forbids a "callback result") is
	// scanned here. Flip alone is exempt: it returns the DrainRecord, whose Saved is the helper's own list, not the caller's.
	bo := reflect.TypeOf(BackOutOptions{})
	for i := 0; i < bo.NumField(); i++ {
		f := bo.Field(i)
		if f.Type.Kind() != reflect.Func || f.Name == "Flip" {
			continue
		}
		for j := 0; j < f.Type.NumOut(); j++ {
			if carriesRefs(f.Type.Out(j), refs, 0) {
				t.Fatalf("BackOutOptions.%s returns a []ScheduleRef", f.Name)
			}
		}
	}
	count := func(method string) int {
		m, ok := reflect.TypeOf(&Provisioner{}).MethodByName(method)
		if !ok {
			t.Fatalf("Provisioner has no method %s", method)
		}
		n := 0
		for i := 1; i < m.Type.NumIn(); i++ { // 0 is the receiver
			if carries(m.Type.In(i)) {
				n++
			}
		}
		return n
	}
	if n := count("BackOutDrain"); n != 0 {
		t.Fatalf("BackOutDrain has %d parameter(s) that carry a []ScheduleRef, want 0", n)
	}
	if n := count("RestoreSchedules"); n != 1 {
		t.Fatalf("RestoreSchedules has %d []ScheduleRef parameter(s), want exactly its `saved`: the scan must see one", n)
	}
}

// carriesRefs reports whether t is, or holds in a field, slice element, pointer, map or func INPUT, the type want. A func's
// outputs are not read here: the caller scans them, with Flip's exemption.
func carriesRefs(t, want reflect.Type, depth int) bool {
	if t == want {
		return true
	}
	if depth > 4 {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return carriesRefs(t.Elem(), want, depth+1)
	case reflect.Map:
		return carriesRefs(t.Key(), want, depth+1) || carriesRefs(t.Elem(), want, depth+1)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if carriesRefs(t.Field(i).Type, want, depth+1) {
				return true
			}
		}
	case reflect.Func:
		for i := 0; i < t.NumIn(); i++ {
			if carriesRefs(t.In(i), want, depth+1) {
				return true
			}
		}
	}
	return false
}

// (o9) *crash between add and send*: the record holds the add and no request reached any worker; restore gets 501, giving
// Unproven and restoring. The leg tests the cost: the record cannot tell this case from a committed disable.
func TestBackOut_S5eO9_CrashBetweenAddAndSend(t *testing.T) {
	e := boNewEnv(t, fwOptions{})
	c := e.boSchedules(1, 0)[0]
	e.bind()
	if _, err := e.rec.mem(e.opt.DrainID).Checkpoint(e.fw.waitCtx, e.opt.DrainID, e.inc, []ScheduleRef{c}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d request(s) reached the fake before the back-out", n)
	}
	e.boLock(true)
	gens := e.record().Gens
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, gens)
	if !e.scheduleEnabled(c.ID) {
		t.Fatal("the schedule was never disabled and must read enabled")
	}
	e.noUnguarded()
}

// boS5ePassed runs a drain to ready with one schedule, so the record is fenced and its disable acknowledged by a guarded 200.
func boS5ePassed(t *testing.T) (*boEnv, ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{})
	c := e.boSchedules(1, 0)[0]
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant = %v, want ready", err)
	}
	return e, c
}

// (o9) *pass 6 501*: pass 5 answers guarded 200 and pass 6 guarded 501: exactly two enables, ErrBackOutUnsupported{restore,
// Unproven: [ref]}, restoring.
func TestBackOut_S5eO9_Pass6501(t *testing.T) {
	e, c := boS5ePassed(t)
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", BodyField: "enabled", Value: true, Nth: 2}, fwReply{
		Status: http.StatusNotImplemented, Guarded: true, Body: map[string]any{"detail": "incarnation_lock_unavailable"},
	})
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, nil)
	if n := e.restoreRequests(); n != 2 {
		t.Fatalf("%d enable(s), want exactly 2", n)
	}
	e.noUnguarded()
}

// (o9) *mixed fleet*: a disable acknowledged by a guarded 200 at worker A, then a restore at worker B answered 501, gives
// Unproven and restoring: the acknowledgment settled the disable, not the restore.
func TestBackOut_S5eO9_MixedFleet(t *testing.T) {
	e, c := boS5ePassed(t)
	if g := e.record().Gens; len(g) != 1 || g[0].SettledGen != g[0].Gen {
		t.Fatalf("gens = %+v, want the disable acknowledged", g)
	}
	e.boLock(true)
	res, err := e.backOut()
	e.requireUnproven(res, err, []ScheduleRef{c}, nil)
	if n := e.restoreRequests(); n != 1 {
		t.Fatalf("%d enable(s), want exactly 1", n)
	}
	e.noUnguarded()
}

// boI1 is the *I1 replaced after the check* setup: the first BackOutDrain ends ErrBackOutUnsupported{restore, Unproven: [core C,
// plugin P]} on I1, which has no authorized suspend. It returns the environment and the references, with both guarded
// routes serving again.
func boI1(t *testing.T) (*boEnv, []ScheduleRef) {
	t.Helper()
	e, refs := boS5eTwo(t)
	e.boLock(true)
	res, err := e.backOut()
	e.requireUnproven(res, err, refs, nil)
	e.boLock(false)
	return e, refs
}

// requireI2Untouched asserts zero writes to I2: no request authenticated with its key, its schedules disabled, and the record
// restoring or dropped, never restored.
func (e *boEnv) requireI2Untouched(refs []ScheduleRef, i2 int64) {
	e.t.Helper()
	if n := rsI2Writes(e.fw, i2); n != 0 {
		e.t.Fatalf("%d schedule request(s) authenticated with I2's key, want 0", n)
	}
	for _, r := range refs {
		if e.scheduleEnabled(r.ID) {
			e.t.Fatalf("I2's schedule %v was enabled", r)
		}
	}
	if e.state() == "restored" {
		e.t.Fatal("the record was marked restored over a replaced incarnation")
	}
}

// (o9) *I1 replaced*, (i) the app's key: a second BackOutDrain with the KeyStore holding I1's key; the key no longer
// authenticates (401), one drop-plan read sees I2, and the result is droppedResult.
func TestBackOut_S5eO9_I1Replaced_i(t *testing.T) {
	e, refs := boI1(t)
	i2 := e.reuse(refs, false, false, false)
	plans := e.count("drop-plan")
	res, err := e.backOut()
	e.requireDropped(res, err)
	if n := e.count("drop-plan") - plans; n != 1 {
		t.Fatalf("%d drop-plan read(s) after the 401, want exactly one", n)
	}
	e.requireI2Untouched(refs, i2)
	e.noUnguarded()
}

// (o9) *I1 replaced*, (ii) the replacement's key published: the KeyStore publishes I2's live key as Current; Ik (I2) differs
// from the record's I1, so nothing is sent with it, then drop-plan, then droppedResult.
func TestBackOut_S5eO9_I1Replaced_ii(t *testing.T) {
	e, refs := boI1(t)
	i2 := e.reuse(refs, false, true, false)
	plans := e.count("drop-plan")
	res, err := e.backOut()
	e.requireDropped(res, err)
	if n := e.count("drop-plan") - plans; n != 1 {
		t.Fatalf("%d drop-plan read(s), want exactly one", n)
	}
	if n := rsI2Probes(e.fw, i2); n != 1 {
		t.Fatalf("%d probe(s) with I2's key, want exactly the Ik compare's one", n)
	}
	e.requireI2Untouched(refs, i2)
	e.noUnguarded()
}

// (o9) *I1 replaced*, (iii) held request: the replacement lands after the helper's Ik compare and before the guarded enable
// executes (the fake holds the request after authentication, performs drop, tombstone clear and recreate, then releases it);
// the route's locked compare answers 409 incarnation_moved, nothing written. The helper stops, makes one drop-plan read, and
// sends no further schedule request: dropped. (The design narrates a retry that gets 401; the refusal rule says stop and read,
// and both end dropped with zero writes to I2.)
func TestBackOut_S5eO9_I1Replaced_iii(t *testing.T) {
	e, refs := boI1(t)
	g := e.fw.Gate(fwMatch{Route: "core-set-enabled-guarded", BodyField: "enabled", Value: true})
	t.Cleanup(g.Release)
	repliesBefore := len(e.tap.replies("/set-enabled-guarded"))
	type outcome struct {
		res BackOutResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := e.backOut()
		done <- outcome{res, err}
	}()
	select {
	case <-g.arrived:
	case o := <-done:
		t.Fatalf("the back-out returned (%+v, %v) before its first enable arrived", o.res, o.err)
	case <-e.fw.waitCtx.Done():
		t.Fatal("the first enable never arrived")
	}
	writes, plans := rsWrites(e.fw), e.count("drop-plan")
	i2 := e.reuse(refs, false, false, false)
	g.Release()
	o := <-done
	e.requireDropped(o.res, o.err)
	// The held enable is the first restore request of the call, so its reply is the first one after the earlier calls'.
	if st := e.tap.replies("/set-enabled-guarded"); len(st) <= repliesBefore || st[repliesBefore].Status != http.StatusConflict || st[repliesBefore].detail() != "incarnation_moved" {
		t.Fatalf("the held enable's reply is %+v, want 409 incarnation_moved", st[min(repliesBefore, len(st)-1):])
	}
	if n := rsWrites(e.fw) - writes; n != 0 {
		t.Fatalf("%d schedule request(s) after the replacement landed", n)
	}
	if n := e.count("drop-plan") - plans; n != 1 {
		t.Fatalf("%d drop-plan read(s), want exactly one", n)
	}
	e.requireI2Untouched(refs, i2)
	e.noUnguarded()
}

// (o9) *I1 replaced*, (iv) a 501 restore with the unguarded route live: the fake answers the guarded enable 501 and also serves
// the unguarded POST /api/schedules/{name}/enable and plugin PUT /schedules/{id}. Any unguarded request is held after
// authentication and the fake replaces I1 while it is held. This leg reverses the shared setup's order: the second BackOutDrain
// runs on I1 before the replacement, and if no unguarded request arrives the replacement happens after BackOutDrain returns.
// Exactly one guarded enable per reference (501), Unproven [C, P], restoring, 0 unguarded requests, I2's C and P disabled.
func TestBackOut_S5eO9_I1Replaced_iv(t *testing.T) {
	e, refs := boS5eTwo(t)
	e.boLock(true)
	gc := e.fw.Gate(fwMatch{Route: "core-enable"})
	gp := e.fw.Gate(fwMatch{Route: "plugin-update"})
	t.Cleanup(gc.Release)
	t.Cleanup(gp.Release)
	before := e.restoreRequests()
	type outcome struct {
		res BackOutResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := e.backOut()
		done <- outcome{res, err}
	}()
	// The fake replaces I1 while an unguarded request is held after authentication, if one ever arrives. Otherwise the
	// replacement happens after BackOutDrain returns.
	var i2 int64
	var o outcome
	select {
	case <-gc.arrived:
		i2 = e.reuse(refs, false, false, false)
		gc.Release()
		o = <-done
	case <-gp.arrived:
		i2 = e.reuse(refs, false, false, false)
		gp.Release()
		o = <-done
	case o = <-done:
		i2 = e.reuse(refs, false, false, false)
	case <-e.fw.waitCtx.Done():
		t.Fatal("neither an unguarded request nor the back-out's return was reached")
	}
	// The safety assertions first: they are the leg's reason, and the others follow from them.
	rsNoUnguarded(t, e.fw)
	e.requireI2Untouched(refs, i2)
	e.requireUnproven(o.res, o.err, refs, nil)
	if n := e.restoreRequests() - before; n != 2 {
		t.Fatalf("%d guarded enable(s), want exactly one per reference", n)
	}
}

// (o9) *I1 replaced*, (iv) known-positive: the test sends one unguarded enable for C itself, with I1's key, through the same
// hold, and after the release the fake shows I2's C enabled. This is the one place an unguarded request with I1's key can reach
// I2, and it can see that write: the leg above is not vacuous.
func TestBackOut_S5eO9_I1Replaced_iv_KnownPositive(t *testing.T) {
	e, refs := boS5eTwo(t)
	kr, err := e.ks.Load(e.fw.waitCtx, e.tid)
	if err != nil || kr.Current == nil {
		t.Fatalf("no key: %v", err)
	}
	g := e.fw.Gate(fwMatch{Route: "core-enable"})
	t.Cleanup(g.Release)
	reply := make(chan int, 1)
	go func() {
		st, _, _ := e.fw.Do(kr.Current.Secret, http.MethodPost, "/api/schedules/"+refs[0].ID+"/enable", nil, nil)
		reply <- st
	}()
	e.fw.WaitArrived(g)
	i2 := e.reuse(refs, false, false, false)
	g.Release()
	if st := <-reply; st != http.StatusOK {
		t.Fatalf("the held unguarded enable answered %d, want 200", st)
	}
	if !e.scheduleEnabled(refs[0].ID) {
		t.Fatalf("I2's C is disabled: the fake cannot see the write the leg above guards against (incarnation %d)", i2)
	}
	if n := e.fw.UnguardedWrites(fwOriginHelper); n != 1 {
		t.Fatalf("%d unguarded write(s), want exactly the one this known-positive sent", n)
	}
}

// (o9) *no unguarded write*: across the legs the fake counts requests to the unguarded POST /api/schedules/{name}/enable and plugin
// PUT /schedules/{id}; the count is 0. This runs both families through the 501 and the served restore.
func TestBackOut_S5eO9_NoUnguardedWrite(t *testing.T) {
	e, refs := boS5eTwo(t)
	e.boLock(true)
	if _, err := e.backOut(); err == nil {
		t.Fatal("the 501 call returned nil")
	}
	e.boLock(false)
	res, err := e.backOut()
	e.requireRestored(res, err)
	if !e.allEnabled(refs) {
		t.Fatal("not every schedule was restored")
	}
	for route := range fwUnguardedRoutes {
		if n := len(e.fw.Arrivals(fwMatch{Route: route})); n != 0 {
			t.Fatalf("%d request(s) to the unguarded route %s", n, route)
		}
	}
	rsNoUnguarded(t, e.fw)
}
