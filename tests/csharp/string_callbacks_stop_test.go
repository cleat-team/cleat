//go:build cgo

package csharp

import (
	"errors"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5145, through the real C# SDK: durable-poll-update and set-scope return result<string, call-failure> now, and the SDK has to
// turn the failure half into the exceptions the promise calls already use. Before the change both returned the import straight out, which
// compiles and throws at runtime once the import is typed: a defer-segment stop -- which ExceptionInfo.IsSuspend does not peel out of a
// WitException -- killed the run and dropped the cleanup, the exact harm cleat#5170 removed for CreatePromise.
//
// Separate top-level functions on purpose, as in the rest of the group: a t.Run loop skips as subtests while its parent reports PASS.

// deferSegmentRefusedCleanly asserts the shape both defer-segment tests share: the run is suspended and not failed, the defer body ran
// exactly once and saw nothing (so the guest did not run on past the refused call), and the call after it never happened.
func deferSegmentRefusedCleanly(t *testing.T, seg conformanceResult, call string) {
	t.Helper()
	if seg.Err != nil {
		t.Fatalf("the defer segment failed: %v (a stop the SDK does not unwind surfaces here, and drops the cleanup)", seg.Err)
	}
	if seg.Suspended == nil {
		t.Fatalf("the segment did not suspend: the %s in a defer segment must reach the guest as err(suspended); result = %q", call, seg.Result)
	}
	var saw []string
	for _, op := range opsOf(seg) {
		switch {
		case op == "svc/after":
			t.Errorf("the guest ran on past the refused %s and made svc/after: %v", call, opsOf(seg))
		case strings.HasPrefix(op, "svc/saw-"):
			saw = append(saw, op)
		}
	}
	if len(saw) != 1 {
		t.Fatalf("the defer body ran %d times, want exactly once; calls = %v", len(saw), opsOf(seg))
	}
	if saw[0] != "svc/saw-" {
		t.Errorf("the defer body saw %q, want svc/saw- (nothing): the guest ran past the %s before it was unwound", saw[0], call)
	}
}

// C1. The suspend case, and the reason SetScope needs the try/catch.
func TestCSharpGroupDSetScopeInADeferSegmentStopsTheGuestAndDrains(t *testing.T) {
	st := newFakeKeyStore()
	seg := runConformanceEntry(t, "d_set_scope_after_defer", entryRun{
		WorkflowID: "wf-ss-defer",
		Input:      `{"type":"order","key":"o-1"}`,
		Options:    append(withStore(st), engine.WithDeferPhase()),
	})
	deferSegmentRefusedCleanly(t, seg, "set-scope")
	if len(st.acquires) != 0 {
		t.Errorf("the segment reached the concurrency-key store %v: a stop must refuse the set, not perform it", st.acquires)
	}
}

// C2. A store failure is err(failed) too, but the run is suspended by the armed suspension, which discards the guest's result and refuses
// every later call, so the exception class the SDK threw is not observable here and nothing asserts on it. What is observable is the
// suspension and the trace: a failed outcome sets the abi_code to 0 and marks its source, which the plain-string path never did.
func TestCSharpGroupDSetScopeStoreFailureSuspendsWithTheStoreReason(t *testing.T) {
	st := newFakeKeyStore()
	st.failWith = errors.New("the lock store is down")
	var events []engine.HostCallTraceEvent
	trace := engine.HostCallTraceOptions{Nonce: "test", Callback: func(e engine.HostCallTraceEvent) { events = append(events, e) }}
	res := runConformanceEntry(t, "d_scope_then_call", entryRun{
		WorkflowID: "wf-ss-store",
		Input:      `{"type":"order","key":"o-1"}`,
		Options:    append(withStore(st), trace.AsEngineOption()),
	})
	if res.Err != nil {
		t.Fatalf("the run failed: %v", res.Err)
	}
	if res.Suspended == nil || !strings.Contains(res.Suspended.Reason, "could not be acquired") {
		t.Fatalf("suspended = %+v result = %q, want a suspension saying the scope could not be acquired", res.Suspended, res.Result)
	}
	for _, op := range opsOf(res) {
		if op == "svc/after-scope" {
			t.Errorf("the guest made svc/after-scope after a store failure: %v", opsOf(res))
		}
	}
	if got := st.heldBy("vo:order:o-1"); got != "" {
		t.Errorf("the scope key is held by %q after a store failure", got)
	}
	var found bool
	for _, e := range events {
		if e.Identity != "wit:set-scope" {
			continue
		}
		found = true
		if e.ABICode == nil || *e.ABICode != 0 || !e.FlagSources.ABICode {
			t.Errorf("the set-scope trace event has abi_code=%v flag_sources.abi_code=%v, want 0 and true: the dispatcher built an err(failed) outcome",
				e.ABICode, e.FlagSources.ABICode)
		}
	}
	if !found {
		t.Fatalf("no wit:set-scope trace event was recorded; events = %d", len(events))
	}
}

// C3. The poll's suspend case: a poll in a defer segment's body is refused with the stop, which must unwind the guest rather than
// answer "" (nothing pending).
func TestCSharpGroupEPollUpdateInADeferSegmentStopsTheGuestAndDrains(t *testing.T) {
	store := newFakeUpdateStore()
	store.add("echo", `{"a":1}`)
	seg := runConformanceEntry(t, "e_poll_update_after_defer", entryRun{
		WorkflowID: "wf-pu-defer",
		Options:    append(withUpdates(store), engine.WithDeferPhase()),
	})
	deferSegmentRefusedCleanly(t, seg, "poll")
	for _, rec := range seg.History {
		if rec.EventType == engine.EventTypeUpdateReceived {
			t.Errorf("a refused poll recorded an update_received event: %v", rec)
		}
	}
	if _, _, done := store.outcome("req-1"); done {
		t.Errorf("the pending update was completed by a segment that must deliver nothing")
	}
}
