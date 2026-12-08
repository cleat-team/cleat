package plugindeps

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func names(r Result) string {
	var n []string
	for k := range r.Names {
		n = append(n, k)
	}
	sort.Strings(n)
	return strings.Join(n, ",")
}

func scanTS(src string) Result {
	return ScanCode("ts", "wf.ts", []byte(src), TSCodeOnly([]byte(src)))
}

func TestScanTS(t *testing.T) {
	for _, c := range []struct {
		name    string
		src     string
		names   string
		unknown int
		unkSub  string
	}{
		{"double quoted literal", `await ctx.pluginCall("audit-log", "record", {});`, "audit-log", 0, ""},
		{"single quoted literal", `await ctx.pluginCall('notifications', 'x');`, "notifications", 0, ""},
		{"plain template", "await ctx.pluginCall(`llm`, 'x');", "llm", 0, ""},
		{"typed", `await ctx.pluginCall<Foo>("typed", "x");`, "typed", 0, ""},
		{"streaming and wait", `ctx.pluginCallStreaming("s", "x"); ctx.waitForEvent("w", "x", "sig");`, "s,w", 0, ""},
		{"variable", `await ctx.pluginCall(name, "x");`, "", 1, "pluginCall(name"},
		{"concatenation", `await ctx.pluginCall("a" + b, "x");`, "", 1, "pluginCall("},
		{"template with a hole", "await ctx.pluginCall(`a-${b}`, 'x');", "", 1, "pluginCall("},
		// negative controls: the same call where it is not code
		{"in a line comment", `// ctx.pluginCall("hidden", "x")`, "", 0, ""},
		{"in a block comment", `/* ctx.pluginCall("hidden", "x") */`, "", 0, ""},
		{"in a string", `const s = 'ctx.pluginCall("hidden", "x")';`, "", 0, ""},
		// second reading: shapes the strict call regex does not model
		{"destructured", `const { pluginCall } = ctx; pluginCall("x", "y");`, "", 1, "pluginCall referenced but not read as a call"},
		{"generic containing parentheses", `ctx.pluginCall<Foo<(a: number) => void>>("x", "y");`, "", 1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := scanTS(c.src)
			if got := names(r); got != c.names {
				t.Errorf("names = %q, want %q", got, c.names)
			}
			u := r.UnknownSites()
			if len(u) != c.unknown {
				t.Fatalf("unknown = %v, want %d entries", u, c.unknown)
			}
			if c.unkSub != "" && !strings.Contains(u[0], c.unkSub) {
				t.Errorf("unknown[0] = %q, want it to contain %q", u[0], c.unkSub)
			}
		})
	}
}

func TestTSCodeOnlyKeepsOffsets(t *testing.T) {
	src := "a /* c */ 'x' `t${ `n` }` // z\n\"s\\\"q\" end"
	code := TSCodeOnly([]byte(src))
	if len(code) != len(src) {
		t.Fatalf("len(code) = %d, want %d", len(code), len(src))
	}
	if strings.Count(string(code), "\n") != strings.Count(src, "\n") {
		t.Errorf("newlines changed: %q", code)
	}
	if strings.ContainsAny(string(code), "'`\"/") {
		t.Errorf("a quote, backtick or slash survived blanking: %q", code)
	}
}

func TestTSStringSpans(t *testing.T) {
	text := func(src string) []string {
		var out []string
		for _, s := range TSStringSpans([]byte(src)) {
			out = append(out, src[s.Start:s.End])
		}
		return out
	}
	for _, c := range []struct {
		name string
		src  string
		want []string
	}{
		{"three kinds", "'./a' \"./b\" `./c`", []string{"./a", "./b", "./c"}},
		{"comments give none", "// \"./d\"\n/* './e' */", nil},
		{"a string after a comment", "// x\n'./f'", []string{"./f"}},
		// A template is one span, holes included; a string inside a hole is not reported separately.
		{"template hole", "`${\"./x\"}`", []string{"${\"./x\"}"}},
		// Brace depth in a hole: the backtick inside the nested string must not end the template.
		{"a backtick inside a hole's string", "`a${ \"`\" }b` './after'", []string{"a${ \"`\" }b", "./after"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := text(c.src); !reflect.DeepEqual(got, c.want) {
				t.Errorf("spans = %q, want %q", got, c.want)
			}
		})
	}
}

func TestMergeDeclaredKeepsDeclaredConstraints(t *testing.T) {
	scan := Result{Names: map[string]bool{"llm": true, "notifications": true}}
	got := MergeDeclared(map[string]string{"llm": ">=1.2.0"}, scan)
	want := map[string]string{"llm": ">=1.2.0", "notifications": "*"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MergeDeclared = %v, want %v", got, want)
	}
	if MergeDeclared(nil, Result{}) != nil {
		t.Errorf("an empty merge must be nil so omitempty holds")
	}
}
