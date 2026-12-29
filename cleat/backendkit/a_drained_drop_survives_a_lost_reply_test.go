package backendkit

// Design (o9): a drop-drained reply lost in transit, and what a restart, a stranger's tenant, a replaced tenant and a
// held request make of it. Each leg is stated fenced and ClockOnly.

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// lostThenCancelled makes the first drop-drained commit and lose its reply, and cancels the call before the resend:
// the state of a helper that died after the drop. It returns the first call's error.
func (e *ddEnv) lostThenCancelled() error {
	e.t.Helper()
	e.fw.DropReply(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	e.fw.Clock.OnTick(func(time.Time) {
		if e.fw.Count("drop-drained", fwOriginHelper) >= 1 {
			cancel()
		}
	})
	_, err := e.runCtx(ctx)
	if _, _, ok := e.fw.Tombstone(e.tid); !ok {
		e.t.Fatalf("the first call left no tombstone: the drop did not commit (err %v)", err)
	}
	return err
}

// TestDropTenantDrained_o9_LostReplyResendsTheIdenticalBody: the worker commits the drop and the reply is lost. The
// helper resends the identical body and headers and returns already_dropped with the tombstone's audit heads; the record
// saw one authorizing call.
func TestDropTenantDrained_o9_LostReplyResendsTheIdenticalBody(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		e.fw.DropReply(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
		res, err := e.run()
		if err != nil || !res.AlreadyDropped || res.Replaced {
			t.Fatalf("got %+v, %v, want AlreadyDropped", res, err)
		}
		if want := ddHeads(e.tid, e.inc); !reflect.DeepEqual(res.Heads, want) {
			t.Errorf("heads = %+v, want the tombstone's %+v", res.Heads, want)
		}
		drops := e.drops()
		if len(drops) != 2 {
			t.Fatalf("drop-drained arrivals = %d, want 2", len(drops))
		}
		e.assertIdentical(drops)
		if n := e.dropAuths(); n != 1 {
			t.Errorf("authorizing calls = %d, want 1: a resend is never a new authorization", n)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o9_Restart: the helper died after the drop. A fresh call reads the record once (the read form),
// reads drop-plan 404, resends LastDrop with the same bytes and returns the same heads, with no second authorization.
func TestDropTenantDrained_o9_Restart(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		if err := e.lostThenCancelled(); !errors.Is(err, context.Canceled) {
			t.Fatalf("first call err = %v, want a cancellation", err)
		}
		before := len(e.mem.log())
		res, err := e.run()
		if err != nil || !res.AlreadyDropped {
			t.Fatalf("restart got %+v, %v, want AlreadyDropped", res, err)
		}
		if want := ddHeads(e.tid, e.inc); !reflect.DeepEqual(res.Heads, want) {
			t.Errorf("heads = %+v, want the tombstone's %+v", res.Heads, want)
		}
		calls := e.mem.log()[before:]
		if len(calls) != 1 || calls[0].Inc != 0 || calls[0].Auth != nil || len(calls[0].Add) != 0 || len(calls[0].Settle) != 0 {
			t.Errorf("the restart's Checkpoint calls = %+v, want exactly one read-form call", calls)
		}
		drops := e.drops()
		if len(drops) != 2 {
			t.Fatalf("drop-drained arrivals = %d, want 2 (the lost one and the restart's resend)", len(drops))
		}
		e.assertIdentical(drops)
		if n := e.dropAuths(); n != 1 {
			t.Errorf("authorizing calls = %d, want 1 over both calls", n)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o9_NotOurs: a tenant this drain never dropped is gone. LastDrop is nil and drop-plan says 404, so
// the answer is ErrTenantNotFound and no drop-drained is sent.
func TestDropTenantDrained_o9_NotOurs(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode, ddNoAuth, ddLive)
		if st, b := e.fw.OpSuspendAndDrop(e.tid); st != 200 {
			t.Fatalf("operator drop: %d %s", st, b)
		}
		res, err := e.run()
		if !errors.Is(err, ErrTenantNotFound) || res.Heads != nil || res.Replaced {
			t.Errorf("got %+v, %v, want ErrTenantNotFound", res, err)
		}
		if n := len(e.drops()); n != 0 {
			t.Errorf("drop-drained arrivals = %d, want 0", n)
		}
		if n := e.dropAuths(); n != 0 {
			t.Errorf("authorizing calls = %d, want 0", n)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o9_ReplacedRestart: after the lost reply the id was handed to a new incarnation and suspended.
// A fresh call reads drop-plan live with another incarnation and returns ErrTenantReplaced with Replaced set; nothing
// more reaches the new tenant and no authorization is recorded.
func TestDropTenantDrained_o9_ReplacedRestart(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		if err := e.lostThenCancelled(); !errors.Is(err, context.Canceled) {
			t.Fatalf("first call err = %v, want a cancellation", err)
		}
		inc2 := e.recreate()
		arrivals := len(e.fw.Log())
		res, err := e.run()
		if !errors.Is(err, ErrTenantReplaced) || !res.Replaced {
			t.Fatalf("got %+v, %v, want ErrTenantReplaced with Replaced", res, err)
		}
		after := e.fw.Log()[arrivals:]
		if len(after) != 1 || after[0].Route != "drop-plan" {
			t.Errorf("requests after the restart began = %d (%v), want the one drop-plan read", len(after), after)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained arrivals = %d, want 1 (the first call's)", n)
		}
		if n := e.dropAuths(); n != 1 {
			t.Errorf("authorizing calls = %d, want 1 (the first call's)", n)
		}
		if snap := e.fw.Tenant(e.tid); !snap.Exists || snap.Incarnation != inc2 || !snap.Suspended {
			t.Errorf("the new tenant = %+v, want incarnation %d, suspended and untouched", snap, inc2)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_o9_HeldRequest: the first drop-drained is held on the worker; the id is dropped, handed to a new
// incarnation and suspended; the held request is released inside its not_after. The route refuses it, fenced with
// fence_moved and ClockOnly with incarnation_moved, and the new tenant is intact.
func TestDropTenantDrained_o9_HeldRequest(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		g := e.fw.Gate(fwMatch{Route: "drop-drained", Origin: fwOriginHelper})
		wait := e.runAsync()
		e.fw.WaitArrived(g)
		inc2 := e.reuse()
		g.Release()
		r := wait()
		if mode == ddFenced {
			if !errors.Is(r.err, ErrFenceMoved) {
				t.Errorf("err = %v, want ErrFenceMoved", r.err)
			}
		} else if !errors.Is(r.err, ErrTenantReplaced) || !r.res.Replaced {
			t.Errorf("got %+v, %v, want ErrTenantReplaced with Replaced", r.res, r.err)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained arrivals = %d, want 1", n)
		}
		if snap := e.fw.Tenant(e.tid); !snap.Exists || snap.Incarnation != inc2 || !snap.Suspended {
			t.Errorf("the new tenant = %+v, want incarnation %d, suspended and intact", snap, inc2)
		}
		e.assertWire()
	})
}
