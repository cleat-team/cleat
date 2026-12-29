package backendkit

// Design (o11) and (s2): DropTenantDrained acts only on the incarnation the record is bound to.

import (
	"errors"
	"testing"
)

// TestDropTenantDrained_o11a_FreshHelperDropsTheBoundIncarnation: a tenant suspended before the drain, its record bound
// by the bind-only Checkpoint. A fresh helper holding only the record sends drop-drained with the bound incarnation and
// its fence, and the tombstone is that incarnation's.
func TestDropTenantDrained_o11a_FreshHelperDropsTheBoundIncarnation(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode, ddNoAuth)
		res, err := e.run()
		if err != nil || res.Heads == nil {
			t.Fatalf("got %+v, %v, want the drop's heads", res, err)
		}
		drops := e.drops()
		if len(drops) != 1 {
			t.Fatalf("drop-drained sends = %d, want 1", len(drops))
		}
		body := ddParseBody(t, drops[0])
		if body.Incarnation != e.inc {
			t.Errorf("body incarnation = %d, want the bound %d", body.Incarnation, e.inc)
		}
		if mode == ddFenced && (body.Fence == nil || *body.Fence != e.fence) {
			t.Errorf("body fence = %v, want the plan's", body.Fence)
		}
		if inc, _, ok := e.fw.Tombstone(e.tid); !ok || inc != e.inc {
			t.Errorf("tombstone incarnation = %d (present %v), want %d", inc, ok, e.inc)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o11b_ReuseDuringHandoffIsReplaced: between the drain and the drop, an operator dropped the
// incarnation the record is bound to and handed the id to a new one, suspended and settled. The read names it, the
// record holds no drop to resend, and the answer is ErrTenantReplaced with nothing authorized or sent.
func TestDropTenantDrained_o11b_ReuseDuringHandoffIsReplaced(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode, ddNoAuth)
		inc2 := e.reuse()
		_, err := e.run()
		if !errors.Is(err, ErrTenantReplaced) {
			t.Fatalf("err = %v, want ErrTenantReplaced", err)
		}
		if n := len(e.drops()) + e.dropAuths(); n != 0 {
			t.Errorf("drop-drained sends and authorizing calls = %d, want 0", n)
		}
		if snap := e.fw.Tenant(e.tid); !snap.Exists || snap.Incarnation != inc2 || !snap.Suspended {
			t.Errorf("the new tenant = %+v, want incarnation %d, present and suspended", snap, inc2)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o11c_UnboundRecordRefusedBeforeAnyRequest: with (b)'s reuse and a record bound to nothing, the
// helper returns ErrDrainUnbound before any request. It runs against the in-memory record and against a double that
// WOULD bind on an authorization, so it is the helper's refusal being tested.
func TestDropTenantDrained_o11c_UnboundRecordRefusedBeforeAnyRequest(t *testing.T) {
	for _, name := range []string{"mem", "binding"} {
		t.Run(name, func(t *testing.T) {
			e := ddSeed(t, ddFenced, ddNoBind)
			if name == "binding" {
				e.rec = ddBindingRecord{e.mem}
			}
			inc2 := e.reuse()
			arrivals := len(e.fw.Log())
			_, err := e.run()
			if !errors.Is(err, ErrDrainUnbound) {
				t.Fatalf("err = %v, want ErrDrainUnbound", err)
			}
			if after := e.fw.Log()[arrivals:]; len(after) != 0 {
				t.Errorf("requests after the call began = %v, want none", after)
			}
			if rec := e.mem.snapshot(); rec.Incarnation != 0 || rec.LastDrop != nil {
				t.Errorf("record = %+v, want it unchanged and unbound", rec)
			}
			if snap := e.fw.Tenant(e.tid); !snap.Exists || snap.Incarnation != inc2 || !snap.Suspended {
				t.Errorf("the new tenant = %+v, want incarnation %d, present and suspended", snap, inc2)
			}
			e.assertWire()
		})
	}
}

// TestDropTenantDrained_s2_LegacyPlanAfterBindIsUnsupported is design (s2): the record is bound and the worker answers a
// legacy drop-plan (no incarnation, now or fence). That is an unsupported fleet, never "another incarnation": no
// authorization, no drop-drained, and not ErrTenantReplaced.
func TestDropTenantDrained_s2_LegacyPlanAfterBindIsUnsupported(t *testing.T) {
	e := ddSeed(t, ddFenced, ddLive)
	e.fw.Set(func(o *fwOptions) { o.LegacyDropPlan = true })
	_, err := e.run()
	if errors.Is(err, ErrTenantReplaced) {
		t.Fatalf("err = %v: an absent incarnation is not another incarnation", err)
	}
	u := ddAs[*ErrDrainUnsupported](t, err)
	if u.LegacyPlans == 0 || u.Incarnation != e.inc {
		t.Errorf("unsupported = %+v, want LegacyPlans > 0 and incarnation %d", *u, e.inc)
	}
	if n := len(e.drops()) + e.dropAuths(); n != 0 {
		t.Errorf("drop-drained sends and authorizing calls = %d, want 0", n)
	}
	if n := len(e.helperArrivals("drop-plan")); n != 1 {
		t.Errorf("drop-plan reads = %d, want 1: a legacy reply stops the call at once", n)
	}
	e.assertWire()
}
