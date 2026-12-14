//go:build cgo

package engine

import (
	"encoding/json"
	"os"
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
