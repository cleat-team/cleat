package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#4609. `cleat init` adds one line when the scaffold's tests link wasmtime and the Go that made it is 1.27.4 or newer.
// The version predicate is the part that can be wrong in both directions, so it is tested at its edges.
func TestGoRefusesTheBundledWasmtimeLibraryAtTheEdges(t *testing.T) {
	for v, want := range map[string]bool{
		"go1.27.3":         false,
		"go1.27.4":         true,
		"go1.27.10":        true, // 10 > 4 numerically, and a string compare would get this wrong
		"go1.28.0":         true,
		"go1.26.9":         false,
		"go1.27":           false, // go1.27 is the first release, 1.27.0
		"go1.27.4-X:nope":  true,
		"go2.0.0":          true,
		"go1.9.9":          false,
		"":                 false,
		"devel go1.28-abc": false, // unparseable: no hint rather than a guess
		"go1.27.x":         false,
	} {
		if got := goRefusesTheBundledWasmtimeLibrary(v); got != want {
			t.Errorf("goRefusesTheBundledWasmtimeLibrary(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestSetupWasmtimeHintOnlyWhereTheProjectLinksWasmtimeOnARefusingGo(t *testing.T) {
	with := t.TempDir()
	if err := os.WriteFile(filepath.Join(with, "go.mod"), []byte("module x\n\nrequire github.com/bytecodealliance/wasmtime-go/v48 v48.0.0 // indirect\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	without := t.TempDir()
	if err := os.WriteFile(filepath.Join(without, "go.mod"), []byte("module x\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := setupWasmtimeHint(with, "go1.27.4"); !strings.Contains(got, "cleat setup-wasmtime") || !strings.Contains(got, with) {
		t.Errorf("a project that links wasmtime on go1.27.4 got %q, want a line naming cleat setup-wasmtime and the directory", got)
	}
	if got := setupWasmtimeHint(with, "go1.27.3"); got != "" {
		t.Errorf("go1.27.3 links the bundled library fine, but got the hint %q", got)
	}
	if got := setupWasmtimeHint(without, "go1.27.4"); got != "" {
		t.Errorf("a project that does not use wasmtime got the hint %q", got)
	}
	if got := setupWasmtimeHint(filepath.Join(with, "missing"), "go1.28.0"); got != "" {
		t.Errorf("a directory with no go.mod got the hint %q", got)
	}
}
