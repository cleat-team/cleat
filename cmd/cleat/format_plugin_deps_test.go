package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4526. formatPluginDeps decides what an operator reads at deploy, so each case of "what the binary
// carries" has its own line, and none of them is a raw map.
func TestFormatPluginDeps(t *testing.T) {
	const caveat = " (from the scanned sources; a plugin call outside them is not seen)"
	deps := map[string]string{"notifications": "*", "audit-log": "*"}
	for _, c := range []struct {
		name string
		m    wasm.Metadata
		want string
	}{
		{"names, sorted", wasm.Metadata{Language: "go", PluginDeps: deps}, "audit-log, notifications"},
		{"a constraint is shown", wasm.Metadata{Language: "go", PluginDeps: map[string]string{"llm": ">=1.2.0"}}, "llm >=1.2.0"},
		{"names and unknown", wasm.Metadata{Language: "go", PluginDeps: map[string]string{"audit-log": "*"}, PluginDepsUnknown: []string{"wf.go: h.PluginCall(name)"}},
			"audit-log; unknown: 1 call site(s) choose the plugin at run time and are not checked at deploy (wf.go: h.PluginCall(name))"},
		{"unknown only", wasm.Metadata{Language: "go", PluginDepsUnknown: []string{"wf.go: h.PluginCall(name)"}},
			"none named; unknown: 1 call site(s) choose the plugin at run time and are not checked at deploy (wf.go: h.PluginCall(name))"},
		{"the floor is not a call site", wasm.Metadata{Language: "go", PluginDepsUnknown: []string{pluginCallFloor}},
			"none named; unknown: " + pluginCallFloor + ", so deploy cannot check which plugins it calls"},
		{"neither, go", wasm.Metadata{Language: "go"}, "none recorded"},
		{"neither, no language", wasm.Metadata{}, "none recorded (this binary may predate plugin-name recording)"},
		{"names without a language carry no scan caveat", wasm.Metadata{PluginDeps: deps}, "audit-log, notifications"},
		{"non-Go names carry the caveat", wasm.Metadata{Language: "rust", PluginDeps: deps}, "audit-log, notifications" + caveat},
		{"non-Go neither", wasm.Metadata{Language: "python"}, "none recorded" + caveat},
		{"non-Go unknown", wasm.Metadata{Language: "java", PluginDepsUnknown: []string{"A.java: pluginCall(x)"}},
			"none named; unknown: 1 call site(s) choose the plugin at run time and are not checked at deploy (A.java: pluginCall(x))" + caveat},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := formatPluginDeps(&c.m); got != c.want {
				t.Errorf("formatPluginDeps =\n  %q\nwant\n  %q", got, c.want)
			}
		})
	}
	// More than three unknown sites show three and say there are more.
	many := wasm.Metadata{Language: "go", PluginDepsUnknown: []string{"a", "b", "c", "d"}}
	if got := formatPluginDeps(&many); !strings.Contains(got, "(a; b; c, ...)") || !strings.Contains(got, "4 call site(s)") {
		t.Errorf("formatPluginDeps with 4 unknown = %q, want the first three and an ellipsis", got)
	}
}

// An empty map printed with %v reads "map[]", which is what cleat#4526 reported: it says "no plugins" about a
// build that could not look. No Printf in main.go may print the PluginDeps field itself.
func TestNoPluginDepsMapIsPrintedRaw(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !strings.Contains(sel.Sel.Name, "rint") {
			return true
		}
		checked++
		for _, arg := range call.Args {
			ast.Inspect(arg, func(m ast.Node) bool {
				if s, ok := m.(*ast.SelectorExpr); ok && s.Sel.Name == "PluginDeps" {
					t.Errorf("%s prints .PluginDeps directly; use formatPluginDeps", fset.Position(s.Pos()))
				}
				return true
			})
		}
		return true
	})
	if checked < 20 {
		t.Fatalf("saw only %d print calls in main.go: the parse is not looking at the file", checked)
	}
}
