//go:build cgo

package engine

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// compilePythonDeferSuspensionFixture compiles one of the two defer-suspension fixtures. The skips stay in the callers, where
// scripts/check-skips.sh attributes them.
func compilePythonDeferSuspensionFixture(t *testing.T, h *pythonWasmTestHelper, pyFile, entry string) []byte {
	t.Helper()
	wasmBytes, err := os.ReadFile(h.compileWorkflow(t, pyFile, entry))
	if err != nil {
		t.Fatalf("read Python WASM: %v", err)
	}
	return wasmBytes
}

// TestPythonDeferSuspensionRule holds the defer-suspension rule (ABI.md section 2.10c, cleat#4183) for the Python SDK:
//   - R2, arm H: the WIT run-deferred export drains with propagate_suspend=False, so the later bodies still run;
//   - R1, arms G1 and G2: the drain @cleat_entry runs after a body that RETURNED stops at the first body that suspends.
//
// The drain after a body that raised is TestPythonDeferSuspensionRuleErrorPath. A pending child await inside a drain answers err(suspended) and
// is inside the rule since cleat#5185 (it was O1, answered with a value); TestPythonGuestsOwnDeferDrainStopsAtAPendingChildAwait and the cleat#4537 test pin it.
func TestPythonDeferSuspensionRule(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a Python workflow with componentize-py")
	}
	h := newPythonWasmTestHelper(t)
	if !h.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, h.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + h.missingTools())
	}
	wasmBytes := compilePythonDeferSuspensionFixture(t, h, "defer_suspends_in_drain_workflow.py", "defer_suspends_in_drain")
	hh, g1, g2 := runDeferSuspensionArms(t, wasmBytes, WasmtimeLanguages, "run", []byte(`{}`))
	assertDeferSuspensionRule(t, "python", hh, g1, g2)
}

// TestPythonDeferSuspensionRuleErrorPath holds R1 on the guest drain's ERROR path: @cleat_entry's `except Exception` handler runs
// a nested run_deferred(), and a body that raised must not let it continue past a body that suspends. It lives beside the cross-SDK
// fixture and is not part of it: the fixture's body returns in every SDK.
//
// It asserts the calls (ops), G1's suspension reason and the wake's error. G1's error is logged and not asserted (the suspension and its reason are required): the engine
// decides the outcome (engine/executor.go lets a recorded suspension win over the error that accompanied it), so it cannot show what the
// wrapper itself returned. Arm H is logged and not asserted: in a defer phase the body's work/body call is refused before the raise,
// so H takes the path TestPythonDeferSuspensionRule already asserts.
func TestPythonDeferSuspensionRuleErrorPath(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a Python workflow with componentize-py")
	}
	h := newPythonWasmTestHelper(t)
	if !h.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, h.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + h.missingTools())
	}
	wasmBytes := compilePythonDeferSuspensionFixture(t, h, "defer_suspends_in_drain_then_raises_workflow.py", "defer_suspends_in_drain_then_raises")
	_, g1, g2 := runDeferSuspensionArms(t, wasmBytes, WasmtimeLanguages, "run", []byte(`{}`))

	t.Logf("outcome (G1's error is logged only; its suspension and reason are asserted below): G1 suspended=%t reason=%q err=%v | G2 suspended=%t err=%v result=%s",
		g1.Suspended != nil, g1.reason(), g1.Err, g2.Suspended != nil, g2.Err, g2.RawResult)

	if len(g1.Ops) < 2 || g1.Ops[0] != "body" || g1.Ops[1] != "newer_before" {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 ops = %v, want them to start %v: the body did not run or NEWER never reached its sleep, so the drain under test was never reached",
			g1.Ops, deferSuspensionWantG1)
	}
	if !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		t.Errorf("python arm G1 (R1, error path): ops = %v, want %v: the guest drain after a raised body continued past the suspending body",
			g1.Ops, deferSuspensionWantG1)
	}
	if g1.Suspended == nil {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 did not suspend (err=%v), so G2 is not a wake and R1's resume was not measured", g1.Err)
	}
	if g1.reason() != deferSuspensionWantReason {
		t.Errorf("python arm G1 (R1, error path): suspension reason = %q, want %q", g1.reason(), deferSuspensionWantReason)
	}
	// The wake records no new suspension, so the engine reports what the wrapper returns: the replayed body's error.
	if g2.Suspended != nil || g2.Err == nil || !strings.Contains(g2.Err.Error(), "the body fails after its call, on purpose") {
		t.Errorf("python arm G2 (R1, error path): suspended=%t err=%v, want no suspension and the body's error", g2.Suspended != nil, g2.Err)
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		t.Errorf("python arm G2 (R1, error path): ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}
	all := append(slices.Clone(g1.Ops), g2.Ops...)
	if !slices.Equal(all, deferSuspensionWantAll) {
		t.Errorf("python arms G1+G2 (R1, error path): ops = %v, want %v: each call once across the two segments", all, deferSuspensionWantAll)
	}
}
