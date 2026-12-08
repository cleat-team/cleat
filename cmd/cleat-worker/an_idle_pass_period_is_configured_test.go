package main

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"
)

// scanMainForIdlePassPeriod reports whether main() calls validateIdlePassPeriod(*idlePassPeriod)
// (also inside an if's init statement) and whether a composite literal sets idlePassPeriod: *idlePassPeriod.
func scanMainForIdlePassPeriod(t *testing.T, src string) (validated, wired bool) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	isDeref := func(e ast.Expr) bool {
		s, ok := e.(*ast.StarExpr)
		id, ok2 := func() (*ast.Ident, bool) {
			if !ok {
				return nil, false
			}
			i, k := s.X.(*ast.Ident)
			return i, k
		}()
		return ok2 && id.Name == "idlePassPeriod"
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "main" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "validateIdlePassPeriod" && len(x.Args) == 1 && isDeref(x.Args[0]) {
					validated = true
				}
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == "idlePassPeriod" && isDeref(x.Value) {
					wired = true
				}
			}
			return true
		})
	}
	return
}

func TestAnIdlePassPeriodIsConfiguredAtBoot(t *testing.T) {
	fl := flag.CommandLine.Lookup("idle-pass-period")
	if fl == nil {
		t.Fatal("--idle-pass-period is not declared")
	}
	if d, err := time.ParseDuration(fl.DefValue); err != nil || d != 30*time.Second {
		t.Errorf("default = %q, want 30s", fl.DefValue)
	}
	for _, c := range []struct {
		d       time.Duration
		wantErr bool
	}{{0, false}, {30 * time.Second, false}, {-time.Second, true}} {
		if err := validateIdlePassPeriod(c.d); (err != nil) != c.wantErr {
			t.Errorf("validateIdlePassPeriod(%v) = %v, wantErr %v", c.d, err, c.wantErr)
		}
	}
	if err := validateIdlePassPeriod(-time.Second); err == nil || !strings.Contains(err.Error(), "--idle-pass-period") {
		t.Errorf("the error must name the flag, got %v", err)
	}
	if (&Worker{}).idlePassPeriod != 0 {
		t.Error("the Worker's zero value must be period 0 (the per-tick backoff)")
	}

	// The negative control first: the scan must report both missing on a main that has neither.
	if v, w := scanMainForIdlePassPeriod(t, "package main\nfunc main(){}\n"); v || w {
		t.Fatalf("negative control: scan reported validated=%v wired=%v on an empty main", v, w)
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	v, w := scanMainForIdlePassPeriod(t, string(src))
	if !v {
		t.Error("main() never calls validateIdlePassPeriod(*idlePassPeriod): a negative value would not stop the worker at boot")
	}
	if !w {
		t.Error("main() never sets the Worker's idlePassPeriod from the flag")
	}
}
