package backendkit

// RestoreSchedules: the key check and (o10)'s published-key legs (cleat#3552, child cleat-3552-s5-5-restore-schedules).
// "Between passes" needs BackOutDrain and is child 6's.

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// rsWantKeyLost asserts the lost key's identity: *TenantKeyLostError, matching ErrTenantKeyLost, with the record's IDs,
// and NOT *DrainKeyLostError, which is what a caller that made the drop-plan read gets.
func rsWantKeyLost(t *testing.T, err error, ids []string) {
	t.Helper()
	var lost *TenantKeyLostError
	if !errors.As(err, &lost) || !errors.Is(err, ErrTenantKeyLost) {
		t.Fatalf("err %v, want *TenantKeyLostError", err)
	}
	if len(lost.KeyIDs) != len(ids) || (len(ids) > 0 && lost.KeyIDs[0] != ids[0]) {
		t.Fatalf("KeyIDs %v, want %v", lost.KeyIDs, ids)
	}
	var dk *DrainKeyLostError
	if errors.As(err, &dk) {
		t.Fatalf("a drop-plan read is the caller's, not this helper's: %v", err)
	}
}

func TestRestoreSchedules_KeyLostAtStart(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	e.fw.storeKey(e.ks, e.id, StoredKey{KeyID: "kid-unknown", Secret: "not-a-key-the-worker-knows", Confirmed: true})
	_, err := e.restore([]ScheduleRef{a})
	rsWantKeyLost(t, err, []string{"kid-unknown"})
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 0 {
		t.Fatalf("%d drop-plan read(s)", n)
	}
	if n := rsWrites(e.fw); n != 0 {
		t.Fatalf("%d schedule write(s) with a key the worker refused", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_NoKeyRecord(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	_, err := NewProvisioner(e.base).RestoreSchedules(e.ctx, e.id, e.inc, &memoryKeyStore{}, e.base, []ScheduleRef{a})
	rsWantKeyLost(t, err, nil)
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d request(s): with no key there is nothing to probe with and no read to make", n)
	}
}

func TestRestoreSchedules_KeyLostMidPass(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b := e.core("sched-a"), e.core("sched-b")
	rec, _ := e.ks.Load(e.ctx, e.id)
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 2}, fwReply{Status: http.StatusUnauthorized, Body: map[string]any{"error": "invalid or revoked API key"}})
	res, err := e.restore([]ScheduleRef{a, b})
	rsWantKeyLost(t, err, []string{rec.Current.KeyID})
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{a})
	if n := rsWrites(e.fw); n != 2 {
		t.Fatalf("%d enable(s), want 2: the second was refused and the key store holds the same key", n)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 0 {
		t.Fatalf("%d drop-plan read(s)", n)
	}
	rsNoUnguarded(t, e.fw)
}

// A 401 whose reload yields a DIFFERENT key at the same incarnation: the new key is probed, then the SAME entry is sent
// again. The entry is not skipped.
func TestRestoreSchedules_RotationMidPassResends(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a, b := e.core("sched-a"), e.core("sched-b")
	e.hooks.after("/set-enabled-guarded", 1, func() { e.fw.MintTenantKey(e.id, e.ks) })
	e.fw.Script(fwMatch{Route: "core-set-enabled-guarded", Nth: 2}, fwReply{Status: http.StatusUnauthorized, Body: map[string]any{"error": "invalid or revoked API key"}})
	res, err := e.restore([]ScheduleRef{a, b})
	if err != nil {
		t.Fatalf("err %v", err)
	}
	rsWantRefs(t, "Enabled", res.Enabled, []ScheduleRef{a, b})
	if n := rsWrites(e.fw); n != 3 {
		t.Fatalf("%d enable(s), want 3: a, b (refused), b again", n)
	}
	if n := len(e.fw.Arrivals(fwMatch{Route: "keys-list"})); n != 2 {
		t.Fatalf("%d probe(s), want 2: the start, and the reloaded key", n)
	}
	if !e.enabled(b) {
		t.Fatal("the second schedule is not enabled")
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_ProbeWithoutHeader(t *testing.T) {
	e := rsNewEnv(t, fwOptions{KeysLegacyNoHeader: true})
	a := e.core("sched-a")
	_, err := e.restore([]ScheduleRef{a})
	var un *ErrDrainUnsupported
	if !errors.As(err, &un) || un.LegacyPlans != 1 {
		t.Fatalf("err %v, want *ErrDrainUnsupported{LegacyPlans: 1}", err)
	}
	if n := rsWrites(e.fw); n != 0 {
		t.Fatalf("%d schedule write(s) with a key that resolves to no incarnation", n)
	}
	rsNoUnguarded(t, e.fw)
}

func TestRestoreSchedules_ProbeKeyManagementRefused(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	e.fw.Script(fwMatch{Route: "keys-list"}, fwReply{Status: http.StatusForbidden, Body: map[string]any{"error": "no"}})
	_, err := e.restore([]ScheduleRef{a})
	if !errors.Is(err, ErrKeyManagementUnavailable) || errors.Is(err, ErrTenantKeyLost) {
		t.Fatalf("err %v, want ErrKeyManagementUnavailable and not a lost key", err)
	}
	if n := rsWrites(e.fw); n != 0 {
		t.Fatalf("%d schedule write(s)", n)
	}
}

func TestRestoreSchedules_ProbeTransportError(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	e.fw.DropReply(fwMatch{Route: "keys-list"})
	_, err := e.restore([]ScheduleRef{a})
	var un *ErrDrainUnsupported
	if err == nil || errors.Is(err, ErrTenantKeyLost) || errors.As(err, &un) {
		t.Fatalf("err %v: a lost reply is neither a lost key nor an unsupported fleet", err)
	}
	if n := rsWrites(e.fw); n != 0 {
		t.Fatalf("%d schedule write(s)", n)
	}
}

func TestRestoreSchedules_RecoveryInProgress(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	// A VALID key marked Recovery: only the flag can refuse it, so a probe sent would succeed.
	keyID, secret := e.fw.MintTenantKey(e.id, nil)
	e.fw.storeKey(e.ks, e.id, StoredKey{KeyID: keyID, Secret: secret, Recovery: true})
	_, err := e.restore([]ScheduleRef{a})
	if !errors.Is(err, ErrRecoveryInProgress) {
		t.Fatalf("err %v, want ErrRecoveryInProgress", err)
	}
	if n := len(e.fw.Log()); n != 0 {
		t.Fatalf("%d request(s)", n)
	}
}

// (o10), before pass 1: the key store already holds the NEW tenant's key. The probe resolves it to I2, the helper reads
// the plan once, and not one schedule request is made with it.
func TestRestoreSchedules_o10_PublishedKeyBeforePass1(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	saved := []ScheduleRef{e.core("sched-a"), e.plugin()}
	i2 := e.reuse(saved, true)
	res, dr, err := rsRestore(e.ctx, e.id, e.inc, e.ks, e.base, saved, nil)
	if !errors.Is(err, ErrTenantReplaced) || dr != (DropResult{}) {
		t.Fatalf("err %v, DropResult %+v, want ErrTenantReplaced and the zero DropResult", err, dr)
	}
	if n := rsI2Writes(e.fw, i2); n != 0 {
		t.Fatalf("%d schedule request(s) authenticated with I2's key", n)
	}
	// The probe necessarily sends I2's key once: that is how the key is found to be I2's. No schedule route is reached.
	if n := rsI2Probes(e.fw, i2); n != 1 {
		t.Fatalf("%d probe(s) with I2's key, want exactly 1", n)
	}
	if len(res.Enabled)+len(res.Missing)+len(res.Unproven) != 0 {
		t.Fatalf("%+v", res)
	}
	for _, s := range e.fw.Schedules() {
		if s.Tenant == e.id && s.Enabled {
			t.Fatalf("I2's schedule %+v was enabled", s)
		}
	}
	rsNoUnguarded(t, e.fw)
}

// (o10), mid-pass: after the first enable the tenant is dropped and recreated and I2's key is published. The next send
// is refused (the old key is dead), the reload yields I2's key, and that key is probed before it is used.
func TestRestoreSchedules_o10_PublishedKeyMidPass(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	saved := []ScheduleRef{e.core("sched-a"), e.core("sched-b")}
	var i2 int64
	e.hooks.after("/set-enabled-guarded", 1, func() { i2 = e.reuse(saved, true) })
	res, err := e.restore(saved)
	if !errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err %v, want ErrTenantReplaced", err)
	}
	if i2 == 0 {
		t.Fatal("the hook never ran")
	}
	rsWantRefs(t, "Enabled", res.Enabled, saved[:1])
	if n := rsI2Writes(e.fw, i2); n != 0 {
		t.Fatalf("%d schedule request(s) authenticated with I2's key", n)
	}
	if n := rsI2Probes(e.fw, i2); n != 1 {
		t.Fatalf("%d probe(s) with I2's key, want 1", n)
	}
	for _, s := range e.fw.Schedules() {
		if s.Tenant == e.id && s.Enabled {
			t.Fatalf("I2's schedule %+v was enabled", s)
		}
	}
	rsNoUnguarded(t, e.fw)
}

// The known-positive for the two legs above: a restore built from ks.Load with no check, sending the UNGUARDED /enable,
// does turn I2's schedule on. Without this, "I2's schedules stay disabled" would be true of a broken harness too.
func TestRestoreSchedules_o10_KnownPositiveUncheckedEnable(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	a := e.core("sched-a")
	e.reuse([]ScheduleRef{a}, true)
	rec, err := e.ks.Load(context.Background(), e.id)
	if err != nil || rec.Current == nil {
		t.Fatalf("load: %+v %v", rec, err)
	}
	st, _, body := e.fw.Do(rec.Current.Secret, http.MethodPost, "/api/schedules/"+a.ID+"/enable", nil, nil)
	if st != http.StatusOK {
		t.Fatalf("the unchecked enable: %d %s", st, body)
	}
	if !e.enabled(a) {
		t.Fatal("the unchecked write did not turn I2's schedule on: the legs above could not fail")
	}
}

// (o10), held after authentication: the first write resolves to I1 on arrival and is held while the id is reused. The
// worker refuses it under the tenant lock; the helper reads the plan once, sends nothing more, and I2 is untouched.
func TestRestoreSchedules_o10_HeldAfterAuthentication(t *testing.T) {
	e := rsNewEnv(t, fwOptions{})
	saved := []ScheduleRef{e.core("sched-a"), e.core("sched-b")}
	g := e.fw.Gate(fwMatch{Route: "core-set-enabled-guarded"})
	ch := rsAsync(e, saved)
	rsWaitGate(t, e, g, ch)
	i2 := e.reuse(saved, false)
	g.Release()
	r := rsAwait(t, e, ch)
	if !errors.Is(r.err, ErrTenantReplaced) {
		t.Fatalf("err %v, want ErrTenantReplaced", r.err)
	}
	if n := rsWrites(e.fw); n != 1 {
		t.Fatalf("%d schedule request(s), want exactly the held one", n)
	}
	if n := e.fw.Count("drop-plan", fwOriginHelper); n != 1 {
		t.Fatalf("%d drop-plan read(s), want 1", n)
	}
	if n := rsI2Writes(e.fw, i2); n != 0 {
		t.Fatalf("%d schedule request(s) authenticated with I2's key", n)
	}
	for _, s := range e.fw.Schedules() {
		if s.Tenant == e.id && s.Enabled {
			t.Fatalf("I2's schedule %+v was enabled", s)
		}
	}
	rsNoUnguarded(t, e.fw)
}
