package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guardAllowedFile and guardAllowedFunc name the one place a sql.Open may appear.
const (
	guardAllowedFile = "db.go"
	guardAllowedFunc = "openDialectDB"
)

// sqlOpenViolations returns one finding per sql.Open / sql.OpenDB call outside the permitted
// function. files maps a path (relative to cmd/cleat, slash-separated) to its source.
func sqlOpenViolations(t *testing.T, files map[string]string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var findings []string
	for path, src := range files {
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		// A call inside a function literal or a package-level var initialiser is still a call
		// site: inspect the whole file, and track the enclosing top-level declaration.
		for _, decl := range f.Decls {
			name := "package scope"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
				if path == guardAllowedFile && name == guardAllowedFunc && fn.Recv == nil {
					continue
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "sql" && (sel.Sel.Name == "Open" || sel.Sel.Name == "OpenDB") {
					findings = append(findings, path+": sql."+sel.Sel.Name+" called outside "+guardAllowedFunc+" in "+name)
				}
				return true
			})
		}
	}
	return findings
}

// guardSources reads every non-test .go file under root, recursively, keyed by its slash-separated
// path relative to root. Nothing is excluded.
func guardSources(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatalf("read %s: %v", path, rerr)
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			t.Fatalf("rel %s: %v", path, rerr)
		}
		files[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

// This is the guard for the defect openDialectDB (db.go) exists to prevent. Ten call sites across
// main.go and plugin_cmd.go each called sql.Open("postgres", connStr) directly, so a DSN for any
// other dialect reached lib/pq unfiltered and failed with whatever lib/pq made of a string it was
// never built to parse (db.go's openPostgresDB comment has the messages). Since cleat#4878 S5 the
// package also opens MySQL and SQL Server, so the rule is stricter: EVERY sql.Open (and sql.OpenDB)
// in cmd/cleat sits inside openDialectDB in db.go, which names the dialect it opens.
//
// SCOPE: the walk is recursive over everything under cmd/cleat/, including cmd/cleat/templates/**,
// and nothing is excluded. A .go file under a nested directory is in scope; a _test.go file is not,
// because a test may open a database to inspect it. The checking function takes the sources as a
// map so the in-memory known-positives below run through the same code as the tree walk.
//
// It needs no database and runs in every job.
func TestNoDirectSQLOpenOutsideHelper(t *testing.T) {
	files := guardSources(t, ".")
	if _, ok := files[guardAllowedFile]; !ok {
		t.Fatalf("the walk did not see %s: it reads the wrong directory, and a guard that sees no file reports a clean tree", guardAllowedFile)
	}
	if got := sqlOpenViolations(t, files); len(got) > 0 {
		t.Fatalf("cmd/cleat must call sql.Open only from %s in %s, so every database it opens has a decided dialect. Found:\n%s",
			guardAllowedFunc, guardAllowedFile, strings.Join(got, "\n"))
	}
}

// The walk itself, over a tree on disk: a call in a nested directory and one in a sibling
// directory are both found, so narrowing the walk (to the top directory, or past templates/)
// fails here rather than passing silently.
func TestTheSQLOpenWalkReachesNestedDirectories(t *testing.T) {
	root := t.TempDir()
	const call = "package p\nimport \"database/sql\"\nfunc f() { _, _ = sql.Open(\"x\", \"y\") }\n"
	for _, rel := range []string{"templates/fullstack/api/db.go", "internal/other/x.go", "top.go"} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(call), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := sqlOpenViolations(t, guardSources(t, root)); len(got) != 3 {
		t.Errorf("found %d of 3 planted calls: %v", len(got), got)
	}
}

// Known-positives, in memory: each is a call the guard must report, and the first two are the
// shapes the walk reaches least obviously (a nested directory, and a function literal).
func TestTheSQLOpenGuardReportsWhatItShould(t *testing.T) {
	const call = "package p\nimport \"database/sql\"\nfunc f() { _, _ = sql.Open(\"x\", \"y\") }\n"
	cases := []struct {
		name  string
		files map[string]string
		want  int
	}{
		{"the permitted function in the permitted file", map[string]string{"db.go": "package p\nimport \"database/sql\"\nfunc openDialectDB() { _, _ = sql.Open(\"x\", \"y\") }\n"}, 0},
		{"a nested template directory", map[string]string{"templates/fullstack/api/db.go": call}, 1},
		{"a sibling directory that is not excluded", map[string]string{"internal/other/x.go": call}, 1},
		{"the permitted name in another file", map[string]string{"other.go": strings.Replace(call, "func f()", "func openDialectDB()", 1)}, 1},
		{"the permitted file, another function", map[string]string{"db.go": call}, 1},
		{"a function literal", map[string]string{"x.go": "package p\nimport \"database/sql\"\nvar g = func() { _, _ = sql.Open(\"x\", \"y\") }\n"}, 1},
		{"sql.OpenDB", map[string]string{"x.go": "package p\nimport \"database/sql\"\nfunc f() { _ = sql.OpenDB(nil) }\n"}, 1},
		{"a package-level initialiser", map[string]string{"x.go": "package p\nimport \"database/sql\"\nvar d, _ = sql.Open(\"x\", \"y\")\n"}, 1},
	}
	for _, c := range cases {
		if got := sqlOpenViolations(t, c.files); len(got) != c.want {
			t.Errorf("%s: %d findings %v, want %d", c.name, len(got), got, c.want)
		}
	}
}
