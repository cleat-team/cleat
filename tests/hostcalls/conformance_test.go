//go:build cgo

package hostcalls

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	"github.com/cleat-team/cleat/tests/hostcalls/runner"
)

// The leg is selected by CLEAT_HOSTCALLS_SDK (design section 7.1), not by -run: a -run filter narrows what runs and says nothing about what was
// expected, which is the one thing a completeness check must know. CI wiring is S7a's.
const (
	envSDK        = "CLEAT_HOSTCALLS_SDK"
	envResults    = "CLEAT_HOSTCALLS_RESULTS"
	envInvocation = "CLEAT_HOSTCALLS_INVOCATION"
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

func header(root string, tree guard.Tree, sdk string, partial bool) (guard.Header, error) {
	sha, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return guard.Header{}, fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	files := make(map[string][]byte)
	for path := range tree.Cases {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return guard.Header{}, err
		}
		files[path] = data
	}
	for _, name := range []string{"calls.json", "inventory.json", "known-failures.json"} {
		data, err := os.ReadFile(filepath.Join(root, "tests/hostcalls", name))
		if err != nil {
			return guard.Header{}, err
		}
		files["tests/hostcalls/"+name] = data
	}
	return guard.Header{Invocation: invocation(), HeadSHA: strings.TrimSpace(string(sha)), SDK: sdk, Schema: guard.ResultsSchema, CasesDigest: guard.CasesDigest(files), Partial: partial}, nil
}

var (
	invocationOnce sync.Once
	invocationID   string
)

// runIdentity is the invocation id section 7.4 step 4 asks for, in the order the design gives it: an explicit CLEAT_HOSTCALLS_INVOCATION, then the CI
// run identity, then a random nonce this process prints at start. The CI form is `<GITHUB_RUN_ID>.<GITHUB_RUN_ATTEMPT>`, so two attempts of one run
// are two invocations; the aggregate (S7a) composes the same string from the same variables.
func runIdentity(getenv func(string) string) string {
	if v := getenv(envInvocation); v != "" {
		return v
	}
	if run := getenv("GITHUB_RUN_ID"); run != "" {
		if attempt := getenv("GITHUB_RUN_ATTEMPT"); attempt != "" {
			return run + "." + attempt
		}
		return run
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func invocation() string {
	invocationOnce.Do(func() {
		invocationID = runIdentity(os.Getenv)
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
	default:
		t.Fatalf("UNMEASURED: %s=%s, and this slice has the Go and Python script guests (S5-S6 add the others)", envSDK, sdk)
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
	}
	if err != nil {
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
	if sdk == "go" {
		// ImportsOf parses core modules only, and a component imports the whole world, so it is meaningless there. Env.Imports nil already means
		// "use the guest's own outcomes" (leg.go), which is what a component leg wants.
		imports, err := runner.ImportsOf(wasm)
		if err != nil {
			t.Fatal(err)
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
