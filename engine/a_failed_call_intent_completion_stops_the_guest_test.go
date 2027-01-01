package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// cleat#5405. A write-ahead-intent call that was dispatched and whose completion (CompleteCallIntent) then failed returned an error to the guest and
// set nothing: recordEventPersisted does no flush, freshCallWithIntent does not go through recordEvent, and stopAfterFailedEventWrite (the only setter
// of eventWriteFailure, which stopBeforeNewWork reads at the NEXT fresh call) was reached only from recordEvent. So the guest went on to its next
// call with the dispatched call's outcome undurable, exactly the hole cleat#4160 closed for an ordinary event.
//
// MEASURED before the fix (2027-01-01, `go test ./engine -run TestAFailedCallIntentCompletionStopsTheGuest -count=1 -v`, stub store, no database):
// the known-positive was refused, the probe was not: the call after the failed completion returned 0x20000000000 (it ran; 2 calls executed), with
// eventWriteFailure nil and no suspension. The fix (freshCallWithIntent calls stopAfterFailedEventWrite) turned the probe green.
//
// The probe is stub-based (g3dStub): it measures the engine's handling of the store's error, not a real store's. A store-backed completion failure
// is not reproduced here and is UNMEASURED.

// intentFailureSession builds a session over a stub store that implements write-ahead intent and fails as configured; work.charge is declared
// write-ahead-intent and work.refund is a plain call.
func intentFailureSession(stub *g3dStub, caller ServiceCaller, extra ...EngineOption) *execSession {
	opts := append([]EngineOption{WithWorkflowID("wf-5405"), WithWorkflowStore(stub), WithWriteAheadIntentOps("work.charge")}, extra...)
	return &execSession{
		engine:     NewEngine(nil, caller, opts...),
		workflowID: "wf-5405", nowMs: time.Now().UnixMilli(), originalInput: `{}`,
		deferrals: map[string]string{}, queryState: map[string]string{},
	}
}

func TestAFailedCallIntentCompletionStopsTheGuestAtItsNextHostCall(t *testing.T) {
	// KNOWN-POSITIVE. The same "next fresh call is refused" assertion, after an ordinary failed flush. If this does not refuse, the probe below
	// cannot tell "not refused" from "this assertion cannot see a refusal", so nothing after it is a measurement.
	kp := t.Run("known-positive: an ordinary failed flush", func(t *testing.T) {
		s, caller, _ := writeFailureSession(t, 1000, errors.New("connection refused"))
		if got := s.DurableCall(hostCtx(), nil, "work", "charge", `{}`, 0, 256); got == callSuspendSentinel {
			t.Fatal("the call whose event failed to write was itself refused")
		}
		if got := s.DurableCall(hostCtx(), nil, "work", "refund", `{}`, 0, 256); got != callSuspendSentinel {
			t.Fatalf("the call after a failed flush returned %#x, want the stop %#x", got, int64(callSuspendSentinel))
		}
		if len(caller.calls) != 1 {
			t.Fatalf("%d calls executed, want 1", len(caller.calls))
		}
	})
	if !kp {
		t.Fatal("UNMEASURED: the known-positive was not refused, so the probe below cannot discriminate")
	}

	t.Run("probe: CompleteCallIntent fails after dispatch", func(t *testing.T) {
		stub := &g3dStub{completeErr: errors.New("connection refused")}
		caller := &mockCaller{}
		s := intentFailureSession(stub, caller)
		first := s.DurableCall(hostCtx(), nil, "work", "charge", `{}`, 0, 256)
		if first == callSuspendSentinel || errCodeOf(first) == 0 {
			t.Fatalf("the call whose completion failed returned %#x, want an error word that is not the stop", first)
		}
		if stub.completed != 1 || len(caller.calls) != 1 {
			t.Fatalf("completions=%d dispatched=%d, want 1 and 1: the probe did not reach the failing completion", stub.completed, len(caller.calls))
		}
		// The question, asserted FIRST: is the next fresh call refused, and does it dispatch nothing?
		second := s.DurableCall(hostCtx(), nil, "work", "refund", `{}`, 0, 256)
		if second != callSuspendSentinel {
			t.Errorf("the call after a failed intent completion returned %#x, want the stop %#x: the guest went on past an undurable outcome", second, int64(callSuspendSentinel))
		}
		if len(caller.calls) != 1 {
			t.Errorf("%d calls executed, want 1", len(caller.calls))
		}
		// Then the session state, with Errorf so none of it is skipped.
		if s.eventWriteFailure == nil {
			t.Errorf("eventWriteFailure is nil: the failed completion was not noted on the session")
		}
		// suspendErr is a *SuspendError, so a nil one would satisfy errors.As with a nil target: test it directly.
		if s.suspendErr == nil || time.Until(s.suspendErr.Until) <= 0 {
			t.Errorf("the run was not suspended into the future: %v", s.suspendErr)
		}
	})

	t.Run("control: a failed WriteCallIntent dispatched nothing and stops nothing", func(t *testing.T) {
		stub := &g3dStub{writeErr: errors.New("intent write refused")}
		caller := &mockCaller{}
		s := intentFailureSession(stub, caller)
		if first := s.DurableCall(hostCtx(), nil, "work", "charge", `{}`, 0, 256); first == callSuspendSentinel || errCodeOf(first) == 0 {
			t.Fatalf("the call whose intent write failed returned %#x, want an error word that is not the stop", first)
		}
		if len(caller.calls) != 0 || s.eventWriteFailure != nil || s.suspendErr != nil {
			t.Fatalf("dispatched=%d failure=%v suspendErr=%v; want 0, nil, nil: nothing was dispatched, so nothing is undurable", len(caller.calls), s.eventWriteFailure, s.suspendErr)
		}
		if second := s.DurableCall(hostCtx(), nil, "work", "refund", `{}`, 0, 256); second == callSuspendSentinel || len(caller.calls) != 1 {
			t.Fatalf("the call after a failed intent write returned %#x with %d dispatched, want it to run", second, len(caller.calls))
		}
	})

	t.Run("control: a lost fence on completion is not a failed write", func(t *testing.T) {
		stub := &g3dStub{completeErr: fmt.Errorf("completing: %w", ErrFenceLost)}
		s := intentFailureSession(stub, &mockCaller{})
		s.DurableCall(hostCtx(), nil, "work", "charge", `{}`, 0, 256)
		if stub.completed != 1 {
			t.Fatalf("completions=%d, want 1: the control did not reach the failing completion", stub.completed)
		}
		if s.eventWriteFailure != nil || s.suspendErr != nil {
			t.Fatalf("a lost fence was handled as a failed write: failure=%v suspendErr=%v", s.eventWriteFailure, s.suspendErr)
		}
	})

	t.Run("control: a hard stop mid-call is not a failed write", func(t *testing.T) {
		hardStop, stopNow := context.WithCancel(context.Background())
		defer stopNow()
		caller := &g3rCaller{}
		caller.learnKeys("wf-5405")
		caller.onAttempt = func(int) { stopNow() }
		stub := &g3dStub{completeErr: fmt.Errorf("completing: %w", context.Canceled)}
		s := intentFailureSession(stub, caller, WithHardStopSignal(hardStop), WithWriteAheadIntentOps("svc.op"))
		s.DurableCall(hostCtx(), nil, "svc", "op", `{}`, 0, 256)
		if stub.completed != 1 || caller.attempts != 1 {
			t.Fatalf("completions=%d attempts=%d, want 1 and 1: the control did not reach the failing completion", stub.completed, caller.attempts)
		}
		if s.eventWriteFailure != nil {
			t.Fatalf("a hard stop's cancelled completion was handled as a failed write: %v", s.eventWriteFailure)
		}
		if s.suspendErr != nil && strings.HasPrefix(s.suspendErr.Reason, "event write failed") {
			t.Fatalf("a hard stop's cancelled completion suspended the run as a failed write: %v", s.suspendErr)
		}
	})
}
