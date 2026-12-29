package backendkit

// Two guards of DropTenantDrained that no conforming double reaches (cleat#3552 S5-4, review round 1): ddRecorded, which
// refuses a Checkpoint reply that does not hold the authorization it was given, and ddRetryable, which decides which
// failed drop-plan reads are polled again and which end the call.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// ddTamperRecord is a record double that records the authorization honestly in the wrapped memDrainRecord and then
// hands the caller a LastDrop that tamper chose: a record that does not hold what it was given.
type ddTamperRecord struct {
	*memDrainRecord
	tamper func(got Authorization) *Authorization
}

func (r ddTamperRecord) Checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	rec, err := r.memDrainRecord.Checkpoint(ctx, drainID, inc, add, settle, auth)
	if err == nil && auth != nil && auth.Route == drainRouteDrop && rec.LastDrop != nil {
		rec.LastDrop = r.tamper(*rec.LastDrop)
	}
	return rec, err
}

// TestDropTenantDrained_RecordThatDoesNotHoldTheAuthorizationIsRefused: a Checkpoint reply whose LastDrop is absent, or
// differs from the authorization just passed in route, incarnation, fence or a later not_after, stops the call with
// ErrInvalidDrainOptions and nothing sent to drop-drained.
func TestDropTenantDrained_RecordThatDoesNotHoldTheAuthorizationIsRefused(t *testing.T) {
	later := func(a Authorization) *Authorization { a.NotAfter = a.NotAfter.Add(time.Second); return &a }
	cases := []struct {
		name   string
		mode   ddMode
		tamper func(got Authorization) *Authorization
	}{
		{"absent", ddFenced, func(Authorization) *Authorization { return nil }},
		{"route", ddFenced, func(a Authorization) *Authorization { a.Route = drainRouteSuspend; return &a }},
		{"incarnation", ddFenced, func(a Authorization) *Authorization { a.Incarnation++; return &a }},
		{"fenceValue", ddFenced, func(a Authorization) *Authorization { f := *a.Fence + 1; a.Fence = &f; return &a }},
		{"fenceDropped", ddFenced, func(a Authorization) *Authorization { a.Fence = nil; return &a }},
		{"fenceAdded", ddClockOnly, func(a Authorization) *Authorization { f := int64(7); a.Fence = &f; return &a }},
		{"laterNotAfter", ddFenced, later},
		{"laterNotAfterUnfenced", ddClockOnly, later},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := ddSeed(t, c.mode)
			e.rec = ddTamperRecord{memDrainRecord: e.mem, tamper: c.tamper}
			_, err := e.run()
			if !errors.Is(err, ErrInvalidDrainOptions) {
				t.Fatalf("err = %v, want ErrInvalidDrainOptions", err)
			}
			if n := len(e.drops()); n != 0 {
				t.Errorf("drop-drained sends = %d, want 0", n)
			}
			e.assertWire()
		})
	}
}

// TestDropTenantDrained_RecordWithAnEarlierNotAfterIsAccepted: a store of lower precision moves not_after earlier,
// which is the safe way, so the call proceeds and sends the RECORDED request, not the authorized one.
func TestDropTenantDrained_RecordWithAnEarlierNotAfterIsAccepted(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		var recorded time.Time
		e.rec = ddTamperRecord{memDrainRecord: e.mem, tamper: func(a Authorization) *Authorization {
			a.NotAfter = a.NotAfter.Add(-time.Second)
			recorded = a.NotAfter
			return &a
		}}
		res, err := e.run()
		if err != nil || res.Heads == nil {
			t.Fatalf("got %+v, %v, want the drop's heads", res, err)
		}
		drops := e.drops()
		if len(drops) != 1 {
			t.Fatalf("drop-drained sends = %d, want 1", len(drops))
		}
		got, perr := time.Parse(time.RFC3339Nano, ddParseBody(t, drops[0]).NotAfter)
		if perr != nil || !got.Equal(recorded) {
			t.Errorf("sent not_after = %v (%v), want the recorded %v", got, perr, recorded)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_DropPlanTransportErrorIsRetried: a drop-plan read whose connection is closed with nothing
// written says nothing about the tenant (a *url.Error); the round observes nothing and the next read goes on to drop it.
func TestDropTenantDrained_DropPlanTransportErrorIsRetried(t *testing.T) {
	ddEach(t, func(t *testing.T, mode ddMode) {
		e := ddSeed(t, mode)
		e.fw.DropReply(fwMatch{Route: "drop-plan", Origin: fwOriginHelper})
		res, err := e.run()
		if err != nil || res.Heads == nil {
			t.Fatalf("got %+v, %v, want the drop's heads", res, err)
		}
		if n := len(e.helperArrivals("drop-plan")); n < 2 {
			t.Errorf("drop-plan reads = %d, want at least 2 (the lost one and the retry)", n)
		}
		if n := len(e.drops()); n != 1 {
			t.Errorf("drop-drained sends = %d, want 1", n)
		}
		e.assertWire()
	})
}

// TestDropTenantDrained_DropPlanAnswerThatIsNotRetryableEndsTheCall: a 4xx other than the three the plan reader names,
// and a 200 whose body is not the plan, are answers a repeat cannot change: the call returns the error at once, with
// one read and nothing sent to drop-drained.
func TestDropTenantDrained_DropPlanAnswerThatIsNotRetryableEndsTheCall(t *testing.T) {
	cases := []struct {
		name  string
		reply fwReply
		check func(t *testing.T, err error)
	}{
		{"409", fwReply{Status: http.StatusConflict, Times: -1}, func(t *testing.T, err error) {
			var ue *UpstreamStatusError
			if !errors.As(err, &ue) || ue.Status != http.StatusConflict {
				t.Errorf("err = %v, want *UpstreamStatusError{409}", err)
			}
		}},
		{"undecodable200", fwReply{Status: http.StatusOK, Body: "<html>not a plan</html>", Times: -1}, func(t *testing.T, err error) {
			if err == nil {
				t.Errorf("err = nil, want a decode error")
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := ddSeed(t, ddFenced)
			e.fw.Script(fwMatch{Route: "drop-plan", Origin: fwOriginHelper}, c.reply)
			_, err := e.run()
			if err == nil {
				t.Fatalf("err = nil, want the read's error")
			}
			c.check(t, err)
			if n := len(e.helperArrivals("drop-plan")); n != 1 {
				t.Errorf("drop-plan reads = %d, want 1: the call must end at once", n)
			}
			if n := len(e.drops()); n != 0 {
				t.Errorf("drop-drained sends = %d, want 0", n)
			}
			e.assertWire()
		})
	}
}
