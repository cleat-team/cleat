//go:build cgo

package engine

// cleat#5192: Go's `h.DeferPhase` and Python's `HostCalls.defer_phase` are public bindings over the host call the SDKs' own drains make. The hostcalls
// leg cannot read what the arm passed (V.on is `na`: arguments are invisible to it), so these two tests measure the thing the binding is for, through a
// real guest on the real backend: the host marks the calls recorded between the bracket's two halves, and no others.
//
// Each guest makes three calls (before, inside, after) with `defer_phase(true)` before the second and `defer_phase(false)` after it. The mark is
// EventRecord.InDeferPhase, stamped at recording time from the session's flag (recordEvent, engine/lifecycle.go).

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// inDeferPhaseByService is the history's service calls, each service's InDeferPhase mark. A service that never appears is absent, not false.
func inDeferPhaseByService(hist []EventRecord) map[string]bool {
	marks := map[string]bool{}
	for _, rec := range hist {
		if rec.EventType == EventTypeCall && rec.Service != "" {
			marks[rec.Service] = rec.InDeferPhase
		}
	}
	return marks
}

func assertOnlyTheBracketedCallIsMarked(t *testing.T, hist []EventRecord) {
	t.Helper()
	marks := inDeferPhaseByService(hist)
	for _, svc := range []string{"before", "inside", "after"} {
		if _, ok := marks[svc]; !ok {
			t.Fatalf("history is missing the %q call (marks %v): %+v", svc, marks, hist)
		}
	}
	if marks["before"] {
		t.Error("the call before the bracket is marked in_defer_phase")
	}
	if !marks["inside"] {
		t.Error("the call inside defer_phase(true)...defer_phase(false) is NOT marked in_defer_phase: the public binding did not tell the host, " +
			"or told it the wrong value")
	}
	if marks["after"] {
		t.Error("the call after defer_phase(false) is marked in_defer_phase: the bracket did not close")
	}
}

func TestPythonGuestPublicDeferPhaseMarksOnlyTheBracketedCall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	wasmBytes, eng := pythonEntryEngine(t, "public_defer_phase_workflow.py", "public_defer_phase_probe", &mockCaller{})

	result, hist, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, "public_defer_phase_probe", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if suspended != nil {
		t.Fatalf("unexpected suspension: %v", suspended.Reason)
	}
	failIfThePythonGuestRaised(t, result)

	assertOnlyTheBracketedCallIsMarked(t, hist)
}

func TestGoGuestPublicDeferPhaseMarksOnlyTheBracketedCall(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "deferphase"))
	if err != nil {
		t.Fatalf("read wasm: %v", err)
	}
	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	eng := NewEngine(rt, &mockCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-5192-go"))

	_, hist, suspended, _, _, err := eng.Execute(ctx, wasmBytes, "defer_phase_probe", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if suspended != nil {
		t.Fatalf("unexpected suspension: %v", suspended.Reason)
	}

	assertOnlyTheBracketedCallIsMarked(t, hist)
}
