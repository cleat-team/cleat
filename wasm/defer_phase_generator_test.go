package wasm

import (
	"strings"
	"testing"
)

// deferPhaseUsage is a usage that names only the DeferPhase method, the way a
// workflow whose only host call is h.DeferPhase would.
func deferPhaseUsage(t *testing.T) *UsageInfo {
	t.Helper()
	for _, hf := range hostFunctions {
		if hf.FieldName == "DeferPhase" {
			return &UsageInfo{Used: map[string]bool{hf.ImportName: true}, Funcs: []HostFunction{hf}}
		}
	}
	t.Fatal("wasm/usage.go has no DeferPhase row: the Go SDK cannot reach cleat_defer_phase (cleat#5192)")
	return nil
}

// TestDeferPhaseImportIsDeclaredExactlyOnce: cleat_defer_phase is emitted
// unconditionally, for the generated defer table (cleat#1155), and is also a
// method row since cleat#5192. A usage that names the method must not declare
// the import a second time, which is a redeclaration compile error in every
// workflow that calls h.DeferPhase.
func TestDeferPhaseImportIsDeclaredExactlyOnce(t *testing.T) {
	const decl = "//go:wasmimport env cleat_defer_phase"

	withMethod := string(GenerateImports("main", deferPhaseUsage(t)))
	if n := strings.Count(withMethod, decl); n != 1 {
		t.Errorf("usage naming DeferPhase: %d declarations of cleat_defer_phase, want exactly 1", n)
	}

	without := string(GenerateImports("main", &UsageInfo{Used: map[string]bool{}}))
	if n := strings.Count(without, decl); n != 1 {
		t.Errorf("usage naming nothing: %d declarations of cleat_defer_phase, want exactly 1 (the defer table's)", n)
	}
}

// TestDeferPhaseAdapterPassesTheBoolAsAWord: the adapter closure takes a bool
// and calls the import with a word. The cleat#1155 failure was the import
// called with no argument at all.
func TestDeferPhaseAdapterPassesTheBoolAsAWord(t *testing.T) {
	src := string(GenerateHostAdapter("main", deferPhaseUsage(t), "go"))
	for _, want := range []string{
		"DeferPhase: func(on bool) {",
		"onWord := uint32(0)",
		"cleatDeferPhaseImport(onWord)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the generated adapter lacks %q:\n%s", want, src)
		}
	}
}
