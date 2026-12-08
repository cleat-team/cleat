//go:build cgo

package engine

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// cleat#4079: a component instance that TRAPPED cannot be re-entered, so a killed component run's defers cannot be drained on the
// instance that was killed. The fresh-instance defer segment (flush.go runDefers, cmd/cleat-worker markKilledRunForItsDefers,
// docs/reference/workflow-lifecycle.md) is built on that answer, and until this file it was a comment ("measured") with no test.
// If wasmtime ever permits the re-entry, the "trapped" rows go red and say that an in-place drain has become possible.
//
// HOW IT LOOKS WITHOUT A DRAIN: ExecuteComponentCGo calls an optional probe, carried on the execution's context (never a package
// variable, so only the execution that attached it can see it), at the point the run export returns. The probe re-enters the same
// instance through run-deferred and reports what happened.
//
// THE C# ROWS NEED NO TOOLCHAIN AND CANNOT SKIP: they read the checked-in engine/testdata/csharp_defer_order/defer_order.wasm and
// stamp it as csharp, as a_real_csharp_component_is_held_through_a_sleep_and_fenced_test.go does. Only the Python row is gated, at
// subtest level, so -short never skips a C# row. The Python fixture is built locally by newPythonWasmTestHelper with the
// componentize-py pin printed by its toolsAvailable (python-sdk/componentize-py-requirements.txt); no container build is performed.

type probeCall struct {
	stage string
	res   componentReentryResult
}

// executeWithReentryProbe runs one component under a fence with the probe attached, re-entering at every probe call, and returns
// what each re-entry did. It is here and not tryExecuteAComponent because that builds its own context.Background().
func executeWithReentryProbe(t *testing.T, wasmBytes []byte, langs []string, input string, fence time.Duration, name string) ([]probeCall, error) {
	t.Helper()
	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx, WithWasmtimeExecutionTimeout(fence))
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	eng := NewEngine(rt, &mockCaller{}, WithBackends(langs, wt), WithWorkflowID("wf-reentry-probe-"+name), WithDefaultWorkflowTimeout(30*time.Second))

	var mu sync.Mutex
	var calls []probeCall
	probe := componentReentryProbe(func(stage string, reenter func() componentReentryResult) {
		res := reenter() // synchronously: the instance is freed when Execute returns
		mu.Lock()
		calls = append(calls, probeCall{stage: stage, res: res})
		mu.Unlock()
	})
	pctx := context.WithValue(ctx, componentReentryProbeKey{}, probe)
	_, _, _, _, _, execErr := eng.Execute(pctx, wasmBytes, "run", []byte(input))
	mu.Lock()
	defer mu.Unlock()
	return append([]probeCall(nil), calls...), execErr
}

// requireTrappedRefusal asserts the measurement on the trapped row. Each outcome has its own message.
func requireTrappedRefusal(t *testing.T, calls []probeCall, execErr error, fence time.Duration) {
	t.Helper()
	if execErr == nil || !strings.Contains(execErr.Error(), "execution time limit exceeded") {
		t.Fatalf("PRECONDITION FAILED: the spinning run was not stopped by the %s fence (err: %v)", fence, execErr)
	}
	if len(calls) != 1 || calls[0].stage != "trapped" {
		t.Fatalf("PRECONDITION FAILED: the probe never ran on the trapped instance (calls: %+v). Either the run export was not reached because the fence fired at "+
			"componentInstantiate (a cold instantiation on a loaded runner under a %s fence), or the probe is not wired; the error was: %v", calls, fence, execErr)
	}
	res := calls[0].res
	switch {
	case res.Err == nil:
		t.Fatalf("wasmtime now permits re-entering a trapped component instance (ran %d defers in %s). The fresh-instance defer segment for killed component runs "+
			"(flush.go runDefers, workflow-lifecycle.md) was built on the opposite measurement. Revisit cleat#4079: an in-place drain may now be possible.", res.Ran, res.Elapsed)
	case res.Step == "lookup":
		t.Fatalf("the export LOOKUP failed on the trapped instance, before any call: %v. This is not the run-deferred call and not a missing export: the control looked the same export up on a returned instance of the same fixture.", res.Err)
	case res.Step == "call" && strings.Contains(res.Err.Error(), "cannot enter component instance"):
		// Measured 2026-12-07 on wasmtime 48 (C# fixture): step "call", "component run-deferred: wasm trap: cannot enter component instance", in microseconds.
		t.Logf("refusal text: %q (after %s)", res.Err.Error(), res.Elapsed)
	case res.Step == "call" && strings.Contains(res.Err.Error(), "interrupt") && res.Elapsed < time.Second:
		t.Fatalf("the probe measured the fence, not re-entry: the deadline or the budget was not reset (%s): %v", res.Elapsed, res.Err)
	case res.Step == "call" && strings.Contains(res.Err.Error(), "interrupt") && res.Elapsed >= componentReentryProbeBound-time.Second:
		t.Fatalf("re-entry was PERMITTED: the guest ran until the probe's own %s bound (%s). Revisit cleat#4079: an in-place drain may now be possible.", componentReentryProbeBound, res.Elapsed)
	default:
		t.Fatalf("unexpected re-entry outcome: step=%q ran=%d elapsed=%s err=%v", res.Step, res.Ran, res.Elapsed, res.Err)
	}
}

func TestATrappedComponentInstanceCannotBeReEntered(t *testing.T) {
	t.Run("csharp", func(t *testing.T) {
		b := csharpFixtureStamped(t)
		langs := append(append([]string{}, WasmtimeLanguages...), "csharp")
		// Warm the compile cache so the fence below is not spent on a cold compile.
		executeAComponent(t, b, langs, `{"mode":"hello"}`, false, "csharp-fixture@1")

		// The control: the same export, looked up and called on an instance that RETURNED. Without it "cannot enter" on the trapped
		// row could mean the probe can never enter anything.
		t.Run("returned", func(t *testing.T) {
			calls, err := executeWithReentryProbe(t, b, langs, `{"mode":"hello"}`, 20*time.Second, "csharp-returned")
			if err != nil {
				t.Fatalf("PRECONDITION FAILED: the control run failed: %v", err)
			}
			if len(calls) != 1 || calls[0].stage != "completed" {
				t.Fatalf("PRECONDITION FAILED: want exactly one probe call at stage completed, got %+v", calls)
			}
			if r := calls[0].res; r.Err != nil || r.Ran != 0 {
				t.Fatalf("the control could not re-enter a RETURNED instance: step=%q ran=%d err=%v", r.Step, r.Ran, r.Err)
			}
		})

		t.Run("trapped", func(t *testing.T) {
			const fence = 300 * time.Millisecond
			calls, err := executeWithReentryProbe(t, b, langs, `{"mode":"spin"}`, fence, "csharp-trapped")
			requireTrappedRefusal(t, calls, err, fence)
		})
	})

	t.Run("python", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping Python WASM integration test in short mode")
		}
		h := newPythonWasmTestHelper(t)
		if !h.toolsAvailable() {
			if toolchainRequired("python") {
				t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, h.missingTools())
			}
			t.Skip("Python WASM prerequisites not met: " + h.missingTools())
		}
		wasmBytes, err := os.ReadFile(h.compileWorkflow(t, "spin_defer_workflow.py", "spin_defer_workflow"))
		if err != nil {
			t.Fatalf("read the compiled fixture: %v", err)
		}
		t.Run("trapped", func(t *testing.T) {
			const fence = 2 * time.Second
			// The C# control above is the only control: this row has none of its own.
			calls, err := executeWithReentryProbe(t, wasmBytes, WasmtimeLanguages, `{"request":{}}`, fence, "python-trapped")
			requireTrappedRefusal(t, calls, err, fence)
		})
	})
}
