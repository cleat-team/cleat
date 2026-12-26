//go:build cgo

package hostcalls

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	"github.com/cleat-team/cleat/tests/hostcalls/legmeta"
	"github.com/cleat-team/cleat/tests/hostcalls/runner"
)

// The leg is selected by CLEAT_HOSTCALLS_SDK (design section 7.1), not by -run: a -run filter narrows what runs and says nothing about what was
// expected, which is the one thing a completeness check must know. CI wiring is S7a's.
const (
	envSDK        = "CLEAT_HOSTCALLS_SDK"
	envResults    = "CLEAT_HOSTCALLS_RESULTS"
	envInvocation = legmeta.EnvInvocation
	envToolchains = "CLEAT_REQUIRE_TOOLCHAINS"
)

var leg struct {
	mu      sync.Mutex
	results []guard.TupleResult
}

// narrowed says whether the run was filtered by value. flag.Lookup("test.run") is non-nil in every test binary, so presence says nothing: only a
// non-empty value narrows (the coordinator's decision 2).
func narrowed() bool {
	f := flag.Lookup("test.run")
	return f != nil && f.Value.String() != ""
}

func listing() bool {
	f := flag.Lookup("test.list")
	return f != nil && f.Value.String() != ""
}

func TestMain(m *testing.M) {
	flag.Parse()
	// The invocation id is printed at start, before any tuple runs (section 7.4 step 4): a run that dies partway still leaves the id its artifact
	// would have carried, and a locally generated nonce is otherwise visible nowhere.
	if sdk := os.Getenv(envSDK); sdk != "" && !listing() {
		fmt.Fprintf(os.Stderr, "LEG: %s invocation %s\n", sdk, invocation())
	}
	code := m.Run()
	if sdk := os.Getenv(envSDK); sdk != "" && !listing() {
		if problems := finish(sdk, narrowed()); len(problems) != 0 {
			for _, p := range problems {
				fmt.Fprintln(os.Stderr, "LEG:", p)
			}
			code = 1
		}
	}
	os.Exit(code)
}

// finish is the leg's completeness check (section 7.4 steps 3 and 4): the result file must be this run's, for this tree, and hold exactly one
// terminal result per expected tuple. A selected leg whose test never ran has no tuples, so every tuple is missing and the leg fails naming them. An
// `unmeasured` tuple fails the leg, and a `skipped` one does when the toolchain was required.
//
// The header it passes to guard.Fresh is this run's own, as both the artifact and the want header, so Fresh's invocation/head_sha/cases_digest
// comparisons are self-comparisons here and cannot fire: a run this process just produced cannot be stale against itself. What Fresh does for the leg
// is the tuple half (one terminal result per expected tuple, no extra tuple, `partial`). The staleness half is the aggregate's, reading somebody
// else's artifact (S7a), and TestFreshHeaderStalenessIsChecked pins that it works before anything relies on it.
func finish(sdk string, partial bool) []string {
	root, err := runner.RepoRoot()
	if err != nil {
		return []string{"UNMEASURED: " + err.Error()}
	}
	tree, err := guard.LoadTree(root)
	if err != nil {
		return []string{"UNMEASURED: " + err.Error()}
	}
	expected, problems := guard.ExpectedSet(tree, sdk)
	leg.mu.Lock()
	results := slices.Clone(leg.results)
	leg.mu.Unlock()
	header, err := header(root, tree, sdk, partial)
	if err != nil {
		return append(problems, "UNMEASURED: "+err.Error())
	}
	problems = append(problems, guard.Fresh(guard.Results{Header: header, Tuples: results}, header, expected)...)
	problems = append(problems, legFailures(results, toolchainRequired(sdk))...)
	if path := os.Getenv(envResults); path != "" {
		data, err := guard.Results{Header: header, Tuples: results}.Canonical()
		if err == nil {
			err = os.WriteFile(path, data, 0o644)
		}
		if err != nil {
			problems = append(problems, "writing "+path+": "+err.Error())
		}
	}
	return problems
}

// legFailures: an `unmeasured` tuple fails the leg, a `skipped` tuple fails it when CLEAT_REQUIRE_TOOLCHAINS is declared.
func legFailures(results []guard.TupleResult, required bool) []string {
	var out []string
	for _, tr := range results {
		switch {
		case tr.Status == guard.StatusUnmeasured:
			out = append(out, fmt.Sprintf("%s is UNMEASURED: %s", tr.Tuple, tr.Reason))
		case tr.Status == guard.StatusSkipped && required:
			out = append(out, fmt.Sprintf("%s was skipped and %s is declared", tr.Tuple, envToolchains))
		}
	}
	return out
}

func toolchainRequired(name string) bool {
	for _, want := range strings.Split(os.Getenv(envToolchains), ",") {
		if strings.TrimSpace(want) == name {
			return true
		}
	}
	return false
}

// missingPythonTools names the tools a Python component build needs and PATH lacks, or "" when both are there. wasm-tools is a second,
// independent prerequisite: componentize-py alone builds nothing here (scripts/docker/python-toolchain.Dockerfile).
func missingPythonTools() string {
	var missing []string
	for _, tool := range []string{"componentize-py", "wasm-tools"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	return strings.Join(missing, ", ")
}

// requireJavaToolchain is the Java leg's toolchain gate: a missing JDK is a failure when the job declared java and a skip only when nobody asked for it,
// the convention the Go and Python legs use. It is a helper so the skip is one function in the skip budget (scripts/skip-baseline.txt counts per function).
func requireJavaToolchain(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("java"); err != nil {
		if toolchainRequired("java") {
			t.Fatalf("the java toolchain is not installed and %s is declared", envToolchains)
		}
		t.Skip("java is not installed: the Java script guest cannot be built")
	}
}

// missingCSharpTools names what the C# guest's build needs and this machine lacks, or "" when it is there: docker on PATH and a daemon that answers
// (tests/csharp gates the same build on the same two facts). An installed docker with no running daemon is as missing as no docker.
func missingCSharpTools() string {
	if _, err := exec.LookPath("docker"); err != nil {
		return "docker"
	}
	if err := exec.Command("docker", "info").Run(); err != nil { //nolint:gosec // G204: fixed binary and arguments, no variable part.
		return "docker (installed, but `docker info` fails: no daemon is reachable)"
	}
	return ""
}

func header(root string, tree guard.Tree, sdk string, partial bool) (guard.Header, error) {
	return legmeta.Header(root, tree, sdk, invocation(), partial)
}

var (
	invocationOnce sync.Once
	invocationID   string
)

// runIdentity is the invocation id section 7.4 step 4 asks for; legmeta owns the derivation because the aggregate
// composes the same string from the same variables.
func runIdentity(getenv func(string) string) string {
	return legmeta.RunIdentity(getenv)
}

func invocation() string {
	invocationOnce.Do(func() {
		invocationID = legmeta.RunIdentity(os.Getenv)
	})
	return invocationID
}

// TestHostCallConformance runs every tuple of E for the selected SDK through the real engine, the real Wasmtime backend and that SDK's script guest.
func TestHostCallConformance(t *testing.T) {
	sdk := os.Getenv(envSDK)
	if sdk == "" {
		t.Skip(envSDK + " unset: no leg is selected, so nothing is measured")
	}
	switch sdk {
	case "go":
		if _, err := exec.LookPath("go"); err != nil {
			if toolchainRequired("go") {
				t.Fatalf("the go toolchain is not installed and %s is declared", envToolchains)
			}
			t.Skip("go is not installed: the Go script guest cannot be built")
		}
	case "python":
		// The same convention the engine's Python tests use: a missing toolchain is a failure when the job declared python, and a skip only
		// when nobody asked for it (engine/python_wasm_e2e_test.go).
		if missing := missingPythonTools(); missing != "" {
			if toolchainRequired("python") {
				t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the Python guest toolchain is not installed: " + missing)
		}
	case "java":
		requireJavaToolchain(t)
	case "typescript":
		// Gated like Python's: a missing toolchain fails when the job declared typescript and skips only when nobody asked for it. The probe is
		// runner.MissingTypeScriptTools, not a helper here, because the toolchain's name stays out of test files (scripts/check-typescript-tier.py).
		root, err := runner.RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		if missing := runner.MissingTypeScriptTools(root); missing != "" {
			if toolchainRequired("typescript") {
				t.Fatalf("the TypeScript guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the TypeScript guest toolchain is not installed: " + missing)
		}
	case "csharp":
		// The C# guest builds in the pinned .NET SDK container (`cleat build --target csharp`), the way tests/csharp gates it: docker on PATH and a
		// daemon that answers. A job that declared csharp and has neither FAILS; one that did not declare it skips.
		if missing := missingCSharpTools(); missing != "" {
			if toolchainRequired("csharp") {
				t.Fatalf("the C# guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the C# guest toolchain is not installed: " + missing)
		}
	case "rust":
		// The Rust guest builds with cargo for wasm32-unknown-unknown (`cleat build --target rust`). A job that declared rust and has neither FAILS;
		// one that did not declare it skips.
		if missing := runner.MissingRustTools(); missing != "" {
			if toolchainRequired("rust") {
				t.Fatalf("the Rust guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the Rust guest toolchain is not installed: " + missing)
		}
	default:
		t.Fatalf("UNMEASURED: %s=%s, and this tree has the Go, Python, Java, TypeScript, C# and Rust script guests", envSDK, sdk)
	}
	ctx := context.Background()
	root, err := runner.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	tree, err := guard.LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range guard.CheckTree(tree) {
		t.Error(v)
	}
	expected, problems := guard.ExpectedSet(tree, sdk)
	for _, p := range problems {
		t.Error(p)
	}
	var wasm []byte
	switch sdk {
	case "go":
		wasm, err = runner.BuildGoGuest(ctx)
	case "python":
		wasm, err = runner.BuildPythonGuest(ctx)
	case "java":
		wasm, err = runner.BuildJavaGuest(ctx)
	case "typescript":
		wasm, err = runner.BuildTypeScriptGuest(ctx)
	case "csharp":
		wasm, err = runner.BuildCSharpGuest(ctx)
	case "rust":
		wasm, err = runner.BuildRustGuest(ctx)
	}
	if err != nil {
		// A refused project (exit 1) is a finding about the guest; a toolchain that could not run (exit 2) is UNMEASURED. Both fail.
		if errors.Is(err, runner.ErrBuildFailed) {
			t.Fatalf("FAIL: %v", err)
		}
		t.Fatalf("UNMEASURED: %v", err)
	}
	abi := string(tree.Inventory.SDKs[sdk].ABI)
	if u := runner.CheckLanguage(wasm, sdk, abi); u != nil {
		t.Fatal(u)
	}
	// The version word separates a core module from a component; the declared language separates two component SDKs. A Python leg handed a C#
	// component would pass the first and measure C# twice (section 5.2).
	if u := runner.CheckDeclaredLanguage(wasm, sdk); u != nil {
		t.Fatal(u)
	}
	env := &runner.Env{Tree: tree, SDK: sdk, Wasm: wasm}
	if abi == "core" {
		// ImportsOf parses core modules only, and a component imports the whole world, so it is meaningless there. Env.Imports nil already means
		// "use the guest's own outcomes" (leg.go), which is what a component leg wants.
		imports, err := runner.ImportsOf(wasm)
		if err != nil {
			t.Fatal(err)
		}
		if sdk == "typescript" || sdk == "rust" || sdk == "java" {
			// A TypeScript module links the whole runtime whatever the guest calls, so its import set cannot say which bindings the guest has.
			// Rust and Java link `cleat_defer_phase` for their own defer drain whether or not an arm calls it (cleat#5242), so for that op
			// the import is the drain's and not an arm's: NoArm names it and the import leaves the set. The same filter also removes every
			// other NoArm op's identity for these SDKs (`side_effect` where one is linked, and `interrupt_requested` on Java), so a step of one in a defer
			// body is counted `unsupported` on Rust and Java. `cleat_fetch` was on that list until cleat#5233 gave Rust and Java a fetch arm.
			imports = runner.ArmImports(tree, sdk, imports)
		}
		env.Imports = imports
	} else {
		sources, returnsWord, err := runner.ComponentSources(root)
		if err != nil {
			t.Fatalf("UNMEASURED: %v", err)
		}
		env.Sources, env.ReturnsWord = sources, returnsWord
	}
	probe, err := runner.RunProbe(ctx, tree, sdk, wasm, wasm, "probe", runner.ProbeScript("probe", false), runner.ProbeScript("probe", false))
	if err != nil {
		t.Fatal(err)
	}
	var results []guard.TupleResult
	reported := make(map[guard.Tuple]bool)
	for _, tuple := range expected {
		t.Run(tuple.String(), func(t *testing.T) {
			var tr guard.TupleResult
			if probe != nil {
				tr = guard.TupleResult{Tuple: tuple, Status: guard.StatusUnmeasured, Reason: probe.Reason}
			} else {
				tr = env.RunTuple(ctx, tuple)
			}
			results = append(results, tr)
			switch tr.Status {
			case guard.StatusFail:
				reported[tuple] = true
				t.Errorf("%s", tr.Reason)
			case guard.StatusUnmeasured:
				t.Errorf("UNMEASURED: %s", tr.Reason)
			default:
				t.Logf("%s %s", tr.Status, tr.Reason)
			}
		})
	}
	// The statuses that need the whole leg: an unsupported tuple is accepted only where it was declared, and a credit needs its siblings.
	before := results
	results, violations := runner.ApplyUnsupported(tree, sdk, results)
	for i, tr := range results {
		if tr.Status == guard.StatusFail && before[i].Status != guard.StatusFail {
			reported[tr.Tuple] = true
			t.Errorf("%s: %s", tr.Tuple, tr.Reason)
		}
	}
	for _, v := range violations {
		t.Error(v)
	}
	results = runner.ApplyCredits(tree, results)
	for _, tr := range results {
		if tr.Status == guard.StatusFail && !reported[tr.Tuple] {
			t.Errorf("%s: %s", tr.Tuple, tr.Reason)
		}
	}
	leg.mu.Lock()
	leg.results = results
	leg.mu.Unlock()
}
