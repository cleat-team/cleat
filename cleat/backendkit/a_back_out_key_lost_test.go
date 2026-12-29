package backendkit

// Case (o10): reuse after the guarded resume and before the restore, and the lost key a restore meets. A definitive 401 is
// not retried, and the back-out reads drop-plan before naming it: gone or another incarnation is dropped (the id may now
// name a replacement, which gets no request), the record's own incarnation is *DrainKeyLostError carrying it, and a legacy
// reply is unresolved, bounded.

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// boFencedDrained is a fenced, suspend-authorized record with one core and one plugin schedule saved: DrainTenant ran to
// ready.
func boFencedDrained(t *testing.T) (*boEnv, []ScheduleRef) {
	t.Helper()
	e := boNewEnv(t, fwOptions{})
	refs := e.boSchedules(1, 1)
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant = %v, want ready", err)
	}
	if rec := e.record(); !rec.Fenced || !rec.SuspendAuthorized || len(rec.Saved) != 2 {
		t.Fatalf("record = %+v, want fenced, suspend-authorized, two saved", rec)
	}
	return e, refs
}

// (o10) reuse after the guarded resume, before the restore, in two variants: the replacement I2 suspended, and live with no
// live key. Step 5's restore meets the definitive 401 (the old keys went with T): BackOutDrain reads drop-plan (another
// incarnation) and ends dropped, DropResult{} (LastDrop nil: the drop was not this drain's), and asks the operator for
// nothing. The replacement's flag, schedules and fence are unchanged, and no helper request reaches it but that read.
func TestBackOut_S5o10_ReuseAfterResume(t *testing.T) {
	for _, suspended := range []bool{true, false} {
		name := map[bool]string{true: "suspended", false: "live-no-key"}[suspended]
		t.Run(name, func(t *testing.T) {
			e, refs := boFencedDrained(t)
			var i2 int64
			var seq int
			var fence int64
			e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
				rep := forward()
				i2 = e.reuse(refs, true, false, suspended)
				seq, fence = len(e.fw.Log()), e.fw.Tenant(e.tid).Fence
				return rep, nil
			}
			res, err := e.backOut()
			e.requireDropped(res, err)
			if res.Drop != (DropResult{}) {
				t.Fatalf("Drop = %+v, want the zero value", res.Drop)
			}
			if n := len(e.op.calls()); n != 1 {
				t.Fatalf("%d Resume call(s), want only the one before the reuse: no operator request after it", n)
			}
			if n := e.fw.Count("recovery-key", fwOriginOperator) + e.fw.Count("resume", fwOriginOperator); n != 0 {
				t.Fatalf("%d operator recovery/resume request(s)", n)
			}
			e.ticks(3)
			e.requireNoWriteToReplacement(seq, i2, fence, suspended)
			if !e.allEnabled(refs) {
				t.Fatal("the replacement's schedules changed")
			}
			e.noUnguarded()
		})
	}
}

// boKeyLostAfterResume runs a back-out whose step 5 meets a key the worker never issued, the tenant being whatever setup
// leaves it at. It returns the result and error of the call.
func boKeyLostAfterResume(e *boEnv, setup func()) (BackOutResult, error) {
	e.op.script = func(n int, forward func() ResumeReport) (ResumeReport, error) {
		rep := forward()
		e.loseKey()
		if setup != nil {
			setup()
		}
		return rep, nil
	}
	return e.backOut()
}

// The restore's lost key is named only after the one drop-plan read: the record's own incarnation is DrainKeyLostError
// carrying it and the key IDs the store holds, matching ErrTenantKeyLost; the state stays restoring.
func TestBackOut_S5o10_KeyLostNamesTheIncarnation(t *testing.T) {
	e, _ := boFencedDrained(t)
	planBefore := 0
	res, err := boKeyLostAfterResume(e, func() { planBefore = e.count("drop-plan") })
	var dk *DrainKeyLostError
	if !errors.As(err, &dk) || !errors.Is(err, ErrTenantKeyLost) || res.Outcome != "" {
		t.Fatalf("BackOutDrain = %+v, %v; want *DrainKeyLostError", res, err)
	}
	if dk.Incarnation != e.inc || len(dk.KeyIDs) != 1 || dk.KeyIDs[0] != "kid-lost" {
		t.Fatalf("lost = %+v, want incarnation %d and the stored key ID", dk, e.inc)
	}
	if n := e.count("drop-plan") - planBefore; n != 1 {
		t.Fatalf("%d drop-plan read(s) after the 401, want exactly one", n)
	}
	e.requireRestoring()
	if n := e.restoreRequests(); n != 0 {
		t.Fatalf("%d restore request(s) with a key the worker refused", n)
	}
	e.noUnguarded()
}

// (o10) leg *after the read*: the reuse lands after the helper returned DrainKeyLostError{I1}, and the fake operator
// follows it: resume-drained and recovery-key carrying I1 each answer 409 incarnation_moved, and the replacement's flag and
// key are unchanged.
func TestBackOut_S5o10_AfterTheRead(t *testing.T) {
	e, refs := boFencedDrained(t)
	_, err := boKeyLostAfterResume(e, nil)
	var dk *DrainKeyLostError
	if !errors.As(err, &dk) {
		t.Fatalf("err = %v, want *DrainKeyLostError", err)
	}
	i2 := e.reuse(refs, true, false, true)
	fence := e.fw.Tenant(e.tid).Fence
	st, body := e.fw.OpResumeDrained(e.tid, dk.Incarnation)
	if st != http.StatusConflict || !strings.Contains(string(body), "incarnation_moved") {
		t.Fatalf("resume-drained with I1 = %d %s, want 409 incarnation_moved", st, body)
	}
	keys, _ := e.ks.Load(e.fw.waitCtx, e.tid)
	st, body = e.fw.OpRecoveryKey(e.tid, dk.Incarnation, e.ks)
	if st != http.StatusConflict || !strings.Contains(string(body), "incarnation_moved") {
		t.Fatalf("recovery-key with I1 = %d %s, want 409 incarnation_moved", st, body)
	}
	if after, _ := e.ks.Load(e.fw.waitCtx, e.tid); after.Current == nil || keys.Current == nil || after.Current.KeyID != keys.Current.KeyID {
		t.Fatal("a recovery key was written to the key store")
	}
	if got := e.fw.Tenant(e.tid); got.Incarnation != i2 || !got.Suspended || got.Fence != fence {
		t.Fatalf("the replacement changed: %+v", got)
	}
	e.noUnguarded()
}

// (o10) known-positive: a fake operator following an id-only path (the plain resume, recovery-key without `incarnation`)
// turns the same setup red: the replacement is resumed and holds an adopted key. This is why DrainKeyLostError carries the
// incarnation every recovery request must name, and why the leg above can see the writes it guards against.
func TestBackOut_S5o10_AfterTheRead_KnownPositive(t *testing.T) {
	e, refs := boFencedDrained(t)
	_, err := boKeyLostAfterResume(e, nil)
	if !errors.Is(err, ErrTenantKeyLost) {
		t.Fatalf("err = %v, want ErrTenantKeyLost", err)
	}
	e.reuse(refs, true, false, true)
	if st, b := e.fw.opDo(http.MethodPost, fwTenantPath(e.tid, "/resume"), nil, nil); st != http.StatusOK {
		t.Fatalf("id-only resume = %d %s, want 200", st, b)
	}
	if e.fw.Tenant(e.tid).Suspended {
		t.Fatal("the id-only resume did not clear the replacement's flag")
	}
	if st, b := e.fw.OpRecoveryKey(e.tid, 0, e.ks); st != http.StatusCreated {
		t.Fatalf("id-only recovery-key = %d %s, want 201", st, b)
	}
	if kr, _ := e.ks.Load(e.fw.waitCtx, e.tid); kr.Current == nil || !kr.Current.Recovery {
		t.Fatalf("key record = %+v, want the adopted recovery key", kr)
	}
	e.noUnguarded() // the id-only writes are the operator's: the helper sent none
}

// (o10) *published key*, between passes: I2 is created live by another replica, which publishes I2's confirmed key as Current
// in the SAME KeyStore, after step 5 returned and before step 6. Pass 6's probe replies X-Cleat-Tenant-Incarnation: I2 and
// the read names I2: dropped, DropResult{}, and the fake counts zero schedule requests authenticated with I2's key.
func TestBackOut_S5o10_BetweenPasses(t *testing.T) {
	e, refs := boFencedDrained(t)
	var i2 int64
	enables := 0
	e.tap.setAfter(func(path string, status int) {
		if !strings.HasSuffix(path, "/set-enabled-guarded") || status != http.StatusOK {
			return
		}
		if enables++; enables == len(refs) {
			i2 = e.reuse(refs, false, true, false)
		}
	})
	res, err := e.backOut()
	e.tap.setAfter(nil)
	e.requireDropped(res, err)
	if res.Drop != (DropResult{}) {
		t.Fatalf("Drop = %+v, want the zero value", res.Drop)
	}
	if i2 == 0 {
		t.Fatal("the reuse never ran: pass 5 did not finish")
	}
	if n := rsI2Writes(e.fw, i2); n != 0 {
		t.Fatalf("%d schedule request(s) authenticated with I2's key", n)
	}
	if n := rsI2Probes(e.fw, i2); n < 1 {
		t.Fatalf("%d probe(s) with I2's key: pass 6 must have probed it", n)
	}
	if e.scheduleEnabled(refs[0].ID) || e.scheduleEnabled(refs[1].ID) {
		t.Fatal("a replacement schedule was enabled")
	}
	e.noUnguarded()
}

// A lost key whose read answers 404 is dropped: the tenant is gone and the id names nothing.
func TestBackOut_KeyLost_Read404(t *testing.T) {
	e, _ := boFencedDrained(t)
	res, err := boKeyLostAfterResume(e, func() {
		if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
			t.Errorf("suspend and drop: %d %s", st, b)
		}
	})
	e.requireDropped(res, err)
	if res.Drop != (DropResult{}) {
		t.Fatalf("Drop = %+v", res.Drop)
	}
	e.noUnguarded()
}

// A lost key whose read is legacy is unresolved, bounded: ErrBackOutUnsupported{final} after three, and never dropped.
func TestBackOut_KeyLost_ReadLegacy(t *testing.T) {
	e, _ := boFencedDrained(t)
	_, err := boKeyLostAfterResume(e, func() { e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = true }) })
	var u *ErrBackOutUnsupported
	if !errors.As(err, &u) || u.Phase != "final" || len(u.Reports) != 3 {
		t.Fatalf("err = %v, want ErrBackOutUnsupported{final} with 3 reports", err)
	}
	e.requireRestoring()
	if !e.fw.Tenant(e.tid).Exists {
		t.Fatal("a legacy read was taken as the tenant being gone")
	}
	e.noUnguarded()
}

// A lost key whose read is answered by the gate is refused as DrainTenant refuses it, not read as unresolved.
func TestBackOut_KeyLost_ReadRefused(t *testing.T) {
	e, _ := boFencedDrained(t)
	_, err := boKeyLostAfterResume(e, func() { e.fw.Set(func(o *fwOptions) { o.NoProvisioner = true }) })
	u := dtTestAsUnsupported(t, err)
	if u.GateRefusals != 1 || u.Phase != "final" {
		t.Fatalf("unsupported = %+v", u)
	}
	e.requireRestoring()
	e.noUnguarded()
}
