//go:build cgo

package engine

import (
	"debug/elf"
	"debug/macho"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// go.mod names the wasmtime-go MODULE, and wasmtime-go publishes one tag per wasmtime major (v48.0.0) while wasmtime itself ships patch releases. The library
// that is linked is the one scripts/wasmtime-archive.sh prepared from scripts/wasmtime-archive.pins, so go.mod saying v48.0.0 says nothing about which wasmtime a
// build contains, and nothing else in the Go tooling will say. The C headers' WASMTIME_VERSION is no better, because it describes the headers.
//
// What does say is the library itself: a few of its exported symbols carry the release in their names (wasmtime_using_libunwind_48_0_10), and those stay in the
// final binary, in a test binary and in a worker built with -s -w alike. The serialized form of a module is no help, because it records only the major version.
// So this reads the running test binary's own symbol table and compares what it finds with the pinned release.

var versionedSymbolRE = regexp.MustCompile(`^_?wasmtime_[a-z0-9_]*?_([0-9]+)_([0-9]+)_([0-9]+)$`)

// linkedVersionsIn returns the wasmtime releases named by versioned symbols among names, as "48.0.10".
func linkedVersionsIn(names []string) []string {
	seen := map[string]bool{}
	for _, n := range names {
		if m := versionedSymbolRE.FindStringSubmatch(n); m != nil {
			seen[m[1]+"."+m[2]+"."+m[3]] = true
		}
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func symbolNamesOfRunningBinary(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locating the running test binary: %v", err)
	}
	var names []string
	switch runtime.GOOS {
	case "linux":
		f, err := elf.Open(exe)
		if err != nil {
			t.Fatalf("opening %s as ELF: %v", exe, err)
		}
		defer f.Close()
		syms, err := f.Symbols()
		if err != nil {
			t.Fatalf("reading the symbol table of %s: %v", exe, err)
		}
		for _, s := range syms {
			names = append(names, s.Name)
		}
	case "darwin":
		f, err := macho.Open(exe)
		if err != nil {
			t.Fatalf("opening %s as Mach-O: %v", exe, err)
		}
		defer f.Close()
		if f.Symtab == nil {
			t.Fatalf("%s has no symbol table", exe)
		}
		for _, s := range f.Symtab.Syms {
			names = append(names, s.Name)
		}
	default:
		// Deliberately a failure and not a skip: a check that cannot look is not a pass, and cleat's wasmtime backend is built only where one of the two above applies.
		t.Fatalf("no symbol reader for GOOS=%s", runtime.GOOS)
	}
	return names
}

func pinnedWasmtimeVersion(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "wasmtime-archive.pins"))
	if err != nil {
		t.Fatalf("reading the pins: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "version" {
			return f[1]
		}
	}
	t.Fatal("scripts/wasmtime-archive.pins names no version")
	return ""
}

func TestTheLinkedWasmtimeIsThePinnedRelease(t *testing.T) {
	want := pinnedWasmtimeVersion(t)
	got := linkedVersionsIn(symbolNamesOfRunningBinary(t))
	if len(got) == 0 {
		t.Fatalf("this test binary carries no version-suffixed wasmtime symbol, so the linked release cannot be read: either the library is not linked or its symbols changed shape; the pinned release is %s", want)
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("the linked wasmtime is %v, and scripts/wasmtime-archive.pins pins %s. go.mod's v48.0.0 names the wasmtime-go module and says nothing about this: run scripts/wasmtime-archive.sh prepare (make wasmtime-archive), and check that go.work replaces the module with .wasmtime/wasmtime-go", got, want)
	}
}

// The headers a build compiles against are engine/wasmtimeinc, a vendored copy, and TestVendoredWasmtimeHeadersMatchModule compares them with the module's
// own. This checks they announce the pinned release, so a refresh of the pins that forgets the headers fails here and not as a struct-layout surprise.
func TestTheVendoredWasmtimeHeadersAreThePinnedRelease(t *testing.T) {
	raw, err := os.ReadFile("wasmtimeinc/wasmtime.h")
	if err != nil {
		t.Fatalf("reading the vendored wasmtime.h: %v", err)
	}
	m := regexp.MustCompile(`(?m)^#define WASMTIME_VERSION "([^"]+)"`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal("the vendored wasmtime.h defines no WASMTIME_VERSION")
	}
	if want := pinnedWasmtimeVersion(t); m[1] != want {
		t.Fatalf("engine/wasmtimeinc/wasmtime.h says WASMTIME_VERSION %q and scripts/wasmtime-archive.pins pins %q: re-copy the headers from .wasmtime/wasmtime-go/build/include after changing the pins", m[1], want)
	}
}

// Known-positives for the symbol reading. A reader that finds nothing, or finds the wrong thing, must not be able to look like one that found the right release.
func TestTheVersionedSymbolReaderReportsWhatItShould(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		want  string
	}{
		{"an ELF symbol of the pinned release", []string{"main", "wasmtime_using_libunwind_48_0_10"}, "48.0.10"},
		{"a Mach-O symbol, with the leading underscore", []string{"_wasmtime_using_libunwind_48_0_10"}, "48.0.10"},
		{"the release this replaced", []string{"wasmtime_using_libunwind_48_0_0"}, "48.0.0"},
		{"two releases linked at once", []string{"wasmtime_a_48_0_0", "wasmtime_b_48_0_10"}, "48.0.0 48.0.10"},
		{"names that merely end in digits", []string{"wasmtime_new", "wasm_engine_new", "foo_1_2_3", "go_wasmtime_x"}, ""},
		{"nothing at all", nil, ""},
	}
	for _, c := range cases {
		if got := strings.Join(linkedVersionsIn(c.names), " "); got != c.want {
			t.Errorf("%s: want %q, got %q", c.name, c.want, got)
		}
	}
}
