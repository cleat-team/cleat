package cleat

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// cleat#4615: an application cannot build a JSONResult from text that is not checked.
//
// Two halves, because "no constructor" and "does not compile" are different claims.

// Half one, the line the type exists to refuse. A program in a module OUTSIDE this tree (example.com/outside, with replace directives to this checkout, which is how a consumer
// resolves the SDK), built with the real `go build`:
//
//	control   returns cleat.JSON(payload)   compiles, so a failure below is about the line and not about the harness
//	bare text returns "done"                does not compile: an untyped string constant is not a JSONResult
func TestAHandlerThatReturnsBareTextDoesNotCompile(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("PRECONDITION FAILED: no go on PATH, so this test measures nothing: %v", err)
	}
	sdk, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(sdk)
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/outside\n\ngo 1.27\n\n"+
		"require github.com/cleat-team/cleat/cleat v0.0.0\n\n"+
		"replace github.com/cleat-team/cleat/cleat => "+sdk+"\n"+
		"replace github.com/cleat-team/cleat => "+root+"\n")
	const header = "package main\n\nimport \"github.com/cleat-team/cleat/cleat\"\n\n"
	write("control/main.go", header+"var h func(string) (cleat.JSONResult, error) = func(p string) (cleat.JSONResult, error) { return cleat.JSON(p) }\n\nfunc main() {}\n")
	write("bare/main.go", header+"var h func(string) (cleat.JSONResult, error) = func(p string) (cleat.JSONResult, error) { return \"done\", nil }\n\nfunc main() {}\n")

	build := func(pkg string) (string, error) {
		cmd := exec.Command("go", "build", "-o", os.DevNull, "./"+pkg)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOSUMDB=off", "GONOSUMDB=*")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := build("control"); err != nil {
		t.Fatalf("PRECONDITION FAILED: the control program, which returns cleat.JSON(payload), does not compile in the outside module, so the refusal below proves nothing:\n%s", out)
	}
	if out, err := build("bare"); err == nil || !strings.Contains(out, "cannot use \"done\" (untyped string constant) as cleat.JSONResult value") {
		t.Errorf("a handler returning bare text must not compile, with the constant named in the error (err=%v):\n%s", err, out)
	}
}

// Half two, the other way in. A constructor that skips the check would put `return "done", nil` back under another spelling, and the compile test above cannot see it. So this
// reads the package's EXPORTED declarations, and names every function or method that returns a JSONResult: the set must be exactly {JSON, RawJSON}, the two that encode or check.
//
// It does not claim more than it can. `unsafe` and reflection can write the one field of any Go struct, JSONResult included, and two test guests do (testdata/updateresults and
// updateresultswait, whose job is to test the host's refusal of a result that is not JSON). What this pins is that no EXPORTED path does it for an application by accident.
func TestOnlyJSONAndRawJSONBuildAJSONResultInTheExportedAPI(t *testing.T) {
	// One file at a time: parser.ParseDir is deprecated since Go 1.25 (staticcheck SA1019), and it would also read this directory's own test files unless filtered.
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: listing the package: %v", err)
	}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("PRECONDITION FAILED: parsing %s: %v", name, err)
		}
		if f.Name.Name != "cleat" {
			t.Fatalf("PRECONDITION FAILED: %s is package %s, not cleat", name, f.Name.Name)
		}
		files = append(files, f)
	}
	if len(files) < 5 {
		t.Fatalf("PRECONDITION FAILED: found %d non-test files in package cleat; the scan would read nothing", len(files))
	}
	returnsResult := func(ft *ast.FuncType) bool {
		if ft.Results == nil {
			return false
		}
		for _, f := range ft.Results.List {
			if id, ok := f.Type.(*ast.Ident); ok && id.Name == "JSONResult" {
				return true
			}
		}
		return false
	}
	var got []string
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !fd.Name.IsExported() || !returnsResult(fd.Type) {
				continue
			}
			if fd.Recv != nil {
				// A method on an exported type is part of the API; one on an unexported type is not reachable by name.
				recv := fd.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); !ok || !id.IsExported() {
					continue
				}
				got = append(got, id(recv)+"."+fd.Name.Name)
				continue
			}
			got = append(got, fd.Name.Name)
		}
	}
	sort.Strings(got)
	if want := "JSON RawJSON"; strings.Join(got, " ") != want {
		t.Errorf("exported functions and methods returning JSONResult = %v, want exactly [JSON RawJSON]: a new one is a way to build a result without the JSON check", got)
	}
}

func id(e ast.Expr) string {
	if i, ok := e.(*ast.Ident); ok {
		return i.Name
	}
	return "?"
}
