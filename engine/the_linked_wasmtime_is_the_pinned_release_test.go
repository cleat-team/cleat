//go:build cgo

package engine

import (
	"debug/elf"
	"debug/macho"
	"errors"
	"fmt"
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
// What does say is the library itself, and it can be read two ways. A few of its exported symbols carry the release in their names
// (wasmtime_using_libunwind_48_0_10), which needs the binary's symbol table; and the library carries its own `version: 48.0.10` string, which is data. A CI job
// that builds its test binary with -ldflags=-s has no symbol table to read (measured on the Multi-DB job: "no symbol section"), so a symbol-only reader fails
// there for a reason that has nothing to do with the release; the string survives. The serialized form of a module is no help, because it records only the major
// version. scripts/linked-wasmtime-release.sh is the same reading for a built artifact; this one reads the running test binary.

var (
	versionedSymbolRE = regexp.MustCompile(`^_?wasmtime_[a-z0-9_]*?_([0-9]+)_([0-9]+)_([0-9]+)$`)
	versionStringRE   = regexp.MustCompile(`version: ([0-9]+\.[0-9]+\.[0-9]+)`)
)

func distinctSorted(seen map[string]bool) []string {
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// linkedVersionsIn returns the wasmtime releases named by versioned symbols among names, as "48.0.10".
func linkedVersionsIn(names []string) []string {
	seen := map[string]bool{}
	for _, n := range names {
		if m := versionedSymbolRE.FindStringSubmatch(n); m != nil {
			seen[m[1]+"."+m[2]+"."+m[3]] = true
		}
	}
	return distinctSorted(seen)
}

// stringVersionsIn returns the releases in `version: x.y.z` strings in data.
func stringVersionsIn(data []byte) []string {
	seen := map[string]bool{}
	for _, m := range versionStringRE.FindAllSubmatch(data, -1) {
		seen[string(m[1])] = true
	}
	return distinctSorted(seen)
}

// resolveRelease turns the two readings into one answer or an error. Symbols are the stronger reading and a string the fallback, but when both exist they must
// agree, and more than one release by either route is an error rather than a guess.
func resolveRelease(bySymbol, byString []string) (string, error) {
	if len(bySymbol) > 1 {
		return "", fmt.Errorf("the symbol table names more than one wasmtime release: %v", bySymbol)
	}
	if len(bySymbol) == 1 {
		if len(byString) > 0 && !(len(byString) == 1 && byString[0] == bySymbol[0]) {
			return "", fmt.Errorf("the two readings disagree: the symbols say %s and the version strings say %v", bySymbol[0], byString)
		}
		return bySymbol[0], nil
	}
	switch len(byString) {
	case 1:
		return byString[0], nil
	case 0:
		return "", errors.New("neither a version-suffixed wasmtime symbol nor a `version: x.y.z` string was found, so the linked release cannot be read: either the library is not linked or both changed shape")
	default:
		return "", fmt.Errorf("the symbol table is unreadable and the binary carries more than one `version: x.y.z` string (%v), so which is wasmtime's cannot be told", byString)
	}
}

// symbolNamesOfRunningBinary returns the symbol names, and false when the binary has no symbol table (a binary built with -ldflags=-s).
func symbolNamesOfRunningBinary(t *testing.T, exe string) ([]string, bool) {
	t.Helper()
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
			if errors.Is(err, elf.ErrNoSymbols) {
				return nil, false
			}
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
			return nil, false
		}
		for _, s := range f.Symtab.Syms {
			names = append(names, s.Name)
		}
	default:
		// Deliberately a failure and not a skip: a check that cannot look is not a pass, and cleat's wasmtime backend is built only where one of the two above applies.
		t.Fatalf("no symbol reader for GOOS=%s", runtime.GOOS)
	}
	return names, true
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
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locating the running test binary: %v", err)
	}
	names, haveSymbols := symbolNamesOfRunningBinary(t, exe)
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("reading the running test binary: %v", err)
	}
	got, err := resolveRelease(linkedVersionsIn(names), stringVersionsIn(data))
	if err != nil {
		t.Fatalf("cannot read the linked wasmtime release (symbols readable: %v; the pinned release is %s): %v", haveSymbols, want, err)
	}
	t.Logf("linked wasmtime %s, read with the symbol table %s", got, map[bool]string{true: "readable", false: "absent (read from the version string)"}[haveSymbols])
	if got != want {
		t.Fatalf("the linked wasmtime is %s, and scripts/wasmtime-archive.pins pins %s. go.mod's v48.0.0 names the wasmtime-go module and says nothing about this: run scripts/wasmtime-archive.sh prepare (make wasmtime-archive), and check that go.work replaces the module with .wasmtime/wasmtime-go", got, want)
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

// Known-positives for both readings and for how they combine. A reader that finds nothing, or finds the wrong thing, must not be able to look like one that found the
// right release, and a symbol-less binary must not make the test fail for a reason that is not about the release.
// verStr builds a `version: x.y.z` string at run time. The fixtures below must NOT be literals: this test binary is the one TestTheLinkedWasmtimeIsThePinnedRelease
// reads, and a literal "version: 48.0.0" in its source is a string in its data, which the reader would count as a second release linked (measured: it did).
//
//go:noinline
func verStr(release string) string { return strings.Join([]string{"version:", release}, " ") }

func TestTheLinkedReleaseReadersReportWhatTheyShould(t *testing.T) {
	sym := func(names ...string) []string { return linkedVersionsIn(names) }
	str := func(parts ...string) []string { return stringVersionsIn([]byte(strings.Join(parts, "\x00"))) }
	cases := []struct {
		name      string
		bySymbol  []string
		byString  []string
		want      string
		wantError string
	}{
		{"an ELF symbol of the pinned release", sym("main", "wasmtime_using_libunwind_48_0_10"), nil, "48.0.10", ""},
		{"a Mach-O symbol, with the leading underscore", sym("_wasmtime_using_libunwind_48_0_10"), nil, "48.0.10", ""},
		{"the release this replaced, by symbol", sym("wasmtime_using_libunwind_48_0_0"), nil, "48.0.0", ""},
		{"symbol and string agree", sym("wasmtime_a_48_0_10"), str("noise", verStr("48.0.10"), "noise"), "48.0.10", ""},
		{"a stripped binary: the string alone answers", nil, str(verStr("48.0.10")), "48.0.10", ""},
		{"a stripped binary carrying the previous release's string", nil, str(verStr("48.0.0")), "48.0.0", ""},
		{"symbol and string disagree", sym("wasmtime_a_48_0_0"), str(verStr("48.0.10")), "", "disagree"},
		{"two releases among the symbols", sym("wasmtime_a_48_0_0", "wasmtime_b_48_0_10"), nil, "", "more than one wasmtime release"},
		{"no symbols and two strings", nil, str(verStr("1.2.3"), verStr("48.0.10")), "", "more than one"},
		{"names that merely end in digits, and no string", sym("wasmtime_new", "wasm_engine_new", "foo_1_2_3", "go_wasmtime_x"), nil, "", "neither"},
		{"nothing at all", nil, nil, "", "neither"},
	}
	for _, c := range cases {
		got, err := resolveRelease(c.bySymbol, c.byString)
		switch {
		case c.wantError == "" && err != nil:
			t.Errorf("%s: unexpected error: %v", c.name, err)
		case c.wantError != "" && (err == nil || !strings.Contains(err.Error(), c.wantError)):
			t.Errorf("%s: want an error containing %q, got %v (release %q)", c.name, c.wantError, err, got)
		case c.wantError == "" && got != c.want:
			t.Errorf("%s: want %q, got %q", c.name, c.want, got)
		}
	}
}
