//go:build cgo

package csharp

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5170, through the real C# SDK: durable-create-promise returns result<string, call-failure> now, and the SDK has to turn the
// failure half into the same exceptions the await already uses. Before the change CreatePromise returned the import straight out, which
// compiles and throws at runtime: a store failure reached the guest as a raw WitException (not a CleatCallException a caller can catch),
// and a defer-segment stop -- which ExceptionInfo.IsSuspend does not peel out of a WitException -- killed the run and dropped the
// cleanup, the exact harm #5170 exists to remove.
//
// These two are the cases the change adds. The success case and the id are already covered by
// TestCSharpGroupBCreatePromiseReturnsTheIdTheStoreWasGiven.
//
// Separate top-level functions on purpose, as in the rest of the group: a t.Run loop skips as subtests while its parent reports PASS.

// TestCSharpGroupBCreatePromiseStoreFailureIsACallException is the store-failure case, and the one that needs no new conformance entry:
// b_create_promise already reports a CleatCallException as `raised`. fakePromiseStore.createErr exists and no test set it before this.
func TestCSharpGroupBCreatePromiseStoreFailureIsACallException(t *testing.T) {
	got := mustFinish(t, runConformanceEntry(t, "b_create_promise", entryRun{Input: `{"name":"approval","ttl_ms":0}`,
		Options: []engine.EngineOption{engine.WithPromiseStore(&fakePromiseStore{createErr: engine.ErrPromiseNotFound})}}))
	if got["id"] != nil {
		t.Fatalf("a store failure was reported as an id (%v); before the change it arrived as a raw WitException", got["id"])
	}
	if got["raised"] != "CleatCallException" {
		t.Fatalf("a store failure surfaced as %v, want CleatCallException", got["raised"])
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, "promise not found") {
		t.Errorf("the raised exception's message is %q, want the store's reason in it", msg)
	}
}

// TestCSharpGroupBCreatePromiseInADeferSegmentStopsTheGuestAndDrains is the suspend case, and the reason CreatePromise needs the
// try/catch: a create in a defer segment's body is new work the host refuses with the stop. The segment runs over an EMPTY history, so
// the guest's first create is the frontier. The defer body's call names what the guest had done, so "the guest ran on past the create"
// is told from "the create stopped it".
func TestCSharpGroupBCreatePromiseInADeferSegmentStopsTheGuestAndDrains(t *testing.T) {
	store := &fakePromiseStore{}
	seg := runConformanceEntry(t, "b_create_promise_after_defer", entryRun{
		WorkflowID: "wf-cp-defer",
		Input:      `{"name":"approval"}`,
		Options:    []engine.EngineOption{engine.WithPromiseStore(store), engine.WithDeferPhase()},
	})
	if seg.Err != nil {
		t.Fatalf("the defer segment failed: %v (a stop the SDK does not unwind surfaces here, and drops the cleanup)", seg.Err)
	}
	// The create is refused with the stop, so the guest unwinds and the run is suspended; the defer body still runs, which the Calls
	// below check. Before the change the raw WitException was not a suspend, so the run FAILED here and the cleanup was dropped.
	if seg.Suspended == nil {
		t.Fatalf("the segment did not suspend: the create in a defer segment must reach the guest as err(suspended)")
	}
	var saw []string
	for _, op := range opsOf(seg) {
		switch {
		case op == "svc/after":
			t.Errorf("the guest ran on past the refused create and made svc/after: %v", opsOf(seg))
		case strings.HasPrefix(op, "svc/saw-"):
			saw = append(saw, op)
		}
	}
	if len(saw) != 1 {
		t.Fatalf("the defer body ran %d times, want exactly once; calls = %v", len(saw), opsOf(seg))
	}
	if saw[0] != "svc/saw-" {
		t.Errorf("the defer body saw %q, want svc/saw- (nothing): the guest ran past the create before it was unwound", saw[0])
	}
	if len(store.created) != 0 {
		t.Errorf("the segment created %d promise(s) %v: a stop must refuse the create, not perform it", len(store.created), store.created)
	}
}
