package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestPluginEnvironmentCarriesTheEncryptSensitivePayloadsFlag pins cleat#4550's one wiring
// line: audit-log cannot tell whether --encrypt-sensitive-payloads is on except through
// plugin.Environment.EncryptSensitivePayloads, and Payloads is live with the key file alone.
// Without the line the flag is silently never passed and record_event stores plaintext.
func TestPluginEnvironmentCarriesTheEncryptSensitivePayloadsFlag(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	literals, carried := 0, 0
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Environment" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "plugin" {
			return true
		}
		literals++
		for _, el := range cl.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "EncryptSensitivePayloads" {
				continue
			}
			star, ok := kv.Value.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); ok && id.Name == "encryptSensitivePayloads" {
				carried++
			}
		}
		return true
	})
	if literals == 0 {
		t.Fatal("scanner sees no plugin.Environment literal in main.go: the test measures nothing")
	}
	if literals != 1 || carried != 1 {
		t.Fatalf("plugin.Environment literals = %d, of which carry EncryptSensitivePayloads: *encryptSensitivePayloads = %d; want 1 and 1", literals, carried)
	}
}
