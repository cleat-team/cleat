// Command cleat is the workflow transformer CLI.
//
// Usage:
//
//	cleat build <package>     — analyze and compile a workflow package
//	cleat vet <package>       — validate a workflow package (no compilation)
//
// The build command runs the full transformer pipeline: package loading,
// call graph construction, cleat closure computation, HostCalls threading
// verification, WASM import generation, host adapter generation, WASM export
// generation, and compilation.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"log/slog"
	"time"

	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/analyzer"
	"github.com/cleat-team/cleat/internal/callgraph"
	"github.com/cleat-team/cleat/internal/closure"
	"github.com/cleat-team/cleat/internal/transform"
	"github.com/cleat-team/cleat/wasm"
	"gopkg.in/yaml.v3"
)

var dbConnStr string
var dbCredProviderName = "env"
var dbCredPath string
var buildTenantID string

func main() {
	flag.StringVar(&dbConnStr, "db", "", "PostgreSQL connection string (or set CLEAT_DATABASE_URL)")
	// Global, not per-subcommand, so it must precede the subcommand:
	// `cleat --tenant X deploy foo.wasm`, never `cleat deploy --tenant X`.
	// flag.Parse() stops at the first non-flag argument and each subcommand
	// builds its own ExitOnError FlagSet, so the trailing form exits 2 with
	// "flag provided but not defined: -tenant".
	//
	// That was inert until cleat#1038 -- `--tenant` did nothing on `deploy` in
	// either position, so the position did not matter. It does now, which is
	// why it is named in Usage below rather than left to be discovered.
	flag.StringVar(&buildTenantID, "tenant", "", "tenant UUID for build-time child-version resolution and for `deploy` (default: zero UUID for single-tenant)")
	flag.StringVar(&dbCredProviderName, "db-credential-provider", "env", "DB credential provider: env, vault, or aws-secrets-manager")
	flag.StringVar(&dbCredPath, "db-credential-path", "", "Path/name for credential provider (vault path or AWS secret name)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: cleat <build|vet|deploy|versions|rollback|dev|schedule|run|dag|plugin|lock|init|setup-wasmtime|capability-check|conformance-report|version> [flags] <args>\n")
		fmt.Fprintf(os.Stderr, "  cleat build [-o <dir>] [--target <target>] <package>\n")
		fmt.Fprintf(os.Stderr, "  cleat vet [--lang go|rust|java|as|python] [--json] [--ci] [--channel <channel>] <package>\n")
		fmt.Fprintf(os.Stderr, "  cleat deploy [--db <conn>] [--name <name>] [--task-queue <queue>] <wasm-file>\n")
		fmt.Fprintf(os.Stderr, "  cleat versions <workflow-name>\n")
		fmt.Fprintf(os.Stderr, "  cleat rollback <workflow-name> <version>\n")
		fmt.Fprintf(os.Stderr, "  cleat dev [--input <json>] [--entry-point <name>] [--concurrency-key <key>] [--watch] <package>\n")
		fmt.Fprintf(os.Stderr, "  cleat schedule add <name> --cron <expr> --def <wf-name> [--entry-point <name>] [--input <json>] [--timezone <iana-zone>]\n")
		fmt.Fprintf(os.Stderr, "  cleat schedule list\n")
		fmt.Fprintf(os.Stderr, "  cleat schedule delete <name>\n")
		fmt.Fprintf(os.Stderr, "  cleat schedule enable <name>\n")
		fmt.Fprintf(os.Stderr, "  cleat schedule disable <name>\n")
		fmt.Fprintf(os.Stderr, "  cleat run [--wasm <file>] [--entry-point <name>] [--input <json>] [--api-addr <addr>] <package>\n")
		fmt.Fprintf(os.Stderr, "  cleat plugin <validate|install|list|update|uninstall> [flags]\n")
		fmt.Fprintf(os.Stderr, "  cleat lock [--db <conn>] [--update] <package>\n")
		fmt.Fprintf(os.Stderr, "  cleat setup-wasmtime --check [--dir <project>]   verify a project links the wasmtime library this cleat carries (no setup is needed on Go 1.27.5 or newer)\n")
		fmt.Fprintf(os.Stderr, "  cleat capability-check --deployment-tier <file>|--worker-url <base-url> [--json] <workflow.wasm>\n")
		fmt.Fprintf(os.Stderr, "  cleat conformance-report --results <file|-> --deployment-tier <file>|--served-form <file> [--require-demonstrated]\n")
		fmt.Fprintf(os.Stderr, "  cleat version\n")
		fmt.Fprintf(os.Stderr, "Common flags:\n")
		fmt.Fprintf(os.Stderr, "  --db <connstr>  PostgreSQL connection string\n")
		fmt.Fprintf(os.Stderr, "  --tenant <uuid> tenant for deploy and build-time resolution;\n")
		fmt.Fprintf(os.Stderr, "                  must come BEFORE the subcommand\n")
		fmt.Fprintf(os.Stderr, "Example: cleat build -o ./out ./testdata/basic/\n")
	}
	flag.Parse()

	args := flag.Args()
	// init doesn't require a second argument (pattern)
	if len(args) >= 1 && args[0] == "init" {
		runInit(flag.Args()[1:])
		return
	}
	// setup-wasmtime works on the project in the current directory, not on a package argument (cleat#4609).
	if len(args) >= 1 && args[0] == "setup-wasmtime" {
		os.Exit(runSetupWasmtime(args[1:], os.Stdout, os.Stderr))
	}
	// capability-check takes one artefact and its own target flags, not a package
	// argument. Dispatched before the switch so the bare form reaches it and can
	// report the usage error as exit 2; main's len(args) < 2 check below exits 1
	// (cleat#4946 slice 2).
	if len(args) >= 1 && args[0] == "capability-check" {
		os.Exit(runCapabilityCheck(args[1:], os.Stdout, os.Stderr))
	}
	// conformance-report reads a results file and a form file, not a package
	// (cleat#4946 slice 4).
	if len(args) >= 1 && args[0] == "conformance-report" {
		os.Exit(runConformanceReport(args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	// version doesn't take a package argument either. docs/tutorials/quick-start.md
	// has documented `cleat version` since before this subcommand existed;
	// main's switch below never had a case for it, so it fell through to
	// "Error: missing command or package argument" or "Unknown command".
	//
	// --version is deliberately not handled here: flag.Parse() above already
	// rejects an unregistered "-version"/"--version" flag before flag.Args()
	// is ever produced, so a check on args[0] here would be unreachable dead
	// code. Making --version itself work would mean registering it as a real
	// top-level flag, which is more than this fix needs.
	if len(args) >= 1 && args[0] == "version" {
		runVersion()
		return
	}
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "Error: missing command or package argument\n")
		flag.Usage()
		os.Exit(1)
	}

	command := args[0]
	pattern := args[1]
	// The subcommands below parse args[1:], not os.Args[2:]. args is flag.Args(),
	// so it starts after the global flags; os.Args[2:] still held a leading
	// `--db <dsn>` or `--tenant <uuid>` and its value, and the value was read as
	// the package (cleat#3519).

	switch command {
	case "build":
		var outDir string
		fs := flag.NewFlagSet("build", flag.ExitOnError)
		var target string
		var entry string
		var jsonOut bool
		var diffOut bool
		var sizeReport bool
		var runtime string
		var buildChannel string
		var workflowVersion int
		var allowUnmeasuredComponentizePy bool
		fs.StringVar(&outDir, "o", "", "output directory for generated files")

		fs.IntVar(&workflowVersion, "version", 1, "workflow version number embedded in WASM metadata")
		fs.StringVar(&target, "target", "go", "compilation target: go (standard Go, default), rust, java, python, ts or csharp (tier 2: see tiers.yaml for what is claimed). csharp builds a project directory or .csproj in a pinned linux docker container (amd64, or arm64 natively on an arm64 host)")
		fs.StringVar(&entry, "entry", "", "entry point in 'file.py:func_name' format (for Python target) or 'file.ts:entry_name[,entry_name]' (for the ts target)")
		fs.StringVar(&runtime, "runtime", "", "WASM runtime: wasmtime, wazero (default: the component, as for wasmtime)")
		fs.StringVar(&buildChannel, "channel", "", "child version resolution channel: stable, latest, canary, or custom tag name")
		fs.BoolVar(&allowUnmeasuredComponentizePy, "allow-unmeasured-componentize-py", false, "python target only: build even when the installed componentize-py is not 0.25.1, the version the Python SDK was measured on (a build with another version is refused, because a standard-library module can be missing only when the workflow runs); CLEAT_ALLOW_UNMEASURED_COMPONENTIZE_PY=1 does the same")
		fs.BoolVar(&jsonOut, "json", false, "output diagnostics as JSON")
		fs.BoolVar(&diffOut, "diff", false, "output unified diff of each file before and after transformation")
		fs.BoolVar(&sizeReport, "size-report", false, "output WASM binary size breakdown by package")
		fs.Parse(args[1:])
		if target == "tinygo" {
			fmt.Fprintf(os.Stderr, "Error: TinyGo support was removed; use the default Go/wasip1 target (--target go, or omit --target).\n")
			os.Exit(1)
		}
		if !isValidTarget(target) {
			fmt.Fprintf(os.Stderr, "Error: unknown target %q. Valid targets: go, rust, java, python, ts, csharp\n", target)
			os.Exit(1)
		}
		if err := applyAllowUnmeasuredComponentizePy(allowUnmeasuredComponentizePy, target); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		// Default channel: when --db is provided, default to "stable".
		// When no --db, default to "latest" (current behavior, backwards compatible).
		if buildChannel == "" {
			if dbConnStr != "" || os.Getenv("CLEAT_DATABASE_URL") != "" {
				buildChannel = "stable"
			} else {
				buildChannel = "latest"
			}
		}
		remainder := fs.Args()
		refuseTrailingFlags("build", remainder)
		if len(remainder) > 0 {
			pattern = remainder[0]
		}
		if target == "csharp" && entry != "" {
			// --entry would silently REPLACE the project path below (it doubles as the Python build's pattern), so refuse it.
			fmt.Fprintf(os.Stderr, "Error: --entry does not apply to the csharp target: the entry points are the [CleatEntry] methods the project declares.\n")
			os.Exit(1)
		}
		if entry != "" {
			// Use --entry as the pattern for Python builds.
			runBuild(entry, outDir, target, runtime, buildChannel, jsonOut, diffOut, sizeReport, workflowVersion)
		} else {
			runBuild(pattern, outDir, target, runtime, buildChannel, jsonOut, diffOut, sizeReport, workflowVersion)
		}
	case "vet":
		fs := flag.NewFlagSet("vet", flag.ExitOnError)
		vetLang := fs.String("lang", "", "language target: go, rust, java, csharp, python, ts (auto-detected if empty)")
		vetJSON := fs.Bool("json", false, "output results as JSON")
		vetCI := fs.Bool("ci", false, "output in GitHub Actions annotation format (takes precedence over --json)")
		vetChannel := fs.String("channel", "", "child version resolution channel, as for build: only frozen changes the verdict (Go)")
		fs.Parse(args[1:])
		remainder := fs.Args()
		refuseTrailingFlags("vet", remainder)
		if len(remainder) > 0 {
			pattern = remainder[0]
		}
		lang := *vetLang
		if lang == "" {
			var err error
			lang, err = detectVetLang(pattern)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v. Use --lang to specify the language.\n", err)
				os.Exit(1)
			}
		}
		// --ci takes precedence over --json when both are set.
		useJSON := *vetJSON && !*vetCI
		var code int
		switch lang {
		case "go":
			code = runVet(pattern, useJSON, *vetCI, *vetChannel)
		case "rust":
			code = runVetRust(pattern)
		case "java":
			code = runVetJava(pattern)
		case "csharp":
			code = runVetCSharp(pattern, useJSON, os.Stdout, os.Stderr)
		case "python":
			code = runVetPython(pattern, useJSON)
		case "ts":
			code = runVetTS(pattern, os.Stderr)
		default:
			fmt.Fprintf(os.Stderr, "Error: unknown vet language %q. Valid: go, rust, java, csharp, python, ts\n", lang)
			os.Exit(1)
		}
		os.Exit(code)
	case "deploy":
		runDeploy(flag.Args()[1:])
	case "versions":
		runVersions(args[1])
	case "rollback":
		// `rollback --clear <name>` removes the pin and returns the workflow
		// to latest-wins. Parsed positionally like the rest of this dispatch
		// rather than with a FlagSet, to match `rollback <name> <version>`
		// beside it; cleat#1887.
		if len(args) >= 3 && args[1] == "--clear" {
			runRollbackClear(args[2])
			return
		}
		if len(args) < 3 {
			fmt.Fprintf(os.Stderr, "Usage: cleat rollback <workflow-name> <version>\n"+
				"       cleat rollback --clear <workflow-name>\n")
			os.Exit(1)
		}
		version, err := strconv.Atoi(args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: version must be a number, got %q\n", args[2])
			os.Exit(1)
		}
		runRollback(args[1], version)
	case "dev":
		runDev(flag.Args()[1:])
	case "schedule":
		runSchedule(flag.Args()[1:])
	case "run":
		runEmbedded(flag.Args()[1:])
	case "dag":
		runDag(flag.Args()[1:])
	case "plugin":
		runPlugin(flag.Args()[1:])
	case "lock":
		runLock(flag.Args()[1:])
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", command)
		fmt.Fprintf(os.Stderr, "Valid commands: build, vet, deploy, versions, rollback, dev, schedule, run, dag, plugin, lock, init, capability-check, conformance-report, version\n")
		flag.Usage()
		os.Exit(1)
	}
}

// ensureOutDir creates the -o directory for the targets that write their .wasm
// into it themselves. The Go build creates what it needs; the Java, Rust
// and Python builds compiled for minutes and then failed at the
// last step with `open <dir>/<name>.wasm: no such file or directory`, after the
// Python build had printed `Build SUCCESS` (cleat#3792). Making it first also
// means a directory that cannot be created fails before the compile, not after.
func ensureOutDir(outDir string) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not create the output directory %s: %v\n", outDir, err)
		os.Exit(1)
	}
}

func runBuild(pattern, outDir, target, runtime, channel string, jsonOut bool, diffOut bool, sizeReport bool, workflowVersion int) {
	if target == "java" {
		if outDir == "" {
			outDir = "."
		}
		ensureOutDir(outDir)
		runBuildJava(pattern, outDir, channel, workflowVersion)
		return
	}
	if target == "rust" {
		if outDir == "" {
			outDir = "."
		}
		ensureOutDir(outDir)
		runBuildRust(pattern, outDir, channel, workflowVersion)
		return
	}
	if target == wasm.PythonTarget {
		if outDir == "" {
			outDir = "."
		}
		ensureOutDir(outDir)
		runBuildPython(pattern, outDir, runtime, channel, workflowVersion)
		return
	}
	if target == "ts" {
		if outDir == "" {
			outDir = "."
		}
		ensureOutDir(outDir)
		runBuildTS(pattern, outDir, channel, workflowVersion)
		return
	}
	if target == "csharp" {
		if outDir == "" {
			outDir = "."
		}
		ensureOutDir(outDir)
		runBuildCSharp(pattern, outDir, workflowVersion)
		return
	}
	result, cg, cr, threadingErrs, usage, tr := analyze(pattern)
	_ = cg

	// cleat#3500, cleat#1986 slice 2c, cleat#3524: the refusals that read the
	// usage scan, taken from the one place `cleat vet` takes them from. All of
	// them are decided before anything is compiled, so a build that cannot keep
	// what it was asked for does not leave an artifact behind. The exposure one
	// used to sit after the compile and left a .wasm without its metadata.
	refusals := analysisRefusals(usage, channel)

	if jsonOut {
		vo := vetJSONOutput(result, cr, threadingErrs)
		addRefusals(&vo, refusals)
		jsonBytes, jErr := json.Marshal(vo)
		if jErr != nil {
			fmt.Fprintf(os.Stderr, "Error building JSON diagnostics: %v\n", jErr)
			os.Exit(1)
		}
		fmt.Println(string(jsonBytes))
		if len(threadingErrs) > 0 || cr.NumErrors() > 0 || len(refusals) > 0 {
			os.Exit(1)
		}
	} else {
		fmt.Fprintf(os.Stderr, "  Analyzing package %s...\n", result.TargetPkg.Path)

		leafCount := len(cr.DurableLeaves)
		closureCount := len(cr.DurableClosure)
		fmt.Fprintf(os.Stderr, "  Found %d functions, %d entry point(s), %d in cleat closure.\n",
			result.NumFuncs, len(result.EntryPoints), leafCount+closureCount)
		fmt.Fprintf(os.Stderr, "  Durable leaves: %s\n", formatDurableLeaves(result, cr))
		// threadingErrs is already filtered by analyze (see there): an error naming
		// a function the transform auto-threaded is not reported.
		fmt.Fprintf(os.Stderr, "  Verifying HostCalls threading... %s\n", formatThreadingStatus(threadingErrs))

		if len(threadingErrs) > 0 {
			fmt.Fprintln(os.Stderr)
			for _, e := range threadingErrs {
				fmt.Fprintf(os.Stderr, "  Error: %s\n", e.Message)
				if len(e.Chain) > 0 {
					fmt.Fprintf(os.Stderr, "         Call chain: %s\n", strings.Join(e.Chain, " → "))
				}
				if e.Line > 0 {
					fmt.Fprintf(os.Stderr, "         At: %d\n", e.Line)
				}
			}
			os.Exit(1)
		}

		warnCount := cr.NumWarnings()
		if warnCount > 0 {
			fmt.Fprintln(os.Stderr)
			for _, w := range cr.SortedWarnings() {
				msg := fmt.Sprintf("  Warning: %s:%d: %s [%s]",
					analyzer.ShortName(w.FuncName), w.Line, w.Message, w.Code)
				fmt.Fprintln(os.Stderr, msg)
				if w.Suggestion != "" {
					fmt.Fprintf(os.Stderr, "    suggestion: %s\n", w.Suggestion)
				}
			}
		}

		errCount := cr.NumErrors()
		if errCount > 0 || len(refusals) > 0 {
			fmt.Fprintln(os.Stderr)
			for _, e := range cr.SortedErrors() {
				fmt.Fprintf(os.Stderr, "  %s: %s: %s\n", e.Code, funcLoc(e.FuncName, e.Line, e.Column), e.Message)
				if e.Suggestion != "" {
					fmt.Fprintf(os.Stderr, "    → %s\n", e.Suggestion)
				}
			}
			for _, msg := range refusals {
				fmt.Fprintf(os.Stderr, "  Error: %s\n", msg)
			}
			os.Exit(1)
		}

		// Trailing break after the analysis summary. Commentary, so it goes where the commentary went.
		fmt.Fprintln(os.Stderr)
	}

	outputs := wasm.BuildOutputs("main", usage, result, target)
	hostCount := usage.Count()
	// One stream, not two. The two arms of this block were byte-identical apart
	// from the writer, which is what cleat#1128 is about: the same commentary
	// reached stdout or stderr depending on a flag the reader does not control.
	fmt.Fprintf(os.Stderr, "  Generating WASM imports (%d host functions used)... ", hostCount)
	fmt.Fprintln(os.Stderr, "OK")
	fmt.Fprintf(os.Stderr, "  Generating host adapter... OK\n")
	fmt.Fprintf(os.Stderr, "  Generating WASM exports (%d entry point(s))... OK\n", len(result.EntryPoints))
	if len(tr.AddedH) > 0 {
		fmt.Fprintf(os.Stderr, "  Auto-threading HostCalls into: %s\n", strings.Join(tr.AddedH, ", "))
	} else {
		fmt.Fprintf(os.Stderr, "  Auto-threading: no changes needed\n")
	}

	if diffOut && len(tr.Diffs) > 0 {
		fmt.Println()
		fmt.Println("  Transformation diffs:")
		for _, d := range tr.Diffs {
			fmt.Println(d)
		}
	}

	keepTempDir := false
	if outDir == "" {
		var err error
		outDir, err = os.MkdirTemp("", "cleat-build-**")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating temp directory: %v\n", err)
			os.Exit(1)
		}
		defer func() {
			if !keepTempDir {
				os.RemoveAll(outDir)
			}
		}()
	}

	// cleat#1889: made absolute HERE, before anything below computes a path
	// from it. wasmPath (below) is `filepath.Join(outDir, wasmFile)`, which
	// if outDir were left relative is relative to THIS process's cwd -- but
	// buildCmd.Dir (below) is set to outDir too, so the "go build -o
	// wasmPath" subprocess resolves that SAME relative wasmPath against ITS
	// OWN cwd (outDir), landing one directory too deep
	// (outDir/outDir/<wasmFile>) and leaving nothing at the path this
	// process then os.Stat's, reporting a build that actually succeeded as
	// "WASM binary not found". os.MkdirTemp above already returns an
	// absolute path, so this changes nothing for the outDir=="" case --
	// only for the -o <relative-path> case, which is the common, documented
	// one (README.md's own Quick Start uses `-o ./out`).
	abs, err := filepath.Abs(outDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not resolve %s to an absolute path: %v\n", outDir, err)
		os.Exit(1)
	}
	outDir = abs

	goVersion := result.GoVersion
	if goVersion == "" {
		goVersion = "1.26"
	}

	if result.TargetPkg != nil {
		checkManifestParses(result.TargetPkg.Dir)
	}
	wasmFile := wasmOutputName(result)
	entryPoints := exportedEntryPointNames(result)
	if result.TargetPkg != nil {
		checkEntryPointsAgainstManifest(result.TargetPkg.Dir, entryPoints)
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
		Target:      target,
		XfrmSource:  tr.Files,
	}

	if err := wasm.PrepareBuildDir(buildCfg); err != nil {
		fmt.Fprintf(os.Stderr, "Error preparing build directory: %v\n", err)
		os.Exit(1)
	}

	logBuildProgress("  Build directory: %s\n", outDir)

	// Run go mod tidy in the build directory to generate go.sum entries
	// before compilation. The replace directive points directly to the
	// project root, so this module never needs the network or the checksum
	// database -- but GONOSUMCHECK/GONOSUMDB/GOPRIVATE were a wildcard ("*")
	// rather than scoped to that module, which does the same thing for it
	// and ALSO, as a side effect nobody intended, forces every ordinary
	// public dependency (e.g. gopkg.in/check.v1, pulled in transitively as a
	// test dependency of gopkg.in/yaml.v3) to bypass the module proxy and
	// resolve direct from its own vanity-import redirect instead -- a far
	// less reliable path that produced a real, intermittent CI failure
	// (cleat#3307: "go: ... gopkg.in/check.v1: unrecognized import path
	// ...: reading https://gopkg.in/check.v1?go-get=1: 502 Proxy Error").
	// Scoping to the actual local module path keeps the original intent
	// (this module's own replace target never hits the network or sumdb
	// regardless) while letting every other dependency use the proxy.
	// Retried on a transient fetch error, never on a checksum mismatch (cleat#4453, go_fetch_retry.go).
	if out, err := runGoFetch("go mod tidy", goFetchAttempts, goFetchSleep, os.Stderr, func() ([]byte, error) {
		tidyCmd := exec.Command("go", "mod", "tidy")
		tidyCmd.Dir = outDir
		tidyCmd.Env = append(os.Environ(),
			"GONOSUMCHECK="+wasm.SDKModulePath,
			"GONOSUMDB="+wasm.SDKModulePath,
			"GOPRIVATE="+wasm.SDKModulePath,
		)
		return tidyCmd.CombinedOutput()
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Error running go mod tidy in build directory: %v\n%s\n", err, out)
		os.Exit(1)
	}

	wasmPath := filepath.Join(outDir, wasmFile)

	// Standard Go wasip1 compilation.
	logBuildProgress("  Compiling WASM module (go/wasip1)...\n")
	//
	// -trimpath (cleat#3501): the module is compiled inside outDir, so without
	// it the toolchain records that directory in the binary and one source
	// tree built to two -o paths gave two different sha256s -- which a guard
	// comparing deployed bytes (cleat#3497) would read as a changed workflow.
	//
	// -buildvcs=false is the same fix for the second leak: with -o inside a git
	// checkout (clew builds to -o dist), the default -buildvcs=auto stamps
	// vcs.revision, vcs.time and vcs.modified, so the bytes changed on every
	// commit, including one touching an unrelated file. Nothing in guest code
	// reads the stamp.
	// Retried like the tidy above (cleat#4453).
	if out, err := runGoFetch("go build", goFetchAttempts, goFetchSleep, os.Stderr, func() ([]byte, error) {
		buildCmd := exec.Command("go", "build",
			"-trimpath",
			"-buildvcs=false",
			"-o", wasmPath,
			".",
		)
		buildCmd.Env = append(os.Environ(),
			"GOOS=wasip1",
			"GOARCH=wasm",
		)
		buildCmd.Dir = outDir
		return buildCmd.CombinedOutput()
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Error compiling WASM module:\n%s\n", string(out))
		os.Exit(1)
	}

	fi, err := os.Stat(wasmPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: WASM binary not found at %s\n", wasmPath)
		os.Exit(1)
	}
	logBuildProgress("  Wrote %s (%s)\n", wasmPath, formatSize(fi.Size()))

	// Embed cleat.metadata custom section for deployment.
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading WASM binary for metadata: %v\n", err)
		os.Exit(1)
	}
	// Resolve child workflow versions from lock file or database.
	var childVersions map[string]int
	// A frozen build resolves even when the scan found no child (cleat#3500).
	// The scan reads only the workflow's own package, so a child started from an
	// imported package is invisible to it; the lock is what names it. Resolving
	// only when the scan found something pinned the WHOLE lock in that case and
	// nothing otherwise, so a helper package's children were pinned exactly when
	// the workflow's own package also started a nameable one.
	if len(usage.Children) > 0 || channel == "frozen" {
		childVersions = resolveBuildChildVersions(usage.Children, channel, jsonOut)
	}

	// workflowLogicalName, not wasmOutputName: the metadata's WorkflowName is
	// a workflow's identity (what `cleat deploy` registers a definition
	// under), not a filename. Until cleat#2842 this called wasmOutputName,
	// so every build embedded a name carrying ".wasm" -- deploy's own
	// `--name`-less fallback trims a wasm path's suffix and so disagreed with
	// the metadata it had just read, and `cleat deploy --dry-run` on a fresh
	// `cleat init` project printed `Would deploy workflow "my-workflow.wasm"`.
	workflowName := workflowLogicalName(result)

	// The source's exposure declaration is validated with the other refusals,
	// before the compile (analysisRefusals above), not here.

	pluginDeps, pluginDepsUnknown := derivePluginDeps(usage)
	meta := &wasm.Metadata{
		WorkflowName:         workflowName,
		WorkflowVersion:      workflowVersion,
		ABIVersion:           wasm.CurrentABIVersion,
		MinCompatibleVersion: wasm.CurrentABIVersion,
		Language:             "go",
		PluginDeps:           pluginDeps,
		PluginDepsUnknown:    pluginDepsUnknown,
		ChildVersions:        childVersions,
		ChildBindingPolicy:   channel,
		EntryPoints:          entryPoints,
		Exposure:             usage.Exposure,
	}
	wasmWithMeta, err := wasm.WriteMetadata(wasmBytes, meta)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error writing WASM metadata: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(wasmPath, wasmWithMeta, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing WASM binary with metadata: %v\n", err)
		os.Exit(1)
	}
	logBuildProgress("  Embedded metadata: %s v%d (ABI v%d)\n",
		meta.WorkflowName, meta.WorkflowVersion, meta.ABIVersion)
	keepTempDir = true

	// cleat#1980: a sidecar next to the WASM binary, not another custom
	// section -- wasm.Metadata is deliberately barred from carrying anything
	// describing an entry point's parameters
	// (wasm/metadata_carries_no_entry_point_parameters_test.go), because
	// the host has nothing to validate a stored payload against and two
	// CHANGELOG/issue references tell an operator so. A schema document is
	// exactly that information, so it travels beside the binary instead:
	// `cleatctl deploy workflow` reads it from the same path plus
	// ".schema.json" if present, and treats its absence (an older build, or a
	// language internal/jsonschema has no emitter for yet) the same as
	// before this existed.
	if schemas := buildEntryPointSchemas(result); len(schemas) > 0 {
		schemaJSON, err := json.MarshalIndent(schemas, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error encoding entry point schemas: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(wasmPath+".schema.json", schemaJSON, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing entry point schemas: %v\n", err)
			os.Exit(1)
		}
		logBuildProgress("  Wrote %s.schema.json\n", wasmPath)
	}

	if sizeReport {
		printSizeReport(wasmPath, fi.Size(), result, usage, target)
	}

	// Post-compilation check: scan the WASM binary for imported host
	// functions from the "env" module that the closure analysis did
	// not predict. These could indicate a bug in the closure analysis
	// or unused imports the developer should investigate.
	if orphans := wasm.FindCleatOrphanedImports(wasmBytes, usage.Used); len(orphans) > 0 {
		// The separator goes where its warnings go. It used to be a bare
		// fmt.Println() -- stdout -- immediately before warnings on stderr, so
		// a reader of either stream got half of the formatting: an unexplained
		// blank line on one, warnings with no leading break on the other. This
		// is cleat#1128's defect in miniature, and it was already present
		// before that issue's change, which is why it is worth naming: a sweep
		// phrased in terms of "Warning:" or os.Stderr cannot see a line that
		// contains neither.
		fmt.Fprintln(os.Stderr)
		for _, orphan := range orphans {
			fmt.Fprintf(os.Stderr, "  Warning: %s\n", orphan)
		}
	}
}

// printSizeReport outputs a size breakdown of the compiled WASM binary by
// package. This helps developers identify which imports contribute the most

// printSizeReport prints a MEASURED per-package breakdown of the compiled
// artifact.
//
// It used to print `totalSize * <a literal>` for each of twenty-odd packages --
// reflect 0.25, net/http 0.20, and so on -- so the only input from the artifact
// was its length and every binary got the same answer in different absolute
// numbers. The constants could also sum past 100% (an import set of reflect,
// encoding/json, fmt, net/http, crypto/tls, time, os and strings reached 108%),
// at which point the "other" remainder line silently disappeared because it had
// gone negative. cleat#1314.
//
// wasm.AnalyzeSize reads the code section and the custom `name` section and
// attributes real bytes to real packages. Where that is impossible -- a binary
// with no name section -- this says so rather than falling back to the model.
func printSizeReport(wasmPath string, totalSize int64, result *analyzer.AnalysisResult, usage *wasm.UsageInfo, target string) {
	fmt.Println()
	fmt.Println("  ===== WASM Size Report =====")
	fmt.Printf("  Binary: %s (%s)\n", filepath.Base(wasmPath), formatSize(totalSize))
	fmt.Printf("  Target: %s\n", target)

	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		fmt.Printf("  Breakdown unavailable: cannot read the artifact: %v\n\n", err)
		return
	}
	br, err := wasm.AnalyzeSize(wasmBytes)
	if err != nil {
		fmt.Printf("  Breakdown unavailable: %v\n\n", err)
		return
	}

	fmt.Printf("  Code section: %s of %s (%.1f%%)\n",
		formatSize(br.CodeSize), formatSize(br.TotalSize), pctOf(br.CodeSize, br.TotalSize))

	if !br.HaveNames {
		fmt.Println()
		fmt.Println("  Per-package breakdown unavailable: this binary carries no WASM name")
		fmt.Println("  section, so its functions cannot be attributed to packages. Build")
		fmt.Println("  without stripping to get one.")
		fmt.Println()
		return
	}

	fmt.Println()
	fmt.Println("  Code size by package (measured from the binary's name section;")
	fmt.Println("  the Go linker encodes '/' as '_' in these names):")
	shown := 0
	for _, ps := range br.Packages {
		if shown >= sizeReportTopN {
			break
		}
		fmt.Printf("    %-45s %10s  (%.1f%% of binary, %d funcs)\n",
			ps.Package, formatSize(ps.Size), pctOf(ps.Size, br.TotalSize), ps.Funcs)
		shown++
	}
	if rest := len(br.Packages) - shown; rest > 0 {
		fmt.Printf("    %-45s %10s\n", fmt.Sprintf("... and %d more package(s)", rest), "")
	}
	if br.Unattributed > 0 {
		fmt.Printf("    %-45s %10s  (%.1f%% of binary)\n", "unattributed (compiler-generated)",
			formatSize(br.Unattributed), pctOf(br.Unattributed, br.TotalSize))
	}
	if nonCode := br.TotalSize - br.CodeSize; nonCode > 0 {
		fmt.Printf("    %-45s %10s  (%.1f%% of binary)\n", "non-code sections (data, types, names)",
			formatSize(nonCode), pctOf(nonCode, br.TotalSize))
	}

	// Recommendations derived from what was MEASURED, not from a table. A
	// suggestion that quotes a saving has to quote the number this binary
	// actually spends, or it is the same defect in a different sentence.
	var recs []string
	for _, ps := range br.Packages {
		pct := pctOf(ps.Size, br.TotalSize)
		if pct < 1.0 {
			continue
		}
		switch ps.Package {
		case "reflect":
			recs = append(recs, fmt.Sprintf("reflect costs %s (%.1f%%) here -- it is usually pulled in by encoding/json; a hand-written marshaller removes both",
				formatSize(ps.Size), pct))
		case "net_http":
			recs = append(recs, fmt.Sprintf("net/http costs %s (%.1f%%) here -- h.DurableFetch() reaches the host instead",
				formatSize(ps.Size), pct))
		case "fmt":
			recs = append(recs, fmt.Sprintf("fmt costs %s (%.1f%%) here -- h.DurableLog() and strconv avoid it",
				formatSize(ps.Size), pct))
		case "database_sql":
			recs = append(recs, fmt.Sprintf("database/sql costs %s (%.1f%%) here -- h.DurableCall() reaches the host instead",
				formatSize(ps.Size), pct))
		case "regexp":
			recs = append(recs, fmt.Sprintf("regexp costs %s (%.1f%%) here -- strings.Contains/HasPrefix is often enough",
				formatSize(ps.Size), pct))
		}
	}
	if len(recs) > 0 {
		fmt.Println()
		fmt.Println("  Recommendations:")
		for _, r := range recs {
			fmt.Printf("    - %s\n", r)
		}
	}
	fmt.Println()
	_ = usage
	_ = result
}

// sizeReportTopN bounds the package list. A build pulls in well over a hundred
// packages and the tail is all sub-0.1% noise.
const sizeReportTopN = 15

func pctOf(part, whole int64) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) * 100 / float64(whole)
}

func runVet(pattern string, jsonOut bool, ciOut bool, channel string) int {
	result, _, cr, threadingErrs, usage, _ := analyze(pattern)
	// The same refusals `cleat build` takes, from the same call (cleat#3524).
	refusals := analysisRefusals(usage, channel)

	if ciOut {
		// GitHub Actions annotation format.
		exitCode := 0
		for _, e := range threadingErrs {
			f := lookupFile(result, e.FuncName)
			if f == "" {
				f = "unknown"
			}
			fmt.Printf("::error file=%s,line=%d,title=Threading::%s\n", f, e.Line, e.Message)
			exitCode = 1
		}
		for _, e := range cr.SortedErrors() {
			f := lookupFile(result, e.FuncName)
			if f == "" {
				f = "unknown"
			}
			if e.Column > 0 {
				fmt.Printf("::error file=%s,line=%d,col=%d,title=%s::%s\n", f, e.Line, e.Column, e.Code, e.Message)
			} else {
				fmt.Printf("::error file=%s,line=%d,title=%s::%s\n", f, e.Line, e.Code, e.Message)
			}
			exitCode = 1
		}
		for _, msg := range refusals {
			// A workflow command's data is one line: newlines travel as %0A.
			fmt.Printf("::error title=Refusal::%s\n", strings.ReplaceAll(msg, "\n", "%0A"))
			exitCode = 1
		}
		for _, w := range cr.SortedWarnings() {
			f := lookupFile(result, w.FuncName)
			if f == "" {
				f = "unknown"
			}
			fmt.Printf("::warning file=%s,line=%d,title=%s::%s\n", f, w.Line, w.Code, w.Message)
		}
		return exitCode
	}

	if jsonOut {
		vo := vetJSONOutput(result, cr, threadingErrs)
		addRefusals(&vo, refusals)
		jsonBytes, jErr := json.Marshal(vo)
		if jErr != nil {
			fmt.Fprintf(os.Stderr, "Error building JSON output: %v\n", jErr)
			return 1
		}
		fmt.Println(string(jsonBytes))
		if len(threadingErrs) > 0 || cr.NumErrors() > 0 || len(refusals) > 0 {
			return 1
		}
		return 0
	}

	fmt.Printf("Analyzing package %s...\n", result.TargetPkg.Path)
	fmt.Printf("  Package: %s\n", result.TargetPkg.Path)
	fmt.Printf("  Functions: %d (%d exported, %d unexported)\n",
		result.NumFuncs, result.NumExported, result.NumFuncs-result.NumExported)
	fmt.Printf("  Entry points: %s\n", strings.Join(shortEntryPoints(result), ", "))
	fmt.Printf("  Durable leaves: %d (%s)\n",
		len(cr.DurableLeaves), formatDurableLeaves(result, cr))

	exitCode := 0
	for _, e := range threadingErrs {
		fmt.Printf("  Error: %s\n", e.Message)
		if len(e.Chain) > 0 {
			fmt.Printf("         Call chain: %s\n", strings.Join(e.Chain, " → "))
		}
		exitCode = 1
	}
	for _, e := range cr.SortedErrors() {
		fmt.Printf("  %s: %s: %s\n", funcLoc(e.FuncName, e.Line, e.Column), e.Code, e.Message)
		if e.Suggestion != "" {
			fmt.Printf("    → %s\n", e.Suggestion)
		}
		exitCode = 1
	}
	for _, msg := range refusals {
		fmt.Printf("  Error: %s\n", msg)
		exitCode = 1
	}
	for _, w := range cr.SortedWarnings() {
		msg := fmt.Sprintf("  %s:%d: %s: %s", analyzer.ShortName(w.FuncName), w.Line, w.Code, w.Message)
		fmt.Println(msg)
		if w.Suggestion != "" {
			fmt.Printf("    suggestion: %s\n", w.Suggestion)
		}
	}

	if exitCode == 0 {
		fmt.Printf("  %s\n", "OK")
	}
	return exitCode
}

// detectVetLang auto-detects the programming language in a directory.
// Returns the language name or an error if detection fails.
func detectVetLang(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}

	// Check for Go module.
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return "go", nil
	}

	// Check for Rust crate.
	if _, err := os.Stat(filepath.Join(dir, "Cargo.toml")); err == nil {
		return "rust", nil
	}

	// Check for Gradle project.
	if _, err := os.Stat(filepath.Join(dir, "build.gradle.kts")); err == nil {
		return "java", nil
	}
	if _, err := os.Stat(filepath.Join(dir, "build.gradle")); err == nil {
		return "java", nil
	}

	// Check for a C# project: exactly one .csproj, as `cleat build --target csharp` requires.
	if m, _ := filepath.Glob(filepath.Join(dir, "*.csproj")); len(m) == 1 {
		return "csharp", nil
	}

	// Check for Python files.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read directory %s: %w", dir, err)
	}
	hasPy := false
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".py") {
			hasPy = true
			break
		}
	}
	if hasPy {
		return "python", nil
	}

	// Fallback: check source file extensions.
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		switch {
		case strings.HasSuffix(e.Name(), ".go"):
			return "go", nil
		case strings.HasSuffix(e.Name(), ".rs"):
			return "rust", nil
		case strings.HasSuffix(e.Name(), ".java"):
			return "java", nil
		}
	}

	return "", fmt.Errorf("could not auto-detect language in %s. Use --lang to specify", dir)
}

// The three things a vet run can report, kept apart because they send the
// reader to different places. cleat#1801.
//
//	0  the file was inspected and is clean
//	1  the file was inspected and has violations -- go and look at them
//	2  the vet could NOT be run (no interpreter, SDK not importable, too old an
//	   interpreter) -- the check is broken, the file may be fine
//
// 0 and 2 must differ because a vet that could not look agrees with every file,
// clean or not. 1 and 2 must differ because a build gate refusing on 2 needs to
// say "I could not check this", not "this is non-deterministic" -- a message
// that names the wrong problem is worse than no message.
//
// Both 1 and 2 are non-zero, so every existing `if err != nil` caller and every
// `cleat vet && deploy` shell chain keeps behaving the same way; the added
// information is only available to anything that looks at the value.
const (
	vetExitOK         = 0
	vetExitViolations = 1
	vetExitUnmeasured = 2
)

// runVetPython runs the Python AST-based vet via subprocess.
func runVetPython(dir string, jsonOut bool) int {
	// Find .py files in the directory.
	var pyFiles []string
	if dir == "" {
		dir = "."
	}
	// THE SINGLE-FILE CASE IS CHECKED FIRST, and the order was the whole bug.
	//
	// os.ReadDir ran before this, so `cleat vet --lang python workflow.py` --
	// the form the flag's help text shows -- died on "cannot read directory
	// workflow.py: not a directory" and never reached the branch written three
	// lines below to handle it. The branch was correct; it was unreachable.
	// cleat#1825.
	if fi, err := os.Stat(dir); err == nil && !fi.IsDir() && strings.HasSuffix(dir, ".py") {
		pyFiles = append(pyFiles, dir)
	} else {
		entries, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: cannot read %s: %v\n", dir, err)
			// UNMEASURED, NOT A FINDING. Nothing was inspected, so this says
			// nothing about any workflow. Returning 1 here reported a mistyped
			// path as a determinism violation -- the same category error as a
			// skip that hides a crash, and precisely what cleat#1801's third
			// outcome exists to prevent.
			return vetExitUnmeasured
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".py") {
				pyFiles = append(pyFiles, filepath.Join(dir, e.Name()))
			}
		}
	}
	if len(pyFiles) == 0 {
		fmt.Fprintf(os.Stderr, "Error: no .py files found in %s\n", dir)
		// Also UNMEASURED, and since cleat#1825 reordered the checks above this
		// is the LOUDER of the two: a mistyped path no longer dies at ReadDir,
		// it lands here. An empty directory and a missing one are unmeasurable
		// for the same reason -- there was nothing to inspect either way.
		return vetExitUnmeasured
	}

	sdkDir := findPythonSDKDir()
	exitCode := 0

	for _, pyFile := range pyFiles {
		args := []string{"-m", "cleat_sdk.vet", pyFile}
		if jsonOut {
			args = append(args, "--json")
		}

		cmd := exec.Command("python3", args...)
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if sdkDir != "" {
			cmd.Env = append(os.Environ(), "PYTHONPATH="+sdkDir)
		}

		runErr := cmd.Run()
		if runErr != nil {
			// EXIT CODE 1 IS OVERLOADED, and that is the whole reason for the
			// stdout check below.
			//
			// cleat_sdk.vet exits 1 when it finds violations, which is normal
			// and must not be reported as a failure. But python3 ALSO exits 1
			// when the module cannot be imported at all -- and this branch used
			// to treat that as "violations found", discard the traceback, and
			// fall through to print an empty stdout. `cleat vet --lang python`
			// then exited non-zero having said nothing on either stream, which
			// left every caller to invent a reason for the failure. TestVetPython's
			// message named one cause and hedged the rest, and two different
			// machines with two different interpreters got the same sentence.
			//
			// The discriminator is stdout. A run that got as far as inspecting
			// the file produces output -- JSON under --json, a report otherwise
			// -- whether or not it found anything. Nothing on stdout means the
			// module never ran.
			exitErr, isExit := runErr.(*exec.ExitError)
			toolingFailure := !isExit || exitErr.ExitCode() > 1 || stdout.Len() == 0
			if toolingFailure {
				if stderr.Len() > 0 {
					fmt.Fprint(os.Stderr, stderr.String())
				}
				fmt.Fprintf(os.Stderr, "Python vet failed for %s: %v\n", pyFile, runErr)
				if hint := pythonVetFailureHint(stderr.String()); hint != "" {
					fmt.Fprint(os.Stderr, hint)
				}
				exitCode = vetExitUnmeasured
				continue
			}

			// Not a tooling failure: the module ran, inspected the file, and
			// exited 1 because it found violations. THAT IS A FAILING VET, and
			// until cleat#1801 nothing said so -- the only path to a non-zero
			// exit below is a non-empty stderr, and the violation report goes
			// to stdout. So `cleat vet --lang python` exited 0 on a file it had
			// just printed "2 errors" for, while go, rust and java all exit 1
			// on their own violating fixtures.
			//
			// It is worth being precise about what was wrong, because the code
			// above is right and was easy to mistake for the bug: separating
			// "could not run" from "found violations" is exactly correct, and
			// the stdout discriminator works. The defect is that only one of
			// those two branches set an exit code.
			if exitCode == vetExitOK {
				exitCode = vetExitViolations
			}
		}

		// Print output (always, even when errors found).
		if jsonOut {
			fmt.Print(stdout.String())
		} else {
			fmt.Print(stdout.String())
			if stderr.Len() > 0 {
				fmt.Fprint(os.Stderr, stderr.String())
			}
		}
		if exitCode == vetExitOK && stderr.Len() > 0 {
			exitCode = vetExitUnmeasured
		}
	}

	return exitCode
}

// runDeploy deploys a compiled WASM workflow to the database.
// Usage: cleat deploy [--db <conn>] [--name <name>] [--task-queue <queue>] <wasm-file>
func runDeploy(args []string) {
	fs := flag.NewFlagSet("deploy", flag.ExitOnError)
	// deploy's own --db, mirroring `cleat lock` (cmd/cleat/main.go's runLock):
	// the global --db (registered on the top-level FlagSet in main) must
	// precede the subcommand -- `cleat --db X deploy` -- because flag.Parse()
	// stops at the first non-flag argument. Every doc that showed
	// `cleat deploy --db X` (README.md, docs/reference/cli.md, and others;
	// cleat#1970) was demonstrating a form that exited 2 with "flag provided
	// but not defined: -db", because this FlagSet never declared it. Declare
	// it here and let getDBConnStr's own fallback (global --db, then a
	// credential provider that checks CLEAT_DATABASE_URL) supply the rest.
	dbFlag := fs.String("db", "", "PostgreSQL connection string (or set CLEAT_DATABASE_URL)")
	nameFlag := fs.String("name", "", "workflow name (derived from filename if not set)")
	taskQueueFlag := fs.String("task-queue", "default", "task queue for this workflow (e.g. default, gpu, high-memory)")
	// 0 keeps the column default, which means "use the global threshold". Set
	// per definition rather than per instance because the column is keyed
	// (tenant_id, name, version) -- see WorkflowDef.MaxHistoryLength and #889.
	maxHistoryLengthFlag := fs.Int("max-history-length", 0, "cap this definition's event history before compaction, overriding the global threshold (0 = use the global)")
	// cleat#2065. Without this, an unset --db/CLEAT_DATABASE_URL silently
	// printed a preview and exited 0 -- the fullstack template's `make
	// deploy` hit this on every run, and the operator had no way to tell
	// "deployed" from "nothing happened" short of reading stdout. Explicit
	// beats implicit-but-nonzero here: a scripted `make deploy` that checks
	// only the exit code now fails loudly instead of quietly skipping, and
	// `--dry-run` gives a real, opt-in way to preview without a database --
	// the same flag name and behavior as `cleat plugin install --dry-run`.
	dryRunFlag := fs.Bool("dry-run", false, "print what would be deployed without connecting to a database")
	// cleat#3497. Without it, redeploying different bytes onto a version that
	// still has open runs is refused: they replay their history under whatever
	// bytes the version holds, so replacing them under a live run can diverge it.
	// cleat#3600 (owner D52): the explicit override of the plugin-dependency check.
	allowMissingPlugins := fs.Bool("allow-missing-plugins", false, "deploy even though a plugin this binary depends on has never been registered by any worker (logged; a run that needs it is released until a worker carrying it registers)")
	forceFlag := fs.Bool("force", false, "replace the WASM of a version that has open runs and different bytes (a deliberate hot-fix: those runs will replay their history under the new code, and a running worker can keep the previous bytes for up to about 5 seconds after a replacement of the same length)")
	fs.Parse(args)

	remainder := fs.Args()
	if len(remainder) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: cleat deploy [--db <conn>] [--name <name>] [--task-queue <queue>] [--max-history-length <n>] [--force] [--dry-run] <wasm-file>\n")
		os.Exit(1)
	}
	wasmPath := remainder[0]

	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading WASM file %s: %v\n", wasmPath, err)
		os.Exit(1)
	}

	// Extract metadata from the WASM custom section.
	meta, metaErr := wasm.ReadMetadata(wasmBytes)
	if metaErr == nil {
		fmt.Printf("  Workflow: %s v%d (ABI v%d, min compatible: %d)\n",
			meta.WorkflowName, meta.WorkflowVersion,
			meta.ABIVersion, meta.MinCompatibleVersion)
		fmt.Printf("  Plugin deps: %s\n", formatPluginDeps(meta))
		if err := meta.Validate(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: metadata validation failed: %v\n", err)
			os.Exit(1)
		}
	} else {
		fmt.Printf("  Note: no cleat.metadata section found in WASM binary (%v)\n", metaErr)
		fmt.Printf("  Continuing with flags-only configuration.\n")
	}

	name := resolveDeployName(*nameFlag, meta, wasmPath)

	connStr := *dbFlag
	if connStr == "" {
		connStr = getDBConnStr()
	}

	if connStr == "" && !*dryRunFlag {
		fmt.Fprintln(os.Stderr, "Error: no database configured. Set CLEAT_DATABASE_URL or --db to deploy, or pass --dry-run to preview without one.")
		os.Exit(1)
	}

	if *dryRunFlag {
		version := 1
		if metaErr == nil && meta.WorkflowVersion > 0 {
			version = meta.WorkflowVersion
		}
		fmt.Printf("Would deploy workflow %q (version %d) from %s (%d bytes) to queue %q\n",
			name, version, wasmPath, len(wasmBytes), *taskQueueFlag)
		if metaErr == nil {
			fmt.Printf("  Metadata: %s v%d (ABI: %d, min ver: %d)\n",
				meta.WorkflowName, meta.WorkflowVersion,
				meta.ABIVersion, meta.MinCompatibleVersion)
			if meta.SourceDigest != "" {
				fmt.Printf("  Source digest: %s\n", meta.SourceDigest)
			}
		}
		fmt.Println("Dry run: no changes were made.")
		return
	}

	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		fmt.Fprintf(os.Stderr, "Error pinging database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}

	// Build the SQL with metadata columns if available.
	abiVersion := 1
	minVersion := 1
	pluginDepsJSON := "{}"
	if metaErr == nil {
		abiVersion = meta.ABIVersion
		minVersion = meta.MinCompatibleVersion
		if depsBytes, merr := json.Marshal(meta.PluginDeps); merr == nil {
			pluginDepsJSON = string(depsBytes)
		}
	}

	// cleat#3150: `cleat build` writes a `<wasm>.schema.json` sidecar next to
	// the binary when it computed one (entrypoint_schemas.go's
	// buildEntryPointSchemas); `cleatctl deploy workflow` already reads it
	// (cmd/cleatctl/deploy.go), and this mirrors that read so the documented
	// `cleat deploy` path stops silently omitting it. Absence is not an
	// error -- an older build, or a build from a language
	// internal/jsonschema has no emitter for yet, simply has none.
	var entryPointSchemas map[string]engine.EntryPointSchema
	if schemaBytes, serr := os.ReadFile(wasmPath + ".schema.json"); serr == nil {
		if uerr := json.Unmarshal(schemaBytes, &entryPointSchemas); uerr != nil {
			fmt.Fprintf(os.Stderr, "Warning: %s.schema.json is not valid JSON, deploying without entry point schemas: %v\n", wasmPath, uerr)
			entryPointSchemas = nil
		}
	}
	// entry_point_schemas is nullable with no default (migrations/postgres/
	// 006), unlike pluginDepsJSON above: "no schema was computed" is a real
	// state, and a nil []byte parameter binds to SQL NULL rather than the
	// literal `null` json.Marshal(nil map) would produce -- mirroring
	// engine/store_deployment.go's DeployWorkflowDef.
	var entryPointSchemasJSON []byte
	if len(entryPointSchemas) > 0 {
		var merr error
		entryPointSchemasJSON, merr = json.Marshal(entryPointSchemas)
		if merr != nil {
			fmt.Fprintf(os.Stderr, "Error encoding entry point schemas: %v\n", merr)
			os.Exit(1)
		}
	}

	// The tenant this deploy belongs to, resolved the way `cleat lock` already
	// resolves it: flag, then environment, then the single-tenant default.
	//
	// Until cleat#1038 this INSERT did not list tenant_id at all, so the column
	// took its schema DEFAULT and every deploy landed on the default tenant
	// whatever the configuration said. That is not merely misattribution: the
	// conflict target below is (tenant_id, name, version), so a second tenant
	// deploying the same name and version OVERWROTE the first one's binary.
	deployTenantID := resolveDeployTenant(buildTenantID, os.Getenv("CLEAT_TENANT_ID"))

	// cleat#2065. workflow_defs carries row-level security (migrations/postgres/
	// 001_schema.sql's tenant_isolation_defs), so both the version query below
	// and the INSERT are RLS-scoped reads/writes: on the cleat_app role -- the
	// one the worker's own error messages tell an operator to use, since the
	// worker refuses a superuser or BYPASSRLS connection -- they fail with
	// "cleat.tenant_id is not set" unless something sets it first. Setting
	// --tenant alone did nothing before this fix: deployTenantID was computed
	// but never told to Postgres. Mirror engine/db.go's beginTxWithRLS: open a
	// transaction and set_config('cleat.tenant_id', ...) before any
	// tenant-scoped statement in it. (The role that owns migrations bypasses
	// RLS, so this only bites the app role -- which is the one deploy is
	// supposed to work under.)
	// cleat#3600. Before the transaction, so a refusal writes nothing. This path writes
	// the binary's plugin_deps to the row, so the two declarations are the same map.
	var declaredDeps map[string]string
	pluginDepVersion := 0 // 0: the next free number, which is not known until the transaction below
	if metaErr == nil {
		declaredDeps = meta.PluginDeps
		if meta.WorkflowVersion > 0 {
			pluginDepVersion = meta.WorkflowVersion
		}
	}
	pluginReg := &engine.PluginNameRegistry{DB: db, Dialect: engine.DialectPostgres}
	if perr := engine.EnforcePluginDeps(context.Background(), pluginReg, declaredDeps, declaredDeps, engine.EnforceOptions{
		AllowMissing: *allowMissingPlugins,
		Log:          slog.Default(),
		Recorder:     pluginReg,
		Override:     engine.PluginDepOverride{TenantID: deployTenantID, Definition: name, Version: pluginDepVersion, Via: "cleat-deploy", Actor: engine.CommandLineActor()},
	}); perr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", perr)
		if errors.Is(perr, engine.ErrUnmetPluginDeps) {
			fmt.Fprintln(os.Stderr, engine.UnmetPluginDepsCLIAdvice)
		}
		os.Exit(1)
	}
	// cleat#4526: the gate above checked only the names the build could read. Say what it could not check.
	if metaErr == nil && len(meta.PluginDepsUnknown) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: %d plugin call site(s) choose their plugin at run time; deploy checked only the named plugins and cannot check these: %s\n",
			len(meta.PluginDepsUnknown), strings.Join(meta.PluginDepsUnknown, "; "))
	}
	// cleat#4946 §9.10: say when the artefact's required capability set cannot be judged, as the
	// line above does for plugin deps. `cleat deploy` is not capability-gated (the definition
	// POST is), so this is information, not a decision.
	warnUnmeasuredCapabilitySet(os.Stderr, wasmBytes)

	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting deploy transaction: %v\n", err)
		os.Exit(1)
	}
	if _, err := tx.Exec("SELECT set_config('cleat.tenant_id', $1, true)", deployTenantID); err != nil {
		_ = tx.Rollback()
		fmt.Fprintf(os.Stderr, "Error setting tenant context: %v\n", err)
		os.Exit(1)
	}

	// Use the version embedded in WASM metadata if available; otherwise
	// auto-increment. Deploying the same version again is idempotent only when the
	// bytes are identical: different bytes on a version that still has open runs
	// are refused below unless --force is given (cleat#3497), because `cleat build`
	// stamps version 1 by default and this used to replace v1's WASM under them.
	version := 1
	if metaErr == nil && meta.WorkflowVersion > 0 {
		version = meta.WorkflowVersion
	} else {
		err = tx.QueryRow("SELECT COALESCE(MAX(version), 0) + 1 FROM workflow_defs WHERE name = $1", name).Scan(&version)
		if err != nil {
			_ = tx.Rollback()
			fmt.Fprintf(os.Stderr, "Error querying max version: %v\n", err)
			os.Exit(1)
		}
	}

	// The same rule PostgresStore.DeployWorkflowDef applies, from the same function,
	// so `cleat deploy` and every store-backed deploy path refuse the same thing.
	if cerr := engine.CheckWorkflowDefReplacementPostgres(context.Background(), tx, deployTenantID, name, version, wasmBytes, *forceFlag); cerr != nil {
		_ = tx.Rollback()
		if reportDeployCheckError(os.Stdout, os.Stderr, cerr) {
			return
		}
		os.Exit(1)
	}

	_, err = tx.Exec(
		`INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, tenant_id, entry_point_schemas)
		 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11)
		 ON CONFLICT (tenant_id, name, version) DO UPDATE SET
		   wasm_bytes = EXCLUDED.wasm_bytes,
		   abi_version = EXCLUDED.abi_version,
		   plugin_deps = EXCLUDED.plugin_deps,
		   min_version = EXCLUDED.min_version,
		   entry_points = EXCLUDED.entry_points,
		   task_queue = EXCLUDED.task_queue,
		   max_history_length = EXCLUDED.max_history_length,
		   entry_point_schemas = EXCLUDED.entry_point_schemas`,
		name, version, wasmBytes, abiVersion, pluginDepsJSON, minVersion, []string{}, *taskQueueFlag, *maxHistoryLengthFlag,
		deployTenantID, entryPointSchemasJSON,
	)
	if err != nil {
		_ = tx.Rollback()
		fmt.Fprintf(os.Stderr, "Error inserting workflow definition: %v\n", err)
		os.Exit(1)
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "Error committing deploy transaction: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Deployed workflow %q version %d (%d bytes) to queue %q\n", name, version, len(wasmBytes), *taskQueueFlag)
	if metaErr == nil {
		fmt.Printf("  Metadata: %s v%d (ABI: %d, min ver: %d, plugins: %s)\n",
			meta.WorkflowName, meta.WorkflowVersion,
			meta.ABIVersion, meta.MinCompatibleVersion, formatPluginDeps(meta))
		if meta.SourceDigest != "" {
			fmt.Printf("  Source digest: %s\n", meta.SourceDigest)
		}
	}
}

// warnUnmeasuredCapabilitySet prints the design's §9.10 sentence when the artefact's required
// capability set cannot be judged (a component at admission, an unparseable import section, or
// a newer artefact ABI). It is information: `cleat deploy` is not capability-gated -- the
// definition POST is -- so the deploy proceeds either way, and this is the CLI's counterpart of
// the POST's capability_check payload.
//
// It calls engine.RequiredCallIDs over contract.Load, the SAME predicate the POST uses, not a
// second implementation. A registry-load failure prints NOTHING and leaves the decision to the
// POST's own check, which still runs server-side; failing the CLI deploy on a registry-load
// error would refuse an artefact the POST would have judged.
func warnUnmeasuredCapabilitySet(stderr io.Writer, wasmBytes []byte) {
	reg, err := contract.Load()
	if err != nil {
		return
	}
	_, reason, err := engine.RequiredCallIDs(reg, wasmBytes)
	if err != nil || reason == "" {
		return
	}
	fmt.Fprintf(stderr, "Warning: the workflow's required capability set is unknown, so a server-side deploy check would admit it as unmeasured: %s\n", reason)
}

// reportDeployCheckError prints what `cleat deploy` says about a non-nil error from
// CheckWorkflowDefReplacementPostgres. It returns true when that error is cleat#4545's
// no-op -- a SUCCESS, so the caller returns 0 having written nothing -- and false when
// it is a refusal, which the caller reports with exit 1.
//
// A function returning a bool, so the branch is testable without a database. An
// errors.As arm placed after the refusal's os.Exit is unreachable, and a branch
// forgotten entirely still compiles and still exits 1, leaving every other test in
// this package green -- the "mechanism wired to nothing" shape.
func reportDeployCheckError(stdout, stderr io.Writer, cerr error) bool {
	var unchanged *engine.WorkflowDefUnchangedError
	if errors.As(cerr, &unchanged) {
		fmt.Fprintln(stdout, engine.WorkflowDefUnchangedCLIOutput(unchanged))
		// The remedy this command actually has. cleatctl deploy has no --force and
		// prints no such line (engine.WorkflowDefUnchangedCLIAdvice says why the
		// shared text names no flag).
		fmt.Fprintln(stdout, "Pass --force to deploy the new bytes anyway.")
		return true
	}
	fmt.Fprintf(stderr, "Error: %v\n", cerr)
	if errors.Is(cerr, engine.ErrWorkflowDefInUse) {
		fmt.Fprintln(stderr, engine.WorkflowDefInUseCLIAdvice)
	}
	return false
}

// resolveDeployName picks the name `cleat deploy` registers a definition
// under: the --name flag, then the WASM metadata's declared name, then a
// name derived from the wasm file's own filename. meta is nil exactly when
// it could not be read (wasm.ReadMetadata's contract) -- checked here rather
// than passing a separate ok bool, so a caller cannot pass true with a nil
// meta and panic on the field access.
//
// Extracted for the same reason resolveDeployTenant below is: testable
// without a database, and the fallback ORDER is what cleat#2842 got wrong.
// Until that issue's build-side fix, meta.WorkflowName unconditionally
// carried a ".wasm" suffix (the wasm output FILENAME, not the workflow's
// declared identity), while the no-metadata fallback already trimmed
// wasmPath's own suffix -- so `cleat deploy --dry-run` on a fresh
// `cleat init` project printed `Would deploy workflow "my-workflow.wasm"`,
// disagreeing with the fallback purely because metadata happened to be
// present. TrimSuffix here, rather than a bare assignment, means this
// branch is correct for both an already-fixed binary (where the suffix is
// simply absent, so TrimSuffix is a no-op) and one built by a cleat from
// before cleat#2842 (where the suffix is present and gets removed) -- a
// rebuild is not required to deploy an old binary under its right name.
func resolveDeployName(nameFlag string, meta *wasm.Metadata, wasmPath string) string {
	if nameFlag != "" {
		return nameFlag
	}
	if meta != nil && meta.WorkflowName != "unknown" {
		return strings.TrimSuffix(meta.WorkflowName, ".wasm")
	}
	return strings.TrimSuffix(filepath.Base(wasmPath), ".wasm")
}

// resolveDeployTenant picks the tenant a deploy is written under: the --tenant
// flag, then CLEAT_TENANT_ID, then the single-tenant default.
//
// Same order `cleat lock` already uses. Extracted so the order is testable
// without a database -- the deploy itself needs one, and the ordering is the
// part that decides which tenant owns the row.
func resolveDeployTenant(flagValue, envValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if envValue != "" {
		return envValue
	}
	return engine.DefaultTenantUUID
}

func analyze(pattern string) (*analyzer.AnalysisResult, *callgraph.Graph, *closure.Result, []closure.ThreadingError, *wasm.UsageInfo, *transform.Result) {
	fset := token.NewFileSet()

	result, err := analyzer.LoadPackages(pattern, fset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading package: %v\n", err)
		os.Exit(1)
	}

	cg, err := callgraph.Build(result)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building call graph: %v\n", err)
		os.Exit(1)
	}

	cr := closure.Compute(result, cg)

	threadingErrs := closure.VerifyThreading(result, cg, cr)

	// Analyze usage BEFORE transform — the direct-call transform rewrites
	// h.MethodName(...) → host_MethodName(...), so usage analysis must see
	// the original HostCalls method calls.
	usage := wasm.AnalyzeUsage(result, cr)

	tr, err := transform.Transform(&transform.Config{
		Result:    result,
		CallGraph: cg,
		Closure:   cr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error in AST transformation: %v\n", err)
		os.Exit(1)
	}

	// VerifyThreading reports the PRE-TRANSFORM state, deliberately -- see
	// TestVerifyThreadingAutothreadReportsPassThroughErrors, whose comment
	// says pass-through functions in a global-h package "are correctly
	// reported as unthreaded BEFORE the transform runs. After the transform
	// they get h added as a parameter."
	//
	// So an error naming a function the transform auto-threaded is not a
	// failure; it is a stale reading of a state that no longer exists. Failing
	// on it made `cleat build` reject packages the very next stage was designed
	// to fix -- examples/fooddash, where the error told the author to declare a
	// package-level var h that order.go:36 already declares. IMPROVEMENT-PLAN
	// 3.229.
	//
	// FILTERED HERE, NOT IN runBuild, because the filter was applied only in
	// runBuild's plain path. `cleat vet` and `cleat build --json` read the
	// unfiltered list and exited 1 on a package that `cleat build` accepts
	// (testdata/autothread: build exit 0, vet exit 1, build --json exit 1,
	// cleat#3524). Every caller of analyze now gets the same answer.
	threadingErrs = dropAutoThreaded(threadingErrs, tr)

	return result, cg, cr, threadingErrs, usage, tr
}

// buildJSONDiagnostics builds a JSON representation of all diagnostics.
// logBuildProgress prints a build progress message. In JSON output mode,
// the message goes to stderr so stdout contains only the JSON diagnostics.
// logBuildProgress writes build commentary to stderr, always.
//
// It used to take jsonOut and pick the stream from it: stderr when --json was
// set so the JSON on stdout stayed parseable, stdout otherwise. That was option
// A already implemented, for one flag. cleat#1128's decision generalises it --
// stdout carries what the caller asked for, stderr carries commentary about the
// build -- so the parameter and the branch both go away rather than a third
// case being added.
func logBuildProgress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format, args...)
}

// dropAutoThreaded removes threading errors for functions the transform gave
// an h parameter to. See the call site for why they are not failures.
func dropAutoThreaded(errs []closure.ThreadingError, tr *transform.Result) []closure.ThreadingError {
	if tr == nil || len(tr.AddedH) == 0 || len(errs) == 0 {
		return errs
	}
	added := make(map[string]bool, len(tr.AddedH))
	for _, name := range tr.AddedH {
		added[name] = true
	}
	kept := errs[:0:0]
	for _, e := range errs {
		if !added[e.FuncName] {
			kept = append(kept, e)
		}
	}
	return kept
}

// vetJSONOutput builds a VetOutput from analysis results.
func vetJSONOutput(result *analyzer.AnalysisResult, cr *closure.Result, threadingErrs []closure.ThreadingError) VetOutput {
	var out VetOutput
	out.Errors = make([]VetResult, 0)
	out.Warnings = make([]VetResult, 0)

	// Threading errors.
	for _, te := range threadingErrs {
		out.Errors = append(out.Errors, VetResult{
			File:    lookupFile(result, te.FuncName),
			Line:    te.Line,
			Column:  0,
			Message: te.Message,
			Chain:   te.Chain,
		})
	}

	// Validation errors.
	for _, e := range cr.SortedErrors() {
		out.Errors = append(out.Errors, VetResult{
			Code:       e.Code,
			File:       lookupFile(result, e.FuncName),
			Line:       e.Line,
			Column:     e.Column,
			Message:    e.Message,
			Suggestion: e.Suggestion,
		})
	}

	// Warnings.
	for _, w := range cr.SortedWarnings() {
		out.Warnings = append(out.Warnings, VetResult{
			Code:       w.Code,
			File:       lookupFile(result, w.FuncName),
			Line:       w.Line,
			Column:     0,
			Message:    w.Message,
			Suggestion: w.Suggestion,
		})
	}

	// Summary.
	out.Summary = VetSummary{
		Functions:      result.NumFuncs,
		DurableLeaves:  result.NumDurableLeaves,
		DurableClosure: result.NumDurableClosure,
		Pure:           result.NumPure,
	}

	return out
}

// funcLoc formats a diagnostic's location as "FuncName:Line:Column" when a
// column is available, or "FuncName:Line" when it is not (col is 0 for
// diagnostics -- most of them -- that never computed one). Most callers used
// to hardcode the two-field form; that stopped being able to show the
// column E008 (cleat#2516) started reporting.
func funcLoc(funcName string, line, col int) string {
	if col > 0 {
		return fmt.Sprintf("%s:%d:%d", analyzer.ShortName(funcName), line, col)
	}
	return fmt.Sprintf("%s:%d", analyzer.ShortName(funcName), line)
}

// lookupFile returns the base filename for a function by its fully-qualified name.
func lookupFile(result *analyzer.AnalysisResult, funcName string) string {
	fd, ok := result.Funcs[funcName]
	if !ok || fd.Pkg == nil || fd.Pkg.Fset == nil {
		return ""
	}
	pos := fd.Pkg.Fset.Position(fd.Ast.Pos())
	if pos.Filename != "" {
		return filepath.Base(pos.Filename)
	}
	return ""
}

func formatDurableLeaves(result *analyzer.AnalysisResult, cr *closure.Result) string {
	var names []string
	for name := range cr.DurableLeaves {
		names = append(names, analyzer.ShortName(name))
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func formatThreadingStatus(errs []closure.ThreadingError) string {
	if len(errs) == 0 {
		return "OK"
	}
	return fmt.Sprintf("%d error(s)", len(errs))
}

func shortEntryPoints(result *analyzer.AnalysisResult) []string {
	var names []string
	for _, ep := range result.EntryPoints {
		names = append(names, analyzer.ShortName(ep))
	}
	return names
}

// exportedEntryPointNames returns the actual WASM export names generateExport
// (wasm/exports.go) will give each entry point -- ToSnakeCase of the short Go
// name, the same conversion workflowLogicalName below already applies to the
// first one (via wasmOutputName, in the fallback case with no manifest).
// cleat#2066: this is what cmd/cleat-worker/setup.go's
// determineEntryPoint needs in wasm.Metadata to resolve a start with no
// explicit __entry_point, so it has to be the export name a caller can
// actually invoke, not the Go source name nothing outside this build knows.
func exportedEntryPointNames(result *analyzer.AnalysisResult) []string {
	var names []string
	for _, short := range shortEntryPoints(result) {
		names = append(names, wasm.ToSnakeCase(short))
	}
	return names
}

// exposureDeclarationError reports why the source's `//cleat:exposure`
// declaration cannot be stamped into build metadata, or "" when it can.
//
// WHY THIS IS A FUNCTION AND NOT STRAIGHT-LINE CODE IN runBuild. runBuild
// reports a refusal by writing to stderr and calling os.Exit, so anything
// inlined into it is untestable except by running the whole binary: a test that
// drove it would take the test process down with it. Extracting the decision
// keeps the refusal in one place and makes it a value a test can assert on.
//
// BOTH REFUSALS COULD BE LEFT TO DEPLOY, and deliberately are not. The column's
// CHECK rejects the same two things, but the loop that would close is a slow
// one: `cleat build` succeeds, `cleat deploy` fails, and the operator's next
// step is to work out which artifact on disk carried the bad value. The
// declaration is in SOURCE, and source is where a reader is looking when they
// get it wrong.
//
// The CONFLICT case is the one that matters. Two files declaring different
// classes have no correct merge -- see wasm.collectExposure -- and silently
// taking one of them is how a workflow ends up less protected than its author
// wrote. It is also the case `cleat deploy` CANNOT catch: both values are from
// the closed set, so the column accepts whichever one the build happened to
// stamp.
//
// Empty is not an error: it means the source declared nothing, which the deploy
// path distinguishes from a declared class, since only a declared one can be
// tightened.
func exposureDeclarationError(usage *wasm.UsageInfo) string {
	if usage == nil {
		return ""
	}
	if usage.ExposureConflict != "" {
		return fmt.Sprintf("//cleat:exposure declares conflicting classes (%s). "+
			"A package may declare at most one; remove all but the intended one.", usage.ExposureConflict)
	}
	if usage.Exposure == "" {
		return ""
	}
	if _, ok := engine.ParseExposure(usage.Exposure); !ok {
		return fmt.Sprintf("//cleat:exposure must be one of %q, %q or %q, got %q",
			engine.ExposureAuth, engine.ExposurePublic, engine.ExposureInternal, usage.Exposure)
	}
	return ""
}

// frozenChildBindingError is the refusal for `cleat build --channel frozen` when
// the source starts a child whose name is not a compile-time constant
// (cleat#3500).
//
// "frozen" promises exactly-this-version children. The pin is a map from child
// name to version, built from names the scan can read; a child it cannot name
// gets no entry, resolves to MAX(version) at runtime, and the build still said
// `child_binding_policy: "frozen"` and exited 0. A user who chose frozen to
// get a fixed set got a mix, and nothing said so -- clew's ctolap named its
// children through Go constants and hit exactly this.
//
// Only "frozen" refuses. The other channels (stable, latest, a tag) resolve a
// name at the point of use by design, so an unpinned child is not a broken
// promise there; changing that is a behaviour change nobody asked for.
//
// Empty means nothing to refuse.
func frozenChildBindingError(usage *wasm.UsageInfo, channel string) string {
	if usage == nil || channel != "frozen" || len(usage.UnresolvedChildren) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "--channel frozen cannot pin %d child workflow start(s) whose name is not a compile-time constant:\n", len(usage.UnresolvedChildren))
	for _, u := range usage.UnresolvedChildren {
		fmt.Fprintf(&b, "  %s: %s(%s)\n", u.Pos, u.Method, u.Expr)
	}
	b.WriteString("An unpinned child would resolve to the highest deployed version at runtime. " +
		"Name each child with a string literal or a const, or build with a channel that resolves at the point of use (stable, latest).")
	return b.String()
}

// analysisRefusals is every refusal that follows from the analysis but is not
// one of its own diagnostics (closure errors, threading errors): the checks
// that read wasm.UsageInfo. `cleat build` and `cleat vet` both call it, so a
// package one refuses the other refuses.
//
// They did not, until cleat#3524. exposureDeclarationError and
// frozenChildBindingError were called from runBuild alone, so `cleat vet` printed
// OK on a package whose build then exited 1 -- the exposure one only after the
// WASM had been compiled and written. A function that two commands must agree on
// belongs behind one call, because a third check added beside the first two in
// runBuild would reopen the gap without any test noticing.
//
// channel is the --channel value; only "frozen" refuses (see
// frozenChildBindingError), so an empty channel, vet's default, is the same
// verdict as any of build's defaults.
func analysisRefusals(usage *wasm.UsageInfo, channel string) []string {
	var out []string
	if msg := exposureDeclarationError(usage); msg != "" {
		out = append(out, msg)
	}
	if msg := frozenChildBindingError(usage, channel); msg != "" {
		out = append(out, msg)
	}
	if msg := opaqueHostCallError(usage); msg != "" {
		out = append(out, msg)
	}
	return out
}

// opaqueHostCallError is the refusal for a workflow that reaches a function from another package which hands the
// host-call runtime to code the build cannot read (cleat#3803).
//
// The build links a host function only for a call it can see. It sees a function's own body, and it follows the
// calls inside a dependency's body, but a call through an INTERFACE method that is passed the runtime could run
// anything. Reporting "this reaches no host call" for it would build a module that fails at run time with "the
// HostCalls runtime was not initialized" -- a message that names the entry point and points away from the cause --
// so the build says it cannot tell instead. The repair is on the workflow's side: call the host through h
// directly where the build can see it, or declare what the dependency needs with //cleat:require.
func opaqueHostCallError(usage *wasm.UsageInfo) string {
	if usage == nil || len(usage.OpaqueHostCalls) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cannot tell which host calls %d dependency call(s) make, so the module could fail at run time with \"the HostCalls runtime was not initialized\":\n", len(usage.OpaqueHostCalls))
	for _, o := range usage.OpaqueHostCalls {
		fmt.Fprintf(&b, "  %s: %s reaches %s, where %s -- %s\n", o.Pos, o.Callee, o.Inside, o.Call, o.Why)
	}
	b.WriteString("Call the host through h where the build can see it, or name what the dependency needs with //cleat:require <HostCallsMethod>[,...] in its package.")
	return b.String()
}

// addRefusals puts analysisRefusals into the JSON diagnostics as errors.
func addRefusals(vo *VetOutput, refusals []string) {
	for _, msg := range refusals {
		vo.Errors = append(vo.Errors, VetResult{Message: msg})
	}
}

// workflowLogicalName returns the workflow's declared or derived name, with
// no file extension -- the identity `cleat deploy` registers a definition
// under and what a client later starts via /api/workflows/<name>/start.
// wasmOutputName below is only this name plus ".wasm", for the build's
// OUTPUT FILE.
//
// The two were one function until cleat#2842: cleat.metadata's WorkflowName
// was assigned wasmOutputName's result directly, so it carried the ".wasm"
// file suffix too -- a workflow's identity, not a filename. `cleat deploy`'s
// own `--name`-less fallback trims a wasm path's suffix, so the two
// disagreed depending only on whether metadata happened to be present.
//
// The naming RULE below -- what this function actually decides -- predates
// that split and is unchanged by it: names the workflow after cleat.yaml's
// own `name:` field, not the entry point (#2048/#2049's bug) and not the
// entry point's source file either (owner decision, 2026-09-29, cleat#2692,
// superseding the 2026-09-26 source-file decision, cleat#2407). The
// source-file rule broke the same way the entry-point rule did, one level
// down: Go convention puts a package's entry file at main.go, so any two
// workflows that are each a single main.go -- examples/integration-hub's
// three tenant-steps packages are exactly this -- both resolved to "main",
// indistinguishable once deployed. cleat.yaml already carries the one name
// that has to be unique and meaningful regardless: "what `cleat deploy
// --name` registers and what a caller names when it starts a run" (that
// file's own header comment, in every example here). Naming the workflow
// after it makes the built file, the deploy name and the start name one
// string, which no source-derived rule can promise.
func workflowLogicalName(result *analyzer.AnalysisResult) string {
	// result.TargetPkg is nil only for a synthesized AnalysisResult (a real
	// one always has it set, loader.go:95) -- the same case
	// workflowManifestName's own doc comment already calls out for
	// lookupFile below. Treated as "no manifest" rather than dereferenced.
	if result.TargetPkg != nil {
		if name := workflowManifestName(result.TargetPkg.Dir); name != "" {
			return name
		}
	}
	// No cleat.yaml, or one with no usable `name:` -- `cleat build` works on
	// a bare package too (nothing above requires a manifest), and this is
	// that fallback's own fallback. It stays at the #2407 rule -- the entry
	// point's own source file -- rather than reverting to #2048's bug of
	// naming after whichever entry point EntryPoints[0] happens to be
	// (alphabetically first, per loader.go's sort.Strings): a package with no
	// manifest but several entry points across several files is exactly the
	// shape that bug was filed against, and the source-file rule still
	// distinguishes them correctly. It only collides when the manifest that
	// would have distinguished them is itself missing, which is the case
	// this comment is naming rather than hiding.
	if len(result.EntryPoints) == 0 {
		return "output"
	}
	if file := lookupFile(result, result.EntryPoints[0]); file != "" {
		stem := strings.TrimSuffix(file, filepath.Ext(file))
		return wasm.ToSnakeCase(stem)
	}
	// lookupFile returns "" only when the entry point's position information
	// is unavailable (fd.Pkg, fd.Pkg.Fset, or the AST node's file are nil) --
	// not reachable through the loader's normal path, which always resolves
	// real source files, but a caller could in principle hand this a
	// synthesized AnalysisResult with EntryPoints set and Funcs not. Falling
	// back to the entry-point name rather than "output" keeps that case
	// at the OLD behaviour instead of a name carrying no information at all.
	return wasm.ToSnakeCase(analyzer.ShortName(result.EntryPoints[0]))
}

// wasmOutputName is workflowLogicalName plus the ".wasm" extension --
// used for the build's OUTPUT FILE (joined into a filesystem path by this
// function's caller), never for cleat.metadata's WorkflowName. See
// workflowLogicalName's doc comment for why the two are no longer one
// function.
func wasmOutputName(result *analyzer.AnalysisResult) string {
	return workflowLogicalName(result) + ".wasm"
}

// workflowManifestNamePattern is deliberately conservative: cleat.yaml is
// ordinary source-tree content, not privileged input, but its `name:` value
// flows straight into filepath.Join(outDir, name+".wasm") below in
// wasmOutputName's caller. Every real manifest in this repo is
// lowercase-and-hyphens (`order-lifecycle`, `ai-agent-platform`, ...); this
// accepts underscores and digits too but refuses anything that could act as
// a path component -- a "/", a "..", or an empty string after trimming --
// falling back to wasmOutputName's own fallback rather than ever joining an
// unvalidated string into a filesystem path.
var workflowManifestNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// checkManifestParses fails the build if cleat.yaml exists but is not valid
// YAML at all. Called once, before workflowManifestName and
// workflowManifestEntryPoints below -- both of those coalesce "no cleat.yaml"
// and "a cleat.yaml that fails to parse" into the same "nothing to use"
// result, because a top-level yaml.Unmarshal error looks, to each of them,
// like any other reason to fall back. That is the right behaviour for an
// absent file (cleat build works on a bare package with no manifest at all)
// and the wrong one for a present, broken one: a user who wrote a cleat.yaml
// clearly intended a manifest, and silently ignoring it -- building
// successfully under the #2407 fallback name instead -- is exactly the
// silent-wrong-manifest failure checkEntryPointsAgainstManifest's own doc
// comment already exists to close for the entry_points: key specifically.
// cleat#2813: this closes the same hole for the file as a whole, including
// for name:, which had no failure-mode check of its own at all.
func checkManifestParses(srcDir string) {
	data, err := os.ReadFile(filepath.Join(srcDir, "cleat.yaml"))
	if err != nil {
		// os.IsNotExist is the ONLY silent case -- no cleat.yaml is a
		// supported, ordinary way to run `cleat build`. Anything else
		// (permission denied, a directory named cleat.yaml, ...) is
		// unexpected enough to surface rather than silently treat as
		// "no manifest".
		if os.IsNotExist(err) {
			return
		}
		fmt.Fprintf(os.Stderr, "Error: cleat.yaml could not be read: %v\n", err)
		os.Exit(1)
	}
	var probe yaml.Node
	if err := yaml.Unmarshal(data, &probe); err != nil {
		fmt.Fprintf(os.Stderr,
			"Error: cleat.yaml is not valid YAML (%v).\n"+
				"cleat build reads its name: and entry_points: fields; fix the syntax "+
				"error, or remove the file if it is not meant to be a manifest yet -- "+
				"cleat build works on a bare package with no cleat.yaml at all.\n",
			err)
		os.Exit(1)
	}
}

// workflowManifestName reads cleat.yaml's `name:` field from the workflow's
// own source directory, or "" if there is none, its name is empty, or not
// filename-safe. checkManifestParses above has already exited the process if
// cleat.yaml exists and fails to parse as YAML at all, so by the time this
// runs a read or parse error here means the file was removed, or started
// failing to parse, in the (very short) window between the two reads --
// treated the same as "no manifest" rather than a race worth its own error
// path. Together with workflowManifestEntryPoints below, these are the only
// other places `cleat build` reads cleat.yaml -- everywhere else in this
// tree it is documentation for a human running `cleat deploy --name` by
// hand, never a build input, which is why this file needed a YAML import it
// did not already have.
func workflowManifestName(srcDir string) string {
	data, err := os.ReadFile(filepath.Join(srcDir, "cleat.yaml"))
	if err != nil {
		return ""
	}
	var manifest struct {
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return ""
	}
	name := strings.TrimSpace(manifest.Name)
	if !workflowManifestNamePattern.MatchString(name) {
		return ""
	}
	return name
}

// workflowManifestEntryPoints reads cleat.yaml's `entry_points:` field from
// the workflow's own source directory. present is false when there is no
// cleat.yaml or the key is simply absent -- both cases workflowManifestName
// already treats as "nothing to check". checkManifestParses above has
// already exited the process if cleat.yaml exists and fails to parse as YAML
// at all, so a read or parse error reaching this function means the file
// changed underneath the two reads; see workflowManifestName's doc comment. When present is true and malformed is nil, declared
// is the list. When present is true and malformed is non-nil, the key exists
// but is not a list of strings -- the caller must not treat that the same as
// absent.
//
// cleat#2698: until this function existed, entry_points: was inert in two
// incompatible shapes -- a list of strings in every hand-written example, a
// list of {name, function} maps in the agent scaffold and its generator --
// because nothing read either one, so nothing noticed they disagreed. The
// schema is fixed to a list of strings: the entry point is part of the
// workflow's ABI (see the comment every hand-written examples/*/cleat.yaml
// carries), the same snake_case names wasm.ToSnakeCase gives each one
// (exportedEntryPointNames above), not free-form documentation.
//
// cleat-review (cleat#2812 R1): the first version unmarshalled straight into
// []string and returned nil on any error, which reads the OLD {name,
// function} map shape -- exactly the manifest every pre-#2812 `cleat init
// --template agent` project carries, with the wrong name (agent/AgentLoop
// never matches what cleat build actually finds) -- as "absent" and skips it
// silently. A scalar entry_points: value does the same. Decoding the key as
// a yaml.Node first, rather than straight into []string, is what makes
// "the key is absent" (Kind == 0, the zero value) distinguishable from "the
// key is present but not a list of strings" (Kind != 0, Decode fails) --
// gopkg.in/yaml.v3's Node has no other way to represent "never populated".
func workflowManifestEntryPoints(srcDir string) (declared []string, present bool, malformed error) {
	data, err := os.ReadFile(filepath.Join(srcDir, "cleat.yaml"))
	if err != nil {
		return nil, false, nil
	}
	var manifest struct {
		EntryPoints yaml.Node `yaml:"entry_points"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return nil, false, nil
	}
	if manifest.EntryPoints.Kind == 0 {
		return nil, false, nil
	}
	var list []string
	if err := manifest.EntryPoints.Decode(&list); err != nil {
		return nil, true, err
	}
	return list, true, nil
}

// checkEntryPointsAgainstManifest fails the build if cleat.yaml declares
// entry_points that disagree with exported, the analyzer's own
// exportedEntryPointNames -- the real WASM export names. cleat#2698 option
// (b): a manifest assertion that is checked against the build, the same
// design workflowManifestName's `name:` already gets, rather than a second
// field to keep in sync by hand.
//
// An absent entry_points: is not an error -- the field is optional, and
// this only checks it where present. A PRESENT one that is not a list of
// strings -- the old {name, function} map shape, or a bare scalar -- fails
// the build too (cleat-review, cleat#2812 R1): it is not documentation
// nobody reads any more, and silently skipping it would be the exact
// silent-wrong-manifest failure this whole feature exists to close, for the
// one manifest shape (the pre-#2812 agent scaffold's) most likely to
// disagree with the build. Compared as SETS, not sequences: cleat.yaml has
// no reason to declare its entry points in the same order the analyzer's
// own sort.Strings does, and a reordering is not the mismatch this exists
// to catch.
func checkEntryPointsAgainstManifest(srcDir string, exported []string) {
	declared, present, malformed := workflowManifestEntryPoints(srcDir)
	if !present {
		return
	}
	if malformed != nil {
		fmt.Fprintf(os.Stderr,
			"Error: cleat.yaml's entry_points: is not a list of strings (%v).\n"+
				"Write it as a list of the exported entry point names, e.g.:\n"+
				"  entry_points:\n"+
				"    - %s\n"+
				"not the old { name, function } map form.\n",
			malformed, strings.Join(exported, "\n    - "))
		os.Exit(1)
	}
	if len(declared) == 0 {
		return
	}
	got := append([]string(nil), exported...)
	want := append([]string(nil), declared...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") == strings.Join(want, ",") {
		return
	}
	fmt.Fprintf(os.Stderr,
		"Error: cleat.yaml's entry_points: (%s) does not match what cleat build "+
			"actually found (%s).\n"+
			"The Go build names an entry point by its exported function in snake case "+
			"(SigEcho is sig_echo); a `// @cleatEntry(name=...)` comment is not read, so "+
			"changing its name= does not rename anything.\n"+
			"Update cleat.yaml, or the entry point's exported Go function, so they "+
			"agree -- a caller starting a run by the manifest's stale name would "+
			"otherwise fail at start time, after the run id has already been handed "+
			"out, rather than here at build time.\n",
		strings.Join(want, ", "), strings.Join(got, ", "))
	os.Exit(1)
}

// pluginCallFloor is the one PluginDepsUnknown entry that is not a call site (cleat#4526).
const pluginCallFloor = "a plugin-call host function is linked but no call site naming a plugin was found"

// maxUnknownExprBytes bounds how much of an unreadable expression an unknown entry carries.
const maxUnknownExprBytes = 80

// derivePluginDeps returns the plugin names the workflow passes as constants, each with the "any version"
// constraint "*", and the call sites whose name the build could not read (cleat#4526).
//
// An unknown entry is "<file base>: <call>(<expression>)": no line number, so a whitespace edit does not change
// the artifact. If a plugin-call host function is linked but nothing at all was found, the result is the floor
// entry, never (nil, nil): a build that links plugin_call and reports "no plugins" would be a silent empty.
func derivePluginDeps(usage *wasm.UsageInfo) (deps map[string]string, unknown []string) {
	if usage == nil {
		return nil, nil
	}
	for name := range usage.Plugins {
		if deps == nil {
			deps = map[string]string{}
		}
		deps[name] = "*"
	}
	seen := map[string]bool{}
	for _, u := range usage.UnresolvedPlugins {
		expr := u.Expr
		if len(expr) > maxUnknownExprBytes {
			expr = expr[:maxUnknownExprBytes] + "..."
		}
		entry := u.File + ": " + u.Call + "(" + expr + ")"
		if !seen[entry] {
			seen[entry] = true
			unknown = append(unknown, entry)
		}
	}
	sort.Strings(unknown)
	if len(deps) == 0 && len(unknown) == 0 && (usage.Used["plugin_call"] || usage.Used["plugin_call_streaming"]) {
		unknown = []string{pluginCallFloor}
	}
	return deps, unknown
}

// formatPluginDeps renders the plugin dependencies a binary carries for the deploy output (cleat#4526). It
// never prints a raw map: an empty map reads as "this workflow uses no plugins", which a build that could not
// look cannot say.
func formatPluginDeps(m *wasm.Metadata) string {
	// The scan caveat applies to a binary whose build scanned source files, which is every non-Go build.
	caveat := ""
	if m.Language != "" && m.Language != "go" {
		caveat = " (from the scanned sources; a plugin call outside them is not seen)"
	}
	names := make([]string, 0, len(m.PluginDeps))
	for n := range m.PluginDeps {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		if c := m.PluginDeps[n]; c != "" && c != "*" {
			parts = append(parts, n+" "+c)
		} else {
			parts = append(parts, n)
		}
	}
	list := strings.Join(parts, ", ")
	unk := m.PluginDepsUnknown
	switch {
	case len(unk) == 1 && unk[0] == pluginCallFloor && m.Language == "go":
		if list == "" {
			list = "none named"
		}
		return list + "; unknown: " + pluginCallFloor + ", so deploy cannot check which plugins it calls"
	case len(unk) > 0:
		if list == "" {
			list = "none named"
		}
		shown := unk
		more := ""
		if len(shown) > 3 {
			shown = shown[:3]
			more = ", ..."
		}
		return fmt.Sprintf("%s; unknown: %d call site(s) choose the plugin at run time and are not checked at deploy (%s%s)%s",
			list, len(unk), strings.Join(shown, "; "), more, caveat)
	case list != "":
		return list + caveat
	case m.Language == "":
		return "none recorded (this binary may predate plugin-name recording)"
	}
	return "none recorded" + caveat
}

// runVersion implements "cleat version". docs/tutorials/quick-start.md has
// told new users to run this as an install smoke test since before the
// subcommand existed; main's switch had no case for it, so it fell through
// to "missing command or package argument" or "Unknown command: version".
//
// There is no build-time ldflags version injection in this repo (checked:
// no -X github.com/cleat-team/cleat/... in Makefile or CI), so this reports
// what runtime/debug actually knows about the running binary rather than a
// hand-maintained string that would drift the same way the tiers.yaml intro
// warns prose status does. For a binary built with `go install
// .../cmd/cleat@<version>`, Main.Version is that version (e.g. "v0.1.0",
// matching quick-start.md's example); for a binary built from a local
// checkout with plain `go build`, module version information isn't
// embedded and Main.Version reads "(devel)" -- reported as such rather than
// papered over.
func runVersion() {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		fmt.Printf("cleat (devel) (%s)\n", runtime.Version())
		return
	}
	fmt.Printf("cleat %s (%s)\n", info.Main.Version, runtime.Version())
}

// getDBConnStr returns the database connection string using the configured
// credential provider. It checks --db first, then the provider, then
// CLEAT_DATABASE_URL.
func getDBConnStr() string {
	if dbConnStr != "" {
		return dbConnStr
	}
	// Fall back to credential provider.
	// For the "env" provider this checks --db, then CLEAT_DATABASE_URL.
	// It used to check the generic DATABASE_URL in between, and prefer it; #1904
	// removed that, because the generic name is what an unrelated service in the
	// same pod also sets. See engine/credentials.go.
	if dbCredProviderName != "" {
		provider, err := engine.NewDBCredentialProvider(dbCredProviderName, "", dbCredPath)
		if err == nil {
			connStr, err := provider.GetConnectionString(context.Background())
			if err == nil && connStr != "" {
				return connStr
			}
		}
	}
	return os.Getenv("CLEAT_DATABASE_URL")
}

// runVersions lists all deployed versions of a workflow, latest first.
//
// TENANT SCOPE, cleat#3314. Until this fix, this query carried no tenant_id
// predicate at all and never set cleat.tenant_id -- so on the cleat_app role
// (the one `deploy`'s own cleat#2065 fix says "is the one deploy is supposed
// to work under," since the worker refuses a superuser/BYPASSRLS
// connection) it failed outright with "cleat.tenant_id is not set" rather
// than listing anything, and on a superuser/BYPASSRLS connection -- which
// RLS cannot filter at all -- it silently returned every tenant's versions
// for the name, indistinguishably merged into one list. Resolved and bound
// exactly as `rollback`/`rollback-clear` already do (resolveDeployTenant:
// --tenant flag, then CLEAT_TENANT_ID, then the single-tenant default), and
// set_config'd exactly as `deploy` already does, so this works under
// cleat_app AND cannot leak under a connection RLS does not apply to --
// matching both existing siblings instead of neither.
func runVersions(name string) {
	connStr := getDBConnStr()
	if connStr == "" {
		fmt.Fprintf(os.Stderr, "Error: --db flag or CLEAT_DATABASE_URL is required\n")
		os.Exit(1)
	}

	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		fmt.Fprintf(os.Stderr, "Error pinging database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}

	tenantID := resolveDeployTenant(buildTenantID, os.Getenv("CLEAT_TENANT_ID"))

	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting transaction: %v\n", err)
		os.Exit(1)
	}
	defer tx.Rollback()

	if _, err := tx.Exec("SELECT set_config('cleat.tenant_id', $1, true)", tenantID); err != nil {
		fmt.Fprintf(os.Stderr, "Error setting tenant context: %v\n", err)
		os.Exit(1)
	}

	rows, err := tx.Query("SELECT version FROM workflow_defs WHERE name = $1 AND tenant_id = $2 ORDER BY version DESC", name, tenantID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error querying versions: %v\n", err)
		os.Exit(1)
	}
	defer rows.Close()

	var found bool
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			fmt.Fprintf(os.Stderr, "Error scanning row: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(version)
		found = true
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "Error iterating rows: %v\n", err)
		os.Exit(1)
	}
	if !found {
		fmt.Printf("No versions found for workflow %q\n", name)
	}
}

// runRollback sets the active version for a workflow by confirming the version
// exists and printing instructions for new instances.
// runRollback pins new runs of a workflow to a specific version.
//
// WHAT IT WRITES, AND WHY THERE. workflow_defs has no active-version column
// (only disabled_at and gc_eligible), and adding one would put a SECOND
// mechanism in front of the same question -- new-run version resolution --
// whose failure mode when the two disagree is silent. workflow_routing is
// already that mechanism: server.go consults PickVersionByRouting BEFORE
// falling back to the latest version, the table has a foreign key to
// (name, version) so the target cannot dangle, and its reads are RLS-scoped.
// A rollback is therefore a routing rule at weight 1.0, and needs no new
// resolution path at all.
//
// TENANT SCOPE, which cleat#1893 correctly refused to guess. This resolves it
// exactly as `deploy` does -- resolveDeployTenant: --tenant flag, then
// CLEAT_TENANT_ID, then the single-tenant default. Matching deploy is the
// whole argument: a rollback that landed on a different tenant than the
// deploy it reverses would be worse than the no-op this replaces, and the
// only way to be sure they agree is to call the same function.
//
// REPLACE, NOT ADD. Existing rules for this workflow are deleted in the same
// transaction, so a rollback is never partially applied on top of a weighted
// experiment. If an experiment is live, the command refuses rather than
// silently discarding it -- see the weight check below.
//
// THE PIN PERSISTS across later deploys, and `--clear` removes it. The
// alternative -- a deploy silently clearing it -- means shipping N+2 after a
// rollback re-exposes the version the operator withdrew, which is the same
// class of surprise this command was fixed for. `deploy` warns when a pin
// exists instead.
func runRollback(name string, version int) {
	db := openRollbackDB()
	defer db.Close()

	tenantID := resolveDeployTenant(buildTenantID, os.Getenv("CLEAT_TENANT_ID"))

	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting transaction: %v\n", err)
		os.Exit(1)
	}
	defer tx.Rollback()

	// cleat#3314, mirroring `deploy`'s cleat#2065 fix. Every query below is
	// already explicitly tenant_id-scoped, which keeps it correct against a
	// superuser/BYPASSRLS connection -- but workflow_defs/workflow_routing
	// FORCE row-level security regardless, so on the cleat_app role this
	// transaction failed outright with "cleat.tenant_id is not set" before
	// this call existed, never reaching the explicit scoping below at all.
	if _, err := tx.Exec("SELECT set_config('cleat.tenant_id', $1, true)", tenantID); err != nil {
		fmt.Fprintf(os.Stderr, "Error setting tenant context: %v\n", err)
		os.Exit(1)
	}

	var exists bool
	err = tx.QueryRow(
		"SELECT EXISTS(SELECT 1 FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3)",
		name, version, tenantID).Scan(&exists)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error checking version: %v\n", err)
		os.Exit(1)
	}
	if !exists {
		fmt.Fprintf(os.Stderr, "Error: workflow %q version %d not found for tenant %s\n"+
			"Use 'cleat versions <name>' to list available versions.\n", name, version, tenantID)
		os.Exit(1)
	}

	// A weighted experiment is someone else's deliberate state. Refusing is
	// recoverable (clear it, then roll back); silently discarding it is not.
	var experiment int
	err = tx.QueryRow(
		"SELECT COUNT(*) FROM workflow_routing WHERE workflow_name = $1 AND tenant_id = $2 AND weight < 1.0",
		name, tenantID).Scan(&experiment)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading routing rules: %v\n", err)
		os.Exit(1)
	}
	if experiment > 0 {
		fmt.Fprintf(os.Stderr, "Error: %q has %d weighted routing rule(s) -- a rollback would "+
			"discard a live experiment.\nRun 'cleat rollback --clear %s' first if that is what you want.\n",
			name, experiment, name)
		os.Exit(1)
	}

	if _, err = tx.Exec(
		"DELETE FROM workflow_routing WHERE workflow_name = $1 AND tenant_id = $2",
		name, tenantID); err != nil {
		fmt.Fprintf(os.Stderr, "Error clearing existing routing: %v\n", err)
		os.Exit(1)
	}
	if _, err = tx.Exec(
		"INSERT INTO workflow_routing (workflow_name, target_version, weight, tenant_id) VALUES ($1, $2, 1.0, $3)",
		name, version, tenantID); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing routing rule: %v\n", err)
		os.Exit(1)
	}

	// The success message comes AFTER the commit returns, which is the whole
	// defect cleat#1887 recorded: the previous version printed it having
	// written nothing at all.
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "Error committing rollback: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Rolled back %q to version %d. New runs will use version %d until "+
		"'cleat rollback --clear %s'.\n", name, version, version, name)
}

// runRollbackClear removes the pin, returning the workflow to latest-wins.
func runRollbackClear(name string) {
	db := openRollbackDB()
	defer db.Close()

	tenantID := resolveDeployTenant(buildTenantID, os.Getenv("CLEAT_TENANT_ID"))

	// cleat#3314, mirroring `deploy`'s cleat#2065 fix and `runRollback`'s own
	// transaction above. workflow_routing FORCEs row-level security, so the
	// DELETE below -- already explicitly tenant_id-scoped -- failed outright
	// on the cleat_app role with "cleat.tenant_id is not set" before this
	// transaction existed. set_config's third argument is_local=true scopes
	// the setting to one transaction, which is why this needs db.Begin()
	// rather than a bare db.Exec: two separate *sql.DB calls are not
	// guaranteed the same underlying connection, so a session-scoped set on
	// one could silently not apply to the other.
	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting transaction: %v\n", err)
		os.Exit(1)
	}
	defer tx.Rollback()

	if _, err := tx.Exec("SELECT set_config('cleat.tenant_id', $1, true)", tenantID); err != nil {
		fmt.Fprintf(os.Stderr, "Error setting tenant context: %v\n", err)
		os.Exit(1)
	}

	res, err := tx.Exec(
		"DELETE FROM workflow_routing WHERE workflow_name = $1 AND tenant_id = $2",
		name, tenantID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error clearing routing for %q: %v\n", name, err)
		os.Exit(1)
	}
	n, _ := res.RowsAffected()

	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "Error committing: %v\n", err)
		os.Exit(1)
	}

	if n == 0 {
		// Not an error: clearing an unpinned workflow is the state the caller
		// asked for. Said plainly so it is not read as a silent success on a
		// misspelled name.
		fmt.Printf("%q had no routing rules; new runs already use the latest version.\n", name)
		return
	}
	fmt.Printf("Cleared %d routing rule(s) for %q. New runs will use the latest version.\n", n, name)
}

// openRollbackDB is the connection both rollback paths share.
func openRollbackDB() *sql.DB {
	connStr := getDBConnStr()
	if connStr == "" {
		fmt.Fprintf(os.Stderr, "Error: --db flag or CLEAT_DATABASE_URL is required\n")
		os.Exit(1)
	}
	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		fmt.Fprintf(os.Stderr, "Error pinging database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	return db
}

// runSchedule manages cron schedules for recurring workflow execution.
func runSchedule(args []string) {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: cleat schedule <add|list|delete|enable|disable> [args]\n")
		os.Exit(1)
	}

	subCmd := args[0]
	remainder := args[1:]

	connStr := getDBConnStr()
	if connStr == "" {
		fmt.Fprintf(os.Stderr, "Error: --db flag or CLEAT_DATABASE_URL is required\n")
		os.Exit(1)
	}

	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		fmt.Fprintf(os.Stderr, "Error pinging database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}

	store := engine.NewPostgresStore(db)
	ctx := context.Background()

	switch subCmd {
	case "add":
		if len(remainder) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: cleat schedule add <name> --cron <expr> --def <wf-name> [--entry-point <name>] [--input <json>]\n")
			os.Exit(1)
		}
		fs := flag.NewFlagSet("schedule add", flag.ExitOnError)
		cronExpr := fs.String("cron", "", "cron expression (5-field: minute hour dom month dow)")
		defName := fs.String("def", "", "workflow definition name")
		entryPoint := fs.String("entry-point", "", "entry point function name")
		inputJSON := fs.String("input", "{}", "workflow input JSON")
		timezone := fs.String("timezone", engine.DefaultScheduleTimezone,
			"IANA timezone the cron expression is evaluated in (e.g. America/New_York)")
		misfire := fs.String("misfire-policy", engine.MisfireCatchUp,
			"what a firing missed during an outage means: catch_up or skip")
		catchUp := fs.Int("catch-up-limit", engine.DefaultCatchUpLimit,
			"how many owed firings catch_up delivers before resuming in the future")
		overlap := fs.String("overlap-policy", engine.OverlapAllow,
			"what happens when the previous run is still going: allow or skip")
		fs.Parse(remainder)

		fsArgs := fs.Args()
		if len(fsArgs) < 1 || *cronExpr == "" || *defName == "" {
			fmt.Fprintf(os.Stderr, "Usage: cleat schedule add <name> --cron <expr> --def <wf-name> [--entry-point <name>] [--input <json>] [--timezone <iana-zone>]\n")
			os.Exit(1)
		}
		name := fsArgs[0]

		// Reject at the point of entry. Both of these used to be accepted and
		// then silently degrade much later, inside the scheduler: an
		// unparseable expression fell back to firing daily, and an unknown
		// zone fell back to UTC. Neither had anywhere to report itself from
		// there.
		if err := engine.ValidateCronExpr(*cronExpr); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := engine.ValidateTimezone(*timezone); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := engine.ValidateMisfirePolicy(*misfire); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := engine.ValidateOverlapPolicy(*overlap); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		loc, _ := engine.LoadScheduleLocation(*timezone)
		nextRun := engine.NextCronTimeIn(*cronExpr, time.Now(), loc)
		sch := engine.Schedule{
			Name:           name,
			DefName:        *defName,
			EntryPoint:     *entryPoint,
			CronExpression: *cronExpr,
			Input:          json.RawMessage(*inputJSON),
			// A new schedule is live, which after cleat#1702 is the zero value.
			NextRunAt:     nextRun,
			Timezone:      *timezone,
			MisfirePolicy: *misfire,
			CatchUpLimit:  *catchUp,
			OverlapPolicy: *overlap,
		}

		if err := store.CreateSchedule(ctx, sch); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating schedule: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Created schedule %q: %s every %s (%s) (next at %s)\n",
			name, *defName, *cronExpr, loc, nextRun.In(loc).Format(time.RFC3339))

	case "list":
		schedules, err := store.ListSchedules(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing schedules: %v\n", err)
			os.Exit(1)
		}
		if len(schedules) == 0 {
			fmt.Println("No schedules found.")
			return
		}
		// NEXT RUN is rendered in the schedule's own zone, and TIMEZONE is
		// shown next to it. A next-run time printed in UTC beside a cron
		// expression written for America/New_York is the operator-facing
		// version of the bug the timezone column fixes: both are correct and
		// they do not look like they agree.
		fmt.Printf("%-20s %-20s %-20s %-7s %-20s %s\n", "NAME", "DEFINITION", "CRON", "ENABLED", "TIMEZONE", "NEXT RUN")
		for _, sch := range schedules {
			// The ENABLED column stays yes/no: this is operator-facing text,
			// not the API surface cleat#1702 changed. The instant a schedule
			// was retired is in disabled_at, which `GET /api/schedules`
			// returns; a fixed-width table column is not the place for it.
			enabled := "no"
			if !sch.Disabled() {
				enabled = "yes"
			}
			loc, _ := engine.LoadScheduleLocation(sch.Timezone)
			fmt.Printf("%-20s %-20s %-20s %-7s %-20s %s\n",
				sch.Name, sch.DefName, sch.CronExpression, enabled, loc,
				sch.NextRunAt.In(loc).Format(time.RFC3339))
		}

	case "delete":
		if len(remainder) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: cleat schedule delete <name>\n")
			os.Exit(1)
		}
		if err := store.DeleteSchedule(ctx, remainder[0]); err != nil {
			fmt.Fprintf(os.Stderr, "Error deleting schedule: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Deleted schedule %q\n", remainder[0])

	case "enable":
		if len(remainder) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: cleat schedule enable <name>\n")
			os.Exit(1)
		}
		if err := store.SetScheduleEnabled(ctx, remainder[0], true); err != nil {
			fmt.Fprintf(os.Stderr, "Error enabling schedule: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Enabled schedule %q\n", remainder[0])

	case "disable":
		if len(remainder) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: cleat schedule disable <name>\n")
			os.Exit(1)
		}
		if err := store.SetScheduleEnabled(ctx, remainder[0], false); err != nil {
			fmt.Fprintf(os.Stderr, "Error disabling schedule: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Disabled schedule %q\n", remainder[0])

	default:
		fmt.Fprintf(os.Stderr, "Unknown schedule subcommand: %s\n", subCmd)
		os.Exit(1)
	}
}

func isValidTarget(t string) bool {
	valid := map[string]bool{
		"go": true, "rust": true,
		"java": true, "python": true,
		"ts":     true, // tier 2, in development, not supported: see cmd/cleat/build_ts.go and tiers.yaml
		"csharp": true, // tier 2 (owner decision 2026-11-19): see cmd/cleat/build_csharp.go and tiers.yaml (cleat#4080)
	}
	return valid[t]
}

func formatSize(n int64) string {
	const (
		KB = 1 << 10
		MB = 1 << 20
	)
	switch {
	case n >= MB:
		return fmt.Sprintf("%.1f MB", float64(n)/MB)
	case n >= KB:
		return fmt.Sprintf("%.1f KB", float64(n)/KB)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// resolveBuildChildVersions resolves child workflow versions for a build.
// Priority: 1) --db flag / CLEAT_DATABASE_URL (creates a tenant-scoped store,
// resolves via store methods, writes lock file), 2) existing cleat.lock file,
// 3) warn and return nil (dynamic runtime resolution).
//
// When a DB connection is available, resolution goes through the store's
// tenant-aware methods (ResolveLatestVersion, ResolveVersionByTag) rather than
// raw SQL. This ensures proper tenant isolation — the --tenant flag (or
// CLEAT_TENANT_ID env var) scopes all queries to the correct tenant.
func resolveBuildChildVersions(children map[string]bool, channel string, jsonOut bool) map[string]int {
	connStr := dbConnStr
	if connStr == "" {
		connStr = os.Getenv("CLEAT_DATABASE_URL")
	}
	tenantID := buildTenantID
	if tenantID == "" {
		tenantID = os.Getenv("CLEAT_TENANT_ID")
	}
	if tenantID == "" {
		tenantID = engine.DefaultTenantUUID
	}

	// With nothing to resolve (a frozen build whose own package starts no
	// child) the database branch would write an EMPTY lock over the one the
	// imported packages' children are pinned by. Fall through to read it.
	if connStr != "" && len(children) > 0 {
		db, err := openPostgresDB(connStr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: cannot connect to database: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		// Use the tenant-scoped store so all queries are isolated.
		store := engine.NewPostgresStore(db).WithTenant(tenantID)

		resolved, err := resolveChildVersionsFromStore(ctx, store, children, channel)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: resolving child workflow versions: %v\n", err)
			os.Exit(1)
		}

		// Write lock file for reproducible builds without DB access.
		//
		// MERGED INTO THE LOCK THAT IS THERE, NOT WRITTEN FROM THE SCAN ALONE
		// (cleat#3508). The scan reads only this workflow's own package, so a
		// child started from an imported package is in the lock only because
		// someone added it by hand. Writing the lock from the scan dropped that
		// entry whenever the own package had a nameable child, and dropped it
		// from the build's pins as well, which under --channel frozen is the
		// child silently resolving to MAX(version) at run time.
		var existing *wasm.LockFile
		if lf, err := wasm.ReadLockFile("."); err == nil && (lf.Version == wasm.LockFileVersion || lf.Version == 1) {
			existing = lf
		}
		entries, kept := mergeLockEntries(existing, resolved)
		if len(kept) > 0 {
			logBuildProgress("  Kept %d %s entr%s the scan did not find: %s\n",
				len(kept), wasm.LockFileName, map[bool]string{true: "y", false: "ies"}[len(kept) == 1], strings.Join(kept, ", "))
			for _, name := range kept {
				resolved[name] = entries[name].Version
			}
		}
		lf := &wasm.LockFile{
			Version: wasm.LockFileVersion,
			Policy:  channel,
			Entries: entries,
		}
		if err := wasm.WriteLockFile(".", lf); err != nil {
			logBuildProgress("  Warning: could not write %s: %v\n", wasm.LockFileName, err)
		} else if !jsonOut {
			fmt.Printf("  Wrote %s (%d child workflow version(s))\n", wasm.LockFileName, len(entries))
		}
		return resolved
	}

	// No DB connection: try existing lock file (v1 or v2).
	if lf, err := wasm.ReadLockFile("."); err == nil && (lf.Version == wasm.LockFileVersion || lf.Version == 1) {
		result := make(map[string]int, len(lf.Entries))
		for name, entry := range lf.Entries {
			result[name] = entry.Version
		}
		if !jsonOut {
			fmt.Printf("  Read %s (%d child workflow version(s))\n", wasm.LockFileName, len(result))
		}
		return result
	}

	if len(children) == 0 {
		// Only a frozen build gets here with nothing found. Say what the scan
		// cannot see rather than imply it found children it could not pin.
		logBuildProgress("  Warning: --channel frozen found no child workflow in this package and there is no %s. "+
			"A child started from an imported package is not visible to the build and will NOT be pinned.\n", wasm.LockFileName)
		return nil
	}
	logBuildProgress("  Warning: no %s and no --db flag. Child workflow versions will be resolved dynamically at runtime.\n", wasm.LockFileName)
	return nil
}

// mergeLockEntries returns the lock entries to write: every resolved child, at
// its resolved version, plus every entry of the existing lock whose name the
// scan did not resolve, unchanged. kept names the latter, sorted.
//
// An existing entry for a name the scan DID resolve is replaced, because
// re-resolving it is what --db is for. One for a name the scan did not find is
// indistinguishable from a child that is no longer called and from one started
// by an imported package, and dropping the second is the worse mistake: this
// keeps both. Remove a stale entry from cleat.lock by hand: `cleat lock` does
// not prune either (cleat#3521).
func mergeLockEntries(existing *wasm.LockFile, resolved map[string]int) (entries map[string]wasm.LockEntry, kept []string) {
	entries = make(map[string]wasm.LockEntry, len(resolved))
	if existing != nil {
		for name, e := range existing.Entries {
			if _, found := resolved[name]; !found {
				entries[name] = e
				kept = append(kept, name)
			}
		}
	}
	sort.Strings(kept)
	for name, v := range resolved {
		entries[name] = wasm.LockEntry{Version: v}
	}
	return entries, kept
}

// resolveChildVersionsFromStore resolves child workflow versions using the
// tenant-scoped store. If channel is "latest" or empty, uses ResolveLatestVersion.
// Otherwise resolves via ResolveVersionByTag, falling back to ResolveLatestVersion
// if the tag is not found.
func resolveChildVersionsFromStore(ctx context.Context, store engine.WorkflowStore, children map[string]bool, channel string) (map[string]int, error) {
	result := make(map[string]int, len(children))
	for name := range children {
		var v int
		var err error
		if channel == "" || channel == "latest" {
			v, err = store.ResolveLatestVersion(ctx, name)
		} else {
			v, err = store.ResolveVersionByTag(ctx, name, channel)
			if err != nil {
				// Tag not found — fall back to latest.
				v, err = store.ResolveLatestVersion(ctx, name)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("resolve child %q: %w", name, err)
		}
		if v == 0 {
			return nil, fmt.Errorf("child workflow %q has no non-deprecated versions deployed", name)
		}
		result[name] = v
	}
	return result, nil
}

// runLock implements the "cleat lock" subcommand.
func runLock(args []string) {
	fs := flag.NewFlagSet("lock", flag.ExitOnError)
	lockDB := fs.String("db", "", "PostgreSQL connection string (or set CLEAT_DATABASE_URL)")
	lockUpdate := fs.Bool("update", false, "re-resolve every child named in cleat.lock from the database, replacing a version chosen by hand and printing each version it moves (with a <package>, only the children it finds; other entries are kept)")
	lockChannel := fs.String("channel", "stable", "channel for version resolution: stable, latest, canary, or custom tag")
	lockTenant := fs.String("tenant", "", "tenant UUID for scoped resolution (default: zero UUID)")
	fs.Parse(args)

	connStr := *lockDB
	if connStr == "" {
		connStr = os.Getenv("CLEAT_DATABASE_URL")
	}
	if connStr == "" {
		fmt.Fprintf(os.Stderr, "Error: --db flag or CLEAT_DATABASE_URL required\n")
		fmt.Fprintf(os.Stderr, "Usage: cleat lock [--db <conn>] [--update] <package>\n")
		os.Exit(1)
	}
	tenantID := *lockTenant
	if tenantID == "" {
		tenantID = os.Getenv("CLEAT_TENANT_ID")
	}
	if tenantID == "" {
		tenantID = engine.DefaultTenantUUID
	}

	var existing *wasm.LockFile
	if lf, err := wasm.ReadLockFile("."); err == nil && (lf.Version == wasm.LockFileVersion || lf.Version == 1) {
		existing = lf
	}

	var children map[string]bool
	if *lockUpdate && len(fs.Args()) == 0 {
		// Re-resolve every name the lock holds. This is the documented meaning of
		// --update, and it replaces a version someone chose by hand, so each
		// version it moves is reported below (cleat#3521).
		if existing == nil {
			fmt.Fprintf(os.Stderr, "Error: no %s found (required with --update)\n", wasm.LockFileName)
			os.Exit(1)
		}
		children = make(map[string]bool, len(existing.Entries))
		for name := range existing.Entries {
			children[name] = true
		}
	} else {
		// Run analysis on the package to find child workflow calls.
		remainder := fs.Args()
		if len(remainder) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: cleat lock [--db <conn>] [--update] <package>\n")
			os.Exit(1)
		}
		pattern := remainder[0]
		_, _, _, _, usage, _ := analyze(pattern)
		children = usage.Children
		// cleat#3500: the lock is the pin source, so a child the scan cannot
		// name is a child the lock silently omits.
		for _, u := range usage.UnresolvedChildren {
			fmt.Fprintf(os.Stderr, "Warning: %s: %s(%s) -- the child name is not a compile-time constant, so it is NOT in the lock.\n",
				u.Pos, u.Method, u.Expr)
		}
	}

	if len(children) == 0 {
		fmt.Println("No child workflow calls detected. Nothing to lock.")
		return
	}

	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: cannot connect to database: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Use the tenant-scoped store so all queries are isolated.
	store := engine.NewPostgresStore(db).WithTenant(tenantID)
	lf, resolved, kept, changed, err := lockFileFor(ctx, store, existing, children, *lockChannel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: resolving child workflow versions: %v\n", err)
		os.Exit(1)
	}
	entries := lf.Entries
	if err := wasm.WriteLockFile(".", lf); err != nil {
		fmt.Fprintf(os.Stderr, "Error: writing %s: %v\n", wasm.LockFileName, err)
		os.Exit(1)
	}
	fmt.Printf("Wrote %s with %d child workflow version(s)\n", wasm.LockFileName, len(entries))
	names := make([]string, 0, len(resolved))
	for name := range resolved {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("  %s: v%d\n", name, resolved[name])
	}
	for _, c := range changed {
		fmt.Printf("  Changed %s: v%d -> v%d\n", c.Name, c.From, c.To)
	}
	if len(kept) > 0 {
		fmt.Printf("  Kept %d entr%s this run did not resolve: %s\n",
			len(kept), map[bool]string{true: "y", false: "ies"}[len(kept) == 1], strings.Join(kept, ", "))
	}
}

// lockFileFor resolves children against the store and returns the lock to write,
// merged into the existing one (see lockEntriesFor), the resolved versions, the
// names kept and the versions changed. It is runLock without the database
// connection and the file write, so a test can drive it with a stub store.
func lockFileFor(ctx context.Context, store engine.WorkflowStore, existing *wasm.LockFile, children map[string]bool, channel string) (lf *wasm.LockFile, resolved map[string]int, kept []string, changed []lockChange, err error) {
	resolved, err = resolveChildVersionsFromStore(ctx, store, children, channel)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	entries, kept, changed := lockEntriesFor(existing, resolved)
	return &wasm.LockFile{Version: wasm.LockFileVersion, Policy: channel, Entries: entries}, resolved, kept, changed, nil
}

// lockChange is an entry whose version a lock run moved.
type lockChange struct {
	Name     string
	From, To int
}

// lockEntriesFor is what `cleat lock` writes: the resolved children, merged into
// the existing lock so that every entry it did not resolve stays as it was
// (cleat#3521). kept names those, sorted; changed lists each resolved child whose
// version differs from the existing entry, sorted by name, so a version that was
// chosen by hand and is replaced is reported rather than lost silently.
//
// `cleat lock <package>` resolves only the children the scan finds, so a child
// started from an imported package, which is in the lock only because someone
// listed it, survives. `cleat lock --update` resolves every name in the lock, so
// nothing is kept and every moved version is in changed.
func lockEntriesFor(existing *wasm.LockFile, resolved map[string]int) (entries map[string]wasm.LockEntry, kept []string, changed []lockChange) {
	entries, kept = mergeLockEntries(existing, resolved)
	if existing != nil {
		for name, v := range resolved {
			if old, ok := existing.Entries[name]; ok && old.Version != v {
				changed = append(changed, lockChange{Name: name, From: old.Version, To: v})
			}
		}
		sort.Slice(changed, func(i, j int) bool { return changed[i].Name < changed[j].Name })
	}
	return entries, kept, changed
}
