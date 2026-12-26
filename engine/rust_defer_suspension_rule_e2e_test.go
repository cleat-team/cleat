//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// TestRustDeferSuspensionRule holds ABI.md §2.10c (cleat#4183) for the Rust SDK,
// through the shared harness in defer_suspension_rule_test.go. The TestRust prefix
// is what e2e-cross-language.yml's E2E_SELECTOR selects: the only job that installs
// cargo and wasm32-wasip1 for ./engine and sets CLEAT_REQUIRE_TOOLCHAINS=rust, so
// there buildRustWasm fails rather than skips.
func TestRustDeferSuspensionRule(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Rust WASM integration test in short mode")
	}
	wasmBytes, err := os.ReadFile(buildRustWasm(t))
	if err != nil {
		t.Fatalf("read Rust WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(wasmBytes); lang != "rust" {
		t.Fatalf("the built module declares language %q, not \"rust\"", lang)
	}
	h, g1, g2 := runDeferSuspensionArms(t, wasmBytes, WasmtimeLanguages, "defer_suspends_in_drain", []byte(`{}`))

	// The parent's record of what a guest drain does on the wake needs G1's full
	// returned history (ordered), not only the ops. Logged before any assertion.
	for _, e := range g1.History {
		b, _ := json.Marshal(e)
		t.Logf("[arm=G1 history] %s", b)
	}

	assertDeferSuspensionRule(t, "rust", h, g1, g2)
}

// TestRustDeferSuspensionRuleTermination is the termination path: a workflow that was suspended in its own defer
// drain (arm G1) is terminated, so its next segment is a defer segment replaying G1's history. The guest drain stops
// at NEWER's sleep; the host drain that follows on the same instance must still run OLDER, once, and NEWER's
// post-sleep call must not reach the host (nothing resumes a defer segment). Name carries DeferSuspensionRule.
func TestRustDeferSuspensionRuleTermination(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Rust WASM integration test in short mode")
	}
	wasmBytes, err := os.ReadFile(buildRustWasm(t))
	if err != nil {
		t.Fatalf("read Rust WASM: %v", err)
	}
	_, g1, _ := runDeferSuspensionArms(t, wasmBytes, WasmtimeLanguages, "defer_suspends_in_drain", []byte(`{}`))
	if g1.Suspended == nil {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 did not suspend, so there is no history to terminate")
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
	caller := &mockCaller{}
	eng := NewEngine(rt, caller, WithBackends(WasmtimeLanguages, wt),
		WithWorkflowID(deferSuspensionWorkflowG), WithDeferPhase())
	res, _, susp, _, _, err := eng.Replay(ctx, wasmBytes, "defer_suspends_in_drain", json.RawMessage(`{}`), g1.History)
	ops := operationsCalled(caller)
	t.Logf("[arm=T wf=%s defer_phase=yes history=%d clock=real] err=%v suspended=%t result=%q ops=%v",
		deferSuspensionWorkflowG, len(g1.History), err, susp != nil, res, ops)
	if err != nil {
		t.Errorf("rust termination path: err = %v, want nil", err)
	}
	if want := []string{"older"}; !reflect.DeepEqual(ops, want) {
		t.Errorf("rust termination path (R1 stops the guest drain, R2 host drain finishes): ops = %v, want %v "+
			"(older exactly once; newer_after absent)", ops, want)
	}
}
