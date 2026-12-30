package backendkit

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// A drop-plan preview that never answers with a plan is the error itself (plan D4): no run is known to be stuck, so
// the call must not end as ErrDrainBlocked, and nothing was sent, so a re-run is safe.
func TestDrainTenant_S5r_PreviewPersistent5xxReturnsTheError(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.Script(fwMatch{Route: "drop-plan"}, fwReply{Status: 503, Body: map[string]any{"error": "down"}, Times: -1})
	err := e.runDefault()
	var us *UpstreamStatusError
	if !errors.As(err, &us) || us.Status != http.StatusServiceUnavailable {
		t.Fatalf("err = %v (%T), want *UpstreamStatusError 503", err, err)
	}
	var b *ErrDrainBlocked
	if errors.As(err, &b) {
		t.Fatalf("a preview that never answered ended as ErrDrainBlocked %+v", b)
	}
	if n := e.count("drop-plan"); n != 1 {
		t.Fatalf("%d drop-plan reads, want 1", n)
	}
	if len(e.mutating()) != 0 {
		t.Fatalf("mutating requests %v", e.mutating())
	}
	e.noUnguarded()
}

func TestDrainTenant_S5r_PreviewTransportErrorReturnsTheError(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.DropReply(fwMatch{Route: "drop-plan"})
	err := e.runDefault()
	if err == nil {
		t.Fatal("err = nil, want the transport error")
	}
	var b *ErrDrainBlocked
	var u *ErrDrainUnsupported
	if errors.As(err, &b) || errors.As(err, &u) {
		t.Fatalf("a preview that never answered ended as %T: %v", err, err)
	}
	if len(e.mutating()) != 0 {
		t.Fatalf("mutating requests %v", e.mutating())
	}
	e.noUnguarded()
}

// A drop-plan that answers once and then keeps answering 5xx ends at the stall rule with the count it last read, never
// with a count nobody read.
func TestDrainTenant_S5r_MidDrainPersistent5xxKeepsTheLastCount(t *testing.T) {
	e := dtTestNewEnv(t, fwOptions{})
	e.fw.Clock.SetBound(10 * time.Minute)
	e.fw.InsertRun(e.tid, fwRunSpec{OwesDefers: true, SettleAfter: fwNever})
	e.fw.Script(fwMatch{Route: "drop-plan", Nth: 2}, fwReply{Status: 502, Body: map[string]any{"error": "bad gateway"}, Times: -1})
	b := dtTestAsBlocked(t, e.runDefault())
	if b.Unsettled != 1 {
		t.Fatalf("Unsettled = %d, want the 1 the last read gave", b.Unsettled)
	}
	if b.Phase != "live" || b.Incarnation != e.inc {
		t.Fatalf("blocked = %+v, want phase live at incarnation %d", b, e.inc)
	}
	e.noUnguarded()
}

// D1: a record whose read-form Checkpoint answers a state other than "draining" without an error is ErrDrainAbandoned
// before one request is sent. (The in-memory record refuses that state itself, so this needs its own Checkpoint.)
func TestDrainTenant_S5o11d_ReadFormStateNotDrainingIsAbandoned(t *testing.T) {
	for _, state := range []string{"restoring", "restored", "dropped"} {
		e := dtTestNewEnv(t, fwOptions{})
		before := len(e.fw.Log())
		e.opt.Checkpoint = func(context.Context, string, int64, []ScheduleRef, []ScheduleAck, *Authorization) (DrainRecord, error) {
			return DrainRecord{State: state}, nil
		}
		if err := e.runDefault(); !errors.Is(err, ErrDrainAbandoned) {
			t.Fatalf("state %q: err = %v, want ErrDrainAbandoned", state, err)
		}
		if n := len(e.fw.Log()) - before; n != 0 {
			t.Fatalf("state %q: %d requests were sent", state, n)
		}
	}
}
