package contractsuite

// Guards for the capability tags (cleat#4946 slice 4, tier-capabilities.md §10).
// The table is tests/contractsuite/capabilitytags/tags.yaml. None of these can skip:
// an unreadable table or a missing worker build is a failure, not a skip.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/contract/validate"
	"github.com/cleat-team/cleat/tests/contractsuite/capabilitytags"
)

func loadTagTable(t *testing.T) (*capabilitytags.Table, *contract.Registry) {
	t.Helper()
	reg, err := contract.Load()
	if err != nil {
		t.Fatalf("loading the registry: %v", err)
	}
	tab, err := capabilitytags.Parse(capabilitytags.Bytes(), reg)
	if err != nil {
		t.Fatalf("the embedded tag table does not parse: %v", err)
	}
	return tab, reg
}

// suiteFuncs parses every *_test.go file in the package directory and returns its
// top-level functions by name.
func suiteFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files found (err %v)", err)
	}
	fset := token.NewFileSet()
	out := map[string]*ast.FuncDecl{}
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", f, err)
		}
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				out[fd.Name.Name] = fd
			}
		}
	}
	return out
}

// isTopLevelTest reports whether fd is `func TestX(t *testing.T)`.
func isTopLevelTest(fd *ast.FuncDecl) bool {
	if !strings.HasPrefix(fd.Name.Name, "Test") || fd.Type.Params == nil || len(fd.Type.Params.List) != 1 {
		return false
	}
	star, ok := fd.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// G1: every top-level Test is in exactly one list of the table, and the table names nothing else.
func TestEveryTopLevelTestHasExactlyOneTagRow(t *testing.T) {
	tab, _ := loadTagTable(t)
	funcs := map[string]bool{}
	for name, fd := range suiteFuncs(t) {
		if isTopLevelTest(fd) {
			funcs[name] = true
		}
	}
	tabled := map[string]bool{}
	for _, s := range tab.Scenarios {
		tabled[s.Test] = true
	}
	for _, n := range tab.NotScenarios {
		tabled[n.Test] = true
	}
	for _, name := range sortedKeys(funcs) {
		if !tabled[name] {
			t.Errorf("%s is a top-level test with no row in capabilitytags/tags.yaml", name)
		}
	}
	for _, name := range sortedKeys(tabled) {
		if !funcs[name] {
			t.Errorf("tags.yaml names %s, which is not a top-level test in this package", name)
		}
	}
}

// G2: every tagged id is live in the registry (Parse checks it).
func TestEveryTagIsALiveRegistryID(t *testing.T) {
	loadTagTable(t)
}

// G4: every listed guest directory exists.
func TestEveryListedGuestExists(t *testing.T) {
	tab, _ := loadTagTable(t)
	for _, s := range tab.Scenarios {
		for _, g := range s.Guests {
			if _, err := os.Stat(filepath.Join("testdata", g, "workflow.go")); err != nil {
				t.Errorf("%s lists the guest %q: %v", s.Test, g, err)
			}
		}
	}
}

// G3: every call.* tag is imported by one of the row's guests, read from the built
// artifact and not predicted from source.
func TestEveryCallTagIsImportedByItsGuests(t *testing.T) {
	tab, _ := loadTagTable(t)
	for _, s := range tab.Scenarios {
		imported := map[string]bool{}
		for _, g := range s.Guests {
			version := 1
			if g == "contractv2" {
				version = 2
			}
			b, err := os.ReadFile(buildGuest(t, "testdata/"+g, version))
			if err != nil {
				t.Fatalf("%s: reading the built guest %s: %v", s.Test, g, err)
			}
			_, imports, _, unmeasured := validate.DeriveImports(b)
			if unmeasured != "" {
				t.Fatalf("%s: the imports of guest %s could not be read: %s", s.Test, g, unmeasured)
			}
			for _, im := range imports {
				imported[im.Name] = true
			}
		}
		for _, id := range s.Capabilities {
			if !strings.HasPrefix(id, contract.KindCall+".") {
				continue
			}
			if !imported[strings.TrimPrefix(id, contract.KindCall+".")] {
				t.Errorf("%s tags %s, which none of its guests %v import", s.Test, id, s.Guests)
			}
		}
	}
}

// runDepth returns the deepest nesting of t.Run(name, func) calls under n.
func runDepth(n ast.Node) int {
	max := 0
	ast.Inspect(n, func(c ast.Node) bool {
		call, ok := c.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" && len(call.Args) == 2 {
			inner := 0
			for _, a := range call.Args {
				if d := runDepth(a); d > inner {
					inner = d
				}
			}
			if inner+1 > max {
				max = inner + 1
			}
			return false
		}
		return true
	})
	return max
}

func rangesOverDialects(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if r, ok := n.(*ast.RangeStmt); ok {
			if id, ok := r.X.(*ast.Ident); ok && id.Name == "contractDialects" {
				found = true
			}
		}
		return true
	})
	return found
}

// G5: each scenario row's shape matches the scenario's t.Run nesting, which is the
// source-side derivation of the leaves the report tool judges.
func TestEveryTagRowsShapeMatchesItsScenario(t *testing.T) {
	tab, _ := loadTagTable(t)
	funcs := suiteFuncs(t)

	// The tool's dialect set (contract.Dialects) must equal the suite's.
	var suite []string
	for _, d := range contractDialects {
		suite = append(suite, d.name)
	}
	if strings.Join(suite, ",") != strings.Join(contract.Dialects, ",") {
		t.Errorf("contractDialects %v differ from contract.Dialects %v", suite, contract.Dialects)
	}

	// The case lists of the depth-2 scenarios, from the slices they range over.
	caseNames := map[string][]string{}
	var hk []string
	for _, c := range hardKillCases {
		hk = append(hk, c.name)
	}
	caseNames["TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere"] = hk

	scenario := map[string]bool{}
	for _, s := range tab.Scenarios {
		scenario[s.Test] = true
		fd := funcs[s.Test]
		if fd == nil {
			t.Errorf("%s has a row but no function (G1 names it)", s.Test)
			continue
		}
		if !rangesOverDialects(fd) {
			t.Errorf("%s does not range over contractDialects, so its first t.Run level is not the dialect", s.Test)
		}
		switch depth := runDepth(fd.Body); depth {
		case 1:
			if len(s.Cases) != 0 {
				t.Errorf("%s has depth 1 but its row lists cases %v", s.Test, s.Cases)
			}
		case 2:
			want, ok := caseNames[s.Test]
			if !ok {
				t.Errorf("%s nests t.Run to depth 2; add its case list to this guard", s.Test)
				continue
			}
			if len(s.Cases) == 0 {
				t.Errorf("%s nests t.Run to depth 2 but its row lists no cases; want %v", s.Test, want)
				continue
			}
			got := append([]string(nil), s.Cases...)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%s lists cases %v, but the scenario ranges over %v", s.Test, got, want)
			}
		default:
			t.Errorf("%s nests t.Run to depth %d; the conformance tool has no shape for that", s.Test, depth)
		}
	}
	// A helper that nests subtests out of lexical sight would defeat the depth count.
	for name, fd := range funcs {
		if scenario[name] || fd.Body == nil {
			continue
		}
		if runDepth(fd.Body) > 0 {
			t.Errorf("%s calls t.Run but is not a tagged scenario; the depth count cannot see its subtests", name)
		}
	}
}
