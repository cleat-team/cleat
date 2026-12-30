//go:build cgo

package engine

// cleat#5273: what a Rust guest built with this SDK reports when the host answers `interrupt_requested` TRUE. The doc on
// HostCalls::interrupt_requested says a guest that traps ends the run as the host's time-limit kill with its defers run in the
// host drain, and a guest that returns ends it with its own result and its defers run in the guest drain. Until this test that was
// READ from engine/backend_wasmtime.go (interruptError, runGuestDefersAfterKill) and never run with a Rust guest.
//
// The probe is examples/rust-workflow's `interrupt_probe`: it registers one defer (inventory/cleanup), spins until the host asks, then
// traps (mode "abort") or returns. It traps with core::arch::wasm32::unreachable() and NOT std::process::abort(), which the
// determinism gate refuses in a guest `cleat build` accepts (R003). The 800ms execution budget is the TypeScript twin's
// (tests/typescript/typescript_interrupt_test.go): sub-second on purpose, so the reserve floor is what is exercised.
// Every test name starts with TestRust: Cross-Language E2E selects the Rust tests by that prefix.

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

func TestRustInterruptRequestedTrue(t *testing.T) {
	// buildRustWasm is called ONCE, here, before any t.Run, so a missing toolchain skips the parent and a skip reports this name
	// (scripts/skip-ledger.d/a-rust-guest-that-stops-on-interrupt-requested.tsv), never a subtest's.
	b, err := os.ReadFile(buildRustWasm(t))
	if err != nil {
		t.Fatalf("read Rust WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(b); lang != "rust" {
		t.Fatalf("the built module declares language %q, not \"rust\"; this test would be measuring another code path than the one it names", lang)
	}

	// run executes the probe in a fresh runtime and backend and returns the result, the error and the calls the host saw.
	run := func(t *testing.T, mode string) (string, error, []string) {
		t.Helper()
		ctx := context.Background()
		rt, err := NewRuntime(ctx, 0, 0)
		if err != nil {
			t.Fatalf("NewRuntime: %v", err)
		}
		t.Cleanup(func() { _ = rt.Close(ctx) })
		wt, err := NewWasmtimeBackend(ctx, WithWasmtimeExecutionTimeout(800*time.Millisecond))
		if err != nil {
			t.Fatalf("NewWasmtimeBackend: %v", err)
		}
		t.Cleanup(func() { _ = wt.Close(ctx) })
		caller := &mockCaller{}
		eng := NewEngine(rt, caller,
			WithBackends(WasmtimeLanguages, wt),
			WithWorkflowID("wf-rust-interrupt-"+mode))
		result, _, _, _, _, execErr := eng.Execute(ctx, b, "interrupt_probe", []byte(`{"mode":"`+mode+`"}`))
		var seen []string
		for _, rec := range caller.calls {
			seen = append(seen, rec.Service+"/"+rec.Op)
		}
		return result, execErr, seen
	}

	t.Run("abort", func(t *testing.T) {
		_, err, seen := run(t, "abort")
		if err == nil {
			t.Fatal("the trapping guest returned without an error, so nothing was killed and this test measured nothing")
		}
		if !strings.Contains(err.Error(), "execution time limit exceeded") {
			t.Fatalf("the guest trapped after the host asked it to stop, but the run did not report the time-limit kill: %v", err)
		}
		if len(seen) != 1 || seen[0] != "inventory/cleanup" {
			t.Fatalf("the killed guest's defer recorded %v, want exactly one inventory/cleanup (the host drain, R2)", seen)
		}
	})

	t.Run("return", func(t *testing.T) {
		result, err, seen := run(t, "return")
		if err != nil {
			t.Fatalf("a guest that returns when the host asks it to stop must end as an ordinary completed run, got: %v", err)
		}
		if result != `{"returned":true}` {
			t.Fatalf("the run's result is %q, want {\"returned\":true}", result)
		}
		if len(seen) != 1 || seen[0] != "inventory/cleanup" {
			t.Fatalf("the returning guest's defer recorded %v, want exactly one inventory/cleanup (the guest drain, R1)", seen)
		}
	})
}
