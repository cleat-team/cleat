package wasm

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/internal/analyzer"
	"golang.org/x/mod/modfile"
)

// BuildConfig holds the parameters for assembling a build directory.
type BuildConfig struct {
	// SrcDir is the directory containing the user's source files.
	SrcDir string

	// OutDir is the directory where generated files and the WASM binary
	// are written.
	OutDir string

	// PkgName is the Go package name for the build directory.
	PkgName string

	// ModulePath is the module path from the project's go.mod
	// (e.g., "github.com/cleat-team/cleat").
	ModulePath string

	// ProjectRoot is the absolute path to the project root (where go.mod lives).
	ProjectRoot string

	// GoVersion is the Go version from the project's go.mod (e.g., "1.26").
	GoVersion string

	// Outputs holds the generated file contents.
	Outputs *OutputFiles

	// WASMOutput is the filename for the compiled WASM binary
	// (e.g., "order.wasm").
	WASMOutput string

	// Target is the compilation target. Only "go" (standard Go/wasip1) is
	// currently supported.
	Target string

	// XfrmSource, if non-nil, provides transformed source files to write
	// instead of copying original source files. Keyed by filename.
	XfrmSource map[string][]byte
}

// stagedManifestName records which user sources the last build copied into an
// output directory. A dotfile, so the Go toolchain ignores it when compiling
// the directory.
const stagedManifestName = ".cleat-staged"

// clearStaleStagedSources removes the user sources a PREVIOUS build staged into
// this directory and this one will not.
//
// THE DEFECT. -o is both the artifact destination and the staging directory:
// the build copies the workflow's own .go files there beside the generated
// ones. Nothing removed them, and every Go example's README documents the same
// `-o /tmp/out`, so following two of them in a row fails. Measured on
// cleat#1823:
//
//	cleat build -o /tmp/out ./examples/datapipeline/    exit 0
//	cleat build -o /tmp/out ./examples/event-driven/    exit 1
//	    subscription_workflow.go:190:6: toJSON redeclared in this block
//	        pipeline.go:186:6: other declaration of toJSON
//
// pipeline.go belongs to datapipeline. The error names two files from two
// different examples, reports a Go symbol clash rather than anything about
// cleat, and points at line numbers in a directory the user thinks of as
// output. The gen_*.go files are overwritten every time, which is why this
// bites only when two projects' OWN sources differ in name -- and why building
// one example twice is fine, so the failure looks intermittent.
//
// A MANIFEST, NOT A GLOB, AND THAT IS THE WHOLE DESIGN. Deleting *.go from
// OutDir would be deleting the user's files: -o is a path they chose, and
// `cleat build -o ~/src/myproject` is a typo away. This removes only names a
// previous cleat build recorded writing, so a directory cleat has never
// written to is never touched.
//
// AND A DIRECTORY WITH FOREIGN SOURCES IS REFUSED RATHER THAN MIXED. Without a
// manifest there is no way to tell a leftover from a file that was always
// there, so the honest answer is to stop and say which files are in the way.
// That replaces a compile error about redeclared symbols with one about the
// output directory, which is where the problem actually is.
func clearStaleStagedSources(outDir string, keep map[string]bool) error {
	previous, hadManifest := readStagedManifest(outDir)
	if hadManifest {
		for _, base := range previous {
			if keep[base] || strings.HasPrefix(base, "gen_") {
				continue
			}
			if err := os.Remove(filepath.Join(outDir, base)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("removing %s staged by a previous build: %w", base, err)
			}
		}
		return nil
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		return fmt.Errorf("reading the build directory: %w", err)
	}
	var foreign []string
	for _, e := range entries {
		base := e.Name()
		if e.IsDir() || !strings.HasSuffix(base, ".go") {
			continue
		}
		if keep[base] || strings.HasPrefix(base, "gen_") {
			continue
		}
		foreign = append(foreign, base)
	}
	if len(foreign) == 0 {
		return nil
	}
	sort.Strings(foreign)
	return fmt.Errorf(
		"the build directory %s already contains Go sources this build did not put there: %s\n"+
			"  cleat stages the workflow's own sources into -o beside the generated files, so\n"+
			"  building into a directory that already has .go files in it compiles them together\n"+
			"  and fails with a redeclaration error naming files from both.\n"+
			"  Use an empty directory, or one only cleat writes to.",
		outDir, strings.Join(foreign, ", "))
}

func readStagedManifest(outDir string) ([]string, bool) {
	data, err := os.ReadFile(filepath.Join(outDir, stagedManifestName))
	if err != nil {
		return nil, false
	}
	var names []string
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, true
}

func writeStagedManifest(outDir string, names []string) error {
	sort.Strings(names)
	body := strings.Join(names, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(filepath.Join(outDir, stagedManifestName), []byte(body), 0644); err != nil {
		return fmt.Errorf("writing the staged-source manifest: %w", err)
	}
	return nil
}

// staged is one user source file PrepareBuildDir will copy into the build
// directory, keyed by the flat base name it is staged under.
type staged struct {
	base    string
	content []byte
}

// PrepareBuildDir assembles the build directory: copies user source files,
// writes generated files, and creates a go.mod for wasip1 compilation.
func PrepareBuildDir(cfg *BuildConfig) error {
	// Create the build directory.
	if err := os.MkdirAll(cfg.OutDir, 0755); err != nil {
		return fmt.Errorf("creating build directory: %w", err)
	}

	// Collect the user sources this build will stage, BEFORE writing any of
	// them, so the stale ones from a previous build into the same directory
	// can be removed first. cleat#1823.
	var toStage []staged

	if len(cfg.XfrmSource) > 0 {
		for filename, content := range cfg.XfrmSource {
			base := filepath.Base(filename)
			if strings.HasPrefix(base, "gen_") {
				continue
			}

			// Warn on files with platform-specific suffixes that the
			// compiler will exclude for the WASM target.
			for _, warn := range analyzer.WasmFilenameWarnings(base) {
				fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
			}

			// Evaluate build constraints; skip files constrained out.
			ok, err := analyzer.MatchWasmBuildConstraint(filename, content)
			if err != nil {
				return fmt.Errorf("checking build constraints for %s: %w", base, err)
			}
			if !ok {
				continue
			}
			toStage = append(toStage, staged{base, rewritePackageToMain(content)})
		}
	} else {
		goFiles, err := filepath.Glob(filepath.Join(cfg.SrcDir, "*.go"))
		if err != nil {
			return fmt.Errorf("globbing source files: %w", err)
		}
		for _, src := range goFiles {
			base := filepath.Base(src)
			if strings.HasPrefix(base, "gen_") {
				continue
			}

			// Warn on files with platform-specific suffixes that the
			// compiler will exclude for the WASM target.
			for _, warn := range analyzer.WasmFilenameWarnings(base) {
				fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
			}

			// Evaluate build constraints; skip files constrained out.
			content, err := os.ReadFile(src)
			if err != nil {
				return fmt.Errorf("reading %s: %w", base, err)
			}
			ok, err := analyzer.MatchWasmBuildConstraint(src, content)
			if err != nil {
				return fmt.Errorf("checking build constraints for %s: %w", base, err)
			}
			if !ok {
				continue
			}
			toStage = append(toStage, staged{base, rewritePackageToMain(content)})
		}
	}

	keep := make(map[string]bool, len(toStage))
	for _, f := range toStage {
		keep[f.base] = true
	}
	if err := clearStaleStagedSources(cfg.OutDir, keep); err != nil {
		return err
	}

	for _, f := range toStage {
		if err := os.WriteFile(filepath.Join(cfg.OutDir, f.base), f.content, 0644); err != nil {
			return fmt.Errorf("writing %s: %w", f.base, err)
		}
	}
	names := make([]string, 0, len(toStage))
	for _, f := range toStage {
		names = append(names, f.base)
	}
	if err := writeStagedManifest(cfg.OutDir, names); err != nil {
		return err
	}

	// Write generated files.
	writeFile := func(name, content string) error {
		if content == "" {
			return nil
		}
		path := filepath.Join(cfg.OutDir, name)
		return os.WriteFile(path, []byte(content), 0644)
	}

	if err := writeFile("gen_wasm_imports.go", cfg.Outputs.Imports); err != nil {
		return err
	}
	if err := writeFile("gen_wasm_memory.go", cfg.Outputs.Memory); err != nil {
		return err
	}
	if err := writeFile("gen_host_adapter.go", cfg.Outputs.Adapter); err != nil {
		return err
	}
	patchAdapterImports(filepath.Join(cfg.OutDir, "gen_host_adapter.go"))
	if err := writeFile("gen_wasm_exports.go", cfg.Outputs.Exports); err != nil {
		return err
	}

	// main is required by Go wasip1.  The wasmtime backend calls _start
	// which runs main().  main() polls for work via cleat_poll_work,
	// dispatches to the entry point via cleatDispatch, and signals
	// completion via cleatCompleteImport.  If no work is available
	// (entryLen == 0, e.g. wazero backend), main() returns immediately
	// and the backend calls exports directly instead.
	mainStub := MainStubSource()
	if err := writeFile("gen_main_stub.go", mainStub); err != nil {
		return err
	}

	// Create go.mod with replace directive pointing to the project root.
	goVersion := cfg.GoVersion
	if goVersion == "" {
		goVersion = "1.23"
	}
	// Write a minimal go.mod for wasip1 compilation. go mod tidy is run by
	// the caller to generate go.sum.
	//
	// The require line names SDKModulePath, a constant. It used to be built as
	// cfg.ModulePath+"/cleat" -- the *enclosing* module's path with "/cleat"
	// appended -- with a replace pointing at cfg.ProjectRoot+"/cleat". That is
	// only correct for a workflow that lives directly in this repository's root
	// module, because only there does "<module>/cleat" happen to name the SDK.
	// For a project `cleat init` scaffolds (module example.com/myapp) it
	// generated `require example.com/myapp/cleat v0.0.0` replaced by a
	// myapp/cleat directory that does not exist, and `go mod tidy` in the build
	// directory failed with exactly that path. The same thing happens for a
	// workflow in any nested module of this repo.
	//
	// The version and the local checkout, unlike the path, are not fixed:
	//   - sdkReplaceDir finds a sibling SDK checkout by walking up from the
	//     project root, which is what makes an in-repo workflow build against
	//     the tree it sits in rather than a published release.
	//   - failing that, the version the workflow's own module already requires
	//     is used, so an external project builds against the SDK it compiles
	//     against.
	sdkDir := sdkReplaceDir(cfg.ProjectRoot)
	sdkVersion := "v0.0.0"
	if sdkDir == "" {
		if v := sdkRequiredVersion(cfg.ProjectRoot); v != "" {
			sdkVersion = v
		}
	}

	if err := checkStagedImportsSatisfiable(cfg, toStage, sdkDir != ""); err != nil {
		return err
	}

	modContent := fmt.Sprintf(`module cleat-build

go %s

require %s %s
`, goVersion, SDKModulePath, sdkVersion)
	if sdkDir != "" {
		modContent += fmt.Sprintf("\nreplace %s => %s\n", SDKModulePath, sdkDir)
		// The root module too, when the SDK comes from a local checkout.
		//
		// cleat/go.mod requires the root module at v0.0.0 and resolves it with
		// its own `replace ../` -- and a replace inside a *dependency* module is
		// ignored, so nothing here can resolve v0.0.0 unless this go.mod says
		// how. It went unnoticed for a long time only because module graph
		// pruning usually drops that edge; the moment anything in package cleat's
		// own tests imports the engine, `go mod tidy` in this directory needs the
		// root module's go.mod and fails with "unknown revision v0.0.0" -- for
		// every workflow build, from a change in a test file that never runs here.
		//
		// Emitting it unconditionally alongside the SDK replace removes that
		// coupling. TestGeneratedGoModResolvesTheRootModule pins it.
		modContent += fmt.Sprintf("\nrequire %s v0.0.0\n\nreplace %s => %s\n",
			RootModulePath, RootModulePath, filepath.Dir(sdkDir))
	}

	modPath := filepath.Join(cfg.OutDir, "go.mod")
	if err := os.WriteFile(modPath, []byte(modContent), 0644); err != nil {
		return fmt.Errorf("writing go.mod: %w", err)
	}

	// Propagate replace directives from the source module's go.mod into the
	// build directory.  The generated go.mod has a single replace for the
	// cleat submodule, but workflows that import other local modules (e.g.
	// protocol packages, sibling modules) need those path-based replaces
	// carried forward so that go mod tidy resolves local files instead of
	// trying to pull from the network.
	//
	// Whether the SDK and root replaces were written above is passed in rather
	// than assumed: see the skip in propagateReplaces, which is correct only
	// when they were.
	if err := propagateReplaces(cfg.ProjectRoot, cfg.OutDir, modPath, sdkDir != ""); err != nil {
		fmt.Fprintf(os.Stderr, "warning: propagating replace directives: %v\n", err)
	}

	return nil
}

// sourceModuleDirectoryReplaces returns the Old.Path of every directory-path
// replace declared in projectRoot's own go.mod -- the same set
// propagateReplaces forwards into the generated build go.mod (see its
// identical modfile.IsDirectoryPath filter). Returns nil if the file is
// missing or does not parse; a check with nothing to compare against should
// not invent a new failure mode out of that.
func sourceModuleDirectoryReplaces(projectRoot string) []string {
	modPath := filepath.Join(projectRoot, "go.mod")
	data, err := os.ReadFile(modPath)
	if err != nil {
		return nil
	}
	modFile, err := modfile.Parse(modPath, data, nil)
	if err != nil {
		return nil
	}
	var paths []string
	for _, r := range modFile.Replace {
		if modfile.IsDirectoryPath(r.New.Path) {
			paths = append(paths, r.Old.Path)
		}
	}
	return paths
}

// checkStagedImportsSatisfiable refuses a build whose staged sources import a
// package this build cannot resolve locally: one that belongs to the
// workflow's own source module (cfg.ModulePath) but is not the workflow's own
// directory.
//
// PrepareBuildDir stages a workflow's source with a flat, non-recursive copy
// (filepath.Glob(cfg.SrcDir+"/*.go"), or XfrmSource keyed and copied by
// filepath.Base) -- either way, the ONLY package of cfg.ModulePath's tree this
// build ever has locally is the one being compiled. A subpackage of SrcDir --
//
//	order-lifecycle/
//	  order.go              <- staged
//	  emailclient/          <- never staged, and staging cannot notice
//	    client.go
//
// -- and a SIBLING package elsewhere in the same module are equally absent:
// staging never copies anything outside SrcDir, so neither shape is a special
// case of the other. `go mod tidy` in the build directory then falls through
// to the module proxy for such an import: if cfg.ModulePath has never been
// published there, resolution fails loudly (the incident this guards,
// cleat#2658 / cleat#2657); if it has, and a published version happens to
// contain a package at that import path, the build can succeed SILENTLY
// against that stale published copy instead of the local one sitting unbuilt
// in the tree.
//
// The question this asks is "which module owns this import", not "is it
// nested under SrcDir" -- and it is answered by the LONGEST matching prefix
// among every module path this build actually knows how to resolve locally:
// cfg.ModulePath itself, SDKModulePath (always an explicit require),
// RootModulePath (replaced locally whenever rootReplaced, i.e. a local SDK
// checkout was found), and whatever directory-path replaces the workflow's
// own go.mod declares (sourceModuleDirectoryReplaces -- the identical set
// propagateReplaces forwards). Refusing only when the LONGEST match is
// cfg.ModulePath itself, and cfg.ModulePath is not among the paths already
// covered by one of those replaces, is what tells a nested module apart from
// a module whose path it merely shares a string prefix with:
// "github.com/cleat-team/cleat/examples/order-lifecycle/emailclient" starts
// with RootModulePath, but examples/ is its own go.mod, so that subtree is
// NOT part of the root module and RootModulePath's replace does not reach it
// -- cfg.ModulePath ("github.com/cleat-team/cleat/examples") is the longer,
// and correct, match. The same rule also covers the root-module-workflow
// edge case this file's history got wrong the first time: there,
// cfg.ModulePath IS RootModulePath, so the "already covered by a replace"
// check is what excuses it, not a name comparison against RootModulePath or
// SDKModulePath bolted on beside the main rule.
func checkStagedImportsSatisfiable(cfg *BuildConfig, toStage []staged, rootReplaced bool) error {
	if cfg.ModulePath == "" {
		return nil
	}

	replacedElsewhere := sourceModuleDirectoryReplaces(cfg.ProjectRoot)

	knownModules := make([]string, 0, len(replacedElsewhere)+3)
	knownModules = append(knownModules, cfg.ModulePath, SDKModulePath)
	if rootReplaced {
		knownModules = append(knownModules, RootModulePath)
	}
	knownModules = append(knownModules, replacedElsewhere...)

	isReplaced := func(mod string) bool {
		if mod == SDKModulePath || (rootReplaced && mod == RootModulePath) {
			return true
		}
		for _, r := range replacedElsewhere {
			if mod == r {
				return true
			}
		}
		return false
	}

	owningModule := func(path string) string {
		best := ""
		for _, m := range knownModules {
			if path != m && !strings.HasPrefix(path, m+"/") {
				continue
			}
			if len(m) > len(best) {
				best = m
			}
		}
		return best
	}

	fset := token.NewFileSet()
	for _, f := range toStage {
		af, err := parser.ParseFile(fset, f.base, f.content, parser.ImportsOnly)
		if err != nil {
			// A file that fails to parse fails later, at compile time, with a
			// clearer message than this check could give; do not shadow it.
			continue
		}
		for _, imp := range af.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if owningModule(path) != cfg.ModulePath || isReplaced(cfg.ModulePath) {
				continue
			}
			return fmt.Errorf(
				"%s imports %q, a package in this workflow's own module (%s) that is neither "+
					"its own directory nor covered by a replace -- cleat build stages only this "+
					"workflow's own source files, with a flat copy, so a sibling or subpackage "+
					"import can never be satisfied from the local build and would otherwise be "+
					"resolved from the module proxy, possibly against a stale published copy "+
					"instead of the code sitting in this tree",
				f.base, path, cfg.ModulePath)
		}
	}
	return nil
}

// FindRepoRoot walks up from the given directory looking for go.mod to
// locate the repository root. Returns the absolute path to the directory
// containing go.mod, or an error if not found.
func FindRepoRoot(from string) (string, error) {
	abs, err := filepath.Abs(from)
	if err != nil {
		return "", fmt.Errorf("resolving path %s: %w", from, err)
	}
	// Two passes, and the order matters. The first looks for the go.mod that
	// declares the ROOT module; only if there is none does it fall back to the
	// nearest go.mod of any kind.
	//
	// Nearest-first was the original behaviour and it broke the moment this
	// repository grew nested modules. Called from a Python workflow under
	// tests/plugin-harness/testdata/, the nearest go.mod became
	// tests/plugin-harness/go.mod, so repoRoot resolved to tests/plugin-harness
	// and the caller looked for python-sdk/scripts/build_wasm.py underneath it.
	// The build failed, and TestPluginCalls_Wasm_Python t.Skipf'd on that
	// failure -- a skip standing in for a break, which only the job's skip
	// budget of 0 caught.
	//
	// The fallback keeps the old behaviour for a tree that is not this
	// repository, where there is no root module to find.
	if root := findModuleRootDeclaring(abs, RootModulePath); root != "" {
		return root, nil
	}
	dir := abs
	for {
		if fi, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !fi.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found from %s", from)
		}
		dir = parent
	}
}

// findModuleRootDeclaring walks up from dir looking for a go.mod whose module
// path is exactly want, and returns that directory, or "" if there is none.
func findModuleRootDeclaring(dir, want string) string {
	for {
		modPath := filepath.Join(dir, "go.mod")
		if data, err := os.ReadFile(modPath); err == nil {
			if f, err := modfile.Parse(modPath, data, nil); err == nil &&
				f.Module != nil && f.Module.Mod.Path == want {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func BuildPythonWasm(entry, output string, verbose bool) error {
	return BuildPythonWasmWithRuntime(entry, output, "", verbose)
}

// AbsoluteEntryPath makes the file half of a "path:function" entry spec
// absolute, leaving the function name untouched.
//
// Exported so it can be tested without a Python toolchain: the behaviour is
// pure string and filesystem-path work, and the alternative is a test that
// needs componentize-py to say anything at all.
//
// rsplit on the LAST colon, matching build_wasm.py's `entry.rsplit(":", 1)`,
// so a directory containing a colon resolves the same way on both sides.
//
// An entry with no colon, or one whose colon is at position 0, is returned
// untouched: there is no file half to resolve, and build_wasm.py's parse_entry
// should reject it with its own message rather than have this silently
// reinterpret it. Same for a path that is already absolute, and for the case
// where filepath.Abs fails -- passing the original through leaves the error to
// the layer that can describe it.
func AbsoluteEntryPath(entry string) string {
	i := strings.LastIndex(entry, ":")
	if i <= 0 {
		return entry
	}
	abs, err := filepath.Abs(entry[:i])
	if err != nil {
		return entry
	}
	return abs + entry[i:]
}

// BuildPythonWasmWithRuntime compiles a Python workflow to WASM, selecting
// the output format based on targetRuntime:
//   - "wasmtime" — Component Model binary (skip decomposition)
//   - "wazero"   — decomposed core WASM module
//   - ""         — the component, as for "wasmtime" (default; it used to mean both formats and
//     warned about wasm-tools on every build, cleat#3818)
//
// WHERE build_wasm.py COMES FROM. Until cleat#3793 this found it only by walking
// up from the project directory to a cleat repo root and into
// python-sdk/scripts/ (cleat#1971), so a project outside a checkout -- every
// real user's, once cleat-sdk was on PyPI -- failed with "finding repo root:
// go.mod not found". findPythonBuildScript tries the checkout first, so a build
// inside the repository behaves as it always did, and then the cleat-sdk
// package installed for the python3 on PATH, which ships the script and the WIT
// beside it (python-sdk/setup.py).
func BuildPythonWasmWithRuntime(entry, output, targetRuntime string, verbose bool) error {
	return buildPythonWasm(entry, output, targetRuntime, "", verbose, false, nil)
}

// BuildPythonWasmForCLI compiles with CLI-managed schema output and stamp inputs.
func BuildPythonWasmForCLI(entry, output, targetRuntime, packageRoot string, stampEnv map[string]string) error {
	return buildPythonWasm(entry, output, targetRuntime, packageRoot, false, true, stampEnv)
}

func buildPythonWasm(entry, output, targetRuntime, packageRoot string, verbose, cliSchema bool, stampEnv map[string]string) error {
	buildScript, workDir, err := findPythonBuildScript()
	if err != nil {
		return err
	}

	// THE ENTRY PATH IS MADE ABSOLUTE HERE, and the reason is cmd.Dir below.
	//
	// build_wasm.py runs with its working directory set to the SDK root, and
	// validate_entry resolves the path with a bare Path(entry_file) -- so a
	// RELATIVE entry was looked up under python-sdk/ rather than under the
	// directory the user ran the command in. Both documented Python example
	// commands are relative, so both failed:
	//
	//	$ cd examples/python-langchain
	//	$ cleat build --target python --entry research_agent.py:langchain_research_agent
	//	Error: Entry file not found: research_agent.py     <- it is right there
	//
	// cleat#1836. Resolving in Go rather than in build_wasm.py keeps the fix
	// next to the cmd.Dir that causes it: the script is entitled to assume its
	// own working directory, and the caller is the one changing it.
	//
	if packageRoot == "" {
		entry = AbsoluteEntryPath(entry)
	}
	args := []string{buildScript, "--entry", entry, "--output", output}
	if packageRoot != "" {
		args = append(args, "--path", packageRoot)
	}
	if verbose {
		args = append(args, "--verbose")
	}
	if targetRuntime != "" {
		args = append(args, "--runtime", targetRuntime)
	}

	cmd := exec.Command("python3", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Dir = workDir

	if cliSchema {
		// An older installed SDK can still compile a file entry. It ignores
		// this environment variable and would reject a new command-line flag.
		cmd.Env = append(cmd.Environ(), "CLEAT_BUILD_SKIP_SCHEMA=1")
		for key, value := range stampEnv {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	return cmd.Run()
}

// PythonBuildExitUnmeasuredComponentizePy is the exit status build_wasm.py gives a build it REFUSED because the installed componentize-py is not the
// version the SDK was measured on (cleat#4383), as opposed to 1, a build that ran and failed. It must equal EXIT_UNMEASURED_COMPONENTIZE_PY in
// python-sdk/scripts/build_wasm.py; TestPythonBuildExitStatusMatchesTheScript holds the two together.
const PythonBuildExitUnmeasuredComponentizePy = 3

// AllowUnmeasuredComponentizePyEnv is the variable that lets such a build go on. `cleat build --allow-unmeasured-componentize-py` sets it for the script it
// runs, and the script reads the same name, so a CI job or a container can set it without a flag.
const AllowUnmeasuredComponentizePyEnv = "CLEAT_ALLOW_UNMEASURED_COMPONENTIZE_PY"

// IsPythonComponentizeVersionRefused reports whether err is the build script refusing an unmeasured componentize-py. The script has already said so on
// stderr, with the fix and the override; the CLI's own advice ("check that the file has a @cleat_entry function") is about a compile that failed, and
// printed after this it would send the reader to their source for a problem in their environment.
func IsPythonComponentizeVersionRefused(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == PythonBuildExitUnmeasuredComponentizePy
}

// pythonBuildScriptError is returned when no build_wasm.py can be found, as
// opposed to one that was found and failed. The two need different messages:
// the CLI's "check that the file has a @cleat_entry function" advice is about a
// failed compile, and printed after "cleat-sdk is not installed" it sends the
// reader to their own source for a problem that is in their environment.
type pythonBuildScriptError struct{ msg string }

func (e *pythonBuildScriptError) Error() string { return e.msg }

// IsPythonBuildScriptNotFound reports whether err means no build script could be
// located, in a checkout or in an installed cleat-sdk.
func IsPythonBuildScriptNotFound(err error) bool {
	var e *pythonBuildScriptError
	return errors.As(err, &e)
}

// pythonBuildScriptRel is where build_wasm.py sits inside the cleat-sdk package
// once installed; python-sdk/setup.py puts it there.
var pythonBuildScriptRel = filepath.Join("_build", "build_wasm.py")

// findPythonBuildScript returns the build script to run and the directory to
// run it in. It prefers a checkout, then the installed package.
//
// workDir is the SDK root for a checkout, because the script has always run
// there, and "" for an installed package, which leaves the process working
// directory alone: every path build_wasm.py receives is absolute, and an
// installed SDK has no root of its own to stand in.
func findPythonBuildScript() (script, workDir string, err error) {
	return locatePythonBuildScript(FindRepoRoot, installedPythonSDKDir)
}

// PythonSDKBuildRoot reports the cleat-sdk ROOT the next Python build will compile from: the
// checkout's python-sdk directory (or an editable install's source root), or "" when the build
// will use the cleat-sdk package installed for the python3 on PATH.
//
// It answers the question the BUILD answers, because it calls the build's own lookup
// (findPythonBuildScript). A second lookup that agreed only sometimes is how a build fact goes
// wrong: cmd/cleat's findPythonSDKDir checks <exeDir>/python-sdk, <exeDir>/../python-sdk and
// CWD/python-sdk and never walks up, so `cd examples/python-hello && cleat build --target python`
// -- the invocation that example's README and docstring document -- resolves the checkout for the
// compile and "" for anything built on findPythonSDKDir. A source digest stamped from the wrong
// answer would name the installed distribution for bytes compiled from the checkout (cleat#4545).
//
// An error is exactly the error BuildPythonWasmWithRuntime returns for the same state, so a caller
// that ignores it is about to fail the build anyway.
func PythonSDKBuildRoot() (root string, err error) {
	_, workDir, err := findPythonBuildScript()
	if err != nil {
		return "", err
	}
	return workDir, nil
}

// locatePythonBuildScript is findPythonBuildScript with its two lookups passed
// in, so the order and the messages can be tested without a Python toolchain.
func locatePythonBuildScript(
	repoRoot func(from string) (string, error),
	installedDir func() (string, error),
) (script, workDir string, err error) {
	var checkoutNote string
	if root, rerr := repoRoot("."); rerr != nil {
		checkoutNote = fmt.Sprintf("not inside a cleat checkout (%v)", rerr)
	} else {
		sdkRoot := filepath.Join(root, "python-sdk")
		candidate := filepath.Join(sdkRoot, "scripts", "build_wasm.py")
		if _, serr := os.Stat(candidate); serr == nil {
			return candidate, sdkRoot, nil
		}
		// A go.mod was found, but it is some other project's: the nearest
		// go.mod of any kind is FindRepoRoot's documented fallback.
		checkoutNote = fmt.Sprintf("no %s", candidate)
	}

	pkg, ierr := installedDir()
	if ierr != nil {
		return "", "", &pythonBuildScriptError{fmt.Sprintf("cannot build a Python workflow: %s, and the cleat-sdk "+
			"package is not installed for the python3 on PATH (%v).\n"+
			"Install it in the environment you build from, for example:\n"+
			"    python3 -m venv .venv && . .venv/bin/activate\n"+
			"    pip install cleat-sdk componentize-py==0.25.1", checkoutNote, ierr)}
	}
	candidate := filepath.Join(pkg, pythonBuildScriptRel)
	if _, serr := os.Stat(candidate); serr != nil {
		// An editable install (pip install -e <checkout>/python-sdk) points the package at the SDK's own source tree, and _build/ is made only when
		// the package is BUILT (python-sdk/setup.py), so an editable install never has it (cleat#4516). The script it would have shipped is the
		// source file beside the package, and it runs exactly as it does in a checkout: from the SDK root.
		if script, root, ok := editablePythonBuildScript(pkg); ok {
			return script, root, nil
		}
		return "", "", &pythonBuildScriptError{fmt.Sprintf("cannot build a Python workflow: %s, and the cleat-sdk installed at %s "+
			"has no build script (%s). A release install ships it, so this is a cleat-sdk older than the build tooling "+
			"(upgrade it with `pip install --upgrade cleat-sdk`) or an install that does not carry it; install the SDK "+
			"without -e (`pip install cleat-sdk`), or build from a cleat checkout",
			checkoutNote, pkg, pythonBuildScriptRel)}
	}
	return candidate, "", nil
}

// editablePythonBuildScript reports the build script of an editable install: pkg is <root>/cleat_sdk, and <root> is a Python project (setup.py or
// pyproject.toml) whose scripts/build_wasm.py is the source of the file a built package ships under _build/. Both conditions are asked, because a
// directory that merely has a scripts/ folder beside a package called cleat_sdk is not evidence of an SDK source tree.
func editablePythonBuildScript(pkg string) (script, root string, ok bool) {
	if filepath.Base(pkg) != "cleat_sdk" {
		return "", "", false
	}
	root = filepath.Dir(pkg)
	script = filepath.Join(root, "scripts", "build_wasm.py")
	if _, err := os.Stat(script); err != nil {
		return "", "", false
	}
	for _, project := range []string{"setup.py", "pyproject.toml"} {
		if _, err := os.Stat(filepath.Join(root, project)); err == nil {
			return script, root, true
		}
	}
	return "", "", false
}

// installedPythonSDKDir asks the python3 on PATH where cleat_sdk is installed.
// importlib's find_spec does not import the package, so a package whose own
// import fails still reports where it is; and it prints nothing for a package
// that is not installed, which is how "not installed" is told from "python3
// is missing".
func installedPythonSDKDir() (string, error) {
	out, err := exec.Command("python3", "-c",
		"import importlib.util as u\n"+
			"s = u.find_spec('cleat_sdk')\n"+
			"print(list(s.submodule_search_locations)[0] if s and s.submodule_search_locations else '')").Output()
	if err != nil {
		return "", fmt.Errorf("running python3: %w", err)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return "", errors.New("import cleat_sdk finds nothing")
	}
	return dir, nil
}

// rewritePackageToMain replaces the first "package <name>" declaration with
// "package main", preserving any //go:build constraints or comments above it.
func rewritePackageToMain(content []byte) []byte {
	// Find the first "package <name>" line and rewrite it.
	// We scan each line by looking for newline characters. For files that end
	// without a trailing newline we also check the last fragment directly.
	var result []byte
	done := false
	for i := 0; i < len(content); i++ {
		if !done && content[i] == '\n' {
			// Check if the previous line was "package X"
			lineStart := 0
			if i > 0 {
				for j := i - 1; j >= 0 && content[j] != '\n'; j-- {
					lineStart = j
				}
			}
			line := string(content[lineStart:i])
			if strings.HasPrefix(strings.TrimSpace(line), "package ") {
				// Found the package declaration — rewrite it.
				result = append(result, content[:lineStart]...)
				result = append(result, []byte("package main")...)
				result = append(result, content[i:]...)
				done = true
				break
			}
		}
	}
	if !done {
		// Check the last line of the file (handles files without a trailing
		// newline whose last line is the package declaration).
		lineStart := 0
		for j := len(content) - 1; j >= 0 && content[j] != '\n'; j-- {
			lineStart = j
		}
		line := string(content[lineStart:])
		if strings.HasPrefix(strings.TrimSpace(line), "package ") {
			result = append(result, content[:lineStart]...)
			result = append(result, []byte("package main")...)
			return result
		}
		return content // no package declaration found, return as-is
	}
	return result
}

// SDKModulePath is the guest SDK's module path. It is a constant of the
// project, not something to derive from whichever module a workflow happens to
// live in.
const SDKModulePath = "github.com/cleat-team/cleat/cleat"

// RootModulePath is the engine module's path. The SDK requires it, so a build
// directory replacing the SDK with a local checkout must be able to resolve it
// too -- see where this is used.
const RootModulePath = "github.com/cleat-team/cleat"

// sdkReplaceDir returns the absolute path of a local SDK checkout to replace
// SDKModulePath with, or "" if there is none.
//
// It walks up from start looking for a cleat/ subdirectory whose go.mod
// declares SDKModulePath. That finds this repository's own cleat/ directory
// from anywhere inside the repo -- including from a nested module such as
// tests/plugin-harness or examples/, which is the case that stopped working
// when those became separate modules -- and finds nothing in a user's project,
// which is correct: they should build against a released SDK.
//
// The go.mod is read rather than just stat'ed. A directory named "cleat" in
// someone's project is not unusual, and replacing the SDK with an unrelated
// directory would fail in a way that points nowhere near the cause.
func sdkReplaceDir(start string) string {
	dir := start
	for {
		mod := filepath.Join(dir, "cleat", "go.mod")
		if data, err := os.ReadFile(mod); err == nil {
			if f, err := modfile.Parse(mod, data, nil); err == nil &&
				f.Module != nil && f.Module.Mod.Path == SDKModulePath {
				return filepath.Join(dir, "cleat")
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// sdkRequiredVersion returns the version of SDKModulePath that the module
// rooted at projectRoot requires, or "" if it does not require it.
//
// Used only when there is no local checkout: an external project builds its
// workflow against the same SDK version its own code compiles against, rather
// than against a v0.0.0 that resolves to nothing.
func sdkRequiredVersion(projectRoot string) string {
	modPath := filepath.Join(projectRoot, "go.mod")
	data, err := os.ReadFile(modPath)
	if err != nil {
		return ""
	}
	f, err := modfile.Parse(modPath, data, nil)
	if err != nil {
		return ""
	}
	for _, r := range f.Require {
		if r.Mod.Path == SDKModulePath {
			return r.Mod.Version
		}
	}
	return ""
}

// propagateReplaces reads the source module's go.mod, extracts all replace
// directives with local filesystem paths, adjusts paths to be relative to
// the build directory, and appends them to the build directory's go.mod.
// The generated go.mod only has a single replace for the cleat submodule,
// but workflows often import other local modules that use path-based replaces.
func propagateReplaces(projectRoot, outDir, modPath string, wroteSDKReplaces bool) error {
	srcModPath := filepath.Join(projectRoot, "go.mod")
	data, err := os.ReadFile(srcModPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("reading source go.mod: %w", err)
	}

	modFile, err := modfile.Parse(srcModPath, data, nil)
	if err != nil {
		return fmt.Errorf("parsing source go.mod: %w", err)
	}

	if len(modFile.Replace) == 0 {
		return nil
	}

	var extra []string
	for _, r := range modFile.Replace {
		if !modfile.IsDirectoryPath(r.New.Path) {
			continue
		}
		// The SDK's replace, if one was needed AND found, was already written
		// above. Emitting it twice is not a duplicate that go tolerates -- it
		// is "go.mod: repeated replacement of <path>", and the build fails.
		//
		// The condition used to be unguarded, and "already written above" is
		// true only when sdkReplaceDir found a checkout. When it returned "",
		// nothing was written above and this dropped the only replaces that
		// could resolve the SDK locally -- so a project that deliberately pins
		// the SDK to its own checkout got a workflow compiled against whatever
		// the module proxy served, with no diagnostic. See #771: cleat-ports
		// clones cleat to .cleat-src/ and pins the workflow module there, a
		// layout sdkReplaceDir cannot find, and every workflow it built would
		// have been testing a published release while reporting on a commit.
		// It surfaced only because v0.0.0 does not exist on the proxy and go
		// mod tidy failed for that unrelated reason; a project pinning a real
		// version would have gotten a clean, wrong build.
		if wroteSDKReplaces && (r.Old.Path == SDKModulePath || r.Old.Path == RootModulePath) {
			continue
		}
		// filepath.Join does NOT special-case an already-absolute second
		// argument -- Join("/proj", "/abs/dep") is "/proj/abs/dep" -- so
		// joining unconditionally nested an absolute replace under the project
		// and produced a path that does not exist. `go mod edit
		// -replace=foo=/abs/path` writes exactly that form, and it is the
		// natural one in a monorepo; the failure surfaced as an opaque `go mod
		// tidy` error about a module it could not find. cleat#1322.
		//
		// A RELATIVE path must still resolve against projectRoot, which is what
		// the join was for and what a naive fix would break. Both cases are
		// pinned in absolute_replace_is_not_nested_test.go.
		newPath := r.New.Path
		if !filepath.IsAbs(newPath) {
			newPath = filepath.Join(projectRoot, newPath)
		}
		absReplace, err := filepath.Abs(newPath)
		if err != nil {
			continue
		}
		extra = append(extra, fmt.Sprintf("replace %s => %s", r.Old.Path, absReplace))
	}

	if len(extra) == 0 {
		return nil
	}

	f, err := os.OpenFile(modPath, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("appending to build go.mod: %w", err)
	}
	defer f.Close()

	fmt.Fprintln(f, "")
	for _, s := range extra {
		fmt.Fprintln(f, s)
	}
	return nil
}

// patchAdapterImports adds missing "strings" import to the generated host adapter
// if the adapter body references strings.* functions.
// patchAdapterImports adds "strings" to the generated adapter when its code
// actually uses the package.
//
// It asks the QUESTION with a parser rather than a substring search, and that
// is not fastidiousness. It was
//
//	if !strings.Contains(content, "strings.") { return }
//
// which cannot tell a use from a SENTENCE ABOUT a use. A comment in the
// emitted helpers reading "this was strings.Index(json, ...)" -- prose
// explaining a call that is no longer there -- made this add an import nothing
// referenced, and every guest build failed with
//
//	./gen_host_adapter.go:8:2: "strings" imported and not used
//
// That is the same defect this file's PR was fixing one layer down, where a
// brace scan could not tell a brace from a brace inside a string. A text
// search cannot tell a thing from a sentence about the thing; a parser can,
// because comments are not in the AST.
//
// The generated file parses cleanly even while it is missing this import --
// an undefined package qualifier is a type error, not a syntax error -- so
// go/parser is usable here without the import already being present.
func patchAdapterImports(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	content := string(data)
	if strings.Contains(content, `"strings"`) {
		return
	}
	if !usesPackage(content, "strings") {
		return
	}
	content = strings.Replace(content, "import (", "import (\n\t\"strings\"", 1)
	os.WriteFile(path, []byte(content), 0644)
}

// usesPackage reports whether src contains a real qualified reference to pkg,
// e.g. strings.Index. Comments and string literals do not count.
//
// A parse failure returns false rather than guessing: the caller's only action
// is to ADD an import, and adding one that is not needed breaks the build
// outright, while failing to add one that is needed breaks it in a way the
// compiler names precisely. Neither is good, but the second is diagnosable.
func usesPackage(src, pkg string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if found {
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
			found = true
			return false
		}
		return true
	})
	return found
}

// MainStubSource is the gen_main_stub.go this package emits for a Go guest.
//
// Exported so that engine/guest_buffer_matches_the_host_test.go can assert the
// input buffer it declares equals engine.DefaultOutBufSize. The dependency only
// runs one way -- engine imports wasm -- so the guest cannot reference the
// host's constant and nothing but that test relates the two numbers.
//
// Returning the SOURCE rather than the size is deliberate: what ships is this
// string, and a stub that stopped using its declared size would still satisfy
// an assertion about a size constant.
func MainStubSource() string {
	return `package main

import "unsafe"

const argsBufSize = 65536

func main() {
	var entryNameBuf [256]byte

	// THE INPUT BUFFER STAYS AT 64 KiB, AND THAT IS A MEASURED DECISION
	// RATHER THAN AN OVERSIGHT -- see the long note on argsBufSize below.
	var argsBuf [argsBufSize]byte

	ret := cleatPollWorkImport(
		unsafe.Pointer(&entryNameBuf[0]), 256,
		unsafe.Pointer(&argsBuf[0]), argsBufSize,
	)
	entryNameLen := uint32(ret >> 32)
	argsLen := uint32(ret)
	if entryNameLen == 0 {
		return
	}
	entryName := string(entryNameBuf[:entryNameLen])
	args := argsBuf[:argsLen]
	result := cleatDispatch(entryName, args)
	if result == nil {
		// nil means cleatDispatch did not recognise entryName. That is a
		// FAILURE and must be reported on the error channel; it used to be
		// returned as a result reading {"error":"unknown entry point: ..."},
		// which arrived here and was completed with status 0 -- success. The
		// host routes by entry-point name and had no other way to tell a name
		// the guest never heard of from one that ran, which is how every defer
		// in every Go WASM workflow did nothing while the host recorded
		// success. IMPROVEMENT-PLAN 3.70.
		errStr := encodeJSONString("unknown entry point: " + entryName)
		errPtr, errLen := stringPtr(errStr)
		cleatCompleteImport(1, errPtr, errLen)
		return
	}
	resultPtr, resultLen := stringPtr(string(result))
	cleatCompleteImport(0, resultPtr, resultLen)
}
`
}
