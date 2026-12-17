package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// cleat#4549. Two ways to finish a Python build: the Go CLI (`cleat build
// --target python`, which also compiles) and `python -m cleat_sdk.build`, which
// stamps an already-compiled module from Python alone so a Python project needs
// no Go toolchain.
//
// THE PARITY TEST IS THE BINDING. Neither side is stubbed or restated: the Go
// side is the REAL CLI binary (TestMain builds it) and the Python side is the
// REAL module, so a drift in either turns this red. The only stand-in is
// componentize-py, and it stands in for a step that runs strictly AFTER
// everything under test -- the same argument
// a_relative_python_entry_resolves_where_the_user_stands_test.go makes for its
// stub. Both sides reach the assertion with the stamping stage real.
//
// WHAT IT CANNOT SEE, stated so the gap is not inferred: the componentize-py
// compile itself; the installed-wheel layout of build.py's stamp-script lookup
// (python-sdk/tests/test_the_python_build_stamps_what_the_go_build_stamps.py's
// test_the_installed_layout_finds_the_shipped_stamp_script covers that branch);
// and non-ASCII metadata, where Go's encoder escapes U+2028/U+2029 and Python's
// ensure_ascii=False does not. The fixture is ASCII.

const childTimeout = 120 * time.Second

// seedModule is a valid 8-byte core module. It is what the stub "compiler"
// emits; the stamping stage appends the cleat.metadata section to it.
var seedModule = []byte("\x00asm\x01\x00\x00\x00")

// cleanEnv is the child's environment, built explicitly rather than inherited.
//
// Every exclusion is load-bearing. A developer with CLEAT_PLUGIN_DEPS or
// SOURCE_DATE_EPOCH exported would change what the test measures -- the second
// silently, since it is the field the whole comparison turns on. PYTHONPATH is
// the same hazard one layer down: this repo's Python work exports one. The
// subtest names exactly what its Python environment is.
func cleanEnv(extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if strings.HasPrefix(key, "CLEAT_") {
			continue
		}
		switch key {
		case "SOURCE_DATE_EPOCH", "PYTHONPATH", "PYTHONHOME", "VIRTUAL_ENV":
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// runChild runs one subprocess with a bounded timeout and prints what it was
// waiting for when the timeout expires (CONTRACT.md).
func runChild(t *testing.T, dir string, env []string, name string, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), childTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second // do not block on a grandchild holding the pipe
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("%s %s did not finish within %s; output so far:\n%s",
			name, strings.Join(args, " "), childTimeout, out)
	}
	return out, err
}

// componentizePyPin reads the one place the version is stated, so this test does
// not hardcode a second copy of it.
func componentizePyPin(t *testing.T, sdk string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sdk, "componentize-py-requirements.txt"))
	if err != nil {
		t.Fatalf("reading the componentize-py pin: %v", err)
	}
	m := regexp.MustCompile(`componentize-py==([0-9][^\s\\]*)`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("no `componentize-py==<version>` line in componentize-py-requirements.txt")
	}
	return string(m[1])
}

// writeComponentizePyStub writes an executable stub that reports versionOutput
// for --version and copies the seed module to the path after -o otherwise. The
// mode bit is 0o755 on purpose: without it exec.LookPath skips the file and the
// Go child fails with "componentize-py not found", which reads like an
// environment problem rather than a test-setup bug.
func writeComponentizePyStub(t *testing.T, dir, versionOutput string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "seed.wasm"), seedModule, 0o644); err != nil {
		t.Fatalf("writing the stub seed: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  printf '%%s\n' %q
  exit 0
fi
if [ -n "$TEST_PACKAGE_ROOT" ]; then
  python3 - "$@" <<'PYTHON' || exit 1
import importlib, os, sys
args = sys.argv[1:]
paths = [args[i+1] for i, arg in enumerate(args) if arg == "-p"]
assert paths[-1] == os.path.realpath(os.environ["TEST_PACKAGE_ROOT"]), paths
module = args[args.index("componentize") + 1]
assert module == "cleat_first.wf.hello", args
sys.path[:0] = paths
importlib.import_module(module)
PYTHON
fi
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  prev="$a"
done
if [ -z "$out" ]; then
  echo "stub componentize-py: no -o argument" >&2
  exit 1
fi
cat "$(dirname "$0")/seed.wasm" > "$out"
`, versionOutput)
	path := filepath.Join(dir, "componentize-py")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the componentize-py stub: %v", err)
	}
}

// parityDirs copies the tracked fixture into a fresh go/ and py/ pair. Same
// file name and same content in two directories give identical scanned sets and
// an identical entry= line; the copies also keep __pycache__ (which importing
// the fixture creates) out of the tracked tree.
func parityDirs(t *testing.T, fixture string) (goDir, pyDir string) {
	t.Helper()
	source, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("reading the parity fixture %s: %v", fixture, err)
	}
	base := t.TempDir()
	goDir = filepath.Join(base, "go")
	pyDir = filepath.Join(base, "py")
	for _, dir := range []string{goDir, pyDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "workflow.py"), source, 0o644); err != nil {
			t.Fatalf("writing the fixture copy in %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(pyDir, "place_order.wasm"), seedModule, 0o644); err != nil {
		t.Fatalf("seeding the Python-side module: %v", err)
	}
	return goDir, pyDir
}

// readMetadataDoc reads a module's cleat.metadata through the same
// stamp_metadata.py the build runs. RawMessage values keep entry_points an
// array and let a missing key be told from an empty one.
func readMetadataDoc(t *testing.T, sdk, wasmPath string) map[string]json.RawMessage {
	t.Helper()
	out, err := runChild(t, "", cleanEnv(), "python3", "-c",
		`import sys,json; sys.path.insert(0, sys.argv[1]); import stamp_metadata as sm
sys.stdout.write(json.dumps(sm.read_metadata(open(sys.argv[2],"rb").read())))`,
		filepath.Join(sdk, "scripts"), wasmPath)
	if err != nil {
		t.Fatalf("reading metadata from %s: %v\n%s", wasmPath, err, out)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("decoding metadata %q: %v", out, err)
	}
	return doc
}

// pluginDepKeys returns plugin_deps' keys in DOCUMENT order, so a recursive
// sort (which the Go side never applies) is visible.
func pluginDepKeys(t *testing.T, sdk, wasmPath string) []string {
	t.Helper()
	out, err := runChild(t, "", cleanEnv(), "python3", "-c",
		`import sys,json; sys.path.insert(0, sys.argv[1]); import stamp_metadata as sm
print(json.dumps(list(sm.read_metadata(open(sys.argv[2],"rb").read())["plugin_deps"].keys())))`,
		filepath.Join(sdk, "scripts"), wasmPath)
	if err != nil {
		t.Fatalf("reading plugin_deps order from %s: %v\n%s", wasmPath, err, out)
	}
	var keys []string
	if err := json.Unmarshal(out, &keys); err != nil {
		t.Fatalf("decoding plugin_deps keys %q: %v", out, err)
	}
	return keys
}

func mustField(t *testing.T, doc map[string]json.RawMessage, field, wantJSON, what string) {
	t.Helper()
	raw, ok := doc[field]
	if !ok {
		t.Fatalf("the Go artifact has no %q, so %s cannot be compared", field, what)
	}
	if string(raw) != wantJSON {
		t.Fatalf("the Go artifact's %s is %s, want %s; %s", field, raw, wantJSON, what)
	}
}

func TestAPythonBuildAndThePythonSDKStampTheSameArtifacts(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	skipIfNoCleatSDKPython(t)

	root := repoRoot(t)
	sdk := filepath.Join(root, "python-sdk")
	fixture := filepath.Join(root, "cmd", "cleat", "testdata", "python_parity", "workflow.py")
	if _, err := os.Stat(fixture); err != nil {
		t.Fatalf("the parity fixture is missing: %v", err)
	}

	pin := componentizePyPin(t, sdk)
	stubDir := t.TempDir()
	writeComponentizePyStub(t, stubDir, "componentize-py "+pin)
	// A stub that reports the name with no version token: both readers reject it
	// (Go's fields rule needs a second field; build_wasm's regex needs \s+(\S+)).
	unreadableStubDir := t.TempDir()
	writeComponentizePyStub(t, unreadableStubDir, "componentize-py")

	// t.Setenv must run BEFORE any cleanEnv(...) slice is built: cleanEnv
	// snapshots os.Environ(), so building the slices first would silently drop the
	// stub directory.
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	t.Run("the Go CLI and python -m cleat_sdk.build agree byte for byte", func(t *testing.T) {
		goDir, pyDir := parityDirs(t, fixture)
		env := cleanEnv("PYTHONPATH="+sdk, "SOURCE_DATE_EPOCH=1700000000")

		goOut, err := runChild(t, root, env, cleatBinary,
			"build", "--target", "python", "-o", goDir,
			"--entry", filepath.Join(goDir, "workflow.py")+":place_order")
		if err != nil {
			t.Fatalf("cleat build failed: %v\n%s", err, goOut)
		}
		if !bytes.Contains(goOut, []byte("Source digest: ")) {
			t.Fatalf("the Go build did not stamp a source digest, so the comparison would "+
				"be about less than it claims:\n%s", goOut)
		}

		pyOut, err := runChild(t, root, env, "python3",
			"-m", "cleat_sdk.build",
			"--wasm", filepath.Join(pyDir, "place_order.wasm"),
			"--entry", filepath.Join(pyDir, "workflow.py")+":place_order")
		if err != nil {
			t.Fatalf("python -m cleat_sdk.build failed: %v\n%s", err, pyOut)
		}

		goWasm := filepath.Join(goDir, "PlaceOrder.wasm")
		pyWasm := filepath.Join(pyDir, "place_order.wasm")

		// PAYLOAD PRECONDITIONS, read from the Go artifact before any comparison.
		// Without these the byte comparison could be satisfied by both sides
		// stamping nothing.
		doc := readMetadataDoc(t, sdk, goWasm)
		mustField(t, doc, "workflow_name", `"place_order"`,
			"the identifier, not the decorator name")
		mustField(t, doc, "entry_points", `["PlaceOrder"]`,
			"the decorator's own name (cleat#2914)")
		mustField(t, doc, "child_binding_policy", `"latest"`,
			"the CLI's resolved default channel (main.go:164-171)")
		digest, ok := doc["source_digest"]
		if !ok || !regexp.MustCompile(`^"[0-9a-f]{64}"$`).Match(digest) {
			t.Fatalf("the Go artifact's source_digest is %s, want 64 hex characters", digest)
		}

		goBytes, err := os.ReadFile(goWasm)
		if err != nil {
			t.Fatalf("reading the Go artifact: %v", err)
		}
		pyBytes, err := os.ReadFile(pyWasm)
		if err != nil {
			t.Fatalf("reading the Python artifact: %v", err)
		}
		if !bytes.Equal(goBytes, pyBytes) {
			t.Fatalf("the two build paths produced different modules: go=%d bytes, python=%d bytes\n"+
				"Go metadata:\n%s\nPython metadata:\n%s",
				len(goBytes), len(pyBytes),
				metadataPretty(t, sdk, goWasm), metadataPretty(t, sdk, pyWasm))
		}

		goSchema, err := os.ReadFile(goWasm + ".schema.json")
		if err != nil {
			t.Fatalf("reading the Go schema sidecar: %v", err)
		}
		pySchema, err := os.ReadFile(pyWasm + ".schema.json")
		if err != nil {
			t.Fatalf("reading the Python schema sidecar: %v", err)
		}
		if !bytes.Equal(goSchema, pySchema) {
			t.Fatalf("the two build paths wrote different schema sidecars:\nGo:     %s\nPython: %s",
				goSchema, pySchema)
		}
	})

	t.Run("package root binds compiler imports and both stamps", func(t *testing.T) {
		project := t.TempDir()
		files := map[string]string{
			"src/cleat_first/__init__.py": "from .init_dep import invoke\n",
			"src/cleat_first/init_dep.py": "def invoke(h):\n    h.plugin_call('init')\n",
			"src/cleat_first/payload.py":  "from dataclasses import dataclass\n@dataclass\nclass Payload:\n    value: int\n",
			"src/shared.py":               "def invoke(h):\n    h.plugin_call('absolute')\n",
			"src/unused.py":               "def invoke(h):\n    h.plugin_call('unused')\n",
			"src/cleat_first/wf/hello.py": `from cleat_sdk import cleat_entry, HostCalls
from ..payload import Payload
import shared

@cleat_entry("o" + "k")
def wf(h: HostCalls, payload: Payload) -> int:
    return payload.value
`,
		}
		for rel, content := range files {
			path := filepath.Join(project, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		env := cleanEnv("PYTHONPATH="+sdk, "SOURCE_DATE_EPOCH=1700000000", "TEST_PACKAGE_ROOT="+filepath.Join(project, "src"))
		const module = "cleat_first.wf.hello"
		run := func(program string, args ...string) {
			t.Helper()
			if out, err := runChild(t, project, env, program, args...); err != nil {
				t.Fatalf("%s %v: %v\n%s", program, args, err, out)
			}
		}
		read := func(path string) []byte {
			t.Helper()
			b, err := os.ReadFile(filepath.Join(project, path))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}

		run(cleatBinary, "build", "--target", "python", "--path", "src", "-o", "dist.wasm", module)
		defaultWasm := "dist.wasm/ok.wasm"
		if _, err := os.Stat(filepath.Join(project, "dist.wasm/wf.wasm")); !os.IsNotExist(err) {
			t.Fatalf("unexpected function-named output: %v", err)
		}
		run(cleatBinary, "build", "--target", "python", "--path", "src", "--output", "nested/custom.wasm", "--entry", module+":wf")
		if err := os.WriteFile(filepath.Join(project, "sdk.wasm"), seedModule, 0o644); err != nil {
			t.Fatal(err)
		}
		run("python3", "-m", "cleat_sdk.build", "--path", "src", "--entry", module+":wf", "--wasm", "sdk.wasm")
		for _, suffix := range []string{"", ".schema.json"} {
			if !bytes.Equal(read(defaultWasm+suffix), read("sdk.wasm"+suffix)) ||
				!bytes.Equal(read("nested/custom.wasm"+suffix), read("sdk.wasm"+suffix)) {
				t.Fatalf("Go positional, Go explicit and SDK output disagree for suffix %q", suffix)
			}
		}
		doc := readMetadataDoc(t, sdk, filepath.Join(project, defaultWasm))
		mustField(t, doc, "workflow_name", `"wf"`, "the function identifier")
		mustField(t, doc, "entry_points", `["ok"]`, "the registry name")
		mustField(t, doc, "plugin_deps", `{"absolute": "*", "init": "*"}`, "the package import graph")
		if !regexp.MustCompile(`^"[0-9a-f]{64}"$`).Match(doc["source_digest"]) {
			t.Fatalf("missing or invalid package digest: %s", doc["source_digest"])
		}
		if schema := read(defaultWasm + ".schema.json"); !bytes.Contains(schema, []byte(`"ok"`)) ||
			!bytes.Contains(schema, []byte(`"value"`)) {
			t.Fatalf("missing package schema: %s", schema)
		}

		for _, test := range []struct {
			args []string
			want string
		}{
			{[]string{"--target", "python", "--entry", module + ":wf"}, "Dotted module entries require --path ROOT"},
			{[]string{"--target", "python", "--path", "src", "--entry", "hello.py:wf"}, "--path requires a module inside a package"},
			{[]string{"--target", "python", "--path", "missing", module}, "resolving package root"},
			{[]string{"--target", "python", "-o", "dir", "--output", "file"}, "either -o DIR or --output FILE"},
			{[]string{"--output", "file"}, "apply only to the Python target"},
		} {
			out, err := runChild(t, project, env, cleatBinary, append([]string{"build"}, test.args...)...)
			if err == nil || !strings.Contains(string(out), test.want) {
				t.Errorf("build %v: want failure containing %q, got %v\n%s", test.args, test.want, err, out)
			}
		}
		t.Run("unsafe implicit basename", func(t *testing.T) {
			entry := "src/cleat_first/wf/hello.py"
			source := strings.Replace(files[entry], `"o" + "k"`, `"../escape"`, 1)
			if err := os.WriteFile(filepath.Join(project, entry), []byte(source), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := runChild(t, project, env, cleatBinary, "build", "--target", "python", "--path", "src", module)
			if err == nil || !strings.Contains(string(out), "invalid entry point name for an output filename") {
				t.Fatalf("want unsafe basename failure, got %v\n%s", err, out)
			}
		})
	})

	t.Run("out-of-order plugin deps keep their order inside a sorted top level", func(t *testing.T) {
		goDir, pyDir := parityDirs(t, fixture)
		const deps = `{"z":"1","a":"2"}`
		env := cleanEnv("PYTHONPATH="+sdk, "SOURCE_DATE_EPOCH=1700000000", "CLEAT_PLUGIN_DEPS="+deps)

		if out, err := runChild(t, root, env, cleatBinary,
			"build", "--target", "python", "-o", goDir,
			"--entry", filepath.Join(goDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("cleat build failed: %v\n%s", err, out)
		}
		if out, err := runChild(t, root, env, "python3",
			"-m", "cleat_sdk.build",
			"--wasm", filepath.Join(pyDir, "place_order.wasm"),
			"--entry", filepath.Join(pyDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("python -m cleat_sdk.build failed: %v\n%s", err, out)
		}

		goWasm := filepath.Join(goDir, "PlaceOrder.wasm")
		pyWasm := filepath.Join(pyDir, "place_order.wasm")

		// PRECONDITION: the Go payload carries the document's order, not sorted
		// order. Without it a recursive sort on the Python side could not be told
		// from the correct behaviour, and the mutant would read as a pass.
		if keys := pluginDepKeys(t, sdk, goWasm); len(keys) != 2 || keys[0] != "z" || keys[1] != "a" {
			t.Fatalf("the Go artifact's plugin_deps keys are %v, want [z a] in document order", keys)
		}

		goBytes, err := os.ReadFile(goWasm)
		if err != nil {
			t.Fatalf("reading the Go artifact: %v", err)
		}
		pyBytes, err := os.ReadFile(pyWasm)
		if err != nil {
			t.Fatalf("reading the Python artifact: %v", err)
		}
		if !bytes.Equal(goBytes, pyBytes) {
			t.Fatalf("the two build paths ordered plugin_deps differently:\nGo:     %s\nPython: %s",
				metadataPretty(t, sdk, goWasm), metadataPretty(t, sdk, pyWasm))
		}
	})

	// cleat#4526. The plugin names the entry (and the local modules it imports) call are stamped by BOTH paths, and
	// the sibling module that nothing imports is stamped by neither. Without --source in build_wasm.py the Go side
	// would stamp no plugin_deps while the Python module path names them, and this is the only test that sees it.
	t.Run("plugin deps the source names are stamped the same by both paths", func(t *testing.T) {
		pluginsFixture := filepath.Join(root, "cmd", "cleat", "testdata", "python_parity", "plugins")
		goDir, pyDir := parityDirs(t, filepath.Join(pluginsFixture, "workflow.py"))
		for _, dir := range []string{goDir, pyDir} {
			for _, f := range []string{"helper.py", "sibling.py"} {
				b, err := os.ReadFile(filepath.Join(pluginsFixture, f))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		env := cleanEnv("PYTHONPATH="+sdk, "SOURCE_DATE_EPOCH=1700000000")
		if out, err := runChild(t, root, env, cleatBinary,
			"build", "--target", "python", "-o", goDir,
			"--entry", filepath.Join(goDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("cleat build failed: %v\n%s", err, out)
		}
		if out, err := runChild(t, root, env, "python3",
			"-m", "cleat_sdk.build",
			"--wasm", filepath.Join(pyDir, "place_order.wasm"),
			"--entry", filepath.Join(pyDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("python -m cleat_sdk.build failed: %v\n%s", err, out)
		}
		goWasm := filepath.Join(goDir, "PlaceOrder.wasm")
		pyWasm := filepath.Join(pyDir, "place_order.wasm")

		// PRECONDITION, from the Go artifact: the names are there, and the unimported sibling's is not.
		doc := readMetadataDoc(t, sdk, goWasm)
		mustField(t, doc, "plugin_deps", `{"audit-log": "*", "notifications": "*"}`,
			"the entry's own call and the imported helper's, and not sibling.py's")
		if _, ok := doc["plugin_deps_unknown"]; ok {
			t.Errorf("plugin_deps_unknown is stamped for a source whose every plugin name is a literal: %s", doc["plugin_deps_unknown"])
		}

		goBytes, err := os.ReadFile(goWasm)
		if err != nil {
			t.Fatal(err)
		}
		pyBytes, err := os.ReadFile(pyWasm)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(goBytes, pyBytes) {
			t.Fatalf("the two build paths stamped different plugin deps:\nGo:     %s\nPython: %s",
				metadataPretty(t, sdk, goWasm), metadataPretty(t, sdk, pyWasm))
		}
	})

	// cleat#4526. A call site whose plugin cannot be read is stamped as plugin_deps_unknown, a key Go's own metadata
	// struct also knows (in a different position). Both build paths must still write the same bytes, which is the
	// property that a Go re-marshal of the section would break.
	t.Run("an unreadable plugin call is stamped the same by both paths", func(t *testing.T) {
		fixture := filepath.Join(root, "cmd", "cleat", "testdata", "python_parity", "plugins_unknown", "workflow.py")
		goDir, pyDir := parityDirs(t, fixture)
		env := cleanEnv("PYTHONPATH="+sdk, "SOURCE_DATE_EPOCH=1700000000")
		if out, err := runChild(t, root, env, cleatBinary,
			"build", "--target", "python", "-o", goDir,
			"--entry", filepath.Join(goDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("cleat build failed: %v\n%s", err, out)
		}
		if out, err := runChild(t, root, env, "python3",
			"-m", "cleat_sdk.build",
			"--wasm", filepath.Join(pyDir, "place_order.wasm"),
			"--entry", filepath.Join(pyDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("python -m cleat_sdk.build failed: %v\n%s", err, out)
		}
		goWasm := filepath.Join(goDir, "PlaceOrder.wasm")
		pyWasm := filepath.Join(pyDir, "place_order.wasm")
		doc := readMetadataDoc(t, sdk, goWasm)
		mustField(t, doc, "plugin_deps", `{"audit-log": "*"}`, "the literal call")
		if got := string(doc["plugin_deps_unknown"]); !strings.Contains(got, "h.plugin_call(which") {
			t.Fatalf("the Go artifact's plugin_deps_unknown is %s, want the call that names its plugin by a variable", got)
		}
		goBytes, err := os.ReadFile(goWasm)
		if err != nil {
			t.Fatal(err)
		}
		pyBytes, err := os.ReadFile(pyWasm)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(goBytes, pyBytes) {
			t.Fatalf("the two build paths stamped different unknown sites:\nGo:     %s\nPython: %s",
				metadataPretty(t, sdk, goWasm), metadataPretty(t, sdk, pyWasm))
		}
	})

	t.Run("with no readable componentize-py neither side stamps a digest", func(t *testing.T) {
		goDir, pyDir := parityDirs(t, fixture)
		env := cleanEnv(
			"PYTHONPATH="+sdk,
			"SOURCE_DATE_EPOCH=1700000000",
			"PATH="+unreadableStubDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		)

		if out, err := runChild(t, root, env, cleatBinary,
			"build", "--target", "python", "--allow-unmeasured-componentize-py", "-o", goDir,
			"--entry", filepath.Join(goDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("cleat build failed: %v\n%s", err, out)
		}
		if out, err := runChild(t, root, env, "python3",
			"-m", "cleat_sdk.build",
			"--wasm", filepath.Join(pyDir, "place_order.wasm"),
			"--entry", filepath.Join(pyDir, "workflow.py")+":place_order"); err != nil {
			t.Fatalf("python -m cleat_sdk.build failed: %v\n%s", err, out)
		}

		goWasm := filepath.Join(goDir, "PlaceOrder.wasm")
		pyWasm := filepath.Join(pyDir, "place_order.wasm")

		// Asserted on BOTH artifacts: a shared bug that invented a digest on both
		// sides would satisfy the byte comparison, and this is the only check that
		// catches it.
		for _, path := range []string{goWasm, pyWasm} {
			if _, ok := readMetadataDoc(t, sdk, path)["source_digest"]; ok {
				t.Fatalf("%s carries a source_digest, but neither side could read a "+
					"componentize-py version", path)
			}
		}

		goBytes, err := os.ReadFile(goWasm)
		if err != nil {
			t.Fatalf("reading the Go artifact: %v", err)
		}
		pyBytes, err := os.ReadFile(pyWasm)
		if err != nil {
			t.Fatalf("reading the Python artifact: %v", err)
		}
		if !bytes.Equal(goBytes, pyBytes) {
			t.Fatalf("the two build paths produced different modules without a digest:\nGo:     %s\nPython: %s",
				metadataPretty(t, sdk, goWasm), metadataPretty(t, sdk, pyWasm))
		}
	})
}

// metadataPretty renders a module's payload for a failure message, so the reader
// sees which field drifted rather than two blob sizes.
func metadataPretty(t *testing.T, sdk, wasmPath string) string {
	t.Helper()
	out, err := runChild(t, "", cleanEnv(), "python3", "-c",
		`import sys,json; sys.path.insert(0, sys.argv[1]); import stamp_metadata as sm
print(json.dumps(sm.read_metadata(open(sys.argv[2],"rb").read()), indent=2, sort_keys=True))`,
		filepath.Join(sdk, "scripts"), wasmPath)
	if err != nil {
		return fmt.Sprintf("(could not read %s: %v)", wasmPath, err)
	}
	return string(out)
}
