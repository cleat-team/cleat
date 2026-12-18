//go:build cgo

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// cleat#1381, the component half. The fixtures are in testdata/wasi_p2_policy (build.sh). A fixture's own failure to link would read as a policy
// refusal, so every case below asserts the TEXT of the error, not only that there was one: a refusal names the interface and ErrPermanent, a trap
// names the function and the policy, and a plain wasmtime link error matches neither.

func runP2Fixture(t *testing.T, name string) (string, error) {
	t.Helper()
	wasm, err := os.ReadFile(filepath.Join("testdata", "wasi_p2_policy", name+".wasm"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v (testdata/wasi_p2_policy/build.sh regenerates it)", name, err)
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
	eng := NewEngine(rt, &mockCaller{},
		WithBackends(WasmtimeLanguages, wt),
		WithWorkflowID("wf-p2-policy"),
		WithWorkflowStartTime(pinnedClockMs),
		WithClock(func() int64 { return pinnedClockMs }),
	)
	res, _, _, _, _, err := eng.Execute(ctx, wasm, "run", []byte(`{}`))
	return res, err
}

// iface builds a name at run time so no `wasi:<x>@0.x.y` literal that is not a table key enters the test binary: the offered-set guard reads that
// binary, and a literal here would join the set it derives.
func iface(pkgIface, ver string) string { return "wasi:" + pkgIface + "@" + ver }

func TestWasiP2UnlistedInterfaceRefusedAtInstantiation(t *testing.T) {
	for _, c := range []struct{ fixture, want string }{
		{"refuse-foo-bar", iface("foo/bar", "0.2.0")},
		{"refuse-http-types", iface("http/types", "0.2.0")},
		{"refuse-gen3-clock", iface("clocks/monotonic-clock", "0.3.0")},
		{"refuse-noversion-clock", "wasi:clocks/wall-clock"},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			_, err := runP2Fixture(t, c.fixture)
			if err == nil {
				t.Fatalf("a component importing %s was not refused", c.want)
			}
			if !strings.Contains(err.Error(), "preview 2 policy") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("refused, but not by the policy or not naming %q: %v", c.want, err)
			}
			var ce *CleatError
			if !errors.As(err, &ce) || ce.Code != ErrPermanent {
				t.Fatalf("a policy refusal must be ErrPermanent (retrying cannot fix an import), got %v", err)
			}
		})
	}
}

func TestWasiP2TrapOnCall(t *testing.T) {
	for _, c := range []struct{ fixture, iface, fn string }{
		{"trap-tcp-0.2.0", "wasi:sockets/tcp-create-socket", "create-tcp-socket"},
		{"trap-tcp-0.2.6", "wasi:sockets/tcp-create-socket", "create-tcp-socket"},
		{"trap-udp-0.2.6", "wasi:sockets/udp-create-socket", "create-udp-socket"},
		{"trap-network-0.2.6", "wasi:sockets/instance-network", "instance-network"},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			res, err := runP2Fixture(t, c.fixture)
			if err == nil {
				t.Fatalf("the call to %s.%s came back (%q): it is not refused", c.iface, c.fn, res)
			}
			if !strings.Contains(err.Error(), c.iface+"."+c.fn) || !strings.Contains(err.Error(), "refused by the WASI preview 2 policy") {
				t.Fatalf("the call failed, but not with the policy's trap for %s.%s: %v", c.iface, c.fn, err)
			}
		})
	}
}

// ---- the offered set, derived from the linked runtime ----------------------------------------------------------------------------------------------

// wasiNamesIn returns every `wasi:<pkg>/<iface>@<x.y.z>` in data, sorted and distinct.
func wasiNamesIn(data []byte) []string {
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`wasi:[a-z0-9-]+/[a-z0-9-]+@[0-9]+\.[0-9]+\.[0-9]+`).FindAll(data, -1) {
		seen[string(m)] = true
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// wasiP2OfferedButUnlisted is the one deliberate exception: wasmtime's library carries the wasi:http bindings, and cleat never links them
// (TestCleatNeverLinksWasiHTTP), so they are in the binary and not in the table. Pinned UNVERSIONED so these two strings are not themselves matched
// by the scan, and so a third http interface turns red rather than passing as "http".
var wasiP2OfferedButUnlisted = map[string]bool{"wasi:http/types": true, "wasi:http/outgoing-handler": true}

// TestWasiP2OfferedSetMatchesTheTable is the guard the contract asks for: a runtime bump that adds, renames or removes a preview 2 interface turns it
// red. The C API cannot list what add_wasip2 defines, so the set is DERIVED from the thing that defines it, the wasmtime library linked into this very
// test binary, by reading the names it carries. It asserts on VERSIONED names, because stripping the version first would let a new GENERATION of an
// existing interface (`monotonic-clock@0.3.0` beside `@0.2.12`) produce a key that is already in the table.
func TestWasiP2OfferedSetMatchesTheTable(t *testing.T) {
	// THE LIBRARY, NOT THE TEST BINARY. The first version of this read os.Executable() and was red on its first run, for a reason worth keeping:
	// the test binary also carries every `wasi:x/y@0.x.y` LITERAL in cleat's own test sources (wall-clock@0.3.0, random@1.0.0, from tests that
	// assert a later generation is not shadowed), and those joined the derived set. A string constant is folded at compile time, so even
	// `"wasi:a/b" + "@0.2.9"` is one literal. The archive is what defines the offered set and carries nothing of ours.
	archives, _ := filepath.Glob(filepath.Join("..", ".wasmtime", "wasmtime-go", "build", "*", "libwasmtime.a"))
	if len(archives) == 0 {
		t.Fatal("no .wasmtime/wasmtime-go/build/*/libwasmtime.a: run `make wasmtime-archive` (CLAUDE.md rule 8). A guard that cannot read the runtime is not a pass")
	}
	var data []byte
	for _, a := range archives {
		raw, err := os.ReadFile(a)
		if err != nil {
			t.Fatalf("reading %s: %v", a, err)
		}
		data = append(data, raw...)
	}
	derived := wasiNamesIn(data)
	offeredAt := wasiP2OfferedKeys(t, derived)

	// The scan must be able to see: an empty or partial one would make both directions below true of nothing.
	if len(derived) == 0 {
		t.Fatal("the scan found no wasi:* name in the test binary: it is reading the wrong thing, and every check below would hold vacuously")
	}
	if !offeredAt["wasi:clocks/monotonic-clock"] {
		t.Fatalf("the scan does not see wasi:clocks/monotonic-clock, which cleat is known to link; it found %v", derived)
	}
	for _, d := range derived {
		if iface := d[:strings.LastIndex(d, "@")]; wasiP2OfferedButUnlisted[iface] {
			continue
		}
		if wasiP2IsFatal(d) {
			t.Errorf("the linked runtime (or this test binary) carries %s, which the preview 2 policy would refuse: a bump added or renamed an interface or moved a generation. Decide its bucket in wasiPreview2Policy", d)
		}
	}
	for k := range wasiPreview2Policy {
		if !offeredAt[k] {
			t.Errorf("%s is in the table and the linked runtime no longer carries it at any 0.2.x version: remove it or find where it went", k)
		}
	}
	for k := range wasiP2OfferedButUnlisted {
		if _, listed := wasiPreview2Policy[k]; listed {
			t.Errorf("%s is both pinned as offered-but-unlisted and a table key", k)
		}
	}
	for _, d := range derived {
		iface := d[:strings.LastIndex(d, "@")]
		if strings.HasPrefix(iface, "wasi:http/") && !wasiP2OfferedButUnlisted[iface] {
			t.Errorf("the runtime carries %s, a wasi:http interface the pin does not know", d)
		}
	}
}

// wasiP2OfferedKeys returns the table keys that appear in derived at an accepted version.
func wasiP2OfferedKeys(t *testing.T, derived []string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range derived {
		if iface, _, ok := wasiP2Lookup(d); ok {
			out[iface] = true
		}
	}
	return out
}

// TestWasiP2OfferedSetGuardCanDisagree is the known-positive for the guard above: the same derivation, over bytes with a 0.3 generation of an
// existing interface and an interface nobody listed, must report both.
func TestWasiP2OfferedSetGuardCanDisagree(t *testing.T) {
	synthetic := []byte(strings.Join([]string{
		wasiVer("wasi:clocks/monotonic-clock", "0.2.12"),
		wasiVer("wasi:clocks/monotonic-clock", "0.3.0"),
		wasiVer("wasi:newthing/widget", "0.2.12"),
	}, "\x00"))
	var refused []string
	for _, d := range wasiNamesIn(synthetic) {
		if wasiP2IsFatal(d) {
			refused = append(refused, d)
		}
	}
	if len(refused) != 2 {
		t.Fatalf("a new generation of a listed interface and a new interface must both be refused, got %v", refused)
	}
}

// TestWasiP2InterceptedEntriesAreExactlyWhatIsShadowed ties the table's intercepted bucket to the code that does the intercepting, both ways.
func TestWasiP2InterceptedEntriesAreExactlyWhatIsShadowed(t *testing.T) {
	for k, e := range wasiPreview2Policy {
		_, shadowed := wasiDeterminismInterfaces[k]
		_, emptied := wasiP2EmptyResults[k]
		if shadowed && emptied {
			t.Errorf("%s is both shadowed for determinism and answered empty", k)
		}
		if (e.bucket == wasiP2Intercepted) != (shadowed || emptied) {
			t.Errorf("%s: bucket %s, shadowed by registerWasiDeterminismImports: %v, answered empty: %v", k, e.bucket, shadowed, emptied)
		}
	}
	for k := range wasiDeterminismInterfaces {
		if _, ok := wasiPreview2Policy[k]; !ok {
			t.Errorf("%s is shadowed and not in the table", k)
		}
	}
}

// TestNoWasiP2InterfaceARealGuestImportsIsRefused is the analogue of TestNoWasiFunctionARealGuestImportsIsRefused. A real C# component (always runs)
// and a real componentize-py build checked in for the plugin harness (27 imports; it cannot LINK today, but its import list is what it is) must pass
// Layer A, and the Python one must import exactly the table's keys: the table is then what a shipped guest imports, and nothing else.
func TestNoWasiP2InterfaceARealGuestImportsIsRefused(t *testing.T) {
	for _, g := range []struct {
		name, path string
		exactly    bool
		minWasi    int
	}{
		{"C#", filepath.Join("testdata", "csharp_defer_order", "defer_order.wasm"), false, 18},
		{"Python", filepath.Join("..", "tests", "plugin-harness", "testdata", "pythonworkflow", "call_all_plugins.wasm"), true, 27},
	} {
		t.Run(g.name, func(t *testing.T) {
			wasm, err := os.ReadFile(g.path)
			if err != nil {
				t.Fatalf("read %s: %v", g.path, err)
			}
			names, err := componentTopLevelImports(wasm)
			if err != nil {
				t.Fatalf("read the imports of %s: %v", g.path, err)
			}
			var wasiNames []string
			keys := map[string]bool{}
			for _, n := range names {
				if strings.HasPrefix(n, "wasi:") {
					wasiNames = append(wasiNames, n)
					keys[n[:strings.LastIndex(n, "@")]] = true
				}
			}
			if len(wasiNames) < g.minWasi {
				t.Fatalf("%s imports %d wasi:* names, want at least %d: the reader is not seeing the guest's imports (%v)", g.name, len(wasiNames), g.minWasi, names)
			}
			if err := wasiP2Refusal(names); err != nil {
				t.Fatalf("the policy refuses a shipped %s guest: %v", g.name, err)
			}
			if g.exactly {
				for k := range wasiPreview2Policy {
					if !keys[k] {
						t.Errorf("the Python guest does not import %s, which the table lists", k)
					}
				}
				for k := range keys {
					if _, ok := wasiPreview2Policy[k]; !ok {
						t.Errorf("the Python guest imports %s, which the table does not list", k)
					}
				}
			}
		})
	}
}

// componentTopLevelImports reads a component's top-level import names from its bytes, in Go, with no wasmtime: a SECOND reading of what Layer A reads
// through wasmtime's type API, written so the two can disagree (and it cannot call cgo: a _test.go may not). It handles the import kinds a shipped
// guest has (instance, func, component, core module, type) and FAILS on any other, so it cannot quietly mis-frame the section and report fewer names.
func componentTopLevelImports(wasm []byte) ([]string, error) {
	uleb := func(b []byte) (uint64, int) {
		var v uint64
		for i := 0; i < len(b) && i < 10; i++ {
			v |= uint64(b[i]&0x7f) << (7 * uint(i))
			if b[i]&0x80 == 0 {
				return v, i + 1
			}
		}
		return 0, 0
	}
	if len(wasm) < 8 || string(wasm[:4]) != "\x00asm" || wasm[6] != 0x01 {
		return nil, fmt.Errorf("not a component")
	}
	var names []string
	for pos := 8; pos < len(wasm); {
		id := wasm[pos]
		pos++
		size, n := uleb(wasm[pos:])
		if n == 0 || size > uint64(len(wasm)-pos-n) {
			return nil, fmt.Errorf("section table does not parse at %d", pos)
		}
		pos += n
		body := wasm[pos : pos+int(size)]
		pos += int(size)
		if id != 10 {
			continue
		}
		count, n := uleb(body)
		if n == 0 {
			return nil, fmt.Errorf("import count does not parse")
		}
		p := n
		for i := uint64(0); i < count; i++ {
			if p >= len(body) || body[p] != 0x00 {
				return nil, fmt.Errorf("import %d: unexpected name form", i)
			}
			l, n := uleb(body[p+1:])
			p += 1 + n
			if n == 0 || p+int(l) > len(body) {
				return nil, fmt.Errorf("import %d: name does not parse", i)
			}
			names = append(names, string(body[p:p+int(l)]))
			p += int(l)
			if p >= len(body) {
				return nil, fmt.Errorf("import %d: no extern descriptor", i)
			}
			switch body[p] {
			case 0x01, 0x04, 0x05: // func, component, instance: a type index
				_, n := uleb(body[p+1:])
				p += 1 + n
			case 0x00: // core module: 0x11 then a type index
				_, n := uleb(body[p+2:])
				p += 2 + n
			case 0x03: // type: a bound, which is 0x00 and a type index (eq) or 0x01 (a resource)
				switch body[p+1] {
				case 0x00:
					_, n := uleb(body[p+2:])
					p += 2 + n
				case 0x01:
					p += 2
				default:
					return nil, fmt.Errorf("import %d (%s): type bound %#x is not one this reader frames", i, names[len(names)-1], body[p+1])
				}
			default:
				return nil, fmt.Errorf("import %d (%s): extern descriptor %#x is not one this reader frames", i, names[len(names)-1], body[p])
			}
		}
	}
	return names, nil
}

// TestComponentTopLevelImportsReaderKnownPositive: the reader above must find what wasm-tools printed for a fixture, or the test that uses it
// measures nothing. The C# fixture's list was read with `wasm-tools component wit` on 2026-12-17.
func TestComponentTopLevelImportsReaderKnownPositive(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("testdata", "csharp_defer_order", "defer_order.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	names, err := componentTopLevelImports(wasm)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, want := range []string{wasiVer("wasi:clocks/monotonic-clock", "0.2.6"), wasiVer("wasi:filesystem/preopens", "0.2.6"), wasiVer("wasi:random/random", "0.2.6")} {
		if !have[want] {
			t.Errorf("the reader did not find %s among %v", want, names)
		}
	}
}

// TestWasiP2PreopensAnswersNoDirectories: get-directories stays CALLABLE (wasi-libc calls it on the first path operation, which Python's import
// search is) and answers an empty list, at every version a guest imports. The answer comes from the policy and not from the WasiConfig, which is what
// the contained-by-configuration alternative would have rested on.
func TestWasiP2PreopensAnswersNoDirectories(t *testing.T) {
	for _, fixture := range []string{"empty-fs-0.2.0", "empty-fs-0.2.6"} {
		t.Run(fixture, func(t *testing.T) {
			res, err := runP2Fixture(t, fixture)
			if err != nil {
				t.Fatalf("get-directories must be callable: %v", err)
			}
			if !strings.Contains(res, `"n":0`) {
				t.Fatalf("a guest was handed directories (%s)", res)
			}
		})
	}
}
