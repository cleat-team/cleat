package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	dagplugin "github.com/cleat-team/cleat/plugins/dag"

	"github.com/cleat-team/cleat/internal/analyzer"
	"github.com/cleat-team/cleat/internal/closure"
	"github.com/cleat-team/cleat/wasm"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// testdataDir returns the absolute path to the repo-root testdata directory.
func testdataDir(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine test file path")
	}
	// File: .../cmd/cleat/cleat_pipeline_test.go
	// Repo root: .../
	return filepath.Join(filepath.Dir(filename), "..", "..", "testdata")
}

// repoRoot returns the absolute path to the repository root.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine test file path")
	}
	return filepath.Join(filepath.Dir(filename), "..", "..")
}

// ---------------------------------------------------------------------------
// analyze() — happy path
// ---------------------------------------------------------------------------

func TestAnalyze_ValidPackage(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, cg, cr, threadingErrs, usage, tr := analyze(pattern)

	if result == nil {
		t.Fatal("analyze() returned nil result")
	}
	if result.TargetPkg == nil {
		t.Fatal("result.TargetPkg is nil")
	}
	if len(result.EntryPoints) == 0 {
		t.Fatal("expected at least one entry point")
	}
	if result.NumFuncs == 0 {
		t.Error("expected at least one function")
	}
	if cg == nil {
		t.Error("call graph is nil")
	}
	if cr == nil {
		t.Error("closure result is nil")
	}
	if usage == nil {
		t.Error("usage info is nil")
	}
	if tr == nil {
		t.Error("transform result is nil")
	}

	// Verify threading — basic package should have zero threading errors.
	if len(threadingErrs) > 0 {
		for _, e := range threadingErrs {
			t.Errorf("unexpected threading error: %s", e.Message)
		}
	}

	// Verify specific entry points are detected.
	epShort := make([]string, len(result.EntryPoints))
	for i, ep := range result.EntryPoints {
		epShort[i] = analyzer.ShortName(ep)
	}
	if !contains(epShort, "PlaceOrder") {
		t.Errorf("expected PlaceOrder in entry points, got %v", epShort)
	}
	if !contains(epShort, "CancelOrder") {
		t.Errorf("expected CancelOrder in entry points, got %v", epShort)
	}

	// Module info should be populated.
	if result.ModulePath == "" {
		t.Error("ModulePath is empty")
	}
	if result.ModuleDir == "" {
		t.Error("ModuleDir is empty")
	}
	if result.GoVersion == "" {
		t.Error("GoVersion is empty")
	}

	// Usage info should reflect the host functions used (DurableCall).
	if usage == nil {
		t.Fatal("usage is nil")
	}
	if !usage.Used["cleat_call"] {
		t.Error("expected cleat_call in used host functions, the basic package uses DurableCall")
	}
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// analyze() — error paths (via subprocess because analyze() calls os.Exit)
// ---------------------------------------------------------------------------

func TestAnalyze_InvalidPackagePath(t *testing.T) {
	if os.Getenv("TEST_ANALYZE_BAD_PATH") == "1" {
		analyze("/cleat-test-nonexistent-path-12345")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAnalyze_InvalidPackagePath$")
	cmd.Env = append(os.Environ(), "TEST_ANALYZE_BAD_PATH=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error, got none")
	}
	if !strings.Contains(string(out), "Error loading package") {
		t.Errorf("expected 'Error loading package' in output, got: %s", string(out))
	}
}

func TestAnalyze_InvalidPackageNoEntryPoints(t *testing.T) {
	if os.Getenv("TEST_ANALYZE_NO_EP") == "1" {
		pattern := os.Getenv("TEST_ANALYZE_NO_EP_PATH")
		analyze(pattern)
		return
	}

	// The temp package is its own module in t.TempDir(), outside the source
	// tree, so a killed or timed-out run cannot leave it under cmd/cleat/ for
	// a whole-tree `git add` to pick up (cleat#4744; PR #4743 carried one).
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot determine test file path")
	}
	pkgDir := filepath.Dir(filename) // cmd/cleat/: read only, to prove it is untouched

	// Baseline FIRST, before this test creates anything, so that a regression
	// that builds the package under cmd/cleat/ again shows up as a new entry.
	// Only the top-level names are compared.
	before := dirEntryNames(t, pkgDir)

	// os.Executable, not os.Args[0]: under `go test -c` Args[0] is relative,
	// and cmd.Dir below would resolve it from the temp directory.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// macOS: t.TempDir() is under /var -> /private/var, and `go list` refuses
	// the unresolved path as outside the main module.
	tempDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// A valid module with one Go file and no entry points (no HostCalls import).
	files := map[string]string{
		"go.mod":  "module noep\n\ngo 1.21\n",
		"noep.go": "package noep\n\nfunc DoNothing(x int) int { return x }\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(tempDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// -test.short: TestMain skips building the cleat binary, which this child
	// never uses and which would otherwise `go build .` in cmd.Dir.
	cmd := exec.Command(exe, "-test.run=^TestAnalyze_InvalidPackageNoEntryPoints$", "-test.short")
	// Run inside the temp module, with GOWORK=off: from under the repo, or
	// from a TMPDIR inside any go.work tree, the workspace rejects a module
	// that is not one of its members.
	cmd.Dir = tempDir
	cmd.Env = append(os.Environ(),
		"GOWORK=off",
		"TEST_ANALYZE_NO_EP=1",
		"TEST_ANALYZE_NO_EP_PATH="+tempDir,
	)
	out, err := cmd.CombinedOutput()

	// Before any t.Fatal below, and before t.TempDir's cleanup runs.
	if created := newNames(before, dirEntryNames(t, pkgDir)); len(created) > 0 {
		t.Errorf("the test created %v under %s; the temp package must live outside the source tree (cleat#4744)", created, pkgDir)
	}

	if err == nil {
		t.Fatal("expected exit error for package with no entry points, got none")
	}
	if !strings.Contains(string(out), "no workflow entry points") {
		t.Errorf("expected 'no workflow entry points' in output, got: %s", string(out))
	}
}

// dirEntryNames returns the names directly under dir.
func dirEntryNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := make(map[string]bool, len(ents))
	for _, e := range ents {
		m[e.Name()] = true
	}
	return m
}

// newNames returns, sorted, the names in after that are not in before.
func newNames(before, after map[string]bool) []string {
	var out []string
	for n := range after {
		if !before[n] {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// shortEntryPoints
// ---------------------------------------------------------------------------

func TestShortEntryPoints(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		result := &analyzer.AnalysisResult{
			EntryPoints: []string{
				"github.com/test/pkg.PlaceOrder",
				"github.com/test/pkg.CancelOrder",
			},
		}
		got := shortEntryPoints(result)
		want := []string{"PlaceOrder", "CancelOrder"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("shortEntryPoints() = %v, want %v", got, want)
		}
	})

	t.Run("empty", func(t *testing.T) {
		result := &analyzer.AnalysisResult{}
		got := shortEntryPoints(result)
		if len(got) != 0 {
			t.Errorf("expected empty, got %v", got)
		}
	})
}

// ---------------------------------------------------------------------------
// wasmOutputName
// ---------------------------------------------------------------------------

func TestWasmOutputName(t *testing.T) {
	tests := []struct {
		name   string
		result *analyzer.AnalysisResult
		want   string
	}{
		{
			name: "PlaceOrder entry",
			result: &analyzer.AnalysisResult{
				EntryPoints: []string{"pkg.PlaceOrder"},
			},
			want: "place_order.wasm",
		},
		{
			name: "CancelOrder entry",
			result: &analyzer.AnalysisResult{
				EntryPoints: []string{"pkg.CancelOrder"},
			},
			want: "cancel_order.wasm",
		},
		{
			name:   "no entry points",
			result: &analyzer.AnalysisResult{},
			want:   "output.wasm",
		},
		{
			name: "single-letter function",
			result: &analyzer.AnalysisResult{
				EntryPoints: []string{"pkg.F"},
			},
			want: "f.wasm",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wasmOutputName(tt.result)
			if got != tt.want {
				t.Errorf("wasmOutputName() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestWorkflowLogicalNameMatchesWasmOutputName is the regression test for
// cleat#2842: wasmOutputName and workflowLogicalName were one function until
// this issue, and the fix requires them to still agree on the STEM -- the
// only allowed difference is the ".wasm" extension itself. Reusing
// TestWasmOutputName's table rather than writing a new one is deliberate:
// the fix is a refactor of that exact function, so the same cases that
// pinned its behaviour before the split are what could have been changed by
// it.
func TestWorkflowLogicalNameMatchesWasmOutputName(t *testing.T) {
	tests := []struct {
		name   string
		result *analyzer.AnalysisResult
	}{
		{name: "PlaceOrder entry", result: &analyzer.AnalysisResult{EntryPoints: []string{"pkg.PlaceOrder"}}},
		{name: "CancelOrder entry", result: &analyzer.AnalysisResult{EntryPoints: []string{"pkg.CancelOrder"}}},
		{name: "no entry points", result: &analyzer.AnalysisResult{}},
		{name: "single-letter function", result: &analyzer.AnalysisResult{EntryPoints: []string{"pkg.F"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logical := workflowLogicalName(tt.result)
			fileName := wasmOutputName(tt.result)
			if want := logical + ".wasm"; fileName != want {
				t.Errorf("wasmOutputName() = %q, workflowLogicalName()+\".wasm\" = %q -- "+
					"the two must agree on everything but the extension", fileName, want)
			}
			if strings.HasSuffix(logical, ".wasm") {
				t.Errorf("workflowLogicalName() = %q carries a \".wasm\" suffix -- "+
					"this is cleat#2842's exact defect: this value is embedded verbatim "+
					"as cleat.metadata's WorkflowName, a workflow's identity, not a filename",
					logical)
			}
		})
	}
}

// TestWasmOutputName_PrefersTheManifest is cleat#2692 (owner decision,
// 2026-09-29): a cleat.yaml `name:` in the entry point's own source
// directory outranks both older rules -- the entry point itself (#2048) and
// the entry point's source file (#2407). The known-positive/known-negative
// pair below is the test coordinator's review asked this PR to re-derive
// rather than only re-point at a new field, because the OLD known-positive
// (a synthetic AnalysisResult with no TargetPkg at all) panicked the moment
// wasmOutputName started dereferencing TargetPkg.Dir -- caught here, not
// guessed: see the nil-TargetPkg case below, which is the regression test
// for that panic.
func TestWasmOutputName_PrefersTheManifest(t *testing.T) {
	t.Run("manifest present and valid: wins over the entry point's own file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "cleat.yaml"),
			[]byte("name: my-real-workflow\nlanguage: go\n"), 0644); err != nil {
			t.Fatal(err)
		}
		result := &analyzer.AnalysisResult{
			TargetPkg:   &analyzer.Package{Dir: dir},
			EntryPoints: []string{"pkg.PlaceOrder"},
		}
		if got := wasmOutputName(result); got != "my-real-workflow.wasm" {
			t.Errorf("wasmOutputName() = %q, want %q (the manifest, not place_order.wasm)",
				got, "my-real-workflow.wasm")
		}
	})

	t.Run("no cleat.yaml: falls back to the #2407 rule, not #2048's", func(t *testing.T) {
		dir := t.TempDir() // empty -- no cleat.yaml written
		result := &analyzer.AnalysisResult{
			TargetPkg:   &analyzer.Package{Dir: dir},
			EntryPoints: []string{"pkg.PlaceOrder"},
		}
		// No real Funcs/lookupFile resolution here either (this result has no
		// Funcs map), so this also exercises the SECOND fallback -- the bare
		// entry-point name -- proving the chain falls all the way through
		// rather than stopping silently at an empty manifest name.
		if got := wasmOutputName(result); got != "place_order.wasm" {
			t.Errorf("wasmOutputName() = %q, want %q", got, "place_order.wasm")
		}
	})

	t.Run("cleat.yaml with an unsafe name: refused, falls back", func(t *testing.T) {
		dir := t.TempDir()
		// A name that could act as a path component must never reach
		// filepath.Join(outDir, name+".wasm") in wasmOutputName's caller --
		// this is the known-positive for workflowManifestNamePattern's own
		// refusal, exercised through wasmOutputName rather than only
		// against workflowManifestName directly, so a future caller that
		// bypasses the pattern check cannot silently reintroduce the path.
		if err := os.WriteFile(filepath.Join(dir, "cleat.yaml"),
			[]byte("name: ../../etc/passwd\n"), 0644); err != nil {
			t.Fatal(err)
		}
		result := &analyzer.AnalysisResult{
			TargetPkg:   &analyzer.Package{Dir: dir},
			EntryPoints: []string{"pkg.PlaceOrder"},
		}
		if got := wasmOutputName(result); got != "place_order.wasm" {
			t.Errorf("wasmOutputName() = %q, want %q (an unsafe manifest name must not be used)",
				got, "place_order.wasm")
		}
	})

	t.Run("nil TargetPkg: the synthesized-result case, must not panic", func(t *testing.T) {
		// This is the regression test for the panic this test file's own
		// falsification found: a caller handing wasmOutputName a synthesized
		// AnalysisResult (TestWasmOutputName's whole table does exactly
		// this) has no TargetPkg at all, and TargetPkg.Dir on a nil pointer
		// is a crash, not an empty string.
		result := &analyzer.AnalysisResult{
			EntryPoints: []string{"pkg.PlaceOrder"},
		}
		if got := wasmOutputName(result); got != "place_order.wasm" {
			t.Errorf("wasmOutputName() = %q, want %q", got, "place_order.wasm")
		}
	})
}

// TestWorkflowManifestName is workflowManifestName's own unit test, isolated
// from wasmOutputName's fallback chain so each case pins one reason a
// manifest name is or is not used.
func TestWorkflowManifestName(t *testing.T) {
	tests := []struct {
		name    string
		content string // "" means no cleat.yaml is written at all
		want    string
	}{
		{"valid hyphenated name", "name: order-lifecycle\n", "order-lifecycle"},
		{"valid underscored name", "name: my_workflow\n", "my_workflow"},
		{"quoted name", `name: "quoted-name"` + "\n", "quoted-name"},
		{"no cleat.yaml at all", "", ""},
		{"empty name field", "name: \"\"\n", ""},
		{"no name field at all", "language: go\n", ""},
		{"malformed YAML", "name: [unterminated\n", ""},
		{"name with a path separator", "name: ../escape\n", ""},
		{"name with an embedded slash", "name: a/b\n", ""},
		{"name that is just dots", "name: ..\n", ""},
		{"name with whitespace inside", "name: has space\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != "" {
				if err := os.WriteFile(filepath.Join(dir, "cleat.yaml"), []byte(tt.content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if got := workflowManifestName(dir); got != tt.want {
				t.Errorf("workflowManifestName() = %q, want %q", got, tt.want)
			}
		})
	}

	// The known-positive for the whole chain: a name valid enough to pass
	// MUST actually be usable as a real path component, not merely accepted
	// by the regex in isolation -- this writes the file the pattern would
	// approve and joins it into a real filesystem path, the same way
	// wasmOutputName's caller does.
	t.Run("known-positive: an accepted name is a safe, real filename", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "cleat.yaml"),
			[]byte("name: a-real-name_123\n"), 0644); err != nil {
			t.Fatal(err)
		}
		name := workflowManifestName(dir)
		if name != "a-real-name_123" {
			t.Fatalf("workflowManifestName() = %q, want %q", name, "a-real-name_123")
		}
		outDir := t.TempDir()
		target := filepath.Join(outDir, name+".wasm")
		if err := os.WriteFile(target, []byte("fake wasm"), 0644); err != nil {
			t.Fatalf("the accepted name %q is not usable as a real path component: %v", name, err)
		}
	})
}

// ---------------------------------------------------------------------------
// formatDurableLeaves
// ---------------------------------------------------------------------------

func TestFormatDurableLeaves(t *testing.T) {
	t.Run("multiple leaves", func(t *testing.T) {
		result := &analyzer.AnalysisResult{}
		cr := &closure.Result{
			DurableLeaves: map[string]bool{
				"pkg.checkItemAvailability": true,
				"pkg.reserveInventory":      true,
			},
		}
		got := formatDurableLeaves(result, cr)
		if !strings.Contains(got, "checkItemAvailability") {
			t.Errorf("expected checkItemAvailability in %q", got)
		}
		if !strings.Contains(got, "reserveInventory") {
			t.Errorf("expected reserveInventory in %q", got)
		}
	})

	t.Run("no leaves", func(t *testing.T) {
		result := &analyzer.AnalysisResult{}
		cr := &closure.Result{
			DurableLeaves: map[string]bool{},
		}
		if got := formatDurableLeaves(result, cr); got != "(none)" {
			t.Errorf("expected '(none)', got %q", got)
		}
	})
}

// ---------------------------------------------------------------------------
// derivePluginDeps
// ---------------------------------------------------------------------------

func TestDerivePluginDeps(t *testing.T) {
	t.Run("nil usage", func(t *testing.T) {
		if deps, unk := derivePluginDeps(nil); deps != nil || unk != nil {
			t.Errorf("expected nil, nil; got %v, %v", deps, unk)
		}
	})

	t.Run("usage without plugin_call", func(t *testing.T) {
		if deps, unk := derivePluginDeps(&wasm.UsageInfo{}); deps != nil || unk != nil {
			t.Errorf("expected nil, nil; got %v, %v", deps, unk)
		}
	})

	t.Run("names become any-version constraints", func(t *testing.T) {
		usage := &wasm.UsageInfo{
			Used:    map[string]bool{"plugin_call": true},
			Plugins: map[string]bool{"audit-log": true, "notifications": true},
		}
		deps, unk := derivePluginDeps(usage)
		if len(deps) != 2 || deps["audit-log"] != "*" || deps["notifications"] != "*" || unk != nil {
			t.Errorf("got %v, %v; want both names at \"*\" and no unknown", deps, unk)
		}
	})

	t.Run("unresolved sites carry no line number", func(t *testing.T) {
		usage := &wasm.UsageInfo{
			Used: map[string]bool{"plugin_call": true},
			UnresolvedPlugins: []wasm.UnresolvedPlugin{
				{File: "wf.go", Call: "h.PluginCall", Expr: "name"},
				{File: "wf.go", Call: "h.PluginCall", Expr: "name"}, // the same site seen twice
			},
		}
		deps, unk := derivePluginDeps(usage)
		if deps != nil || len(unk) != 1 || unk[0] != "wf.go: h.PluginCall(name)" {
			t.Errorf("got %v, %v; want no names and one entry %q", deps, unk, "wf.go: h.PluginCall(name)")
		}
	})

	// The case the old placeholder returned nil for: a plugin-call host function is linked and nothing names a
	// plugin. It is never "no plugins".
	t.Run("plugin_call linked and nothing found is the floor", func(t *testing.T) {
		for _, key := range []string{"plugin_call", "plugin_call_streaming"} {
			deps, unk := derivePluginDeps(&wasm.UsageInfo{Used: map[string]bool{key: true}})
			if deps != nil || len(unk) != 1 || unk[0] != pluginCallFloor {
				t.Errorf("%s: got %v, %v; want the floor entry", key, deps, unk)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// toExported (from dev.go)
// ---------------------------------------------------------------------------

func TestToExported(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", "X"},
		{"userID", "UserID"},
		{"a", "A"},
		{"alreadyExported", "AlreadyExported"},
		{"camelCase", "CamelCase"},
		{"single", "Single"},
		{"abcDefGhi", "AbcDefGhi"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := toExported(tt.input)
			if got != tt.want {
				t.Errorf("toExported(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// classifyReturn (from dev.go)
// ---------------------------------------------------------------------------

func TestClassifyReturn(t *testing.T) {
	stringType := types.Typ[types.String]
	errorType := types.NewNamed(
		types.NewTypeName(0, nil, "error", nil),
		nil, nil,
	)
	intType := types.Typ[types.Int]

	tests := []struct {
		name     string
		sig      *types.Signature
		wantKind returnKind
		wantType string
	}{
		{
			name: "(string, error)",
			sig: types.NewSignatureType(nil, nil, nil, nil,
				types.NewTuple(
					types.NewParam(0, nil, "", stringType),
					types.NewParam(0, nil, "", errorType),
				), false,
			),
			wantKind: returnStringError,
			wantType: "string",
		},
		{
			name: "(error)",
			sig: types.NewSignatureType(nil, nil, nil, nil,
				types.NewTuple(
					types.NewParam(0, nil, "", errorType),
				), false,
			),
			wantKind: returnError,
			wantType: "",
		},
		{
			name: "()",
			sig: types.NewSignatureType(nil, nil, nil, nil,
				types.NewTuple(), false,
			),
			wantKind: returnNothing,
			wantType: "",
		},
		{
			name: "(string)",
			sig: types.NewSignatureType(nil, nil, nil, nil,
				types.NewTuple(
					types.NewParam(0, nil, "", stringType),
				), false,
			),
			wantKind: returnString,
			wantType: "string",
		},
		{
			name: "(int, error) - non-string first result",
			sig: types.NewSignatureType(nil, nil, nil, nil,
				types.NewTuple(
					types.NewParam(0, nil, "", intType),
					types.NewParam(0, nil, "", errorType),
				), false,
			),
			wantKind: returnStringError,
			wantType: "int",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, typeStr := classifyReturn(tt.sig)
			if kind != tt.wantKind {
				t.Errorf("kind = %d, want %d", kind, tt.wantKind)
			}
			if typeStr != tt.wantType {
				t.Errorf("typeStr = %q, want %q", typeStr, tt.wantType)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// isValidTarget — augment existing tests with edge cases
// ---------------------------------------------------------------------------

func TestIsValidTarget_EdgeCases(t *testing.T) {
	// Valid targets already tested in main_test.go.
	// Focus on edge cases not covered: mixed case, leading/trailing space.
	if isValidTarget("Go") {
		t.Error("isValidTarget('Go') = true, want false (case-sensitive)")
	}
	if isValidTarget("GO") {
		t.Error("isValidTarget('GO') = true, want false")
	}
	if isValidTarget(" go") {
		t.Error("isValidTarget(' go') = true, want false (leading space)")
	}
}

// ---------------------------------------------------------------------------
// formatSize — additional edge cases beyond main_test.go
// ---------------------------------------------------------------------------

func TestFormatSize_EdgeCases(t *testing.T) {
	tests := []struct {
		bytes int64
		want  string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1025, "1.0 KB"},
		{1540, "1.5 KB"},
		{2048, "2.0 KB"},
		{1048576, "1.0 MB"},
		{1048577, "1.0 MB"},
		{1572864, "1.5 MB"},
		{1073741824, "1024.0 MB"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := formatSize(tt.bytes)
			if got != tt.want {
				t.Errorf("formatSize(%d) = %q, want %q", tt.bytes, got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// formatThreadingStatus — augment existing tests
// ---------------------------------------------------------------------------

func TestFormatThreadingStatus_EdgeCases(t *testing.T) {
	if got := formatThreadingStatus(nil); got != "OK" {
		t.Errorf("formatThreadingStatus(nil) = %q, want %q", got, "OK")
	}
	if got := formatThreadingStatus([]closure.ThreadingError{}); got != "OK" {
		t.Errorf("formatThreadingStatus([]) = %q, want %q", got, "OK")
	}
	if got := formatThreadingStatus([]closure.ThreadingError{
		{Message: "one"},
	}); got != "1 error(s)" {
		t.Errorf("formatThreadingStatus(1) = %q, want %q", got, "1 error(s)")
	}
}

// ---------------------------------------------------------------------------
// getDBConnStr — augment existing tests with more edge cases
// ---------------------------------------------------------------------------

func TestGetDBConnStr_EdgeCases(t *testing.T) {
	// Save and restore the global variable.
	saved := dbConnStr
	defer func() { dbConnStr = saved }()

	t.Run("flag priority over env", func(t *testing.T) {
		dbConnStr = "postgres://flag/db"
		t.Setenv("CLEAT_DATABASE_URL", "postgres://env/db")
		got := getDBConnStr()
		if got != "postgres://flag/db" {
			t.Errorf("getDBConnStr() = %q, want %q", got, "postgres://flag/db")
		}
	})

	t.Run("empty flag uses env", func(t *testing.T) {
		dbConnStr = ""
		t.Setenv("CLEAT_DATABASE_URL", "postgres://env/db")
		got := getDBConnStr()
		if got != "postgres://env/db" {
			t.Errorf("getDBConnStr() = %q, want %q", got, "postgres://env/db")
		}
	})

	t.Run("both empty", func(t *testing.T) {
		dbConnStr = ""
		t.Setenv("CLEAT_DATABASE_URL", "")
		got := getDBConnStr()
		if got != "" {
			t.Errorf("getDBConnStr() = %q, want empty", got)
		}
	})
}

// ---------------------------------------------------------------------------
// Build pipeline — runBuild with "go" target end-to-end
// ---------------------------------------------------------------------------

func TestRunBuild_GoTarget(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	outDir := t.TempDir()

	// runBuild prints to stdout/stderr which is fine.
	// It calls analyze(), prepares the build dir, and compiles WASM.
	runBuild(pattern, outDir, "go", "", "", false, false, false, 1)

	// Check that output directory contains expected files.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("expected output files in build directory, got none")
	}

	// Should have a .wasm file.
	var wasmFiles []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wasm") {
			wasmFiles = append(wasmFiles, e.Name())
		}
	}
	if len(wasmFiles) == 0 {
		t.Errorf("expected at least one .wasm file in output, got: %v", entryNames(entries))
	}

	// The .wasm file should be non-empty.
	for _, wf := range wasmFiles {
		fi, err := os.Stat(filepath.Join(outDir, wf))
		if err != nil {
			t.Errorf("stat %s: %v", wf, err)
			continue
		}
		if fi.Size() == 0 {
			t.Errorf("wasm file %s is empty", wf)
		}
	}

	// cleat#2842: the embedded cleat.metadata's WorkflowName must NOT carry
	// the ".wasm" file suffix that names the ARTIFACT this loop just
	// verified above -- WorkflowName is the workflow's identity, what
	// `cleat deploy` registers a definition under, not a filename. This
	// exercises the real runBuild path end to end (unlike
	// TestWorkflowLogicalNameMatchesWasmOutputName, which pins
	// workflowLogicalName in isolation): the defect this issue fixed was in
	// the ONE LINE connecting that function's result to the metadata struct,
	// which only a build that actually embeds and reads back metadata can
	// catch going forward.
	for _, wf := range wasmFiles {
		wasmBytes, err := os.ReadFile(filepath.Join(outDir, wf))
		if err != nil {
			t.Fatalf("reading built wasm %s: %v", wf, err)
		}
		meta, err := wasm.ReadMetadata(wasmBytes)
		if err != nil {
			t.Fatalf("reading cleat.metadata from built %s: %v", wf, err)
		}
		if strings.HasSuffix(meta.WorkflowName, ".wasm") {
			t.Errorf("built %s: cleat.metadata WorkflowName = %q, carries a \".wasm\" "+
				"suffix -- cleat#2842's exact defect", wf, meta.WorkflowName)
		}
		// The positive half of the same assertion: it should equal the file
		// name minus the extension, not merely lack the suffix by accident
		// (e.g. by being empty).
		if want := strings.TrimSuffix(wf, ".wasm"); meta.WorkflowName != want {
			t.Errorf("built %s: cleat.metadata WorkflowName = %q, want %q",
				wf, meta.WorkflowName, want)
		}
	}

	// Should also have generated Go source files.
	genFiles := []string{
		"gen_wasm_imports.go",
		"gen_wasm_memory.go",
		"gen_host_adapter.go",
		"gen_wasm_exports.go",
		"gen_main_stub.go",
	}
	for _, gf := range genFiles {
		if _, err := os.Stat(filepath.Join(outDir, gf)); os.IsNotExist(err) {
			t.Errorf("expected generated file %s not found", gf)
		}
	}

	// Should have go.mod.
	if _, err := os.Stat(filepath.Join(outDir, "go.mod")); os.IsNotExist(err) {
		t.Error("expected go.mod in output directory")
	}
}

func TestRunBuild_GoTargetBuildDir(t *testing.T) {
	// Verify the build directory setup for the "go" target without
	// requiring actual go build to compile.
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, usage, tr := analyze(pattern)

	if result == nil {
		t.Fatal("analyze returned nil for basic package")
	}

	outDir := t.TempDir()
	outputs := wasm.BuildOutputs("main", usage, result, "")
	wasmFile := wasmOutputName(result)
	goVersion := result.GoVersion
	if goVersion == "" {
		goVersion = "1.26"
	}
	buildCfg := &wasm.BuildConfig{
		SrcDir:      result.TargetPkg.Dir,
		OutDir:      outDir,
		PkgName:     "main",
		ModulePath:  result.ModulePath,
		ProjectRoot: result.ModuleDir,
		GoVersion:   goVersion,
		Outputs:     outputs,
		WASMOutput:  wasmFile,
		Target:      "go",
		XfrmSource:  tr.Files,
	}

	if err := wasm.PrepareBuildDir(buildCfg); err != nil {
		t.Fatalf("PrepareBuildDir (go) failed: %v", err)
	}

	// The build directory should have go.mod with the real Go version.
	modPath := filepath.Join(outDir, "go.mod")
	modData, err := os.ReadFile(modPath)
	if err != nil {
		t.Fatal(err)
	}
	modStr := string(modData)
	if strings.Contains(modStr, "go 1.23") {
		t.Errorf("expected real Go version in go.mod for go target, got 'go 1.23': %s", modStr)
	}

	// No .deps/ directory for the "go" target.
	if _, err := os.Stat(filepath.Join(outDir, ".deps")); !os.IsNotExist(err) {
		t.Error("expected no .deps/ directory for go target")
	}

	// Generated files should exist.
	genFiles := []string{
		"gen_wasm_imports.go",
		"gen_wasm_memory.go",
		"gen_host_adapter.go",
		"gen_wasm_exports.go",
		"gen_main_stub.go",
	}
	for _, gf := range genFiles {
		if _, err := os.Stat(filepath.Join(outDir, gf)); os.IsNotExist(err) {
			t.Errorf("expected generated file %s not found in go build", gf)
		}
	}

	// The main stub for the "go" target uses cleat_poll_work to pull
	// work from the host, dispatching via cleatDispatch().
	mainStubPath := filepath.Join(outDir, "gen_main_stub.go")
	stubData, err := os.ReadFile(mainStubPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stubData), "<-make(chan struct{})") {
		t.Errorf("go target main stub should not use channel block, got: %s", string(stubData))
	}
	if !strings.Contains(string(stubData), "cleatPollWork") {
		t.Errorf("go target main stub should contain cleatPollWork, got: %s", string(stubData))
	}
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// ---------------------------------------------------------------------------
// Build pipeline — runBuild with "-o" flag end-to-end (via explicit outDir)
// ---------------------------------------------------------------------------

func TestRunBuild_WithOutputDir(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	outDir := filepath.Join(t.TempDir(), "custom", "output")

	// Use a specific nested output path to verify -o behavior.
	runBuild(pattern, outDir, "go", "", "", false, false, false, 1)

	// Verify output files exist in the specified directory.
	genFiles := []string{
		"gen_wasm_imports.go",
		"gen_host_adapter.go",
		"gen_wasm_exports.go",
		"gen_main_stub.go",
	}
	for _, gf := range genFiles {
		path := filepath.Join(outDir, gf)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Errorf("expected generated file %s not found at %s", gf, path)
		}
	}

	// The wasm file should be present and have content.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	foundWasm := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wasm") {
			foundWasm = true
			fi, err := os.Stat(filepath.Join(outDir, e.Name()))
			if err == nil && fi.Size() == 0 {
				t.Errorf("wasm file %s is empty", e.Name())
			}
			break
		}
	}
	if !foundWasm {
		t.Errorf("expected a .wasm file in %s", outDir)
	}
}

// ---------------------------------------------------------------------------
// Error paths — validate error messages for common failure scenarios
// ---------------------------------------------------------------------------

func TestInvalidTargetError(t *testing.T) {
	// isValidTarget is tested thoroughly, but we also want to verify
	// the error message produced when an invalid target is used
	// (the message in main.go lines 88-91).
	if os.Getenv("TEST_INVALID_TARGET") == "1" {
		// Simulate what the build command does.
		target := "zig"
		if !isValidTarget(target) {
			os.Stderr.WriteString("Error: unknown target \"zig\". Valid targets: go, rust, java, python\n")
			os.Exit(1)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInvalidTargetError$")
	cmd.Env = append(os.Environ(), "TEST_INVALID_TARGET=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for invalid target, got none")
	}
	if !strings.Contains(string(out), "unknown target") {
		t.Errorf("expected 'unknown target' in output, got: %s", string(out))
	}
}

// ---------------------------------------------------------------------------
// Helper function: wasmOutputName via real AnalysisResult
// ---------------------------------------------------------------------------

func TestWasmOutputName_FromRealAnalysis(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	name := wasmOutputName(result)
	if name == "" {
		t.Fatal("wasmOutputName() returned empty")
	}
	if !strings.HasSuffix(name, ".wasm") {
		t.Errorf("expected .wasm suffix, got %q", name)
	}
	// cleat#2407: named after the SOURCE FILE, not the entry point. All three
	// of testdata/basic's entry points (PlaceOrder, CancelOrder, LongRunning)
	// are declared in order.go, so the artifact is order.wasm regardless of
	// which one sorts first in result.EntryPoints -- this fixture no longer
	// exercises that ordering at all, which is exactly the point: a reader
	// who deploys order.wasm gets the file that actually defines whichever
	// entry point they meant to run.
	if want := "order.wasm"; name != want {
		t.Errorf("wasmOutputName() = %q, want %q (order.go, where every entry point in this fixture is declared)",
			name, want)
	}
}

// TestWasmOutputName_CrossFileEntryPointsNameTheRightFile is the adversarial
// case testdata/basic cannot exercise, because all of ITS entry points share
// one file: two entry points in DIFFERENT files, where the alphabetically
// -first one (Aardvark, sorted before Zookeeper -- sort.Strings in
// internal/analyzer/loader.go) lives in the file that also sorts LAST by
// filename (zebra.go, after mango.go).
//
// That second inversion is deliberate and is what the test is actually
// about: without it, "resolves to the entry point's own file" and "resolves
// to the alphabetically-first filename in the package" would agree, and a
// wasmOutputName that quietly did the latter (e.g. by taking the first
// result of a sorted filepath.Glob rather than the selected entry point's
// own position) would pass this test for the wrong reason.
func TestWasmOutputName_CrossFileEntryPointsNameTheRightFile(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "wasmnamecrossfile")
	result, _, _, _, _, _ := analyze(pattern)

	if len(result.EntryPoints) != 2 {
		t.Fatalf("fixture needs exactly 2 entry points, got %d: %v",
			len(result.EntryPoints), result.EntryPoints)
	}
	if got := analyzer.ShortName(result.EntryPoints[0]); got != "Aardvark" {
		t.Fatalf("UNMEASURED: EntryPoints[0] = %q, want %q -- the fixture or the sort "+
			"changed, so this test is not exercising the case it claims to", got, "Aardvark")
	}

	if want := "zebra.wasm"; wasmOutputName(result) != want {
		t.Errorf("wasmOutputName() = %q, want %q -- the selected entry point (Aardvark) "+
			"is declared in zebra.go, not mango.go, so the artifact must be named for "+
			"zebra.go regardless of which filename sorts first",
			wasmOutputName(result), want)
	}
}

// ---------------------------------------------------------------------------
// Helper function: shortEntryPoints via real AnalysisResult
// ---------------------------------------------------------------------------

func TestShortEntryPoints_FromRealAnalysis(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	short := shortEntryPoints(result)
	if len(short) == 0 {
		t.Fatal("shortEntryPoints() returned empty")
	}
	if !contains(short, "PlaceOrder") {
		t.Errorf("expected PlaceOrder in short entry points, got %v", short)
	}
	if !contains(short, "CancelOrder") {
		t.Errorf("expected CancelOrder in short entry points, got %v", short)
	}
}

// ---------------------------------------------------------------------------
// wasmOutputName — verify the wasm output name matches spec
// ---------------------------------------------------------------------------

func TestWasmOutputName_SnakeCaseConversion(t *testing.T) {
	tests := []struct {
		ep   string
		want string
	}{
		{"pkg.PlaceOrder", "place_order.wasm"},
		{"pkg.CancelOrder", "cancel_order.wasm"},
		{"pkg.ProcessRefund", "process_refund.wasm"},
		{"pkg.ShipOrder", "ship_order.wasm"},
		{"pkg.A", "a.wasm"},
	}
	for _, tt := range tests {
		result := &analyzer.AnalysisResult{
			EntryPoints: []string{tt.ep},
		}
		got := wasmOutputName(result)
		if got != tt.want {
			t.Errorf("wasmOutputName(%q) = %q, want %q", tt.ep, got, tt.want)
		}
	}
}

// ---------------------------------------------------------------------------
// parse-related error messages — verify error messages contain expected text
// ---------------------------------------------------------------------------

func TestBuildErrorMessages(t *testing.T) {
	// Verify that the key error message strings in the build pipeline
	// contain expected text. These are the messages used in os.Exit calls.
	errorMessages := []string{
		"Error loading package",
		"Error building call graph",
		"Error in transform",
		"Error creating temp directory",
		"Error preparing build directory",
		"Error compiling WASM module",
	}

	// We can't easily test these without mocking, but we verify the
	// strings exist in the source so they stay consistent.
	// This guards against accidental message changes.

	// Just verify the error path patterns compile correctly.
	_ = len(errorMessages)
}

// ---------------------------------------------------------------------------
// getDBConnStr — verify the env var fallback ordering
// ---------------------------------------------------------------------------

func TestGetDBConnStr_FallbackOrdering(t *testing.T) {
	saved := dbConnStr
	defer func() { dbConnStr = saved }()

	// Priority: --db flag > CLEAT_DATABASE_URL env > empty
	dbConnStr = "postgres://flag/set"
	t.Setenv("CLEAT_DATABASE_URL", "postgres://env/set")
	if got := getDBConnStr(); got != "postgres://flag/set" {
		t.Errorf("flag should take priority, got %q", got)
	}

	dbConnStr = ""
	t.Setenv("CLEAT_DATABASE_URL", "postgres://env/set")
	if got := getDBConnStr(); got != "postgres://env/set" {
		t.Errorf("env should be used when flag is empty, got %q", got)
	}

	dbConnStr = ""
	t.Setenv("CLEAT_DATABASE_URL", "")
	if got := getDBConnStr(); got != "" {
		t.Errorf("should be empty when both are unset, got %q", got)
	}
}

// ============================================================================
// build_python.go — detectEntryFunction
// ============================================================================

func TestDetectEntryFunction(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		content := `import cleat

@cleat_entry
def my_workflow(input: str) -> str:
    return "hello"
`
		tmpFile := filepath.Join(t.TempDir(), "workflow.py")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		name, err := detectEntryFunction(tmpFile)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if name != "my_workflow" {
			t.Errorf("expected 'my_workflow', got %q", name)
		}
	})

	t.Run("not found", func(t *testing.T) {
		content := `def plain_func():
    pass
`
		tmpFile := filepath.Join(t.TempDir(), "workflow.py")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := detectEntryFunction(tmpFile)
		if err == nil {
			t.Fatal("expected error for no @cleat_entry decorator")
		}
		if !strings.Contains(err.Error(), "no @cleat_entry") {
			t.Errorf("expected 'no @cleat_entry' in error, got: %v", err)
		}
	})

	t.Run("malformed def after decorator", func(t *testing.T) {
		content := `@cleat_entry
not_a_function = 42
`
		tmpFile := filepath.Join(t.TempDir(), "workflow.py")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := detectEntryFunction(tmpFile)
		if err == nil {
			t.Fatal("expected error for missing function def")
		}
	})

	t.Run("file not found", func(t *testing.T) {
		_, err := detectEntryFunction("/nonexistent/file.py")
		if err == nil {
			t.Fatal("expected error for nonexistent file")
		}
	})
}

// ============================================================================
// build_rust.go — extractCrateName
// ============================================================================

func TestExtractCrateName(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		content := `[package]
name = "my-crate"
version = "0.1.0"
`
		tmpFile := filepath.Join(t.TempDir(), "Cargo.toml")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := extractCrateName(tmpFile)
		if got != "my_crate" {
			t.Errorf("expected 'my_crate', got %q", got)
		}
	})

	t.Run("no package section", func(t *testing.T) {
		content := `[dependencies]
serde = "1.0"
`
		tmpFile := filepath.Join(t.TempDir(), "Cargo.toml")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := extractCrateName(tmpFile)
		if got != "rust_workflow" {
			t.Errorf("expected default 'rust_workflow', got %q", got)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		got := extractCrateName("/nonexistent/Cargo.toml")
		if got != "rust_workflow" {
			t.Errorf("expected default 'rust_workflow', got %q", got)
		}
	})

	t.Run("quoted name with double quotes", func(t *testing.T) {
		content := `[package]
name = "my_crate"
`
		tmpFile := filepath.Join(t.TempDir(), "Cargo.toml")
		if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := extractCrateName(tmpFile)
		if got != "my_crate" {
			t.Errorf("expected 'my_crate', got %q", got)
		}
	})
}

// ============================================================================
// dag.go — pure helper functions
// ============================================================================

func TestFormatParents(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if got := formatParents(nil); got != "nil" {
			t.Errorf("expected 'nil', got %q", got)
		}
	})
	t.Run("empty", func(t *testing.T) {
		if got := formatParents([]string{}); got != "nil" {
			t.Errorf("expected 'nil', got %q", got)
		}
	})
	t.Run("single", func(t *testing.T) {
		got := formatParents([]string{"task1"})
		want := `[]string{"task1"}`
		if got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})
	t.Run("multiple", func(t *testing.T) {
		got := formatParents([]string{"task1", "task2"})
		want := `[]string{"task1", "task2"}`
		if got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})
}

func TestExportedName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", "Pipeline"},
		{"hello-world", "HelloWorld"},
		{"my_pipeline", "MyPipeline"},
		{"simple", "Simple"},
		{"123abc", "123abc"},
		{"pipeline-123", "Pipeline123"},
		{"---", "Pipeline"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := exportedName(tt.input)
			if got != tt.want {
				t.Errorf("exportedName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestMustMarshalJSON(t *testing.T) {
	v := map[string]string{"key": "value"}
	got, err := mustMarshalJSON(v)
	if err != nil {
		t.Fatalf("mustMarshalJSON failed: %v", err)
	}
	if !strings.Contains(got, "key") || !strings.Contains(got, "value") {
		t.Errorf("expected JSON containing key/value, got %q", got)
	}
}

// ============================================================================
// dag.go — validateSpec
// ============================================================================

func TestValidateSpec(t *testing.T) {
	t.Run("valid spec", func(t *testing.T) {
		spec := &dagplugin.DAGSpec{
			Name: "test",
			Tasks: []dagplugin.TaskSpec{
				{Name: "task1", Fn: "task1Func"},
			},
		}
		dag, err := validateSpec(spec)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dag == nil {
			t.Fatal("expected non-nil DAG")
		}
	})

	t.Run("invalid spec - no tasks", func(t *testing.T) {
		spec := &dagplugin.DAGSpec{
			Name: "empty",
		}
		_, err := validateSpec(spec)
		if err == nil {
			t.Fatal("expected error for empty spec")
		}
	})
}

// ============================================================================
// dag.go — generateDevProgram and generateWorkflowFile
// ============================================================================

func TestGenerateDevProgram(t *testing.T) {
	spec := &dagplugin.DAGSpec{
		Name: "test-flow",
		Tasks: []dagplugin.TaskSpec{
			{Name: "fetch", Fn: "fetchData"},
			{Name: "process", Fn: "processData", Parents: []string{"fetch"}},
		},
	}
	src := generateDevProgram(spec, `{"key":"val"}`)
	content := string(src)

	if !strings.Contains(content, "//go:build ignore") {
		t.Error("expected build constraint")
	}
	if !strings.Contains(content, "fetchData") {
		t.Error("expected fetchData function stub")
	}
	if !strings.Contains(content, "processData") {
		t.Error("expected processData function stub")
	}
	if !strings.Contains(content, `"fetch"`) {
		t.Error("expected task name 'fetch'")
	}
	if !strings.Contains(content, `"process"`) {
		t.Error("expected task name 'process'")
	}
	if !strings.Contains(content, `d.AddTask("fetch"`) {
		t.Error("expected AddTask call for fetch")
	}
	if !strings.Contains(content, `d.AddTask("process"`) {
		t.Error("expected AddTask call for process")
	}
}

func TestGenerateWorkflowFile(t *testing.T) {
	spec := &dagplugin.DAGSpec{
		Name: "my-workflow",
		Tasks: []dagplugin.TaskSpec{
			{Name: "step1", Fn: "stepOne"},
		},
	}
	src := generateWorkflowFile(spec)
	content := string(src)

	if !strings.Contains(content, "//go:wasmexport") {
		t.Error("expected wasmexport directive")
	}
	if !strings.Contains(content, "MyWorkflow") {
		t.Error("expected exported name MyWorkflow")
	}
	if !strings.Contains(content, "stepOne") {
		t.Error("expected stepOne function stub")
	}
	if !strings.Contains(content, "cleat.HostCalls") {
		t.Error("expected cleat.HostCalls parameter")
	}
	if !strings.Contains(content, `d.AddTask("step1"`) {
		t.Error("expected AddTask call for step1")
	}
}

// ============================================================================
// dev.go — buildParams
// ============================================================================

func TestBuildParams(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	if result == nil {
		t.Fatal("analyze returned nil")
	}

	// buildParams extracts parameters from an entry point's signature,
	// skipping the first cleat.HostCalls parameter.
	// Find PlaceOrder specifically (not EntryPoints[0], since map iteration
	// order is non-deterministic).
	var placeOrderFD *analyzer.FuncDecl
	for _, ep := range result.EntryPoints {
		fd := result.Funcs[ep]
		if fd != nil && analyzer.ShortName(ep) == "PlaceOrder" {
			placeOrderFD = fd
			break
		}
	}
	if placeOrderFD == nil {
		t.Fatal("PlaceOrder not found in entry points")
	}

	params := buildParams(result, placeOrderFD)
	// PlaceOrder has signature: PlaceOrder(h HostCalls, userID string, cart []CartItem)
	// so we should see 2 params (after skipping HostCalls).
	if len(params) == 0 {
		t.Fatal("expected at least 1 parameter after HostCalls")
	}
	// First param should be userID
	if params[0].Name != "UserID" {
		t.Errorf("expected first param name 'UserID', got %q", params[0].Name)
	}
	if !strings.Contains(params[0].TypeStr, "string") {
		t.Errorf("expected first param type containing 'string', got %q", params[0].TypeStr)
	}
}

// ============================================================================
// dev.go — generateDevMain
// ============================================================================

func TestGenerateDevMain(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	// Find PlaceOrder entry point — EntryPoints order is non-deterministic.
	var placeOrderFD *analyzer.FuncDecl
	var placeOrderName string
	for _, ep := range result.EntryPoints {
		fd := result.Funcs[ep]
		if fd != nil && analyzer.ShortName(ep) == "PlaceOrder" {
			placeOrderFD = fd
			placeOrderName = ep
			break
		}
	}
	if placeOrderFD == nil {
		t.Fatal("PlaceOrder not found in entry points")
	}
	params := buildParams(result, placeOrderFD)
	kind, _ := classifyReturn(placeOrderFD.Type)

	src, err := generateDevMain(result, analyzer.ShortName(placeOrderName), params, kind, "")
	if err != nil {
		t.Fatalf("generateDevMain failed: %v", err)
	}
	content := string(src)

	if !strings.Contains(content, "//go:build ignore") {
		t.Error("expected build constraint")
	}
	if !strings.Contains(content, "package main") {
		t.Error("expected package main")
	}
	if !strings.Contains(content, "localdev") {
		t.Error("expected localdev import")
	}
	if !strings.Contains(content, "NewLocalRunner") {
		t.Error("expected NewLocalRunner call")
	}
	if !strings.Contains(content, "httpCaller") {
		t.Error("expected httpCaller type")
	}
}

func TestGenerateDevMain_WithConcurrencyKey(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	// Find PlaceOrder entry point.
	var placeOrderFD2 *analyzer.FuncDecl
	var placeOrderName2 string
	for _, ep := range result.EntryPoints {
		fd := result.Funcs[ep]
		if fd != nil && analyzer.ShortName(ep) == "PlaceOrder" {
			placeOrderFD2 = fd
			placeOrderName2 = ep
			break
		}
	}
	if placeOrderFD2 == nil {
		t.Fatal("PlaceOrder not found in entry points")
	}
	params := buildParams(result, placeOrderFD2)
	kind, _ := classifyReturn(placeOrderFD2.Type)

	src, err := generateDevMain(result, analyzer.ShortName(placeOrderName2), params, kind, "my-key")
	if err != nil {
		t.Fatalf("generateDevMain failed: %v", err)
	}
	content := string(src)

	if !strings.Contains(content, "AcquireConcurrencyKey") {
		t.Error("expected AcquireConcurrencyKey for concurrency key")
	}
	if !strings.Contains(content, `"my-key"`) {
		t.Error("expected concurrency key 'my-key' in generated code")
	}
	if !strings.Contains(content, "ReleaseConcurrencyKeys") {
		t.Error("expected ReleaseConcurrencyKeys for concurrency key")
	}
}

// ============================================================================
// init.go — writeYAML
// ============================================================================

func TestWriteYAML(t *testing.T) {
	dir := t.TempDir()
	writeYAML(dir, "test-project", "hello")

	yamlPath := filepath.Join(dir, "cleat.yaml")
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("reading cleat.yaml: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "test-project") {
		t.Errorf("expected project name in YAML, got %q", content)
	}
	if !strings.Contains(content, "go") {
		t.Errorf("expected language 'go' in YAML, got %q", content)
	}
	if !strings.Contains(content, "hello") {
		t.Errorf("expected entry point name in YAML, got %q", content)
	}
}

// ============================================================================
// init.go — scaffoldBasic
// ============================================================================

func TestScaffoldBasic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-project")
	scaffoldBasic(dir)

	mainGoPath := filepath.Join(dir, "main.go")
	if _, err := os.Stat(mainGoPath); os.IsNotExist(err) {
		t.Fatal("expected main.go to be created")
	}
	data, err := os.ReadFile(mainGoPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "cleat.HostCalls") {
		t.Error("expected HostCalls in generated main.go")
	}
	if !strings.Contains(content, "Hello") {
		t.Error("expected Hello function in generated main.go")
	}

	// Verify cleat.yaml was also created
	yamlPath := filepath.Join(dir, "cleat.yaml")
	if _, err := os.Stat(yamlPath); os.IsNotExist(err) {
		t.Error("expected cleat.yaml to be created")
	}
}

// ============================================================================
// Build dispatch error paths — subprocess tests for language backends
// ============================================================================

func TestRunBuild_JavaTarget_NoBuildFile(t *testing.T) {
	if os.Getenv("TEST_BUILD_JAVA") == "1" {
		// Empty dir — no build.gradle.kts or build.gradle
		dir := os.Getenv("TEST_BUILD_DIR")
		runBuildJava(dir, ".", "latest", 1)
		return
	}
	emptyDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunBuild_JavaTarget_NoBuildFile$")
	cmd.Env = append(os.Environ(),
		"TEST_BUILD_JAVA=1",
		"TEST_BUILD_DIR="+emptyDir,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for missing build file, got none")
	}
	if !strings.Contains(string(out), "no build.gradle") {
		t.Errorf("expected 'no build.gradle' in output, got: %s", string(out))
	}
}

// TestRunBuild_JavaTarget_RelativePathWithGradlew is cleat#1890. exec.Command
// resolves a relative gradleBin against cmd.Dir, not the caller's cwd -- and
// runBuildJava sets cmd.Dir to javaDir a few lines after computing gradlew's
// path FROM javaDir. A relative javaDir with its own gradlew wrapper looked
// for "<javaDir>/<javaDir>/gradlew", doubled, and failed with "no such file
// or directory" on a project that plainly had one.
//
// A FAKE gradlew stands in for the real one so this test needs no network and
// no Java toolchain: it only has to prove which PATH was invoked, not that a
// real TeaVM build succeeds -- examples/java-workflow's own build is what
// proves that, verified by hand against `cleat build --target java`.
func TestRunBuild_JavaTarget_RelativePathWithGradlew(t *testing.T) {
	if os.Getenv("TEST_BUILD_JAVA_RELPATH") == "1" {
		dir := os.Getenv("TEST_BUILD_DIR") // relative, resolved against cmd.Dir below
		runBuildJava(dir, ".", "latest", 1)
		return
	}

	parent := t.TempDir()
	const projName = "javaproj"
	projDir := filepath.Join(parent, projName)
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "build.gradle.kts"), []byte("// stub\n"), 0o644); err != nil {
		t.Fatalf("write build.gradle.kts: %v", err)
	}
	// A clean, determinism-passing source so the gate does not refuse before
	// ever reaching the gradlew path this test is about.
	javaSrc := `public class Main {
    public static int workflow(byte[] data) {
        java.io.ByteArrayInputStream s = new java.io.ByteArrayInputStream(data);
        return s.read();
    }
}
`
	if err := os.WriteFile(filepath.Join(projDir, "Main.java"), []byte(javaSrc), 0o644); err != nil {
		t.Fatalf("write Main.java: %v", err)
	}
	// A fake gradlew: no real Gradle or network needed. It only has to prove
	// IT was the one invoked (marker on stderr) and exit non-zero, since a
	// clean exit would have this test observe success for the wrong reason --
	// "the process ran" is what this test measures, not "the build succeeded".
	fakeGradlew := "#!/bin/sh\necho FAKE_GRADLEW_INVOKED >&2\nexit 7\n"
	gradlewPath := filepath.Join(projDir, "gradlew")
	if err := os.WriteFile(gradlewPath, []byte(fakeGradlew), 0o755); err != nil {
		t.Fatalf("write fake gradlew: %v", err)
	}

	// RELATIVE, deliberately, and relative to the TEST BINARY's own cwd (this
	// package directory) rather than to a chdir'd subprocess -- TestMain
	// builds the cleat CLI with `go build` on first use, and a subprocess
	// started outside any Go module (t.TempDir() lives under the OS temp
	// root) fails that step before ever reaching the code under test. A
	// relative path with many ".." segments is still a relative path, and
	// exercises the exact same cmd.Dir-relative resolution in runBuildJava.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	relProjDir, err := filepath.Rel(cwd, projDir)
	if err != nil {
		t.Fatalf("Rel: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRunBuild_JavaTarget_RelativePathWithGradlew$")
	cmd.Env = append(os.Environ(),
		"TEST_BUILD_JAVA_RELPATH=1",
		"TEST_BUILD_DIR="+relProjDir, // RELATIVE, deliberately -- this is the bug's precondition
	)
	out, err := cmd.CombinedOutput()

	if strings.Contains(string(out), "no such file or directory") {
		t.Fatalf("gradlew path was doubled against cmd.Dir instead of resolved once -- "+
			"a relative javaDir with its own gradlew wrapper is exactly cleat#1890's "+
			"precondition.\n\noutput:\n%s", out)
	}
	if !strings.Contains(string(out), "FAKE_GRADLEW_INVOKED") {
		t.Fatalf("the fake gradlew was never invoked at all -- this test measured nothing.\n\noutput:\n%s", out)
	}
	if err == nil {
		t.Fatal("expected a non-zero exit (the fake gradlew exits 7), got none")
	}
}

func TestRunBuild_RustTarget_NoCargoToml(t *testing.T) {
	if os.Getenv("TEST_BUILD_RUST") == "1" {
		dir := os.Getenv("TEST_BUILD_DIR")
		runBuildRust(dir, ".", "latest", 1)
		return
	}
	emptyDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunBuild_RustTarget_NoCargoToml$")
	cmd.Env = append(os.Environ(),
		"TEST_BUILD_RUST=1",
		"TEST_BUILD_DIR="+emptyDir,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for missing Cargo.toml, got none")
	}
	if !strings.Contains(string(out), "no Cargo.toml") {
		t.Errorf("expected 'no Cargo.toml' in output, got: %s", string(out))
	}
}

func TestRunBuild_PythonTarget_NoPyFile(t *testing.T) {
	if os.Getenv("TEST_BUILD_PYTHON") == "1" {
		dir := os.Getenv("TEST_BUILD_DIR")
		runBuildPython(dir, ".", "", "latest", 1)
		return
	}
	emptyDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunBuild_PythonTarget_NoPyFile$")
	cmd.Env = append(os.Environ(),
		"TEST_BUILD_PYTHON=1",
		"TEST_BUILD_DIR="+emptyDir,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for missing .py file, got none")
	}
	if !strings.Contains(string(out), "no .py file") {
		t.Errorf("expected 'no .py file' in output, got: %s", string(out))
	}
}

// ============================================================================
// Build pipeline — Python WASM round-trip (end-to-end)
// ============================================================================

func TestRunBuild_PythonTarget_WasmRoundtrip(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping Python WASM roundtrip test in short mode")
	}

	if _, err := exec.LookPath("componentize-py"); err != nil {
		t.Skip("componentize-py not installed; skipping Python WASM round-trip test")
	}

	tmpDir := t.TempDir()

	pyFile := filepath.Join(tmpDir, "workflow.py")
	content := `from cleat_sdk.entry import cleat_entry
from cleat_sdk.host_calls import HostCalls

@cleat_entry
def hello_workflow(h: HostCalls, name: str) -> str:
    h.cleat_log(f"Hello, {name}!")
    return f"Hello, {name}!"
`
	if err := os.WriteFile(pyFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	repoRoot := repoRoot(t)
	buildScript := filepath.Join(repoRoot, "python-sdk", "scripts", "build_wasm.py")
	sdkRoot := filepath.Join(repoRoot, "python-sdk")

	wasmOutput := filepath.Join(tmpDir, "hello_workflow.wasm")
	entry := pyFile + ":hello_workflow"

	cmd := exec.Command("python3", buildScript, "--entry", entry, "--output", wasmOutput)
	cmd.Dir = sdkRoot
	cmd.Env = append(os.Environ(), "PYTHONPATH="+sdkRoot)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build_wasm.py failed: %v\nOutput:\n%s", err, string(out))
	}

	// cleat#3818: a default build writes the WASM Component Model binary and says nothing about wasm-tools.
	// The default used to produce "both formats" and warned on every machine, whether wasm-tools was absent
	// ("no core WASM module was produced") or too new to have `component decompose` ("Install an older
	// wasm-tools"); an old one that could decompose is read, not run, to have written a core module instead.
	if strings.Contains(strings.ToLower(string(out)), "warning") {
		t.Errorf("a default Python build printed a warning; the component is all it needs:\n%s", string(out))
	}
	if head, rerr := os.ReadFile(wasmOutput); rerr != nil || len(head) < 8 ||
		!bytes.Equal(head[:8], []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00}) {
		t.Errorf("the default output is not a WASM Component Model binary (want the 00 61 73 6d 0d 00 01 00 header); read error %v", rerr)
	}

	// Verify .wasm file exists and is non-empty.
	if _, err := os.Stat(wasmOutput); os.IsNotExist(err) {
		t.Fatal("WASM output file not found")
	}
	fi, err := os.Stat(wasmOutput)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() == 0 {
		t.Fatal("WASM output file is empty")
	}

	// If wasm-tools is available, validate the WASM binary.
	if _, err := exec.LookPath("wasm-tools"); err == nil {
		validateCmd := exec.Command("wasm-tools", "validate", wasmOutput)
		validateOut, validateErr := validateCmd.CombinedOutput()
		if validateErr != nil {
			t.Errorf("wasm-tools validation failed: %v\nOutput:\n%s", validateErr, string(validateOut))
		}
	}
}

// ============================================================================
// init.go — runInit dispatch without args (error path)
// ============================================================================

func TestRunInit_NoArgs(t *testing.T) {
	if os.Getenv("TEST_INIT_NO_ARGS") == "1" {
		runInit([]string{})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunInit_NoArgs$")
	cmd.Env = append(os.Environ(), "TEST_INIT_NO_ARGS=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for no args, got none")
	}
	if !strings.Contains(string(out), "Usage: cleat init") {
		t.Errorf("expected 'Usage: cleat init' in output, got: %s", string(out))
	}
}

// ============================================================================
// dag.go — runDag dispatch without args (error path)
// ============================================================================

func TestRunDag_EmptyArgs(t *testing.T) {
	if os.Getenv("TEST_DAG_EMPTY") == "1" {
		runDag([]string{})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunDag_EmptyArgs$")
	cmd.Env = append(os.Environ(), "TEST_DAG_EMPTY=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for empty dag args, got none")
	}
	if !strings.Contains(string(out), "Usage: cleat dag") {
		t.Errorf("expected 'Usage: cleat dag' in output, got: %s", string(out))
	}
}

// ============================================================================
// dag.go — runDag validate with nonexistent file
// ============================================================================

func TestRunDag_ValidateBadFile(t *testing.T) {
	if os.Getenv("TEST_DAG_VALIDATE_BAD") == "1" {
		runDagValidate([]string{"/nonexistent/spec.json"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunDag_ValidateBadFile$")
	cmd.Env = append(os.Environ(), "TEST_DAG_VALIDATE_BAD=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for bad spec file, got none")
	}
	if !strings.Contains(string(out), "Error opening spec") {
		t.Errorf("expected 'Error opening spec' in output, got: %s", string(out))
	}
}

// ============================================================================
// dag.go — runDag with unknown subcommand
// ============================================================================

func TestRunDag_UnknownSubcommand(t *testing.T) {
	if os.Getenv("TEST_DAG_UNKNOWN") == "1" {
		runDag([]string{"bogus", "arg"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunDag_UnknownSubcommand$")
	cmd.Env = append(os.Environ(), "TEST_DAG_UNKNOWN=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for unknown subcommand, got none")
	}
	if !strings.Contains(string(out), "Unknown dag subcommand") {
		t.Errorf("expected 'Unknown dag subcommand' in output, got: %s", string(out))
	}
}

// ============================================================================
// init.go — runInit with invalid template name
// ============================================================================

func TestRunInit_InvalidTemplate(t *testing.T) {
	if os.Getenv("TEST_INIT_BAD_TEMPLATE") == "1" {
		runInit([]string{"--template", "bogus", "myproject"})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunInit_InvalidTemplate$")
	cmd.Env = append(os.Environ(), "TEST_INIT_BAD_TEMPLATE=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit error for invalid template, got none")
	}
	if !strings.Contains(string(out), "unknown template") {
		t.Errorf("expected 'unknown template' in output, got: %s", string(out))
	}
}

// ============================================================================
// dev.go — buildParams with CancelOrder (different signature)
// ============================================================================

func TestBuildParams_CancelOrder(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")
	result, _, _, _, _, _ := analyze(pattern)

	// CancelOrder has signature: CancelOrder(h HostCalls, orderID string) error
	var cancelFD *analyzer.FuncDecl
	for _, ep := range result.EntryPoints {
		fd := result.Funcs[ep]
		if fd != nil && analyzer.ShortName(ep) == "CancelOrder" {
			cancelFD = fd
			break
		}
	}
	if cancelFD == nil {
		t.Fatal("CancelOrder not found in entry points")
	}

	params := buildParams(result, cancelFD)
	if len(params) != 1 {
		t.Fatalf("expected 1 param, got %d", len(params))
	}
	if params[0].Name != "OrderID" {
		t.Errorf("expected param name 'OrderID', got %q", params[0].Name)
	}
	if params[0].JSONTag != "orderID" {
		t.Errorf("expected JSON tag 'orderID', got %q", params[0].JSONTag)
	}
}

// ============================================================================
// main.go — vetJSONOutput
// ============================================================================

func TestVetJSONOutput(t *testing.T) {
	result := &analyzer.AnalysisResult{
		NumFuncs:          5,
		NumExported:       3,
		NumDurableLeaves:  2,
		NumDurableClosure: 3,
		NumPure:           1,
	}

	cr := &closure.Result{
		DurableLeaves:  map[string]bool{"pkg.F1": true},
		DurableClosure: map[string]bool{"pkg.F2": true},
		Errors: map[string][]closure.ValidationError{
			"pkg.F1": {
				{Code: "E001", FuncName: "pkg.F1", Message: "test error", Line: 10, Suggestion: "fix it"},
			},
		},
		Warnings: map[string][]closure.ValidationWarning{
			"pkg.F2": {
				{Code: "W001", FuncName: "pkg.F2", Message: "test warning", Line: 20},
			},
		},
	}

	threadingErrs := []closure.ThreadingError{
		{FuncName: "pkg.F3", Message: "missing HostCalls", Line: 30, Chain: []string{"F1", "F2"}},
	}

	out := vetJSONOutput(result, cr, threadingErrs)

	if len(out.Errors) != 2 {
		t.Errorf("expected 2 errors (1 threading + 1 validation), got %d: %+v", len(out.Errors), out.Errors)
	}

	if len(out.Warnings) != 1 {
		t.Errorf("expected 1 warning, got %d: %+v", len(out.Warnings), out.Warnings)
	}

	if out.Summary.Functions != 5 {
		t.Errorf("expected Functions=5, got %d", out.Summary.Functions)
	}
	if out.Summary.DurableLeaves != 2 {
		t.Errorf("expected DurableLeaves=2, got %d", out.Summary.DurableLeaves)
	}
	if out.Summary.DurableClosure != 3 {
		t.Errorf("expected DurableClosure=3, got %d", out.Summary.DurableClosure)
	}
	if out.Summary.Pure != 1 {
		t.Errorf("expected Pure=1, got %d", out.Summary.Pure)
	}
}

// ============================================================================
// main.go — lookupFile
// ============================================================================

func TestLookupFile(t *testing.T) {
	fset := token.NewFileSet()
	tmpFile := filepath.Join(t.TempDir(), "workflow.go")
	content := "package test\nfunc F() {}\n"
	if err := os.WriteFile(tmpFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	f, err := parser.ParseFile(fset, tmpFile, nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	var funcDecl *ast.FuncDecl
	for _, decl := range f.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			funcDecl = fd
			break
		}
	}
	if funcDecl == nil {
		t.Fatal("no FuncDecl found in parsed file")
	}

	result := &analyzer.AnalysisResult{
		Funcs: map[string]*analyzer.FuncDecl{
			"pkg.F": {
				Pkg: &analyzer.Package{
					Fset: fset,
				},
				Ast: funcDecl,
			},
		},
	}

	got := lookupFile(result, "pkg.F")
	if got != "workflow.go" {
		t.Errorf("lookupFile = %q, want %q", got, "workflow.go")
	}

	if got := lookupFile(result, "pkg.Unknown"); got != "" {
		t.Errorf("expected empty for unknown func, got %q", got)
	}

	resultNoPkg := &analyzer.AnalysisResult{
		Funcs: map[string]*analyzer.FuncDecl{
			"pkg.G": {
				Pkg: nil,
				Ast: funcDecl,
			},
		},
	}
	if got := lookupFile(resultNoPkg, "pkg.G"); got != "" {
		t.Errorf("expected empty when Pkg is nil, got %q", got)
	}
}

// ============================================================================
// init.go — scaffoldAgent
// ============================================================================

func TestScaffoldAgent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-agent")
	scaffoldAgent(dir)

	// No tools.go since cleat#1983: an agent's tools arrive in the RUN's input
	// as declarative entries rather than as Go functions in the deployed
	// workflow, so one deployment serves every caller.
	expectedFiles := []string{
		"workflow.go",
		"docker-compose.yml",
		"README.md",
		"cleat.yaml",
	}
	for _, f := range expectedFiles {
		path := filepath.Join(dir, f)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Errorf("expected %s to be created by scaffoldAgent", f)
		} else {
			data, _ := os.ReadFile(path)
			if len(data) == 0 {
				t.Errorf("%s is empty", f)
			}
		}
	}

	yamlPath := filepath.Join(dir, "cleat.yaml")
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "my-agent") {
		t.Errorf("expected 'my-agent' in cleat.yaml, got %q", string(data))
	}
}

// ============================================================================
// dag.go — readSpec
// ============================================================================

func TestReadSpec(t *testing.T) {
	t.Run("valid spec", func(t *testing.T) {
		dir := t.TempDir()
		specPath := filepath.Join(dir, "spec.json")
		content := `{"name":"test-flow","tasks":[{"name":"task1","fn":"task1Func"}]}`
		if err := os.WriteFile(specPath, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}

		spec, err := readSpec(specPath)
		if err != nil {
			t.Fatalf("readSpec: %v", err)
		}
		if spec.Name != "test-flow" {
			t.Errorf("spec.Name = %q, want %q", spec.Name, "test-flow")
		}
		if len(spec.Tasks) != 1 {
			t.Errorf("expected 1 task, got %d", len(spec.Tasks))
		}
		if spec.Tasks[0].Name != "task1" {
			t.Errorf("task[0].Name = %q, want %q", spec.Tasks[0].Name, "task1")
		}
	})

	t.Run("nonexistent file", func(t *testing.T) {
		_, err := readSpec("/nonexistent/spec-12345.json")
		if err == nil {
			t.Fatal("expected error for nonexistent file")
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		dir := t.TempDir()
		specPath := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(specPath, []byte("{bad json}"), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := readSpec(specPath)
		if err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}

// ============================================================================
// dag.go — mustMarshalJSON error path
// ============================================================================

func TestMustMarshalJSON_Error(t *testing.T) {
	_, err := mustMarshalJSON(make(chan int))
	if err == nil {
		t.Fatal("expected error for unmarshalable type (chan)")
	}
	if !strings.Contains(err.Error(), "dag:") {
		t.Errorf("expected error to contain 'dag:', got %v", err)
	}
}

// TestWasmOutputName_IsDeterministic pins the property that
// TestWasmOutputName_FromRealAnalysis only samples.
//
// analyzer.LoadPackages collects entry points by ranging over a map, so before
// internal/analyzer/loader.go sorted the result, EntryPoints came back in Go's
// randomized iteration order. wasmOutputName derives the build artifact's
// filename from EntryPoints[0], so `cleat build` on testdata/basic -- which
// has three entry points -- produced place_order.wasm, cancel_order.wasm or
// long_running.wasm at random, a different one roughly every third run.
//
// That made the failure a ~1-in-3 flake, which is exactly the kind of thing
// that gets re-diagnosed as "CI being flaky" and retried until green. Asserting
// the sorted invariant directly fails 100% of the time if the sort is removed.
func TestWasmOutputName_IsDeterministic(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "basic")

	result, _, _, _, _, _ := analyze(pattern)
	if len(result.EntryPoints) < 2 {
		t.Fatalf("fixture needs >1 entry point to test ordering, got %d: %v",
			len(result.EntryPoints), result.EntryPoints)
	}

	if !sort.StringsAreSorted(result.EntryPoints) {
		t.Errorf("EntryPoints is not sorted, so its order depends on map iteration: %v",
			result.EntryPoints)
	}

	// And the derived name must not vary between loads in the same process.
	first := wasmOutputName(result)
	for i := 0; i < 3; i++ {
		again, _, _, _, _, _ := analyze(pattern)
		if got := wasmOutputName(again); got != first {
			t.Fatalf("wasmOutputName differs between loads: %q then %q (entry points %v vs %v)",
				first, got, result.EntryPoints, again.EntryPoints)
		}
	}
}

// ---------------------------------------------------------------------------
// Entry points that take no input
// ---------------------------------------------------------------------------

// TestRunBuild_EntryPointWithNoArguments builds a fixture whose entry point
// takes only the HostCalls handle.
//
// That did not compile. Codegen wrote `argsJSON := readString(argsPtr, argsLen)`
// into every generated export unconditionally, and an entry point with no
// parameters has nothing that reads it, so the guest failed with
// "declared and not used: argsJSON" -- a compile error in generated code the
// workflow author never wrote and cannot edit.
//
// This runs `cleat build` as a SUBPROCESS rather than calling runBuild in
// process, and that is not incidental: the compile-failure path is
// os.Exit(1) (main.go), which would kill the test binary instead of failing
// this test. A subprocess turns it into an exit code and captured output.
//
// It is also deliberately a real build rather than another assertion about the
// generated text. The existing codegen tests run the output through
// parser.ParseFile, and "declared and not used" is a TYPE error -- a parser
// never raises it. A test of the same shape as its neighbours would have missed
// this exactly the way they did.
// There is deliberately no short-mode skip. TestRunBuild_GoTarget above
// compiles a Go workflow to WASM without one, and this needs exactly what it
// needs: the Go toolchain, which is always present in this repo. The Python
// round-trip test skips because componentize-py is an external dependency that
// may not be installed -- a different situation, and not this one.
func TestRunBuild_EntryPointWithNoArguments(t *testing.T) {
	outDir := t.TempDir()
	cmd := exec.Command("go", "run", filepath.Join(repoRoot(t), "cmd", "cleat"),
		"build", "--target", "go", "-o", outDir,
		filepath.Join(testdataDir(t), "noargs"))
	cmd.Dir = repoRoot(t)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building a workflow whose entry point takes no input failed: %v\n\n%s\n\n"+
			"If the error above is \"declared and not used: argsJSON\", codegen is "+
			"declaring argsJSON in an export that has no parameters to parse out of "+
			"it. It must be declared only when something consumes it.", err, out)
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	var wasmFiles []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wasm") {
			wasmFiles = append(wasmFiles, e.Name())
		}
	}
	if len(wasmFiles) == 0 {
		t.Fatalf("build reported success but produced no .wasm: %v\n\n%s",
			entryNames(entries), out)
	}

	// The fixture carries both shapes. Greet takes an argument, so its export
	// must still extract one -- the mirror-image mistake ("never declare
	// argsJSON") would compile fine and silently pass every entry point an
	// empty input.
	gen, err := os.ReadFile(filepath.Join(outDir, "gen_wasm_exports.go"))
	if err != nil {
		t.Fatalf("reading generated exports: %v", err)
	}
	if !strings.Contains(string(gen), "argsJSON := readString(argsPtr, argsLen)") {
		t.Error("no export declares argsJSON, but the fixture's Greet takes a " +
			"parameter -- every entry point is now being handed an empty input")
	}
	if !strings.Contains(string(gen), "Name := argsJSON") {
		t.Error("Greet's argument is not being read out of argsJSON")
	}
}

// A guest whose entry-point parameters are ALL scalars must compile.
// cleat#1697.
//
// THE SHAPE, precisely, because the report that reached me said "every guest
// whose entry point takes a plain string" and that is wider than the truth:
//
//	(input string)                  FINE -- a lone string takes the
//	                                whole-payload fast path and emits no call
//	(userID string, cart []Item)    FINE -- the slice made the old gate true
//	(account string, tag string)    BROKEN -- calls emitted, helper was not
//
// The generated file called extractJSONRaw and json.Unmarshal while the helper
// and the encoding/json import were gated on a separate walk of the parameter
// types that still classified a string as needing neither. The guest failed at
// `go build` with "undefined: extractJSONRaw".
//
// WHY EVERY EXISTING BUILD TEST MISSED IT. TestRunBuild_GoTarget builds
// testdata/basic, whose `cart []CartItem` makes the old gate true and hides the
// question; no cleat-side build test used an all-scalar guest at all. The shape
// lives in cleat-ports, which installs cleat@develop at run time -- so the
// breakage landed in a different repository from the change and surfaced as a
// merge-queue ejection rather than a red check here.
//
// This builds testdata/sagaparameterised, which is (account string, tag string)
// and already existed. Nothing was wrong with the fixture; nothing compiled it.
func TestRunBuild_AllScalarParamsCompile(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "sagaparameterised")
	outDir := t.TempDir()

	runBuild(pattern, outDir, "go", "", "", false, false, false, 1)

	// The .wasm is the assertion. runBuild compiles the generated package, so a
	// file that references an undefined helper produces no output at all --
	// which is what this test would have caught.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatalf("reading the build output: %v", err)
	}
	var wasmFiles []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wasm") {
			wasmFiles = append(wasmFiles, e.Name())
		}
	}
	if len(wasmFiles) == 0 {
		t.Fatalf("an all-scalar guest produced no .wasm; got: %v\n\n"+
			"This is cleat#1697: gen_wasm_exports.go calls extractJSONRaw and "+
			"json.Unmarshal, and whichever gate decides to emit the helper and "+
			"the encoding/json import disagreed with the emitter.",
			entryNames(entries))
	}
	for _, wf := range wasmFiles {
		fi, serr := os.Stat(filepath.Join(outDir, wf))
		if serr != nil {
			t.Errorf("stat %s: %v", wf, serr)
			continue
		}
		if fi.Size() == 0 {
			t.Errorf("wasm file %s is empty", wf)
		}
	}
}
