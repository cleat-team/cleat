//go:build cgo

// cleat#4539, the Python half: the component dispatchers for durable-wait.
//
// The Python SDK's own tests fake the binding, so they never reach
// decodeCallOutcome. These tests do, and the first one is a known-positive for
// the trap the whole change turns on: call-error 9 is packed with errCode 0,
// so decodeCallOutcome on its own reports the interrupted outcome as ok("D,K")
// and a Python workflow would take "D,K" for the claimed event.

package engine

import (
	"testing"
)

func dispatchWaitResumable(t *testing.T, h *mockHostHandler) payloadDispatchOutcome {
	t.Helper()
	b := &wasmtimeBackend{handler: h}
	out, err := b.cgotestDispatchPayload("dispatchWaitForEventResumable", "call",
		"webhook", "claim", "{}", `["event"]`, uint64(1000), uint64(0), uint64(0))
	if err != nil {
		t.Fatalf("dispatchWaitForEventResumable: %v", err)
	}
	return out
}

// TestComponentWaitResumableInterruptedOutcomeIsAnErrorNotAnEvent is the
// known-positive for the code-9 trap. Mutant (verified): delete the
// `byte(u>>8) == callErrorUpdatePending && byte(u) == 0` branch, and this test
// reports kind "ok" with payload "5,7" -- the workflow running on with the
// deadline text as its event.
func TestComponentWaitResumableInterruptedOutcomeIsAnErrorNotAnEvent(t *testing.T) {
	out := dispatchWaitResumable(t, &mockHostHandler{
		ret:           packDurableCallResult(3, callErrorUpdatePending, 0),
		waitEventText: "5,7",
	})
	if out.CallKind != "failed" {
		t.Fatalf("kind = %q, want %q: call-error 9 must not reach the guest as a successful event", out.CallKind, "failed")
	}
	if out.Code != uint32(callErrorUpdatePending) {
		t.Errorf("call-error code = %d, want %d", out.Code, callErrorUpdatePending)
	}
	if out.Payload != "5,7" {
		t.Errorf("payload = %q, want %q (the deadline and the attempt)", out.Payload, "5,7")
	}
}

// TestComponentWaitResumableStopIsSuspended pins the stop branch. Its mutant
// changes the OUTCOME (replace the dispatch tail with an unconditional ok
// write), not merely the branch's position: decodeCallOutcome tests the same
// bit by mask first, so moving or deleting the branch leaves this test green
// and would be a false falsification.
func TestComponentWaitResumableStopIsSuspended(t *testing.T) {
	out := dispatchWaitResumable(t, &mockHostHandler{ret: callSuspendSentinel})
	if out.CallKind != "suspended" {
		t.Fatalf("kind = %q, want %q", out.CallKind, "suspended")
	}
	if out.Payload != "" {
		t.Errorf("payload = %q, want empty", out.Payload)
	}
}

func TestComponentWaitResumableEventAndFailure(t *testing.T) {
	t.Run("event", func(t *testing.T) {
		out := dispatchWaitResumable(t, &mockHostHandler{
			ret:           packDurableCallResult(2, 0, 0),
			waitEventText: "{}",
		})
		if out.CallKind != "ok" {
			t.Fatalf("kind = %q, want ok", out.CallKind)
		}
		if out.Payload != "{}" {
			t.Errorf("payload = %q, want {}", out.Payload)
		}
	})
	t.Run("failure", func(t *testing.T) {
		out := dispatchWaitResumable(t, &mockHostHandler{
			ret:           packDurableCallResult(4, callErrorUnavailable, 1),
			waitEventText: "boom",
		})
		if out.CallKind != "failed" {
			t.Fatalf("kind = %q, want failed", out.CallKind)
		}
		if out.Code != uint32(callErrorUnavailable) {
			t.Errorf("call-error code = %d, want %d", out.Code, callErrorUnavailable)
		}
		if out.Payload != "boom" {
			t.Errorf("payload = %q, want boom", out.Payload)
		}
	})
}

// TestComponentWaitForEventReportsAFailureTheSameWay is a control: the old,
// non-resumable import has no code-9 branch (the host never packs 9 for it),
// and this pins that its behaviour is unchanged -- a failure is still a
// failure. It has no mutant of its own, because there is no line in that
// dispatcher whose removal turns a failure into an event; the pair that shows
// the code-9 branch belongs to the resumable call only is
// TestComponentWaitResumableInterruptedOutcomeIsAnErrorNotAnEvent (red when the
// branch is deleted) beside this test (green).
func TestComponentWaitForEventReportsAFailureTheSameWay(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{
		ret:           packDurableCallResult(4, callErrorUnavailable, 1),
		waitEventText: "boom",
	}}
	out, err := b.cgotestDispatchPayload("dispatchWaitForEvent", "call",
		"webhook", "claim", "{}", `["event"]`, uint64(1000))
	if err != nil {
		t.Fatalf("dispatchWaitForEvent: %v", err)
	}
	if out.CallKind != "failed" {
		t.Fatalf("kind = %q, want failed", out.CallKind)
	}
	if out.Code != uint32(callErrorUnavailable) {
		t.Errorf("call-error code = %d, want %d", out.Code, callErrorUnavailable)
	}
	if out.Payload != "boom" {
		t.Errorf("payload = %q, want boom", out.Payload)
	}
}
