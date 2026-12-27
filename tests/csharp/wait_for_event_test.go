//go:build cgo

package csharp

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5202: HostCalls.WaitForEvent and WaitForEventMs (packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs), through the real engine and
// wasmtime backend, against a claim-shaped plugin function (claimplug/claim: {"found":true,"payload":...} once the test sets the flag, and
// {"found":false} before). The entry is conformance/GroupW.cs.
//
// WHAT THIS HOLDS, AND WHAT IT DOES NOT. Each case is run as separate wakes of one history, as the worker runs them: a fresh segment, then a
// REPLAY of the history it returned, with the store or the flag changed in between. There is no virtual clock; the one case that needs a
// clock (the timeout) moves the recorded rows back instead, as the group tests above do (moveRecordsBack). The two-interruptions case and
// the slice schedule are the engine's and the Python/Rust/TypeScript halves' to measure (engine/python_wait_for_event_update_wake_test.go,
// tests/typescript/typescript_wait_for_event_update_wake_test.go): what is checked here is the C# half of the protocol, which is the
// interruption's "D,K" payload being parsed, the update being served, and the call being made again with the host's own deadline and attempt.

const waitEntry = "w_wait_for_event"

// waitWorld is the plugin and the update store of one test. found is the claim function's state.
type waitWorld struct {
	claims atomic.Int32
	found  atomic.Bool
	store  *fakeUpdateStore
}

func newWaitWorld(t *testing.T) *waitWorld {
	t.Helper()
	return &waitWorld{store: newFakeUpdateStore()}
}

func (w *waitWorld) options(t *testing.T) []engine.EngineOption {
	t.Helper()
	pr := engine.NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(context.Context, string) (string, error) {
		w.claims.Add(1)
		if w.found.Load() {
			return `{"found":true,"payload":"E"}`, nil
		}
		return `{"found":false}`, nil
	}); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	return append(withUpdates(w.store), engine.WithPluginRegistry(pr))
}

func waitInput(timeoutMs int64, span string) string {
	b, _ := json.Marshal(map[string]any{
		"plugin": "claimplug", "function": "claim", "names": []string{"claim"}, "timeoutMs": timeoutMs, "span": span,
	})
	return string(b)
}

// eventTypes lists a history's rows, for a failure message.
func eventTypes(h []engine.EventRecord) []engine.EventType {
	out := make([]engine.EventType, len(h))
	for i := range h {
		out[i] = h[i].EventType
	}
	return out
}

// An event the plugin claims is returned by both entry shapes: WaitForEventMs and WaitForEvent(TimeSpan).
func TestCSharpWaitForEventReturnsTheClaimedEvent(t *testing.T) {
	for _, span := range []string{"ms", "timespan"} {
		t.Run(span, func(t *testing.T) {
			w := newWaitWorld(t)
			w.found.Store(true)
			res := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-claim-" + span, Input: waitInput(60_000, span), Options: w.options(t)})
			got := mustFinish(t, res)
			event, _ := got["event"].(string)
			if !strings.Contains(event, "E") {
				t.Fatalf("the wait returned %v, want the event the plugin claimed (payload E)", got)
			}
			if n := w.claims.Load(); n != 1 {
				t.Errorf("the claim function was called %d time(s), want 1", n)
			}
		})
	}
}

// A wait with nothing to deliver suspends the run, and a wake after its deadline fails it with the host's timeout: code 2, which is
// callErrorUnavailable (engine/wait_for_event.go packs callFailureCode, engine/callerrors.go:86), so the exception is the TRANSIENT family.
func TestCSharpWaitForEventTimeoutIsCode2AndTransient(t *testing.T) {
	w := newWaitWorld(t)
	in := waitInput(1000, "ms")
	first := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-timeout", Input: in, Options: w.options(t)})
	if first.Err != nil || first.Suspended == nil {
		t.Fatalf("a wait with nothing to claim should suspend: err=%v suspended=%v result=%q", first.Err, first.Suspended != nil, first.Result)
	}
	// Move every recorded row back past the 1000 ms budget, so the replay is the wake after the deadline.
	hist := first.History
	for i := range hist {
		hist[i].TimestampMs -= 5_000
	}
	second := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-timeout", Input: in, Options: w.options(t), Replay: hist})
	got := mustFinish(t, second)
	if got["failed"] != true || got["code"] != float64(2) || got["retryable"] != true {
		t.Fatalf("the wait ended with %v (rows %v), want failed, code 2, retryable", got, eventTypes(second.History))
	}
	if text, _ := got["text"].(string); !strings.Contains(text, "claimplug") {
		t.Errorf("the failure text is %q, want the host's timeout naming the plugin function", text)
	}
}

// An update that arrives while the wait is suspended is served at the wake that follows it, and the wait is made again with the host's own D and K:
// the resumed await ends where the interrupted slice would have, not a restarted one. The history is moved back 2 s first, so the update "arrives"
// 2 s into a slice that is 6 s long: a call that resumed with D=0, K=0 would start a NEW 6 s slice, and the carried one has about 4 s left.
func TestCSharpWaitForEventAnUpdateMidWaitIsServedAndTheWaitKeepsItsDeadline(t *testing.T) {
	w := newWaitWorld(t)
	in := waitInput(60_000, "ms")
	first := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-update", Input: in, Options: w.options(t)})
	if first.Err != nil || first.Suspended == nil {
		t.Fatalf("PRECONDITION FAILED: the fresh wait should suspend: err=%v suspended=%v result=%q", first.Err, first.Suspended != nil, first.Result)
	}
	hist := first.History
	last := len(hist) - 1
	if hist[last].EventType != engine.EventTypeAwaitSignals {
		t.Fatalf("PRECONDITION FAILED: the history should end at the wait's await_signals, got %v", eventTypes(hist))
	}
	sliceMs := hist[last].TimeoutMs
	for i := range hist {
		hist[i].TimestampMs -= 2_000
	}
	req, prom := w.store.add("echo", "mid-wait")
	second := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-update", Input: in, Options: w.options(t), Replay: hist})
	if second.Err != nil {
		t.Fatalf("the wake failed: %v", second.Err)
	}
	if second.Suspended == nil {
		t.Fatalf("the wake finished (%s); the wait has 58 s left and nothing to claim, so it should suspend again", second.Result)
	}
	result, errMsg, done := w.store.outcome(req)
	if !done || result != `"echo:mid-wait"` || errMsg != "" {
		t.Fatalf("the update was settled as (%q, %q, done=%v), want it served at this wake. Rows %v", result, errMsg, done, eventTypes(second.History))
	}
	if _, ok := w.store.resolved[prom]; !ok {
		t.Errorf("the caller's promise was not resolved (resolved=%v rejected=%v)", w.store.resolved, w.store.rejected)
	}
	rows := eventTypes(second.History)
	n := len(rows)
	if n < 5 || rows[n-1] != engine.EventTypeAwaitSignals || rows[n-2] != engine.EventTypePluginCall || rows[n-3] != engine.EventTypeUpdateCompleted {
		t.Fatalf("the wake should end [... update_completed plugin_call await_signals]; rows %v", rows)
	}
	if !second.History[n-4].UpdateInterruptsWait {
		t.Errorf("the update_received row is not marked UpdateInterruptsWait: the host did not interrupt the wait, the guest's own dispatch served it. Rows %v", rows)
	}
	if sliceMs < 5_000 {
		t.Fatalf("PRECONDITION FAILED: the first slice is %d ms, want the 6000 ms schedule", sliceMs)
	}
	// The resumed await takes the interrupted slice's own deadline (the host's D and K), so its budget is that deadline less the
	// resumed row's own timestamp. It is derived from the rows' timestamps and not from the wall clock, which the test does not control.
	// A restarted wait would carry a fresh slice (about sliceMs), thousands of ms from this.
	cur := second.History[n-1]
	want := hist[last].TimestampMs + hist[last].TimeoutMs - cur.TimestampMs
	if d := cur.TimeoutMs - want; d > 250 || d < -250 {
		t.Errorf("the resumed await has TimeoutMs %d, want the interrupted slice's remainder %d (off by %d), not a restarted %d", cur.TimeoutMs, want, d, sliceMs)
	}
}

// A timeout the wire cannot carry safely is refused by the SDK before any host call, and before any update is served: a pending update is
// still pending afterwards, and the plugin was never asked. The three shapes: above 100 years in ms, the same through WaitForEvent(TimeSpan),
// and Timeout.InfiniteTimeSpan, which has no meaning for a wait that packs an absolute deadline.
func TestCSharpWaitForEventRefusesAnOverCapOrInfiniteTimeoutBeforeAnyCall(t *testing.T) {
	const overCapMs = int64(100*365*24*60*60*1000) + 1
	for _, tc := range []struct {
		name, span string
		ms         int64
		param      string
	}{
		{"over the cap, ms", "ms", overCapMs, "timeoutMs"},
		{"over the cap, timespan", "timespan", overCapMs, "timeoutMs"},
		{"infinite", "infinite", 0, "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWaitWorld(t)
			req, _ := w.store.add("echo", "must-stay-pending")
			res := runConformanceEntry(t, waitEntry, entryRun{WorkflowID: "wf-wait-refused", Input: waitInput(tc.ms, tc.span), Options: w.options(t)})
			got := mustFinish(t, res)
			if got["invalid"] != tc.param {
				t.Fatalf("got %v, want the SDK to refuse parameter %s", got, tc.param)
			}
			if n := w.claims.Load(); n != 0 {
				t.Errorf("the plugin was asked %d time(s), want 0", n)
			}
			if _, _, done := w.store.outcome(req); done {
				t.Errorf("the pending update was served on the way to a refused wait: the argument must be refused BEFORE the dispatch")
			}
		})
	}
}
