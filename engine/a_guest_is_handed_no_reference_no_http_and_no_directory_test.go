package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// cleat leaves almost everything about its wasmtime engine at wasmtime's own defaults, so what a guest can reach is decided by what cleat does NOT do: it defines no host function that takes or returns a reference type, it never links wasi:http, it
// preopens no directory and opens no network, and it turns fuel on only when an instruction limit is asked for. None of those is visible to a test that runs a guest, because a guest that cannot use something fails in the same way a guest that never tried does.
// Each is a fact about the shape of the code, so each is checked here by reading it, and each has a known-positive below. Which wasmtime advisories apply to cleat depends on these staying true, so changing one is meant to be a deliberate, reviewed decision, and this
// is the place that makes it one.

var (
	cCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	cIdentRE   = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// wasmtimeSurface returns, for one Go source file, every identifier it uses (comments excluded, and the name after `C.` included), every identifier-shaped token in its cgo preamble with the C comments removed, and every string literal. A cgo preamble is a Go COMMENT,
// so an AST walk alone never sees the C code in it, and a call written there would pass any scan that reads only the Go.
func wasmtimeSurface(t *testing.T, file, src string) (names, strs []string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT || gd.Doc == nil {
			continue
		}
		for _, spec := range gd.Specs {
			if is, ok := spec.(*ast.ImportSpec); ok && is.Path.Value == `"C"` {
				c := cCommentRE.ReplaceAllString(gd.Doc.Text(), " ")
				names = append(names, cIdentRE.FindAllString(c, -1)...)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			names = append(names, x.Name)
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil {
					strs = append(strs, s)
				}
			}
		}
		return true
	})
	return names, strs
}

// wasmtimeUsers returns the non-test Go sources, read from the production directories, that import wasmtime-go or carry a cgo preamble. Directories are named rather than found by walking the repository root: that root also holds other checkouts' worktrees, and a scan
// that descends into them reports another tree's code as this one's.
func wasmtimeUsers(t *testing.T) map[string]string {
	t.Helper()
	srcs := map[string]string{}
	for _, root := range []string{"../engine", "../plugin", "../plugins", "../pluginapi", "../wasm", "../cmd", "../cleat", "../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "node_modules", "wasmtimeinc", ".wasmtime":
					return filepath.SkipDir
				}
				return nil
			}
			if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			s := string(raw)
			if strings.Contains(s, "bytecodealliance/wasmtime-go") || strings.Contains(s, `import "C"`) {
				srcs[filepath.ToSlash(path)] = s
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	return srcs
}

// surfaceFact is one shape-of-the-code fact: no identifier or preamble token matching names, and no string literal matching strs, in any of the sources.
type surfaceFact struct {
	what  string
	names *regexp.Regexp
	strs  *regexp.Regexp
}

func (f surfaceFact) problems(t *testing.T, srcs map[string]string) []string {
	t.Helper()
	files := make([]string, 0, len(srcs))
	for n := range srcs {
		files = append(files, n)
	}
	sort.Strings(files)
	var out []string
	for _, file := range files {
		names, strs := wasmtimeSurface(t, file, srcs[file])
		seen := map[string]bool{}
		for _, n := range names {
			if f.names.MatchString(n) && !seen[n] {
				seen[n] = true
				out = append(out, file+" uses "+n+": "+f.what)
			}
		}
		if f.strs != nil {
			for _, s := range strs {
				if f.strs.MatchString(s) {
					out = append(out, file+" holds the string "+strconv.Quote(s)+": "+f.what)
				}
			}
		}
	}
	return out
}

var (
	noReferenceTypes = surfaceFact{
		what:  "a host function that takes or returns a reference type is no longer ruled out",
		names: regexp.MustCompile(`(?i)(externref|anyref|eqref|structref|arrayref|exnref|i31ref)`),
	}
	noWasiHTTP = surfaceFact{
		what:  "wasi:http is no longer left unlinked",
		names: regexp.MustCompile(`(?i)wasi_?http`),
		strs:  regexp.MustCompile(`(?i)wasi:http`),
	}
	noPreopenOrNetwork = surfaceFact{
		what:  "a guest is no longer given no directory and no network",
		names: regexp.MustCompile(`(?i)(preopen|inherit_?network|allow_?ip_?name_?lookup)`),
	}
)

// theSurfaceScanCanSee fails when the scan is reading the wrong files, which would make every fact above true of nothing. It asks for two names cleat is known to use, one from the Go and one from a C call, so a scan that lost either half is noticed.
func theSurfaceScanCanSee(t *testing.T, srcs map[string]string) {
	t.Helper()
	if len(srcs) < 10 {
		t.Fatalf("the scan read only %d source files that use wasmtime; it is reading the wrong directories", len(srcs))
	}
	var goSide, cSide bool
	for file, src := range srcs {
		names, _ := wasmtimeSurface(t, file, src)
		for _, n := range names {
			goSide = goSide || n == "NewWasiConfig"
			cSide = cSide || n == "wasmtime_component_linker_add_wasip2"
		}
	}
	if !goSide || !cSide {
		t.Fatalf("the scan cannot see names cleat is known to use (NewWasiConfig seen: %v, wasmtime_component_linker_add_wasip2 seen: %v): its facts below would hold vacuously", goSide, cSide)
	}
}

func TestACleatHostFunctionTakesAndReturnsNoReferenceType(t *testing.T) {
	srcs := wasmtimeUsers(t)
	theSurfaceScanCanSee(t, srcs)
	for _, p := range noReferenceTypes.problems(t, srcs) {
		t.Error(p)
	}
}

func TestCleatNeverLinksWasiHTTP(t *testing.T) {
	srcs := wasmtimeUsers(t)
	theSurfaceScanCanSee(t, srcs)
	for _, p := range noWasiHTTP.problems(t, srcs) {
		t.Error(p)
	}
}

func TestCleatPreopensNoDirectoryAndOpensNoNetwork(t *testing.T) {
	srcs := wasmtimeUsers(t)
	theSurfaceScanCanSee(t, srcs)
	for _, p := range noPreopenOrNetwork.problems(t, srcs) {
		t.Error(p)
	}
}

// fuelProblems reports every way "fuel is on only when an instruction limit is asked for" is false in srcs: a call to SetConsumeFuel anywhere but newWasmtimeEngine, or one in it that is not under `if fuel`. The default of the flag that feeds it is checked in cmd/cleat-worker.
func fuelProblems(t *testing.T, srcs map[string]string) []string {
	t.Helper()
	files := make([]string, 0, len(srcs))
	for n := range srcs {
		files = append(files, n)
	}
	sort.Strings(files)
	var out []string
	sites := 0
	for _, file := range files {
		src := srcs[file]
		calls := callsIn(t, file, src, "SetConsumeFuel")
		for fn := range calls {
			sites++
			if fn != "newWasmtimeEngine" {
				out = append(out, file+" calls SetConsumeFuel from "+fn+": fuel would be on without an instruction limit having been asked for")
			}
		}
		if _, ok := calls["newWasmtimeEngine"]; !ok {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		guarded := false
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "newWasmtimeEngine" || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				is, ok := n.(*ast.IfStmt)
				if !ok {
					return true
				}
				if id, ok := is.Cond.(*ast.Ident); !ok || id.Name != "fuel" {
					return true
				}
				ast.Inspect(is.Body, func(m ast.Node) bool {
					if c, ok := m.(*ast.CallExpr); ok {
						if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetConsumeFuel" {
							guarded = true
						}
					}
					return true
				})
				return true
			})
		}
		if !guarded {
			out = append(out, file+": newWasmtimeEngine calls SetConsumeFuel outside `if fuel`, so fuel is on whatever the caller asked")
		}
	}
	if sites == 0 {
		out = append(out, "no call to SetConsumeFuel was found anywhere: the scan is reading the wrong files, or fuel is no longer configured here")
	}
	return out
}

func TestFuelIsConfiguredOnlyWhenAnInstructionLimitIsAskedFor(t *testing.T) {
	srcs := wasmtimeUsers(t)
	theSurfaceScanCanSee(t, srcs)
	for _, p := range fuelProblems(t, srcs) {
		t.Error(p)
	}
}

// Known-positives. Each fact is shown to report the constructs it exists to refuse, in each place such a construct can sit (Go code, a `C.` call, C code in a cgo preamble, a string literal), and to stay quiet about a comment that only mentions it.
func TestTheSurfaceFactsReportTheirOwnViolations(t *testing.T) {
	const head = "package x\n\nimport \"github.com/bytecodealliance/wasmtime-go/v48\"\n\nvar _ = wasmtime.NewConfig\n"
	cases := []struct {
		name string
		fact surfaceFact
		src  string
		want int // problems expected
	}{
		{"a Go identifier naming an externref kind", noReferenceTypes, head + "var _ = wasmtime.KindExternref\n", 1},
		{"a cgo call on an anyref", noReferenceTypes, head + "func f() { _ = C.wasmtime_anyref_from_i31 }\n", 1},
		{"C code in a cgo preamble using a structref", noReferenceTypes, "package x\n\n/*\nstatic int f(void) { wasmtime_structref_t *r; return 0; }\n*/\nimport \"C\"\n", 1},
		{"a comment that only mentions externref", noReferenceTypes, head + "// KindExternref is not used here, nor is wasmtime_anyref_t.\nvar _ = wasmtime.KindI64\n", 0},
		{"a C comment in a preamble that only mentions anyref", noReferenceTypes, "package x\n\n/*\n// no anyref here\nstatic int f(void) { return 0; }\n*/\nimport \"C\"\n", 0},
		{"a cgo call linking wasi:http", noWasiHTTP, head + "func f() { _ = C.wasmtime_component_linker_add_wasi_http }\n", 1},
		{"a context set up for wasi:http", noWasiHTTP, head + "func f() { _ = C.wasmtime_context_set_wasi_http }\n", 1},
		{"a string naming a wasi:http interface", noWasiHTTP, head + "var _ = \"wasi:http/types@0.2.0\"\n", 1},
		{"a call that links wasip2 only", noWasiHTTP, head + "func f() { _ = C.wasmtime_component_linker_add_wasip2 }\n", 0},
		{"a Go call preopening a directory", noPreopenOrNetwork, head + "func f(c *wasmtime.WasiConfig) { c.PreopenDir(\"/\", \"/\", 0, 0) }\n", 1},
		{"a cgo call inheriting the network", noPreopenOrNetwork, head + "func f() { _ = C.wasi_config_inherit_network }\n", 1},
		{"a configuration that inherits stderr only", noPreopenOrNetwork, head + "func f(c *wasmtime.WasiConfig) { c.InheritStderr() }\n", 0},
	}
	for _, c := range cases {
		got := c.fact.problems(t, map[string]string{"x.go": c.src})
		if len(got) != c.want {
			t.Errorf("%s: want %d problem(s), got %d: %v", c.name, c.want, len(got), got)
		}
	}
}

func TestTheFuelFactReportsItsOwnViolations(t *testing.T) {
	const ok = "package x\n\nfunc newWasmtimeEngine(fuel bool) {\n\tcfg := newCfg()\n\tif fuel {\n\t\tcfg.SetConsumeFuel(true)\n\t}\n}\n"
	cases := []struct {
		name string
		srcs map[string]string
		want int
	}{
		{"fuel set only under `if fuel`", map[string]string{"a.go": ok}, 0},
		{"fuel set unconditionally", map[string]string{"a.go": "package x\n\nfunc newWasmtimeEngine(fuel bool) {\n\tcfg := newCfg()\n\tcfg.SetConsumeFuel(true)\n}\n"}, 1},
		{"fuel set in another function as well", map[string]string{"a.go": ok, "b.go": "package x\n\nfunc other() { cfg.SetConsumeFuel(true) }\n"}, 1},
		{"fuel set under a different condition", map[string]string{"a.go": "package x\n\nfunc newWasmtimeEngine(fuel bool) {\n\tif other {\n\t\tcfg.SetConsumeFuel(true)\n\t}\n}\n"}, 1},
		{"no call at all", map[string]string{"a.go": "package x\n\nfunc newWasmtimeEngine(fuel bool) {}\n"}, 1},
	}
	for _, c := range cases {
		if got := fuelProblems(t, c.srcs); len(got) != c.want {
			t.Errorf("%s: want %d problem(s), got %d: %v", c.name, c.want, len(got), got)
		}
	}
}
