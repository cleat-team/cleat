package typescript

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

// These tests cover two guards in packages/cleat-ts/build.sh: the entry-export check (cleat#3911) and the plugin variant cache
// (cleat#3897). Like typescript_build_test.go they run the real script, so they need the toolchain and skip or fail on its absence
// the same way (needToolchain). No test in this package is parallel, which the shared packages/cleat-ts/.work below relies on.

// cleanVariantEnv is put in front of every build here. build() appends to os.Environ() and os/exec keeps the LAST duplicate, so a
// CLEAT_SHIMS_OFF, CLEAT_FAULT or PLUGIN exported in the shell that runs `go test` cannot change a row: each row sets its own.
var cleanVariantEnv = []string{"CLEAT_SHIMS_OFF=", "CLEAT_FAULT=", "PLUGIN="}

func guardBuild(t *testing.T, root, src, entries string, env ...string) buildResult {
	t.Helper()
	return build(t, root, src, entries, append(append([]string{}, cleanVariantEnv...), env...)...)
}

// removeWork removes what a build of <name> left in packages/cleat-ts/.work, before the build (so a killed run leaves no stale
// bundle for an "esbuild never ran" assertion to see) and again when the test ends.
func removeWork(t *testing.T, root, name string) {
	t.Helper()
	rm := func() {
		m, _ := filepath.Glob(filepath.Join(root, "packages", "cleat-ts", ".work", name+".*"))
		for _, f := range m {
			_ = os.Remove(f)
		}
	}
	rm()
	t.Cleanup(rm)
}

func writeFixture(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const sdkImport = "import { workflow } from \"@cleat/ts\";\n"

// TestTypeScriptBuildRefusesAnEntryExportItCannotCall is the cleat#3911 refusal: the generated entry calls the camelCase export of
// every ABI entry, and a source that does not provide one as a function used to build and fail at run time with
// `Error: not a function`. Every row must exit 1 at build time, name the entry, the expected export and what was found, and stop
// before esbuild (no bundle is written).
func TestTypeScriptBuildRefusesAnEntryExportItCannotCall(t *testing.T) {
	root := needToolchain(t)
	for _, row := range []struct {
		name, entries, body string
		want, notWant       []string
	}{
		{"snake", "late_scope", sdkImport + "export const late_scope = workflow(async () => 1);\n",
			[]string{`ABI entry "late_scope" calls the export "lateScope"`, `exports "late_scope"`, "snake_case", `rename it to "lateScope"`}, nil},
		{"neither", "late_scope", sdkImport + "export const other = workflow(async () => 1);\n",
			[]string{`calls the export "lateScope"`, "does not have it", "it exports other"}, nil},
		{"value", "late_scope", "export const lateScope = 3;\n",
			[]string{`calls the export "lateScope"`, "is not a function"}, nil},
		{"typeonly", "late_scope", "export type lateScope = number;\n",
			[]string{`calls the export "lateScope"`, "only as a type"}, nil},
		{"class", "late_scope", "export class lateScope {}\n",
			[]string{`calls the export "lateScope"`, "is not a function"}, nil},
		{"onewrong", "good_one,bad_one", sdkImport + "export const goodOne = workflow(async () => 1);\nexport const bad_one = workflow(async () => 1);\n",
			[]string{`ABI entry "bad_one" calls the export "badOne"`, `exports "bad_one"`}, []string{`"good_one"`, `"goodOne"`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := "entry_guard_" + row.name
			removeWork(t, root, name)
			src := writeFixture(t, t.TempDir(), name+".ts", row.body)
			res := guardBuild(t, root, src, row.entries)
			if res.exit != 1 {
				t.Fatalf("exit = %d, want 1 (a finding about the source):\n%s", res.exit, res.output)
			}
			for _, w := range row.want {
				if !strings.Contains(res.output, w) {
					t.Errorf("the refusal does not say %q:\n%s", w, res.output)
				}
			}
			for _, w := range row.notWant {
				if strings.Contains(res.output, w) {
					t.Errorf("the refusal names %q, which is the entry that was fine:\n%s", w, res.output)
				}
			}
			if !strings.Contains(res.output, "build refused by the entry-export check") {
				t.Errorf("the refusal does not say which step refused:\n%s", res.output)
			}
			if res.module != "" {
				t.Errorf("a refused build still reported a module: %s", res.module)
			}
			if _, err := os.Stat(filepath.Join(root, "packages", "cleat-ts", ".work", name+".js")); err == nil {
				t.Errorf("esbuild ran: the build was refused too late to save its cost")
			}
		})
	}
}

// TestTypeScriptBuildAcceptsEveryWayOfExportingACallableEntry is the control for the test above, and the reason the check is
// not "the name appears in a regular expression": each row is a source the guard must NOT refuse, including the two it cannot
// decide (an export * it cannot read the types of), which it accepts by design.
func TestTypeScriptBuildAcceptsEveryWayOfExportingACallableEntry(t *testing.T) {
	root := needToolchain(t)
	typedImpl := sdkImport + "export const lateScope = workflow(async () => 1);\n"
	untypedImpl := "export function lateScope() {}\n" // a .js file: no types, so export * from it cannot be read
	for _, row := range []struct {
		name  string
		files map[string]string
		note  string // a substring of the stderr note the undecidable rows print
	}{
		{"renamed", map[string]string{"main.ts": sdkImport + "const impl = workflow(async () => 1);\nexport { impl as lateScope };\n"}, ""},
		{"typedstar", map[string]string{"main.ts": "export * from \"./impl\";\n", "impl.ts": typedImpl}, ""},
		{"any", map[string]string{"main.ts": sdkImport + "export const lateScope: any = workflow(async () => 1);\n"}, ""},
		{"untypedstar", map[string]string{"main.ts": "export * from \"./impl.js\";\n", "impl.js": untypedImpl}, "./impl.js"},
		{"namedreexport", map[string]string{"main.ts": "export { lateScope } from \"./impl.js\";\n", "impl.js": untypedImpl}, ""},
		{"nestedstar", map[string]string{"main.ts": "export * from \"./mid\";\n", "mid.ts": "export * from \"./impl.js\";\nexport const other = 1;\n", "impl.js": untypedImpl}, "./impl.js"},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := "entry_guard_ok_" + row.name
			removeWork(t, root, name)
			dir := t.TempDir()
			for f, body := range row.files {
				p := writeFixture(t, dir, f, body)
				if f == "main.ts" {
					if err := os.Rename(p, filepath.Join(dir, name+".ts")); err != nil {
						t.Fatal(err)
					}
				}
			}
			res := guardBuild(t, root, filepath.Join(dir, name+".ts"), "late_scope")
			if res.exit != 0 {
				t.Fatalf("exit = %d, want 0 (a source that provides lateScope must build):\n%s", res.exit, res.output)
			}
			if fi, err := os.Stat(res.module); err != nil || fi.Size() == 0 {
				t.Errorf("no module was written: %v", err)
			}
			if row.note != "" && !strings.Contains(res.output, "entry-export check") {
				t.Errorf("an export the check could not read was accepted silently; want a note naming %s:\n%s", row.note, res.output)
			}
			if row.note != "" && !strings.Contains(res.output, row.note) {
				t.Errorf("the note does not name %s:\n%s", row.note, res.output)
			}
		})
	}
}

var pluginLine = regexp.MustCompile(`(?m)^plugin: (\S+) \((.*); (rebuilt|reused|supplied)\)$`)

// pluginOf returns the managed plugin path build.sh printed, absolute, and whether it rebuilt it.
func pluginOf(t *testing.T, root string, res buildResult) (path, state string) {
	t.Helper()
	m := pluginLine.FindStringSubmatch(res.output)
	if m == nil {
		t.Fatalf("build.sh printed no `plugin:` line:\n%s", res.output)
	}
	p := m[1]
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, "packages", "cleat-ts", p)
	}
	return p, m[3]
}

// pinOf is the plugin hash the module carries: the one javy used, read back from the module rather than from the script's
// own account of what it did.
func pinOf(t *testing.T, res buildResult) string {
	t.Helper()
	if res.exit != 0 {
		t.Fatalf("the build failed (exit %d):\n%s", res.exit, res.output)
	}
	b, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	pin, found, err := wasm.ReadJSEnginePin(b)
	if err != nil || !found {
		t.Fatalf("the module carries no readable engine pin (found=%v): %v", found, err)
	}
	return pin.PluginSHA256
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestTypeScriptAControlPluginBuildNeverReachesAnOrdinaryBuild is cleat#3897. A build with CLEAT_SHIMS_OFF (or CLEAT_FAULT) writes a
// plugin the crate compiled differently, and the next ordinary build used to find nothing newer and ship it. The evidence is the
// plugin hash the MODULE carries, against the hash of the file on disk.
//
//	s1 normal                 : the module carries the shipped plugin A
//	s2 control                : its own file, not the shipped path; the module carries C != A; the shipped file is still A
//	s3 normal                 : the module carries A again (the bug: C)
//	s4 control, planted       : the shipped bytes put over the control file with its stamp removed: rebuilt, not trusted
//	s5 normal, planted        : the control bytes put over the shipped file with its stamp removed (the state a developer's
//	                            tree is in from before this fix): rebuilt, not trusted
func TestTypeScriptAControlPluginBuildNeverReachesAnOrdinaryBuild(t *testing.T) {
	root := needToolchain(t)
	const name = "plugin_variant"
	removeWork(t, root, name)
	src := writeFixture(t, t.TempDir(), name+".ts", sdkImport+"export const lateScope = workflow(async () => 1);\n")
	work := filepath.Join(root, "packages", "cleat-ts", ".work")
	shipped := filepath.Join(work, "cleat-plugin.wasm")
	control := []string{"CLEAT_SHIMS_OFF=nativepoll"}
	t.Cleanup(func() { // removeWork does not reach the control plugin files
		m, _ := filepath.Glob(filepath.Join(work, "cleat-plugin.control-*"))
		for _, f := range m {
			_ = os.Remove(f)
		}
	})
	last := time.Now()
	lap := func(step string) { // what each build cost, read with -v: a plugin compile is the expensive part of this test
		t.Logf("%s took %s", step, time.Since(last).Round(time.Second))
		last = time.Now()
	}

	s1 := guardBuild(t, root, src, "late_scope", "REBUILD_PLUGIN=1")
	a := pinOf(t, s1)
	if p, _ := pluginOf(t, root, s1); p != shipped {
		t.Fatalf("a normal build's plugin is %s, want %s", p, shipped)
	}
	if got := sha(t, shipped); got != a {
		t.Fatalf("s1: the module carries plugin %s but %s holds %s", a, shipped, got)
	}

	lap("s1")
	s2 := guardBuild(t, root, src, "late_scope", append([]string{"REBUILD_PLUGIN=1"}, control...)...)
	c := pinOf(t, s2)
	cPath, _ := pluginOf(t, root, s2)
	if cPath == shipped || !strings.HasPrefix(filepath.Base(cPath), "cleat-plugin.control-") {
		t.Errorf("s2: a control build's plugin is %s: it must not be the shipped path", cPath)
	}
	if c == a {
		t.Fatalf("s2: the control build carries the shipped plugin %s: CLEAT_SHIMS_OFF did not reach the plugin, so this test measures nothing", a)
	}
	if got := sha(t, cPath); got != c {
		t.Errorf("s2: the module carries plugin %s but %s holds %s", c, cPath, got)
	}
	if got := sha(t, shipped); got != a {
		t.Errorf("s2: the control build changed the shipped plugin %s: now %s", a, got)
	}

	lap("s2")
	s3 := guardBuild(t, root, src, "late_scope")
	if got := pinOf(t, s3); got != a {
		t.Errorf("s3 (cleat#3897): an ordinary build after a control build carries plugin %s, want the shipped %s (the control's is %s)", got, a, c)
	}

	lap("s3")
	// s4: a control file that is not the control variant (the shipped bytes, no stamp) must be rebuilt, and a control build still
	// gets the variant it asked for.
	copyFile(t, shipped, cPath)
	_ = os.Remove(cPath + ".variant")
	s4 := guardBuild(t, root, src, "late_scope", control...)
	if _, state := pluginOf(t, root, s4); state != "rebuilt" {
		t.Errorf("s4: a control plugin with no stamp was %s, want rebuilt", state)
	}
	if got := pinOf(t, s4); got == a || got != sha(t, cPath) {
		t.Errorf("s4: the control build carries %s (shipped %s, control file %s): it must carry a control plugin", got, a, sha(t, cPath))
	}

	lap("s4")
	// s5: a control plugin on the shipped path with no stamp, as a developer's tree is after the defect.
	planted := sha(t, cPath) // what is put on the shipped path; a rebuild of the control file need not be byte-identical to c
	copyFile(t, cPath, shipped)
	_ = os.Remove(shipped + ".variant")
	s5 := guardBuild(t, root, src, "late_scope")
	if _, state := pluginOf(t, root, s5); state != "rebuilt" {
		t.Errorf("s5: an unstamped plugin on the shipped path was %s, want rebuilt", state)
	}
	lap("s5")
	got := pinOf(t, s5)
	if got == planted || got == c {
		t.Errorf("s5: an ordinary build reused the control plugin %s planted on the shipped path", planted)
	}
	if got != sha(t, shipped) {
		t.Errorf("s5: the module carries %s but the shipped file is %s", got, sha(t, shipped))
	}
	if got != a {
		// Not a failure: a recompile that is not byte-identical is a finding about the plugin's reproducibility, not about the cache.
		t.Logf("s5: the rebuilt shipped plugin %s differs from the first one %s", got, a)
	}
	if b, _ := os.ReadFile(shipped + ".variant"); strings.TrimSpace(string(b)) != "shipped" {
		t.Errorf("s5: the shipped stamp reads %q, want shipped", b)
	}
}

// TestTypeScriptASuppliedPluginIsUsedAsIs pins what PLUGIN means: a plugin the caller supplies is never built, overwritten or
// stamped, and a plugin switch beside it is refused because it cannot reach it (exit 2: the caller's setup, not a finding).
func TestTypeScriptASuppliedPluginIsUsedAsIs(t *testing.T) {
	root := needToolchain(t)
	const name = "plugin_supplied"
	removeWork(t, root, name)
	src := writeFixture(t, t.TempDir(), name+".ts", sdkImport+"export const lateScope = workflow(async () => 1);\n")
	shipped := filepath.Join(root, "packages", "cleat-ts", ".work", "cleat-plugin.wasm")
	if r := guardBuild(t, root, src, "late_scope"); r.exit != 0 {
		t.Fatalf("the ordinary build failed (exit %d):\n%s", r.exit, r.output)
	}
	supplied := filepath.Join(t.TempDir(), "supplied.wasm")
	copyFile(t, shipped, supplied)
	// A valid wasm custom section ("x", one byte) appended, so the supplied file is NOT the shipped plugin: a build that used the
	// shipped one instead would carry a different hash in its module.
	f, err := os.OpenFile(supplied, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0x00, 0x03, 0x01, 'x', 0x00}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	before := sha(t, supplied)
	if before == sha(t, shipped) {
		t.Fatal("the supplied plugin is the shipped one: this test cannot tell which was used")
	}

	a := guardBuild(t, root, src, "late_scope", "PLUGIN="+supplied, "CLEAT_SHIMS_OFF=nativepoll")
	if a.exit != 2 || !strings.Contains(a.output, "PLUGIN") || !strings.Contains(a.output, "CLEAT_SHIMS_OFF") || !strings.Contains(a.output, "UNMEASURED") {
		t.Errorf("a supplied PLUGIN with a plugin switch: exit %d, want 2 naming both:\n%s", a.exit, a.output)
	}

	b := guardBuild(t, root, src, "late_scope", "PLUGIN="+supplied, "REBUILD_PLUGIN=1")
	if got := pinOf(t, b); got != before {
		t.Errorf("a supplied plugin: the module carries %s, want the supplied %s", got, before)
	}
	if _, state := pluginOf(t, root, b); state != "supplied" {
		t.Errorf("a supplied plugin was %s, want supplied", state)
	}
	if got := sha(t, supplied); got != before {
		t.Errorf("the supplied plugin was overwritten: %s -> %s", before, got)
	}
	if _, err := os.Stat(supplied + ".variant"); err == nil {
		t.Errorf("a stamp was written beside a supplied plugin")
	}
}
