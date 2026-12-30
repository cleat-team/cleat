package backendkit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDrainTenant_Options_EmptyDrainIDOrNilCheckpoint(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	p := NewProvisioner(e.base)
	for name, opt := range map[string]DrainOptions{
		"empty drain id": {Checkpoint: e.rec.Checkpoint},
		"nil checkpoint": {DrainID: "d"},
	} {
		t.Run(name, func(t *testing.T) {
			err := p.DrainTenant(context.Background(), e.tid, e.ks, e.base, opt)
			if !errors.Is(err, ErrInvalidDrainOptions) {
				t.Fatalf("err = %v, want ErrInvalidDrainOptions", err)
			}
		})
	}
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d requests sent, want 0", n)
	}
}

// (m): the key is lost: the same version comes back after a 401.
func TestDrainTenant_S5m_KeyLostSameVersion(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.fwRevokeTenantKey(e.keyID)
	err := e.runDefault()
	var lost *DrainKeyLostError
	if !errors.As(err, &lost) || lost.Incarnation != e.inc || !errors.Is(err, ErrTenantKeyLost) {
		t.Fatalf("err = %v, want *DrainKeyLostError{Incarnation: %d} unwrapping to ErrTenantKeyLost", err, e.inc)
	}
	if e.count("keys-list") != 1 || e.count("drop-plan") != 1 || len(e.mutating()) != 0 || len(e.fw.Log()) != 2 {
		t.Fatalf("log = %v, want one keys-list and one drop-plan and nothing else", e.fw.Log())
	}
	e.noUnguarded()
}

func TestDrainTenant_S5m_NoKeyRecord(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.ks = &memoryKeyStore{}
	err := e.runDefault()
	var lost *DrainKeyLostError
	if !errors.As(err, &lost) || lost.Incarnation != e.inc {
		t.Fatalf("err = %v, want *DrainKeyLostError{Incarnation: %d}", err, e.inc)
	}
	if len(e.fw.Log()) != 1 || e.count("drop-plan") != 1 {
		t.Fatalf("log = %v, want only the drop-plan read", e.fw.Log())
	}
	e.noUnguarded()
}

func TestDrainTenant_S5m_RecoveryIsZeroRequests(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	rec, _ := e.ks.Load(context.Background(), e.tid)
	rec.Current = &StoredKey{KeyID: "rk", Secret: "recovery-secret", Recovery: true}
	if ok, err := e.ks.CompareAndSwap(context.Background(), e.tid, rec.Version, rec); err != nil || !ok {
		t.Fatalf("seed recovery key: %v %v", ok, err)
	}
	if err := e.runDefault(); !errors.Is(err, ErrRecoveryInProgress) {
		t.Fatalf("err = %v, want ErrRecoveryInProgress", err)
	}
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d requests, want 0", n)
	}
}

// dtTestRekeyAt runs f once, at the n-th tick (the end of round n).
func dtTestRekeyAt(e *dtTestEnv, n int, f func()) {
	ticks := 0
	e.fw.Clock.OnTick(func(time.Time) {
		ticks++
		if ticks == n {
			f()
		}
	})
}

func authorizationOf(r fwRequest) string { return r.Header.Get("Authorization") }

// A key rotated mid-drain: a 401, a reload that finds a key resolving to I, and the drain finishes with the new key.
func TestDrainTenant_Rekey_RotatedKeyResolvesToI(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	rec, _ := e.ks.Load(context.Background(), e.tid)
	oldSecret := rec.Current.Secret
	dtTestRekeyAt(e, 1, func() {
		e.fw.MintTenantKey(e.tid, e.ks)
		e.fw.fwRevokeTenantKey(e.keyID)
	})
	if err := e.runDefault(); err != nil {
		t.Fatalf("DrainTenant: %v", err)
	}
	var first401 = -1
	for _, r := range e.fw.Log() {
		if r.Status == 401 {
			first401 = r.Seq
			break
		}
	}
	if first401 < 0 {
		t.Fatal("no 401 was ever answered: the rotation did not hit a request")
	}
	for _, r := range e.fw.Log() {
		if r.Seq > first401 && r.Origin == fwOriginHelper && authorizationOf(r) == "Bearer "+oldSecret {
			// the rekey's own probe is the one request that may still be made with a key before it is compared
			t.Errorf("request %d %s still carried the revoked key after the 401", r.Seq, r.Route)
		}
	}
	e.noUnguarded()
}

func TestDrainTenant_Rekey_SameVersionReloadKeyLost(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestRekeyAt(e, 1, func() { e.fw.fwRevokeTenantKey(e.keyID) })
	err := e.runDefault()
	var lost *DrainKeyLostError
	if !errors.As(err, &lost) || lost.Incarnation != e.inc {
		t.Fatalf("err = %v, want *DrainKeyLostError{Incarnation: %d}", err, e.inc)
	}
	var first401 = -1
	for _, r := range e.fw.Log() {
		if r.Status == 401 {
			first401 = r.Seq
			break
		}
	}
	if first401 < 0 {
		t.Fatal("no 401")
	}
	if got := e.after("keys-list", first401-1); got != 1 {
		t.Errorf("keys-list from the 401 on = %d, want 1 (the probe)", got)
	}
	// After the 401: one keys-list (the probe) and one drop-plan, then nothing.
	var tail []string
	for _, r := range e.fw.Log() {
		if r.Seq > first401 {
			tail = append(tail, r.Route)
		}
	}
	if strings.Join(tail, ",") != "keys-list,drop-plan" {
		t.Fatalf("requests after the 401 = %v, want [keys-list drop-plan]", tail)
	}
	e.noUnguarded()
}

func TestDrainTenant_Rekey_LegacyProbe(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestRekeyAt(e, 1, func() {
		e.fw.MintTenantKey(e.tid, e.ks)
		e.fw.fwRevokeTenantKey(e.keyID)
		e.fw.Set(func(o *fwOptions) { o.KeysLegacyNoHeader = true })
	})
	err := e.runDefault()
	u := dtTestAsUnsupported(t, err)
	if u.LegacyPlans != 1 {
		t.Fatalf("LegacyPlans = %d, want 1", u.LegacyPlans)
	}
	if last := e.fw.Log()[len(e.fw.Log())-1]; last.Route != "keys-list" {
		t.Fatalf("last request %s, want the probe (nothing is sent after it)", last.Route)
	}
	e.noUnguarded()
}

// dtTestSuspendedWithRun makes the tenant suspended with one unsettled run that never settles.
func dtTestSuspendedWithRun(e *dtTestEnv) string {
	id := e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.fw.OpSuspend(e.tid)
	return id
}

func TestDrainTenant_S5h_AlreadySuspendedBlocked(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestSuspendedWithRun(e)
	err := e.runDefault()
	b := dtTestAsBlocked(t, err)
	if b.Phase != "suspended" || b.Incarnation != e.inc || b.Unsettled != 1 || b.Visible != 1 {
		t.Fatalf("blocked = %+v, want suspended, unsettled 1, visible 1, incarnation %d", b, e.inc)
	}
	var plain *ErrDrainUnsupported
	if errors.As(err, &plain) {
		t.Fatalf("the verdict is the unsupported type: %v", err)
	}
	if n := e.count("cancel-guarded"); n != 0 {
		t.Fatalf("%d cancel-guarded sends to a suspended tenant", n)
	}
	if len(e.mutating()) != 0 {
		t.Fatalf("mutating requests %v", e.mutating())
	}
	// The bind precedes the first request after the preview.
	binds := 0
	for _, c := range e.rec.calls() {
		if c.Inc == e.inc && len(c.Add) == 0 && len(c.Settle) == 0 && c.Auth == nil {
			binds++
			if c.FwSeq > e.arrivals("drop-plan")[1].Seq {
				t.Errorf("the bind was made after the second drop-plan read")
			}
		}
	}
	if binds != 1 {
		t.Errorf("%d bind calls, want 1", binds)
	}
	e.noUnguarded()
}

func TestDrainTenant_S5h_ResumedUnderDrainNotSuspended(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	dtTestSuspendedWithRun(e)
	dtTestRekeyAt(e, 1, func() {
		if st, body := e.fw.OpResumeDrained(e.tid, e.inc); st != 200 {
			t.Errorf("resume-drained = %d %s", st, body)
		}
	})
	err := e.runDefault()
	if !errors.Is(err, ErrNotSuspended) {
		t.Fatalf("err = %v, want ErrNotSuspended", err)
	}
	if n := len(e.mutating()); n != 0 {
		t.Fatalf("%d mutating requests, want 0", n)
	}
	e.noUnguarded()
}

// (o11): a preview that says suspended binds, sends nothing, and the drain is ready.
func TestDrainTenant_S5o11_SuspendedAtPreviewReturnsReady(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.OpSuspend(e.tid)
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	var first *dtTestCall
	for _, c := range e.rec.calls() {
		if c.Inc != 0 {
			c := c
			first = &c
			break
		}
	}
	if first == nil || first.Inc != e.inc || len(first.Add) != 0 || first.Auth != nil {
		t.Fatalf("first non-read Checkpoint = %+v, want the bind {Inc: %d}", first, e.inc)
	}
	if len(e.rec.writes()) != 0 || len(e.mutating()) != 0 {
		t.Fatalf("writes %v, mutating %v", e.rec.writes(), e.mutating())
	}
	e.noUnguarded()
}

// (o11)(d): the id was dropped and recreated between the key check and the preview.
func TestDrainTenant_S5o11d_ReuseBetweenKeyCheckAndPreview(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	g := e.fw.Gate(fwMatch{Route: "drop-plan", Nth: 1})
	wait := dtTestGo(t, func(ctx context.Context) error {
		return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, e.opt)
	})
	e.fw.WaitArrived(g)
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != 200 {
		t.Fatalf("drop: %d %s", st, b)
	}
	e.fw.OpDeleteTombstone(e.tid)
	i2 := e.fw.OpRecreate(e.tid)
	e.fw.OpSuspend(e.tid)
	g.Release()
	err := wait()
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v, want ErrTenantReplaced", err)
	}
	if i2 == e.inc {
		t.Fatalf("recreated at the same incarnation %d", i2)
	}
	for _, c := range e.rec.calls() {
		if c.Inc != 0 || len(c.Add) != 0 || len(c.Settle) != 0 || c.Auth != nil {
			t.Errorf("Checkpoint call %+v: only the read form is allowed (D2)", c)
		}
	}
	if got := e.rec.mem(e.opt.DrainID).snapshot().Incarnation; got != 0 {
		t.Errorf("the record is bound to %d, want 0 (unbound)", got)
	}
	for _, route := range []string{"cancel-guarded", "core-set-enabled-guarded", "plugin-set-enabled-guarded", "suspend-drained", "drop-drained"} {
		if n := e.count(route); n != 0 {
			t.Errorf("%d %s requests, want 0", n, route)
		}
	}
	if !e.fw.Tenant(e.tid).Suspended || e.fw.Tenant(e.tid).Incarnation != i2 {
		t.Errorf("tenant after = %+v, want I2 suspended", e.fw.Tenant(e.tid))
	}
	e.noUnguarded()
}

func TestDrainTenant_S5o11d_ProbeWithoutHeaderIsLegacy(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{KeysLegacyNoHeader: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LegacyPlans < 1 || u.Incarnation != 0 {
		t.Fatalf("unsupported = %+v, want LegacyPlans >= 1, Incarnation 0", u)
	}
	if n := e.count("drop-plan"); n != 0 {
		t.Fatalf("%d drop-plan reads, want 0", n)
	}
	e.noUnguarded()
}

// (s1): a legacy preview binds nothing and sends nothing.
func TestDrainTenant_S5s1_LegacyPreview(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{LegacyDropPlan: true})
	e.fw.InsertRun(e.tid, fwRunSpec{})
	sched := e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "s", Enabled: true})
	u := dtTestAsUnsupported(t, e.runDefault())
	if u.LegacyPlans < 1 || u.Incarnation != 0 {
		t.Fatalf("unsupported = %+v, want LegacyPlans > 0, Incarnation 0", u)
	}
	if len(e.mutating()) != 0 || !e.scheduleEnabled(sched) {
		t.Fatalf("mutating requests %v, schedule enabled %v", e.mutating(), e.scheduleEnabled(sched))
	}
	for _, c := range e.rec.calls() {
		if c.Inc != 0 || len(c.Add) != 0 || c.Auth != nil {
			t.Errorf("Checkpoint call %+v on a legacy preview", c)
		}
	}
	e.noUnguarded()
}

// (s1): a reply that flips legacy and current sends only after a current read with no legacy read between.
func TestDrainTenant_S5s1_AlternatingLegacyAndCurrent(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{LegacyDropPlan: true})
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true})
	e.opt.StallAfter = 10 * time.Minute
	type flip struct {
		seq    int
		legacy bool
	}
	flips := []flip{{0, true}}
	ticks := 0
	e.fw.Clock.OnTick(func(time.Time) {
		ticks++
		legacy := ticks%2 == 0 // round 1 legacy, round 2 current, round 3 legacy, ...
		flips = append(flips, flip{len(e.fw.Log()), legacy})
		e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = legacy })
	})
	if err := e.runDefault(); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	legacyAt := func(seq int) bool {
		l := true
		for _, f := range flips {
			if f.seq < seq {
				l = f.legacy
			}
		}
		return l
	}
	plans := e.arrivals("drop-plan")
	sends := 0
	for _, r := range e.mutating() {
		var latest *fwRequest
		for i := range plans {
			if plans[i].Seq < r.Seq {
				latest = &plans[i]
			}
		}
		sends++
		if latest == nil || legacyAt(latest.Seq) {
			t.Errorf("%s (Seq %d) was sent with no current read as the latest (latest plan %+v)", r.Route, r.Seq, latest)
		}
	}
	if sends == 0 || e.count("suspend-drained") != 1 {
		t.Errorf("%d mutating sends and %d suspend-drained, want a suspend", sends, e.count("suspend-drained"))
	}
	e.noUnguarded()
}
