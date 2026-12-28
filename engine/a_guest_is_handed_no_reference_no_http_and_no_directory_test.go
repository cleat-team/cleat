package engine

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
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

// goSources returns every non-test Go source, tracked or new and not ignored (a violation in a file that is not yet staged must fail locally too, not only in CI), read from the repository root. The set comes from
// `git ls-files`, not from a walk and not from a list of directories: the repository root also holds other checkouts' worktrees, which a walk descends into and
// reports another tree's code as this one's, and a list of directories misses code in a directory nobody thought to add. git failing is a failure here, not a
// skip, because a scan with nothing to read would hold every fact below vacuously.
func goSources(t *testing.T) map[string]string {
	t.Helper()
	out, err := exec.Command("git", "-C", "..", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go").Output()
	if err != nil {
		t.Fatalf("listing the tracked Go files with git (needed to scan them): %v", err)
	}
	srcs := map[string]string{}
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" || strings.HasSuffix(rel, "_test.go") {
			continue
		}
		skip := false
		for _, seg := range strings.Split(rel, "/") {
			if seg == "testdata" || seg == "node_modules" || seg == "wasmtimeinc" {
				skip = true
			}
		}
		if skip {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(rel)))
		if os.IsNotExist(err) {
			continue // tracked but deleted in this working tree: there is no code to read
		}
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		srcs["../"+rel] = string(raw)
	}
	return srcs
}

// wasmtimeUsers is the part of goSources that imports wasmtime-go or carries a cgo preamble: the files whose identifiers and C can name wasmtime.
func wasmtimeUsers(t *testing.T) map[string]string {
	t.Helper()
	srcs := map[string]string{}
	for file, s := range goSources(t) {
		if strings.Contains(s, "bytecodealliance/wasmtime-go") || strings.Contains(s, `import "C"`) {
			srcs[file] = s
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
		names: regexp.MustCompile(`(?i)(externref|funcref|anyref|eqref|structref|arrayref|exnref|i31ref)`),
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
	// A guest's stderr goes through installGuestWasi's capped writer (wasi_config_set_stderr_custom) and nowhere else. InheritStderr and SetStderrFile
	// are the two ways wasmtime-go offers to send it to the host's stderr or a file with no byte budget, and the C calls under them are the same.
	noUncappedStderr = surfaceFact{
		what:  "a guest's stderr is no longer capped (cleat#5301)",
		names: regexp.MustCompile(`(?i)(inherit_?stderr|set_?stderr_?file)`),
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
			goSide = goSide || n == "NewStore"
			cSide = cSide || n == "wasmtime_component_linker_add_wasip2"
		}
	}
	if !goSide || !cSide {
		t.Fatalf("the scan cannot see names cleat is known to use (NewStore seen: %v, wasmtime_component_linker_add_wasip2 seen: %v): its facts below would hold vacuously", goSide, cSide)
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

func TestCleatNeverHandsAGuestAnUncappedStderr(t *testing.T) {
	srcs := wasmtimeUsers(t)
	theSurfaceScanCanSee(t, srcs)
	for _, p := range noUncappedStderr.problems(t, srcs) {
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

// wasmtime-go derives a host function's WebAssembly type from its Go type by reflection (typeToValType in func.go): int32, int64, float32 and float64 become the
// numeric types, a *wasmtime.Func becomes funcref, and EVERY OTHER Go type becomes externref -- a uint32, a bool, a string, a struct, and a named type whose
// underlying type is int32 alike. So "no host function takes or returns a reference type" is not a statement about wasmtime.Kind constants, which cleat never
// writes: it is a statement about the Go types in the signatures handed to hostFunc, and a single uint32 parameter would break it with nothing in the source
// naming a reference. The first parameter may be a *wasmtime.Caller, which FuncWrap strips and does not turn into a WebAssembly parameter.
var numericGoTypes = map[string]bool{"int32": true, "int64": true, "float32": true, "float64": true}

func isCallerParam(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "wasmtime" && sel.Sel.Name == "Caller"
}

// hostFuncSignatureProblems reports every host function registration in srcs whose WebAssembly type is not numeric, and every registration whose type it
// cannot read. It also reports a FuncWrap or WrapFunc call outside hostFunc, because that is a second way to register a function whose signature this does not look at.
func hostFuncSignatureProblems(t *testing.T, srcs map[string]string) (problems []string, literals int) {
	t.Helper()
	files := make([]string, 0, len(srcs))
	for n := range srcs {
		files = append(files, n)
	}
	sort.Strings(files)
	for _, file := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, srcs[file], 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		var enclosing []string
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			if fd, ok := n.(*ast.FuncDecl); ok {
				enclosing = append(enclosing, fd.Name.Name)
				if fd.Body != nil {
					ast.Inspect(fd.Body, visit)
				}
				enclosing = enclosing[:len(enclosing)-1]
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			where := file + ":" + strconv.Itoa(fset.Position(call.Pos()).Line)
			switch sel.Sel.Name {
			case "FuncWrap", "WrapFunc":
				if len(enclosing) == 0 || enclosing[len(enclosing)-1] != "hostFunc" {
					problems = append(problems, where+": "+sel.Sel.Name+" is called outside hostFunc, so the signature it registers is not checked here")
				}
			case "hostFunc":
				if len(call.Args) == 0 {
					return true
				}
				lit, ok := call.Args[len(call.Args)-1].(*ast.FuncLit)
				if !ok {
					problems = append(problems, where+": hostFunc is given something other than a function literal, so its WebAssembly type cannot be read from here")
					return true
				}
				literals++
				check := func(fl *ast.FieldList, allowCaller bool, what string) {
					if fl == nil {
						return
					}
					first := true
					for _, fld := range fl.List {
						n := len(fld.Names)
						if n == 0 {
							n = 1
						}
						if id, ok := fld.Type.(*ast.Ident); ok && numericGoTypes[id.Name] {
							first = false
							continue
						}
						if allowCaller && first && isCallerParam(fld.Type) {
							first = false
							if n > 1 {
								problems = append(problems, where+": more than one leading *wasmtime.Caller")
							}
							continue
						}
						first = false
						var b strings.Builder
						_ = printer.Fprint(&b, fset, fld.Type)
						problems = append(problems, where+": a host function "+what+" of Go type "+b.String()+", which wasmtime-go registers as a reference type (only int32, int64, float32 and float64 are numeric)")
					}
				}
				check(lit.Type.Params, true, "takes a parameter")
				check(lit.Type.Results, false, "returns a result")
			}
			return true
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncDecl); ok {
				return visit(n)
			}
			return true
		})
	}
	return problems, literals
}

func TestEveryHostFunctionSignatureIsNumeric(t *testing.T) {
	// Every Go source, not only the ones that import wasmtime-go: a hostFunc call needs no import of its own, since hostFunc is a method of a type declared elsewhere in the package.
	theSurfaceScanCanSee(t, wasmtimeUsers(t))
	problems, literals := hostFuncSignatureProblems(t, goSources(t))
	if literals < 20 {
		t.Fatalf("the scan read only %d host function literals; it is reading the wrong files or hostFunc is no longer how they are registered", literals)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestTheSignatureFactReportsItsOwnViolations(t *testing.T) {
	wrap := func(call string) string {
		return "package x\n\nfunc (b *B) reg() {\n\t" + call + "\n}\n"
	}
	cases := []struct {
		name string
		src  string
		want int
	}{
		{"a caller, int32 parameters and an int32 result", wrap(`b.hostFunc(l, "env", "f", func(c *wasmtime.Caller, a, b int32) int32 { return 0 })`), 0},
		{"int64, float32 and float64", wrap(`b.hostFunc(l, "env", "f", func(a int64, b float32) float64 { return 0 })`), 0},
		{"no parameters and no result", wrap(`b.hostFunc(l, "env", "f", func() {})`), 0},
		{"a uint32 parameter, which wasmtime-go registers as externref", wrap(`b.hostFunc(l, "env", "f", func(c *wasmtime.Caller, a uint32) int32 { return 0 })`), 1},
		{"a uint32 result", wrap(`b.hostFunc(l, "env", "f", func(a int32) uint32 { return 0 })`), 1},
		{"a *wasmtime.Func parameter, which is funcref", wrap(`b.hostFunc(l, "env", "f", func(a *wasmtime.Func) int32 { return 0 })`), 1},
		{"a bool and a string", wrap(`b.hostFunc(l, "env", "f", func(a bool, s string) {})`), 2},
		{"a named type over int32, which reflect.TypeOf does not equal int32", wrap(`b.hostFunc(l, "env", "f", func(a Handle) {})`), 1},
		{"a *wasmtime.Caller that is not first", wrap(`b.hostFunc(l, "env", "f", func(a int32, c *wasmtime.Caller) {})`), 1},
		{"a function that is not a literal", wrap(`b.hostFunc(l, "env", "f", someFunc)`), 1},
		{"a raw FuncWrap outside hostFunc", wrap(`l.FuncWrap("env", "f", func(a uint32) {})`), 1},
		{"FuncWrap inside hostFunc itself", "package x\n\nfunc (b *B) hostFunc(l *L, m, n string, f any) error {\n\treturn l.FuncWrap(m, n, f)\n}\n", 0},
	}
	for _, c := range cases {
		got, _ := hostFuncSignatureProblems(t, map[string]string{"x.go": c.src})
		if len(got) != c.want {
			t.Errorf("%s: want %d problem(s), got %d: %v", c.name, c.want, len(got), got)
		}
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
	const head = "package x\n\nimport \"github.com/bytecodealliance/wasmtime-go/v51\"\n\nvar _ = wasmtime.NewConfig\n"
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
		{"a Go call inheriting stderr", noUncappedStderr, head + "func f(c *wasmtime.WasiConfig) { c.InheritStderr() }\n", 1},
		{"a cgo call inheriting stderr", noUncappedStderr, head + "func f() { _ = C.wasi_config_inherit_stderr }\n", 1},
		{"a Go call sending stderr to a file", noUncappedStderr, head + "func f(c *wasmtime.WasiConfig) { c.SetStderrFile(\"x\") }\n", 1},
		{"C code in a cgo preamble inheriting stderr", noUncappedStderr, "package x\n\n/*\nstatic void f(wasi_config_t *c) { wasi_config_inherit_stderr(c); }\n*/\nimport \"C\"\n", 1},
		{"a preamble installing the capped stderr", noUncappedStderr, "package x\n\n/*\nstatic void f(wasi_config_t *c) { wasi_config_set_stderr_custom(c, cb, d, fin); }\n*/\nimport \"C\"\n", 0},
		{"a comment that only mentions InheritStderr", noUncappedStderr, head + "// InheritStderr is not used here.\nvar _ = wasmtime.KindI64\n", 0},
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
