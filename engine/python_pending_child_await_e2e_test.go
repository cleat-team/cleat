//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// cleat#3429, cleat#5185: awaiting a child that has not finished.
//
// The host records the wait, sets its suspension, and answers `err(suspended)`: the three awaits are `result<string, call-failure>`. Until
// cleat#5185 WIT typed them `-> string`, so the answer was flattened to 65536 zero bytes (cleat#3429), then a trap or an empty answer. A trap
// kills the instance, which is why a defer segment and the guest's own drain answered "" instead and a defer body saw an empty result. Every
// context now gets the same answer and the SDK stops where its rule says: an ordinary segment unwinds, a guest's own drain STOPS (ABI.md R1),
// and a host-run drain carries on (R2). These drive real Python components and read what the HOST saw.

const pendingChildFixture = "pending_child_await_workflow.py"

var pendingChildInput = json.RawMessage(`{"pending":"run-pending"}`)

// pendingChildEngine returns an engine whose child store reports every child as
// still running.
func pendingChildEngine(t *testing.T, entry string, caller ServiceCaller, opts ...EngineOption) ([]byte, *Engine) {
	t.Helper()
	return pythonEntryEngine(t, pendingChildFixture, entry, caller,
		append([]EngineOption{WithChildWorkflowStore(&mockChildStore{})}, opts...)...)
}

func TestPythonGuestPendingChildAwaitStopsTheGuestBeforeItsNextSideEffect(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	for _, entry := range []string{"await_child_pending", "await_all_children_pending", "await_any_child_pending"} {
		t.Run(entry, func(t *testing.T) {
			caller := &mockCaller{}
			wasmBytes, eng := pendingChildEngine(t, entry, caller)
			result, hist, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, pendingChildInput)
			if err != nil {
				t.Fatalf("Execute: %v -- the run FAILED where it should have suspended", err)
			}
			if suspended == nil {
				t.Fatalf("the run completed with %q; with a child unfinished it should have suspended", result)
			}
			if ops := operationsCalled(caller); len(ops) != 0 {
				t.Errorf("the guest ran on past the pending await and made %v before the run suspended "+
					"(measured before the fix: await_child made side_effect)", ops)
			}
			if len(hist) != 1 {
				t.Errorf("history has %d events, want only the await: %+v", len(hist), hist)
			}
		})
	}
}

// Before the fix the guest ran on, finished, and drained its own defers, so the
// cleanup ran while the workflow was only suspended.
func TestPythonGuestPendingChildAwaitDoesNotFireTheCleanupOfASuspendedRun(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	const entry = "await_child_with_defer"
	caller := &mockCaller{}
	wasmBytes, eng := pendingChildEngine(t, entry, caller)
	_, _, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, pendingChildInput)
	if err != nil || suspended == nil {
		t.Fatalf("err=%v suspended=%v, want a clean suspension", err, suspended != nil)
	}
	if ops := operationsCalled(caller); len(ops) != 0 {
		t.Errorf("a run that is only suspended made %v; before the fix this was [side_effect release]", ops)
	}
}

// A workflow terminated while it waits on a child is replayed as a defer
// segment to run its defers. A trap there lost them, so the answer was "" until
// cleat#5185; it is `err(suspended)` now and the instance survives to run them.
func TestPythonGuestPendingChildAwaitInADeferSegmentStillRunsTheCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	const entry = "await_child_with_defer"
	wasmBytes, eng1 := pendingChildEngine(t, entry, &mockCaller{})
	_, hist, _, _, _, err := eng1.Execute(context.Background(), wasmBytes, entry, pendingChildInput)
	if err != nil {
		t.Fatalf("original execution: %v", err)
	}

	caller := &mockCaller{}
	_, eng2 := pendingChildEngine(t, entry, caller, WithDeferPhase())
	if _, _, _, _, _, err := eng2.Replay(context.Background(), wasmBytes, entry, pendingChildInput, hist); err != nil {
		t.Fatalf("defer segment: %v", err)
	}
	ops := operationsCalled(caller)
	if len(ops) != 1 || ops[0] != "release" {
		t.Errorf("the defer segment made %v, want exactly [release]: the cleanup must run and the body's "+
			"side effect must not. A trap here gave [] and lost the cleanup", ops)
	}
}

// A defer body that itself waits on a pending child while the GUEST drains its own defers after a failure. The await answers `err(suspended)`
// and the SDK stops the drain (ABI.md R1): the first segment makes the body's call and nothing more, and the run is suspended. The wake, once the
// child has finished, replays the body, runs B and then A, and reports the body's error. The host knows the guest is draining through
// durable-defer-phase (cleat#3428); it no longer changes the answer (cleat#5185).
func TestPythonGuestsOwnDeferDrainStopsAtAPendingChildAwait(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	const entry = "defer_drain_stops_at_a_pending_await"
	caller := &mockCaller{}
	wasmBytes, eng := pendingChildEngine(t, entry, caller)
	_, hist, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, pendingChildInput)
	if err != nil {
		t.Fatalf("Execute: %v -- the run FAILED where it should have suspended", err)
	}
	if suspended == nil {
		t.Fatal("the run did not suspend: the drain ran past a pending await")
	}
	if got := operationsCalled(caller); len(got) != 1 || got[0] != "body" {
		t.Errorf("first segment ops = %v, want [body]: the drain must stop at B's pending await, before B's call and before A (R1)", got)
	}

	wakeCaller := &mockCaller{}
	_, wake := pythonEntryEngine(t, pendingChildFixture, entry, wakeCaller,
		WithChildWorkflowStore(&mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
			return ChildOutcome{Completed: true, Result: `"ok"`}, nil
		}}))
	_, _, wakeSuspended, _, _, wakeErr := wake.Replay(context.Background(), wasmBytes, entry, pendingChildInput, hist)
	if wakeSuspended != nil {
		t.Fatalf("the wake suspended again (%s) with the child finished", wakeSuspended.Reason)
	}
	if wakeErr == nil || !strings.Contains(wakeErr.Error(), "boom") {
		t.Errorf("the wake ended with %v, want the body's error (boom)", wakeErr)
	}
	want := []string{"B", "A"}
	got := operationsCalled(wakeCaller)
	if len(got) < 2 || got[len(got)-2] != want[0] || got[len(got)-1] != want[1] {
		t.Errorf("wake ops = %v, want the defers B then A to run once each", got)
	}
}

// What a defer body that awaits a child that has not finished SEES: the await raises SuspendSentinel, so the body's next call never runs and
// the drain stops, with nothing run behind the unfinished wait. Before cleat#5185 the body got an empty answer -- "" for await_child, [] for
// await_all_children (Python's reading of ""), and an error for await_any_child -- and ran on.
func TestPythonGuestsDeferBodyAwaitingAPendingChildStopsTheDrain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	for _, entry := range []string{"defer_body_awaits_child", "defer_body_awaits_all_children", "defer_body_awaits_any_child"} {
		t.Run(entry, func(t *testing.T) {
			caller := &mockCaller{}
			wasmBytes, eng := pendingChildEngine(t, entry, caller)
			result, _, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, pendingChildInput)
			if err != nil {
				t.Fatalf("Execute: %v -- the run FAILED where it should have suspended", err)
			}
			if suspended == nil {
				t.Fatalf("the run completed with %q; the drain ran past a pending await", result)
			}
			if ops := operationsCalled(caller); len(ops) != 0 {
				t.Errorf("ops = %v, want none: the defer body's next call and the older defer ran behind an unfinished wait", ops)
			}
		})
	}
}
