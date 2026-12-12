package main

// cleat#4664: a test of the metrics package cannot see main.go, so whether the worker calls StartReplayAndCompactionCountersAtZero, and whether a condition sits in front of
// the call, is read from main.go's syntax tree. A text search could not tell the call from the comment above it.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

const zeroMethod = "StartReplayAndCompactionCountersAtZero"

// callsOf returns, for every call of a method or function named sel.Name whose receiver text is recv ("" for any), the chain of ancestors from the root to the call.
func callsOf(f *ast.File, recv, name string) [][]ast.Node {
	var out [][]ast.Node
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		if c, ok := n.(*ast.CallExpr); ok {
			if se, ok := c.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == name {
				if id, ok := se.X.(*ast.Ident); recv == "" || (ok && id.Name == recv) {
					out = append(out, append([]ast.Node(nil), stack...))
				}
			}
		}
		return true
	})
	return out
}

// conditionalAncestor names the first ancestor, below the enclosing FuncDecl, that makes a call not run on every straight-line pass through the function: a branch, a loop,
// a case, or a closure (a deferred or goroutine closure does not run at startup). A bare block is allowed. A defer or go statement of the call itself is refused too.
func conditionalAncestor(chain []ast.Node, fset *token.FileSet) string {
	start := 0
	for i, n := range chain {
		if _, ok := n.(*ast.FuncDecl); ok {
			start = i
		}
	}
	for _, n := range chain[start+1:] {
		switch n.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt,
			*ast.CaseClause, *ast.CommClause, *ast.FuncLit, *ast.DeferStmt, *ast.GoStmt:
			return fmt.Sprintf("%T at line %d", n, fset.Position(n.Pos()).Line)
		}
	}
	return ""
}

func TestMainStartsTheReplayAndCompactionCountersAtZeroUnconditionally(t *testing.T) {
	// The walker has to be able to say yes and no.
	const fixture = `package main
func main() {
	m := prom.New()
	{
		m.Z()
	}
	if cond {
		m.Z()
	}
	defer m.Z()
	go m.Z()
	func() { m.Z() }()
	for { m.Z() }
}`
	fs := token.NewFileSet()
	ff, err := parser.ParseFile(fs, "fixture.go", fixture, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", "*ast.IfStmt", "*ast.DeferStmt", "*ast.GoStmt", "*ast.FuncLit", "*ast.ForStmt"}
	calls := callsOf(ff, "m", "Z")
	if len(calls) != len(want) {
		t.Fatalf("the fixture has %d calls, want %d", len(calls), len(want))
	}
	for i, c := range calls {
		got := conditionalAncestor(c, fs)
		if (want[i] == "") != (got == "") || !strings.HasPrefix(got, want[i]) {
			t.Errorf("fixture call %d: conditionalAncestor = %q, want %q", i, got, want[i])
		}
	}

	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Known positive on the real file: the error exit after prometheus.New sits under `if mErr != nil`, and must be reported as conditional.
	exits := 0
	for _, c := range callsOf(f, "os", "Exit") {
		if conditionalAncestor(c, fset) != "" {
			exits++
		}
	}
	if exits == 0 {
		t.Fatal("the walker reported no os.Exit in main.go as conditional, though the metrics error exit is under an if: it cannot see a condition")
	}

	news := callsOf(f, "prometheus", "New")
	if len(news) != 1 {
		t.Fatalf("main.go has %d calls of prometheus.New, want 1", len(news))
	}
	zeros := callsOf(f, "", zeroMethod)
	if len(zeros) != 1 {
		t.Fatalf("main.go has %d calls of %s, want 1: the replay, checksum, replay-step and compaction counters are then absent from a scrape until their first event (cleat#4664)", len(zeros), zeroMethod)
	}
	zero := zeros[0]
	if why := conditionalAncestor(zero, fset); why != "" {
		t.Errorf("the call of %s is under a %s: it must run on every worker, residency on or off (cleat#4664)", zeroMethod, why)
	}
	if zero[len(zero)-1].Pos() < news[0][len(news[0])-1].Pos() {
		t.Errorf("%s is called before prometheus.New", zeroMethod)
	}
}
