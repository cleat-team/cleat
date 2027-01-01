//go:build cgo

package csharp

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5185, through the real C# SDK: durable-await-child, durable-await-all-children and durable-await-any-child return
// result<string, call-failure> now. The SDK has to turn the failure half into the exceptions the other calls already use, and a pending child
// is err(suspended), which it throws as CleatSuspendException. Before the change the three returned the import straight out: a failed child's
// message arrived as the child's result, and a pending child reached a defer body as an empty answer.
//
// Separate top-level functions on purpose, as in the rest of the group: a t.Run loop skips as subtests while its parent reports PASS.

// A failed child is a CleatCallException carrying its message, and the guest does not read the message as the child's result. The entry
// catches CleatCallException only, so a raw WitException (an SDK that does not translate the failure) would fail the run instead.
func TestCSharpAwaitChildOnAFailedChildIsACallExceptionNotAResult(t *testing.T) {
	store := newFakeChildStore()
	store.fail("child-1", "child blew up")
	got := mustFinish(t, runConformanceEntry(t, "c_await_child", entryRun{Input: `{"run_id":"child-1"}`, Options: withChildren(store)}))
	if got["raised"] == nil || got["result"] != nil {
		t.Fatalf("a failed child reached the guest as a value: %v", got)
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, "child blew up") {
		t.Errorf("raised %v %q, want the child's own message", got["raised"], msg)
	}
}

// The completed child is still an ok with its result: the control for the failure test, so a raise above means something.
func TestCSharpAwaitChildOnACompletedChildReturnsItsResult(t *testing.T) {
	store := newFakeChildStore()
	store.finish("child-1", "one")
	got := mustFinish(t, runConformanceEntry(t, "c_await_child", entryRun{Input: `{"run_id":"child-1"}`, Options: withChildren(store)}))
	if got["raised"] != nil || got["result"] != "one" {
		t.Errorf("a completed child answered %v, want result one and no exception", got)
	}
}

// A pending child stops the guest in an ordinary segment AND in a defer segment: the await is err(suspended) either way, so the guest
// unwinds and makes no call behind it. In the defer segment it used to answer an empty string and the guest ran on.
func TestCSharpAwaitChildPendingStopsTheGuestInEverySegment(t *testing.T) {
	for _, seg := range []struct {
		name string
		opts []engine.EngineOption
	}{
		{"ordinary", nil},
		{"defer segment", []engine.EngineOption{engine.WithDeferPhase()}},
	} {
		store := newFakeChildStore() // child-1 is still running
		res := runConformanceEntry(t, "c_await_child", entryRun{
			WorkflowID: "wf-await-child-pending",
			Input:      `{"run_id":"child-1"}`,
			Options:    append(withChildren(store), seg.opts...),
		})
		if res.Err != nil || res.Suspended == nil {
			t.Errorf("%s: err=%v suspended=%t result=%q, want a clean suspension while the child is unfinished", seg.name, res.Err, res.Suspended != nil, res.Result)
			continue
		}
		if ops := opsOf(res); len(ops) != 0 {
			t.Errorf("%s: the guest ran on past the pending await and made %v", seg.name, ops)
		}
	}
}
