package backendkit

// Design (f2): the old allow-list refuses the drained routes to a provision key, and the helper must tell that from a
// real 403 and from a worker that lacks the route.

import (
	"net/http"
	"testing"
)

// TestDropTenantDrained_f2_GateRefusalsStallToUnsupported: the scope gate's 403 reaches drop-drained every round. It is
// read as an older worker, counted, and the stall rule ends the call with ErrDrainUnsupported; the tenant is untouched.
func TestDropTenantDrained_f2_GateRefusalsStallToUnsupported(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.Set(func(o *fwOptions) { o.Gate403 = true })
	_, err := e.run()
	u := ddAs[*ErrDrainUnsupported](t, err)
	if u.GateRefusals == 0 || u.Unguarded != 0 {
		t.Errorf("unsupported = %+v, want GateRefusals > 0 and no unguarded cause: a gate 403 is cause 4 only", *u)
	}
	if n := len(e.drops()); n < 12 {
		t.Errorf("drop-drained sends = %d, want one per round over StallAfter", n)
	}
	if !e.fw.Tenant(e.tid).Exists {
		t.Errorf("the tenant was dropped")
	}
	e.assertWire()
}

// TestDropTenantDrained_f2_DropPlan403IsForbidden: a 403 on the read is ErrDrainForbidden at once.
func TestDropTenantDrained_f2_DropPlan403IsForbidden(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.Set(func(o *fwOptions) { o.DropPlan403 = true })
	_, err := e.run()
	if err == nil || err.Error() != ErrDrainForbidden.Error() {
		t.Fatalf("err = %v, want ErrDrainForbidden", err)
	}
	if n := len(e.helperArrivals("drop-plan")) + len(e.drops()); n != 1 {
		t.Errorf("helper arrivals = %d, want exactly the one read", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_f2_Drained403OtherBodyIsForbidden: a 403 that is not the gate's body is a real refusal.
func TestDropTenantDrained_f2_Drained403OtherBodyIsForbidden(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.Script(fwMatch{Route: "drop-drained"}, fwReply{Status: http.StatusForbidden, Body: map[string]any{"error": "something else"}, Times: -1})
	_, err := e.run()
	if err == nil || err.Error() != ErrDrainForbidden.Error() {
		t.Fatalf("err = %v, want ErrDrainForbidden", err)
	}
	if n := len(e.drops()); n != 1 {
		t.Errorf("drop-drained sends = %d, want 1: nothing is sent after it", n)
	}
	e.assertWire()
}

// TestDropTenantDrained_UnguardedNotFoundStallsToUnsupported: a worker without the route answers an ordinary 404 with no
// `guarded`. That settles nothing, is counted as cause 1, and the call ends ErrDrainUnsupported, not "dropped".
func TestDropTenantDrained_UnguardedNotFoundStallsToUnsupported(t *testing.T) {
	e := ddSeed(t, ddFenced)
	e.fw.Script(fwMatch{Route: "drop-drained"}, fwReply{Status: http.StatusNotFound, Body: map[string]any{"error": "not found"}, Times: -1})
	_, err := e.run()
	if u := ddAs[*ErrDrainUnsupported](t, err); u.Unguarded == 0 {
		t.Errorf("unsupported = %+v, want Unguarded > 0", *u)
	}
	if !e.fw.Tenant(e.tid).Exists {
		t.Errorf("the tenant was dropped")
	}
	e.assertWire()
}
