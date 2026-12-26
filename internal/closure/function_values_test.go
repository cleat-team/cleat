package closure

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/analyzer"
	"github.com/cleat-team/cleat/internal/callgraph"
)

func TestFunctionValues(t *testing.T) {
	tests := []struct {
		name   string
		source string
		errors map[string]int
	}{
		{"nested local host call", `func Run(h cleat.HostCalls) {
			set := func() { h.DurableLog("updated") }
			update := func() { set() }
			update()
		}`, nil},
		{"local wall clock", `func Run() { f := func() { time.Now() }; f() }`, map[string]int{"Run/E003": 1}},
		{"branch parallel assignment and shadowing", `func Run(b bool) {
			var f func()
			if b { f = func() {} } else { f, b = func() {}, true }
			if b { f, x := f, 1; _ = x; f() }
			f()
		}`, nil},
		{"named alias", `func stamp() {}; func Run() { f := stamp; alias := f; alias() }`, nil},
		{"named wall clock", `func stamp() { time.Now() }; func Run() { f := stamp; f() }`, map[string]int{"stamp/E003": 1}},
		{"argument", `func apply(f func()) { f() }; func stamp() {}; func Run() { apply(stamp) }`, nil},
		{"forwarded argument", `func apply(f func()) { f() }; func forward(f func()) { apply(f) }
			func stamp() { time.Now() }; func Run() { forward(stamp) }`, map[string]int{"stamp/E003": 1}},
		{"recursive forwarding", `func apply(f func(), n int) { if n > 0 { apply(f, n-1) }; f() }
			func Run() { apply(func() {}, 1) }`, nil},
		{"transitive reference and call", `func readClock() { time.Now() }
			func leaf() { readClock() }; func stamp() { f := leaf; f() }
			func Run() { f := stamp; f() }`, map[string]int{"readClock/E003": 1}},
		{"reference but no call", `func stamp() { time.Now() }; func unused() { time.Now() }; func Run() { _ = stamp }`, map[string]int{"stamp/E003": 1}},
		{"clean bound method", `type T struct{}; func (T) stamp() {}; func Run() { f := T{}.stamp; f() }`, nil},
		{"method value and expression", `type T struct{}; func (T) stamp() { time.Now() }
			func (*T) other() { time.Now() }; func Run() { f := T{}.stamp; f(); g := (*T).other; g(&T{}) }`, map[string]int{"T.stamp/E003": 1, "*T.other/E003": 1}},
		{"generic reference", `func stamp[A,B any]() { time.Now() }; func Run() { f := stamp[int,string]; f() }`, map[string]int{"stamp/E003": 1}},
		{"external callback", `func Run() { f := time.Now; f() }`, map[string]int{"Run/E009": 1}},
		{"mixed branch", `func stamp() time.Time { return time.Time{} }
			func Run(b bool) { f := stamp; if b { f = time.Now }; f() }`, map[string]int{"Run/E009": 1}},
		{"mixed capture", `func stamp() time.Time { return time.Time{} }
			func Run() { f := stamp; func() { f = time.Now }(); f() }`, map[string]int{"Run/E009": 1}},
		{"mixed helper call sites", `func apply(f func() time.Time) { f() }
			func stamp() time.Time { return time.Time{} }; func unused() { apply(time.Now) }; func Run() { apply(stamp) }`, map[string]int{"apply/E009": 1}},
		{"opaque operand forms", `func factory() func() time.Time { return time.Now }
			func Run() {
				f := time.Now; (f)()
				s := struct{ callback func() time.Time }{f}; s.callback()
				fns := []func() time.Time{f}; fns[0]()
				fp := &f; (*fp)()
				factory()()
			}`, map[string]int{"Run/E009": 5}},
		{"interface values", `type I interface { stamp() }; type T struct{ I }
			func Run(i I, t T) { f := i.stamp; f(); g := t.stamp; g() }`, map[string]int{"Run/E009": 2}},
		{"side effect escape", `func Run(h cleat.HostCalls) {
			var f func()
			h.SideEffect(func() (string,error) { f = func() { time.Now() }; return "", nil })
			f()
		}`, map[string]int{"Run/E009": 1}},
		{"same side effect scope", `func Run(h cleat.HostCalls) {
			h.SideEffect(func() (string,error) { f := func() { time.Now() }; f(); return "", nil })
		}`, nil},
		{"address taken", `func Run() { f := func() {}; _ = &f; f() }`, map[string]int{"Run/E009": 1}},
		{"escaped helper", `func apply(f func()) { f() }; var escaped = apply
			func Run() { apply(func() {}) }`, map[string]int{"apply/E009": 1}},
		{"tuple argument", `func pair() (func(), int) { return func() {}, 0 }
			func apply(f func(), _ int) { f() }; func Run() { apply(pair()) }`, map[string]int{"apply/E009": 1}},
		{"auto-threaded target", `var h cleat.HostCalls
			func stamp() { h.DurableLog("stamp") }; func Run() { f := stamp; f() }`, map[string]int{"Run/E009": 1}},
		{"explicit HostCalls target", `func stamp(h cleat.HostCalls) { h.DurableLog("stamp") }
			func Run(h cleat.HostCalls) { f := stamp; f(h) }`, nil},
		{"PluginCaller exemption", `type plugin func(); func (plugin) cleatPlugin() {}
			func Run(p plugin) { p() }`, nil},
	}

	stdlib := importer.Default()
	sdk, _, _, _ := checkFunctionValueSource(t, "github.com/cleat-team/cleat/cleat", `package cleat
		type HostCalls interface {
			DurableLog(string)
			SideEffect(func() (string,error)) (string,error)
		}
	`, stdlib)
	imports := functionValueImporter{stdlib, sdk}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := functionValueDiagnostics(t, test.source, imports)
			want := test.errors
			if !maps.Equal(got, want) {
				t.Errorf("diagnostics = %v, want %v", got, want)
			}
		})
	}
}

type functionValueImporter struct {
	types.Importer
	sdk *types.Package
}

func (i functionValueImporter) Import(path string) (*types.Package, error) {
	if path == i.sdk.Path() {
		return i.sdk, nil
	}
	return i.Importer.Import(path)
}

func checkFunctionValueSource(t *testing.T, path, source string, imports types.Importer) (*types.Package, *ast.File, *token.FileSet, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "-", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Instances:  make(map[*ast.Ident]types.Instance),
	}
	pkg, err := (&types.Config{Importer: imports}).Check(path, fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return pkg, file, fset, info
}

func functionValueDiagnostics(t *testing.T, source string, imports types.Importer) map[string]int {
	t.Helper()
	const path = "fixture"
	pkg, file, fset, info := checkFunctionValueSource(t, path, `package fixture
		import ("time"; "github.com/cleat-team/cleat/cleat")
		var _ time.Time
		var _ cleat.HostCalls
	`+source, imports)
	target := &analyzer.Package{Path: path, Types: pkg, Files: []*ast.File{file}, Info: info, Fset: fset}
	result := &analyzer.AnalysisResult{TargetPkg: target, Funcs: make(map[string]*analyzer.FuncDecl), EntryPoints: []string{path + ".Run"}}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		fn := info.Defs[fd.Name].(*types.Func)
		sig := fn.Type().(*types.Signature)
		f := &analyzer.FuncDecl{Name: fn.Name(), Ast: fd, Pkg: target, Type: sig}
		if sig.Recv() != nil {
			f.RecvType = sig.Recv().Type()
		}
		result.Funcs[f.FullyQualifiedName()] = f
	}
	graph, err := callgraph.Build(result)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]int)
	for name, errs := range Compute(result, graph).Errors {
		for _, err := range errs {
			if err.FuncName != name {
				t.Errorf("diagnostic owner = %q, want %q", err.FuncName, name)
			}
			got[strings.TrimPrefix(name, path+".")+"/"+err.Code]++
		}
	}
	return got
}
