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

// scanMainForPairedValidator reports whether main() calls validator(*flagName, *idlePassPeriod), BOTH
// arguments checked (cleat#4712): a call that passes the new flag and a literal 0 for the period would
// fail closed at run time and be caught by nothing but this scan. It also reports whether a composite
// literal sets field: *flagName.
func scanMainForPairedValidator(t *testing.T, src, validator, flagName, field string) (validated, wired bool) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	isDeref := func(e ast.Expr, name string) bool {
		s, ok := e.(*ast.StarExpr)
		if !ok {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && id.Name == name
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "main" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if id, ok := x.Fun.(*ast.Ident); ok && id.Name == validator && len(x.Args) == 2 &&
					isDeref(x.Args[0], flagName) && isDeref(x.Args[1], "idlePassPeriod") {
					validated = true
				}
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == field && isDeref(x.Value, flagName) {
					wired = true
				}
			}
			return true
		})
	}
	return
}

func TestTheNewIdlePassFlagsAreConfiguredAtBoot(t *testing.T) {
	for _, name := range []string{"idle-pass-chunk-gap", "idle-pass-period-per-tenant"} {
		fl := flag.CommandLine.Lookup(name)
		if fl == nil {
			t.Fatalf("--%s is not declared", name)
		}
		if d, err := time.ParseDuration(fl.DefValue); err != nil || d != 0 {
			t.Errorf("--%s default = %q, want 0s: the flat period and the burst are today's behaviour", name, fl.DefValue)
		}
	}
	const s = time.Second
	for _, c := range []struct {
		gap, period time.Duration
		wantErr     string // "" = accepted; else a substring of the error
	}{
		{0, 30 * s, ""},
		{0, 0, ""},
		{20 * time.Millisecond, 30 * s, ""},
		{-time.Millisecond, 30 * s, "negative"},
		{20 * time.Millisecond, 0, "needs a positive --idle-pass-period"},
		{30 * s, 30 * s, "not below --idle-pass-period"},
		{31 * s, 30 * s, "not below --idle-pass-period"},
	} {
		err := validateIdlePassChunkGap(c.gap, c.period)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("validateIdlePassChunkGap(%v, %v) = %v, want accepted", c.gap, c.period, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "--idle-pass-chunk-gap")):
			t.Errorf("validateIdlePassChunkGap(%v, %v) = %v, want an error naming the flag and containing %q", c.gap, c.period, err, c.wantErr)
		}
	}
	for _, c := range []struct {
		perTenant, period time.Duration
		wantErr           string
	}{
		{0, 30 * s, ""},
		{0, 0, ""},
		{189 * time.Millisecond, 30 * s, ""},
		{-time.Millisecond, 30 * s, "negative"},
		{189 * time.Millisecond, 0, "needs a positive --idle-pass-period"},
	} {
		err := validateIdlePassPeriodPerTenant(c.perTenant, c.period)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("validateIdlePassPeriodPerTenant(%v, %v) = %v, want accepted", c.perTenant, c.period, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "--idle-pass-period-per-tenant")):
			t.Errorf("validateIdlePassPeriodPerTenant(%v, %v) = %v, want an error naming the flag and containing %q", c.perTenant, c.period, err, c.wantErr)
		}
	}
	if w := (&Worker{}); w.idlePassChunkGap != 0 || w.idlePassPeriodPerTenant != 0 {
		t.Error("the Worker's zero value must be gap 0 and per-tenant 0: today's behaviour")
	}

	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ validator, flagName, field string }{
		{"validateIdlePassChunkGap", "idlePassChunkGap", "idlePassChunkGap"},
		{"validateIdlePassPeriodPerTenant", "idlePassPeriodPerTenant", "idlePassPeriodPerTenant"},
	} {
		// The negative control first, then a known-positive built from the same names, then the real file.
		if v, w := scanMainForPairedValidator(t, "package main\nfunc main(){}\n", c.validator, c.flagName, c.field); v || w {
			t.Fatalf("%s negative control: scan reported validated=%v wired=%v on an empty main", c.validator, v, w)
		}
		pos := "package main\nfunc main(){ _ = " + c.validator + "(*" + c.flagName + ", *idlePassPeriod); _ = Worker{" + c.field + ": *" + c.flagName + "} }\n"
		if v, w := scanMainForPairedValidator(t, pos, c.validator, c.flagName, c.field); !v || !w {
			t.Fatalf("%s known-positive: scan reported validated=%v wired=%v on a main that does both", c.validator, v, w)
		}
		for _, bad := range []string{
			"_ = " + c.validator + "(0, *idlePassPeriod)",
			"_ = " + c.validator + "(*" + c.flagName + ", 0)",
		} {
			if v, _ := scanMainForPairedValidator(t, "package main\nfunc main(){ "+bad+" }\n", c.validator, c.flagName, c.field); v {
				t.Fatalf("%s: scan accepted %q: a literal 0 in either argument must not count", c.validator, bad)
			}
		}
		v, w := scanMainForPairedValidator(t, string(src), c.validator, c.flagName, c.field)
		if !v {
			t.Errorf("main() never calls %s(*%s, *idlePassPeriod): a bad value would not stop the worker at boot", c.validator, c.flagName)
		}
		if !w {
			t.Errorf("main() never sets the Worker's %s from the flag", c.field)
		}
	}
}
