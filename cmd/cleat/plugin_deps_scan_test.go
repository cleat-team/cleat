package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/plugindeps"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4526. The Rust, Java and C# builds read plugin names from source with internal/plugindeps.

func scanOne(lang, src string, codeOnly func([]byte) []byte) plugindeps.Result {
	return plugindeps.ScanCode(lang, "wf."+lang, []byte(src), codeOnly([]byte(src)))
}

func nameList(r plugindeps.Result) string {
	var n []string
	for k := range r.Names {
		n = append(n, k)
	}
	sort.Strings(n)
	return strings.Join(n, ",")
}

func TestScanPluginDeps(t *testing.T) {
	type row struct {
		name    string
		src     string
		names   string
		unknown int
	}
	for _, c := range []struct {
		lang     string
		codeOnly func([]byte) []byte
		rows     []row
	}{
		{"rust", func(b []byte) []byte { return withoutCfgTest(rustCodeOnly(b)) }, []row{
			{"literal", `let (r, e) = h.plugin_call("audit-log", "record", "{}");`, "audit-log", 0},
			{"typed with a turbofish", `h.plugin_call_typed::<Out>("notifications", "send", &s)?;`, "notifications", 0},
			{"wait for event", `h.wait_for_event("webhook-ingest", "await", "{}", &["e"], d);`, "webhook-ingest", 0},
			{"a variable", `h.plugin_call(name, "record", "{}");`, "", 1},
			{"a format!", `h.plugin_call(&format!("a-{}", n), "record", "{}");`, "", 1},
			{"in a comment", `// h.plugin_call("hidden", "x", "{}")`, "", 0},
			{"in a string", `let s = "h.plugin_call(\"hidden\", \"x\", \"{}\")";`, "", 0},
			{"in a cfg(test) item", "#[cfg(test)]\nmod t { fn f(h: &H) { h.plugin_call(\"hidden\", \"x\", \"{}\"); } }", "", 0},
			{"a bare alias", `let f = HostCalls::plugin_call; f(h, "x", "y", "z");`, "", 1},
		}},
		{"java", javaCodeOnly, []row{
			{"literal", `h.pluginCall("audit-log", "record", "{}");`, "audit-log", 0},
			{"typed with a type argument", `h.<Out>pluginCallTyped("notifications", "send", req, Out.class);`, "notifications", 0},
			{"wait for event", `h.waitForEvent("webhook-ingest", "await", "{}", names, d);`, "webhook-ingest", 0},
			{"a variable", `h.pluginCall(name, "record", "{}");`, "", 1},
			{"in a comment", `// h.pluginCall("hidden", "x", "{}");`, "", 0},
			{"in a block comment", `/* h.pluginCall("hidden", "x", "{}"); */`, "", 0},
			{"a method reference", `Function f = h::pluginCall;`, "", 1},
		}},
		{"csharp", csharpCodeOnly, []row{
			{"literal", `h.PluginCall("audit-log", "record", "{}");`, "audit-log", 0},
			{"typed", `h.PluginCall<A, B>("notifications", "send", req, ctx);`, "notifications", 0},
			{"named argument", `h.PluginCall(pluginName: "llm", functionName: "x", inputJson: "{}");`, "llm", 0},
			{"a variable", `h.PluginCall(name, "record", "{}");`, "", 1},
			{"an interpolated string", `h.PluginCall($"a-{n}", "record", "{}");`, "", 1},
			{"in a comment", `// h.PluginCall("hidden", "x", "{}");`, "", 0},
			{"using static and a bare call", "using static Cleat.HostCalls;\nPluginCall(\"x\", \"y\", \"{}\");", "", 1},
		}},
	} {
		for _, r := range c.rows {
			t.Run(c.lang+"/"+r.name, func(t *testing.T) {
				res := scanOne(c.lang, r.src, c.codeOnly)
				if got := nameList(res); got != r.names {
					t.Errorf("names = %q, want %q", got, r.names)
				}
				if got := len(res.UnknownSites()); got != r.unknown {
					t.Errorf("unknown = %v, want %d entries", res.UnknownSites(), r.unknown)
				}
			})
		}
	}
}

// ScanCode reads the first argument from the ORIGINAL bytes at offsets found in the code-only text, so each
// code-only function must keep every offset.
func TestCodeOnlyFunctionsPreserveLength(t *testing.T) {
	src := "a /* c */ \"s\\\"x\" // z\nb 'c' r#\"raw\"# $\"i{n}\" @\"v\" end\n"
	for name, f := range map[string]func([]byte) []byte{"rust": rustCodeOnly, "java": javaCodeOnly, "csharp": csharpCodeOnly} {
		if got := len(f([]byte(src))); got != len(src) {
			t.Errorf("%sCodeOnly changed the length: %d, want %d", name, got, len(src))
		}
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The file sets are what the artifact is compiled from. A false NAME is a hard dependency, so each file set
// has a row that must NOT appear.
func TestPluginDepsFileSets(t *testing.T) {
	t.Run("rust: src only, not bin or tests", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"src/lib.rs":      "fn f(h: &H) { h.plugin_call(\"in-lib\", \"x\", \"{}\"); }\n// h.plugin_call(\"in-comment\", \"x\", \"{}\")\n",
			"src/sub/mod.rs":  `fn g(h: &H) { h.plugin_call("in-sub", "x", "{}"); }`,
			"src/bin/tool.rs": `fn main(h: &H) { h.plugin_call("in-bin", "x", "{}"); }`,
			"tests/it.rs":     `fn t(h: &H) { h.plugin_call("in-tests", "x", "{}"); }`,
			"build.rs":        `fn main() { h.plugin_call("in-build", "x", "{}"); }`,
		})
		res, err := scanRustPluginDeps(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := nameList(res); got != "in-lib,in-sub" {
			t.Errorf("rust names = %q, want in-lib,in-sub", got)
		}
	})
	t.Run("java: src/main only", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"src/main/java/a/A.java": "class A { void f(HostCalls h) { h.pluginCall(\"in-main\", \"x\", \"{}\"); } }\n// h.pluginCall(\"in-comment\", \"x\", \"{}\");\n",
			"src/test/java/a/T.java": `class T { void f(HostCalls h) { h.pluginCall("in-test", "x", "{}"); } }`,
			"build/gen/G.java":       `class G { void f(HostCalls h) { h.pluginCall("in-build", "x", "{}"); } }`,
		})
		res, err := scanJavaPluginDeps(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := nameList(res); got != "in-main" {
			t.Errorf("java names = %q, want in-main", got)
		}
	})
	t.Run("csharp: the project, not bin/obj or a nested project", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"App.csproj":         "<Project/>",
			"App.cs":             "class A { void F(HostCalls h) { h.PluginCall(\"in-app\", \"x\", \"{}\"); } }\n// h.PluginCall(\"in-comment\", \"x\", \"{}\");\n",
			"Sub/B.cs":           `class B { void F(HostCalls h) { h.PluginCall("in-sub", "x", "{}"); } }`,
			"obj/G.cs":           `class G { void F(HostCalls h) { h.PluginCall("in-obj", "x", "{}"); } }`,
			"Other/Other.csproj": "<Project/>",
			"Other/C.cs":         `class C { void F(HostCalls h) { h.PluginCall("in-nested-project", "x", "{}"); } }`,
		})
		res, err := scanCSharpPluginDeps(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := nameList(res); got != "in-app,in-sub" {
			t.Errorf("csharp names = %q, want in-app,in-sub", got)
		}
	})
}

// The wiring: the C# builder must hand its scan to the stamp. nonGoMetadata and ScanCode each have a test, and
// a caller that passed nil for the scan would leave every one of them green. This one builds a project through
// csharpBuild with a fake toolchain (no .NET, no container) and reads what landed in the artifact.
func TestTheCSharpBuilderStampsTheNamesItsSourceUses(t *testing.T) {
	fakeToolchain(t, okScript)
	proj := project(t)
	src := `public static class Hello { public static void Run(HostCalls h, string n) {
		h.PluginCall("audit-log", "record_event", "{}");
		h.PluginCall(n, "run", "{}");
	} }`
	if err := os.WriteFile(filepath.Join(proj, "Hello.cs"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if code, msg := build(t, proj, out, 1); code != 0 {
		t.Fatalf("csharpBuild = %d:\n%s", code, msg)
	}
	b, err := os.ReadFile(filepath.Join(out, "hello.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := wasm.ReadMetadata(b)
	if err != nil {
		t.Fatal(err)
	}
	if meta.PluginDeps["audit-log"] != "*" {
		t.Errorf("PluginDeps = %v, want audit-log: the builder did not hand its scan to the stamp", meta.PluginDeps)
	}
	if len(meta.PluginDepsUnknown) != 1 || !strings.Contains(meta.PluginDepsUnknown[0], "PluginCall(n") {
		t.Errorf("PluginDepsUnknown = %v, want the one call that names its plugin by a variable", meta.PluginDepsUnknown)
	}
}

// T2. plugindeps.Methods is a hand-kept list of the SDK methods whose first parameter is the plugin's name.
// Each SDK is read here, and a method the SDK declares that the list lacks fails the test: a new
// plugin-call method added to an SDK would otherwise be invisible to the scan, and a call through it would
// record no dependency and no `unknown`.
func TestPluginMethodTablesMatchTheSDK(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(rel ...string) string {
		var sb strings.Builder
		for _, r := range rel {
			b, err := os.ReadFile(filepath.Join(root, r))
			if err != nil {
				t.Fatalf("cannot read the SDK source %s: %v (a parse that finds nothing must not pass)", r, err)
			}
			sb.Write(b)
		}
		return sb.String()
	}
	declared := func(src string, re *regexp.Regexp) []string {
		seen := map[string]bool{}
		var out []string
		for _, m := range re.FindAllStringSubmatch(src, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
		sort.Strings(out)
		return out
	}
	for _, c := range []struct {
		lang string
		src  string
		re   *regexp.Regexp
		// excluded are declarations whose first parameter is a plugin name but that are not workflow-callable
		// plugin calls, each with the reason.
		excluded map[string]string
		minimum  []string
	}{
		{"rust", read("crates/cleat-sdk/src/host_calls.rs"),
			// `pub fn name<T..>(` or `pub fn name(`, whose first non-self parameter is named plugin / plugin_name.
			regexp.MustCompile(`(?s)\bpub fn (\w+)\s*(?:<[^()]*>)?\s*\(\s*&?(?:self|mut self)\s*,\s*plugin(?:_name)?\s*:`),
			nil, []string{"plugin_call", "plugin_call_streaming", "plugin_call_typed", "wait_for_event"}},
		{"java", read("crates/cleat-java/src/main/java/cleat/HostCalls.java"),
			regexp.MustCompile(`(?s)\bpublic\s+(?:<[^>]*>\s+)?[\w<>\[\], .?]+?\s+(\w+)\s*\(\s*String\s+pluginName\b`),
			nil, []string{"pluginCall", "pluginCallStreaming", "pluginCallTyped", "waitForEvent"}},
		{"csharp", read("packages/cleat-csharp/src/Bindings/HostCalls.H.cs"),
			regexp.MustCompile(`(?s)\bpublic\s+[\w<>\[\], .?]+?\s+(\w+)\s*(?:<[^()]*>)?\s*\(\s*string\s+pluginName\b`),
			nil, []string{"PluginCall", "PluginCallStreaming"}},
		{"ts", read("packages/cleat-ts/groups/plugins.ts"),
			regexp.MustCompile(`(?s)^\s{2}(\w+)\s*(?:<[^()]*>)?\s*\(\s*plugin\s*:`),
			nil, []string{"pluginCall", "pluginCallStreaming", "waitForEvent"}},
	} {
		t.Run(c.lang, func(t *testing.T) {
			re := c.re
			if c.lang == "ts" {
				re = regexp.MustCompile(`(?m)^  (\w+)\s*(?:<[^()]*>)?\s*\(\s*plugin\s*:`)
			}
			got := declared(c.src, re)
			want := append([]string(nil), plugindeps.Methods[c.lang]...)
			sort.Strings(want)
			for _, m := range c.minimum {
				found := false
				for _, g := range got {
					found = found || g == m
				}
				if !found {
					t.Errorf("the SDK reading did not find %q: the reading is broken, so its agreement below would mean nothing (read %v)", m, got)
				}
			}
			var onlySDK, onlyList []string
			for _, g := range got {
				if _, ok := c.excluded[g]; !ok && !inList(want, g) {
					onlySDK = append(onlySDK, g)
				}
			}
			for _, w := range want {
				if !inList(got, w) {
					onlyList = append(onlyList, w)
				}
			}
			if len(onlySDK) > 0 || len(onlyList) > 0 {
				t.Errorf("plugindeps.Methods[%q] disagrees with the SDK source.\n  declared by the SDK, missing from the list: %v\n  in the list, not declared by the SDK: %v", c.lang, onlySDK, onlyList)
			}
		})
	}
}

func inList(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
