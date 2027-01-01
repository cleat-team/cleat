package cleat

import (
	"reflect"
	"testing"
	"time"
)

// cleat#4539 step 1, on the engine-hook path: the order a worker's guest sees. cleattest runs the fallback loop, so it cannot show it.
// The WaitForEvent hook stands in for the engine's export; the update primitives are fakes that record their calls.
func TestWaitForEventPollsForUpdatesBeforeItCallsTheEngineHook(t *testing.T) {
	var events []string
	delivered := false
	h := NewHostCalls(HostCallsOptions{
		PollUpdate: func() (string, bool, error) {
			events = append(events, "poll")
			if delivered {
				return "", false, nil
			}
			delivered = true
			return `{"name":"bump","payload":"{}","request_id":"r1"}`, true, nil
		},
		CompleteUpdate: func(requestID, resultJSON, errMsg string) error {
			events = append(events, "complete")
			return nil
		},
		WaitForEvent: func(string, string, string, []string, int64) (string, error) {
			events = append(events, "wait")
			return `{"found":true}`, nil
		},
	})
	h.RegisterUpdateHandler("bump", func(string) (JSONResult, error) {
		events = append(events, "handler")
		return RawJSON(`{}`)
	}, nil)

	if _, err := h.WaitForEvent("webhook-ingest", "await_webhook", "{}", []string{"__evt:payment"}, time.Minute); err != nil {
		t.Fatalf("WaitForEvent: %v", err)
	}
	want := []string{"poll", "handler", "complete", "poll", "wait"}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("update primitives and the engine hook ran in the order %v, want %v: a pending update must be handled before the wait is called (cleat#4539 step 1)", events, want)
	}
}

// cleat#5181: when both wait hooks are set, as a compiled Go module sets them (wasm.TestWaitForEventImportsBothWaitHooks), WaitForEvent dispatches the
// resumable hook and the plain one is never called. That is why the conformance suite records core:cleat_wait_for_event as a permanent departure for Go.
func TestWaitForEventDispatchesOnlyTheResumableHookWhenBothAreSet(t *testing.T) {
	var resumable, plain int
	h := NewHostCalls(HostCallsOptions{
		WaitForEventResumable: func(string, string, string, []string, int64, int64, int64) (string, bool, int64, int64, error) {
			resumable++
			return `{"found":true}`, false, 0, 0, nil
		},
		WaitForEvent: func(string, string, string, []string, int64) (string, error) {
			plain++
			return `{"found":true}`, nil
		},
	})
	if _, err := h.WaitForEvent("webhook-ingest", "await_webhook", "{}", []string{"__evt:payment"}, time.Minute); err != nil {
		t.Fatalf("WaitForEvent: %v", err)
	}
	if resumable != 1 || plain != 0 {
		t.Errorf("resumable hook called %d times and plain hook %d, want 1 and 0", resumable, plain)
	}
}

// cleat#5183: a timeout that is refused (zero or negative once converted to milliseconds, or under a millisecond) errors BEFORE the dispatch point, so
// a pending update handler does not run on the way to the error and the poll does not land inside the call's own bracket. The poll is the fake's
// PollUpdate; the control is the ordinary wait above, which still polls first.
func TestWaitForEventRefusesANonPositiveTimeoutBeforeItPollsForUpdates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{"zero", 0},
		{"negative", -time.Millisecond},
		{"under a millisecond", 500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			h := NewHostCalls(HostCallsOptions{
				PollUpdate: func() (string, bool, error) {
					events = append(events, "poll")
					return "", false, nil
				},
				CompleteUpdate: func(string, string, string) error { return nil },
				WaitForEventResumable: func(string, string, string, []string, int64, int64, int64) (string, bool, int64, int64, error) {
					events = append(events, "wait")
					return `{"found":true}`, false, 0, 0, nil
				},
			})
			// A handler is registered, because DispatchUpdates returns before it polls when there is none: without one this test could not tell the orders apart.
			h.RegisterUpdateHandler("bump", func(string) (JSONResult, error) { return RawJSON(`{}`) }, nil)
			if _, err := h.WaitForEvent("webhook-ingest", "await_webhook", "{}", []string{"__evt:payment"}, tc.timeout); err == nil {
				t.Fatalf("a timeout of %s was accepted", tc.timeout)
			}
			if len(events) != 0 {
				t.Errorf("a refused timeout still ran %v: it must error before it polls for updates or calls the host", events)
			}
		})
	}
}
