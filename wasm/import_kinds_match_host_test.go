package wasm

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// wasmtimeRegistrations reads every non-test engine/*.go file and returns, per
// import name, the WebAssembly parameter types (`i32`/`i64`) and result type of
// each `hostFunc(linker, "env", "<name>", func(...) T {...})` literal, plus the
// number of literals read. A *wasmtime.Caller first parameter is not a wasm
// parameter and is skipped.
//
// It reads ../engine, outside this package, so an edit to a host function does
// not invalidate `go test`'s cache for this package: run with -count=1 after
// touching the engine. wazero's registrations (engine/imports.go) are
// deliberately not compared; engine/hostabi_runtime_parity_test.go owns that.
func wasmtimeRegistrations(t *testing.T, engineDir string) (regs map[string][]string, literals int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(engineDir, "*.go"))
	if err != nil {
		t.Fatalf("glob %s: %v", engineDir, err)
	}
	regs = map[string][]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 4 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "hostFunc" {
				return true
			}
			module, ok1 := call.Args[1].(*ast.BasicLit)
			name, ok2 := call.Args[2].(*ast.BasicLit)
			lit, ok3 := call.Args[3].(*ast.FuncLit)
			if !ok1 || !ok2 || !ok3 {
				return true
			}
			if m, _ := strconv.Unquote(module.Value); m != "env" {
				return true
			}
			importName, _ := strconv.Unquote(name.Value)
			literals++
			regs[importName] = append(regs[importName], wasmSignature(lit.Type))
			return true
		})
	}
	return regs, literals
}

// wasmSignature renders a host function literal's type as "i32 i32 i64 -> i64".
func wasmSignature(ft *ast.FuncType) string {
	wasmType := func(e ast.Expr) string {
		if id, ok := e.(*ast.Ident); ok {
			switch id.Name {
			case "int32", "uint32":
				return "i32"
			case "int64", "uint64":
				return "i64"
			}
			return "?" + id.Name
		}
		return "?"
	}
	var params []string
	for _, field := range ft.Params.List {
		if _, isPtr := field.Type.(*ast.StarExpr); isPtr {
			continue // *wasmtime.Caller
		}
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			params = append(params, wasmType(field.Type))
		}
	}
	result := "none"
	if ft.Results != nil && len(ft.Results.List) == 1 {
		result = wasmType(ft.Results.List[0].Type)
	}
	return strings.Join(params, " ") + " -> " + result
}

// generatorSignature widens an importDefs entry the way the generated guest
// import declares it: a string is a pointer and a length, both i32.
func generatorSignature(def importDef) string {
	var params []string
	for _, p := range def.Params {
		switch p.Kind {
		case kindInString, kindOutString:
			params = append(params, "i32", "i32")
		case kindInt32:
			params = append(params, "i32")
		case kindInt64:
			params = append(params, "i64")
		}
	}
	return strings.Join(params, " ") + " -> i64" // every generated import returns int64
}

// TestEveryImportDefMatchesTheWasmtimeRegistration is the control cleat#5190
// lacked: a guest import the generator declares one way and the host registers
// another is not a build error anywhere. It is a trap at instantiation, only
// for a guest that calls the method, so no fixture that avoids the call sees it.
// Here `cleat_continue_as_new_versioned` was (i32 i32 i64) in the generator and
// (i32 i32 i32) on the host, and every Go guest that used it failed to link.
//
// Keyed on importDefs, so a host function that has no generated import (the
// `int32`-returning cleat_interrupt_requested, `abort`) is never compared.
func TestEveryImportDefMatchesTheWasmtimeRegistration(t *testing.T) {
	repoRoot, err := FindRepoRoot(mustCwd(t))
	if err != nil {
		t.Fatalf("locate repo root: %v", err)
	}
	engineDir := filepath.Join(repoRoot, "engine")
	regs, literals := wasmtimeRegistrations(t, engineDir)

	// Vacuity: a scan that read nothing would agree with every generator entry.
	const minLiterals = 40
	if literals < minLiterals {
		t.Fatalf("read %d hostFunc literals from %s, want at least %d: the scan is not looking at the registrations, so it proves nothing",
			literals, engineDir, minLiterals)
	}

	var problems []string
	for name, def := range importDefs {
		sigs, ok := regs[name]
		if !ok {
			problems = append(problems, name+": the generator declares an import and the wasmtime backend registers none")
			continue
		}
		want := generatorSignature(def)
		for _, got := range sigs {
			if got != want {
				problems = append(problems, name+": generator ("+want+"), host ("+got+")")
			}
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%d generated import(s) disagree with the wasmtime registration, so a guest that calls them fails to instantiate "+
			"(`incompatible import type`):\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
}

// TestContinueAsNewVersionedCarriesA32BitVersion pins the shape of the fix in
// the generated text: the import takes the version as a uint32, the adapter
// passes it as one, and the adapter keeps the public int64 and refuses a value
// the i32 cannot carry (cleat#5190, ABI.md 2.18). The compile of the same output
// is TestEveryAdapterDefCompiles; the instantiation is the hostcalls Go leg.
func TestContinueAsNewVersionedCarriesA32BitVersion(t *testing.T) {
	u := usageCoveringEveryAdapterDef(t)
	imports := string(GenerateImports("main", u))
	adapter := string(GenerateHostAdapter("main", u, "go"))

	decl := imports[strings.Index(imports, "func cleatContinueAsNewVersionedImport("):]
	decl = decl[:strings.Index(decl, ") int64")]
	if !strings.Contains(decl, "newVersion uint32") || strings.Contains(decl, "newVersion int64") {
		t.Errorf("the import must declare newVersion as uint32 (i32 on the wire), got:\n%s", decl)
	}

	start := strings.Index(adapter, "ContinueAsNewWithVersion: func(")
	if start < 0 {
		t.Fatal("the adapter has no ContinueAsNewWithVersion field")
	}
	body := adapter[start:]
	body = body[:strings.Index(body, "\t\tCreatePromise:")]
	for _, want := range []string{
		"newVersion int64",                          // the public Go surface is unchanged
		"newVersion < 0 || newVersion > 2147483647", // the range refusal
		"cleatContinueAsNewVersionedImport(newInputJSONPtr, newInputJSONLen, uint32(newVersion))", // the third argument is passed
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the generated ContinueAsNewWithVersion lacks %q:\n%s", want, body)
		}
	}
}
