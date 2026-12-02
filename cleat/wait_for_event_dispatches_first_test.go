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
