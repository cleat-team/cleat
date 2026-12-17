package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/cleat-team/cleat/wasm"
)

// pythonStampEnv is the environment `cleat build --target python` hands to
// python-sdk/scripts/build_wasm.py, which forwards it to stamp_metadata.py as
// that writes cleat.metadata into the component.
//
// It is a named function rather than three inline os.Setenv calls for the
// reason cmd/cleat/build_metadata.go's nonGoMetadata is one: the contract
// "these variables, carrying these values" is then testable without
// componentize-py installed, on any machine and in any CI job. cleat#1077 was
// the same defect on the other three non-Go targets -- metadata that
// `cleat deploy` rejected, produced by a build nothing had checked -- and the
// test that pins it asserts on the constructed value, not on a build having
// happened.
//
// CLEAT_WORKFLOW_VERSION is the cleat#2936 half of that contract. `--version`
// reached every other target and stopped here: runBuildPython never took the
// flag, so stamp_metadata.py's env_or_arg("CLEAT_WORKFLOW_VERSION", ...) found
// nothing and defaulted the stamp to 0. Nothing noticed while the stamp could
// not be read back -- a Component Model binary's cleat.metadata was unreadable,
// so cmd/cleat-worker/setup.go's version pre-flight saw wfMeta == nil and
// skipped. Making that read work made wfMeta non-nil, and 0 then disagreed with
// the def_version a deploy records (cleat deploy prefers the stamp, and its own
// --version defaults to 1), so every Python run was released as "version_check"
// on claim and looped forever without ever running. Rust and Java
// get the same value from nonGoMetadata.
func pythonStampEnv(workflowName string, workflowVersion int, entryPoints, channel string) map[string]string {
	env := map[string]string{
		"CLEAT_WORKFLOW_VERSION": strconv.Itoa(workflowVersion),
	}
	// stamp_metadata.py defaults the name to "unknown", and `cleat deploy` printed
	// `Workflow: unknown v1` for every Python workflow where a Go one prints its
	// own name (cleat#3792). Use the function identifier for deployment identity.
	if workflowName != "" {
		env["CLEAT_WORKFLOW_NAME"] = workflowName
	}
	// Only set when there is something to say: build_wasm.py treats an empty
	// value as absent, and an entry point name derived from a failed schema
	// computation would be the empty string.
	if entryPoints != "" {
		env["CLEAT_ENTRY_POINTS"] = entryPoints
	}
	if channel != "" {
		env["CLEAT_CHILD_BINDING_POLICY"] = channel
	}
	return env
}

// pythonBuildFailureMessage is what `cleat build --target python` tells the reader when the build script did not produce a component. It is a function of the
// error so the choice between its three messages can be tested without a Python toolchain, and the choice is the point: each failure is something else.
//
//   - No build script anywhere is an environment problem, and its own message says how to fix it.
//   - A build the script REFUSED, because the installed componentize-py is not the measured version (cleat#4383), has already said what to do on stderr,
//     with the pip command and the override. Nothing was compiled, so the advice below is wrong for it and would send the reader to their own source.
//   - Anything else is a compile that ran and failed, and the advice is about the workflow file.
func pythonBuildFailureMessage(err error) string {
	switch {
	case wasm.IsPythonBuildScriptNotFound(err):
		return fmt.Sprintf("Error: %v\n", err)
	case wasm.IsPythonComponentizeVersionRefused(err):
		return "Error: cleat build refused to compile with this componentize-py (see above); nothing was built.\n"
	default:
		return fmt.Sprintf("Error: componentize-py failed: %v\n", err) +
			"Make sure the Python file has a @cleat_entry decorated function.\n" +
			"Check that (1) the Python file has valid syntax, (2) the @cleat_entry function exists and is not async, (3) all imports are available.\n"
	}
}

// applyAllowUnmeasuredComponentizePy turns --allow-unmeasured-componentize-py into the environment variable build_wasm.py reads, and refuses the flag on a
// target it does not apply to rather than ignoring it: a flag that is accepted and does nothing reads as a build that was checked (cleat#4383). It is a
// function of its inputs and sets the variable only when asked, so a variable the caller already exported is left as they set it.
func applyAllowUnmeasuredComponentizePy(allow bool, target string) error {
	if !allow {
		return nil
	}
	if target != wasm.PythonTarget {
		return fmt.Errorf("--allow-unmeasured-componentize-py applies only to --target python, not --target %s", target)
	}
	return os.Setenv(wasm.AllowUnmeasuredComponentizePyEnv, "1")
}

// runBuildPython compiles a Python workflow to WASM using componentize-py
// via the python-sdk/scripts/build_wasm.py helper.
//
// The pattern argument can be:
//   - "file.py:func_name"     — explicit entry file and function name
//   - "file.py"               — a single .py file (auto-detects function)
//   - "path/to/dir/"          — a directory (looks for .py files)
//
// runtime specifies the target WASM runtime: "wasmtime", "wazero", or "" for the component, as for wasmtime
// (cleat#3818: "" used to mean both formats and warned about wasm-tools on every build).
func runBuildPython(pattern, outDir, runtime, channel string, workflowVersion int) {
	if code := buildPython(pattern, outDir, runtime, channel, workflowVersion, "", ""); code != 0 {
		os.Exit(code)
	}
}

var pythonDottedModule = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*(\.[A-Za-z_][A-Za-z_0-9]*)+$`)

func resolvePythonPackageSource(root, module string) (string, string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	root, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", fmt.Errorf("resolving package root %s: %w", abs, err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("package root is not a directory: %s", root)
	}
	source, err := filepath.EvalSymlinks(filepath.Join(root, strings.ReplaceAll(module, ".", string(filepath.Separator))+".py"))
	if err != nil {
		return "", "", fmt.Errorf("resolving module %q under %s: %w", module, root, err)
	}
	if rel, err := filepath.Rel(root, source); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("module %q must resolve to a Python file inside %s", module, root)
	}
	if info, err := os.Stat(source); err != nil || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("module %q does not resolve to a regular Python file: %s", module, source)
	}
	return root, source, nil
}

func buildPython(pattern, outDir, runtime, channel string, workflowVersion int, packageRoot, explicitOutput string) int {
	pyFile := ""
	funcName := ""

	module := ""
	entrySpec := strings.SplitN(pattern, ":", 2)
	dotted := !strings.HasSuffix(entrySpec[0], ".py") && pythonDottedModule.MatchString(entrySpec[0])
	switch {
	case packageRoot != "":
		if !dotted {
			fmt.Fprintln(os.Stderr, "Error: --path requires a dotted module such as pkg.hello")
			return 1
		}
		module = entrySpec[0]
		var err error
		packageRoot, pyFile, err = resolvePythonPackageSource(packageRoot, module)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		if len(entrySpec) == 2 {
			funcName = entrySpec[1]
		}
	case dotted:
		if _, err := os.Stat(entrySpec[0]); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "Error: Dotted module entries require --path ROOT")
			return 1
		}
	}

	// Package mode already resolved the source and optional function.
	switch {
	case pyFile != "":
	case len(entrySpec) == 2 && entrySpec[1] != "":
		pyFile, funcName = entrySpec[0], entrySpec[1]
	default:
		// No function name specified — determine the .py file.
		pyDir := pattern

		if fi, err := os.Stat(pattern); err == nil {
			if fi.IsDir() {
				pyDir = pattern
			} else if strings.HasSuffix(pattern, ".py") {
				pyFile = pattern
				pyDir = filepath.Dir(pattern)
			}
		}
		if pyDir == "" {
			pyDir = "."
		}

		// If no specific .py file was given, look for workflow.py (or any .py file).
		if pyFile == "" {
			candidate := filepath.Join(pyDir, "workflow.py")
			if _, err := os.Stat(candidate); err == nil {
				pyFile = candidate
			} else {
				entries, err := os.ReadDir(pyDir)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: could not read directory %s: %v\n", pyDir, err)
					fmt.Fprintf(os.Stderr, "Check that the directory exists and is readable.\n")
					return 1
				}
				for _, entry := range entries {
					if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".py") {
						pyFile = filepath.Join(pyDir, entry.Name())
						break
					}
				}
				if pyFile == "" {
					fmt.Fprintf(os.Stderr, "Error: no .py file found in %s\n", pyDir)
					fmt.Fprintf(os.Stderr, "Python workflows require a .py file with workflow code.\n")
					fmt.Fprintf(os.Stderr, "Create a workflow.py file or specify the file path explicitly.\n")
					return 1
				}
			}
		}
	}

	// Resolve the entry against the process working directory, which is the
	// only place a path the user typed can mean anything.
	//
	// WHY THE SCRIPT CANNOT DO THIS. build_wasm.py runs with cmd.Dir set to
	// the SDK root (wasm/build.go, `cmd.Dir = sdkRoot`), so every relative
	// resolution it makes lands in python-sdk/ rather than where the user is
	// standing -- and there are three of them, not one: validate_entry's
	// `Path(entry_file).exists()`, and the two `Path(entry_file).resolve()`
	// calls that derive componentize-py's package directory and the output
	// path. The script is RIGHT for the direct invocation its own usage line
	// documents; what is wrong is handing it a path whose meaning depends on a
	// directory cleat chose and the user cannot see.
	//
	// Both documented Python examples pass a relative --entry, so both build
	// commands in their READMEs failed from every working directory (cleat#1836).
	//
	// The --output path was made absolute for exactly this reason, and is
	// commented below; the entry never got the same treatment.
	abs, err := filepath.Abs(pyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not resolve %s against the working directory: %v\n", pyFile, err)
		return 1
	}
	pyFile = abs

	// If no function name was specified, try to auto-detect it from the file.
	if funcName == "" {
		fn, err := detectEntryFunction(pyFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			fmt.Fprintf(os.Stderr, "Specify the entry function with --entry <file.py>:<func_name>\n")
			return 1
		}
		funcName = fn
	}

	// Determinism gate. runBuild early-returns here before reaching analyze(),
	// so a Python workflow compiled to a deployable artifact with no
	// determinism checking at all (cleat#1770). Rust landed in #1784, Java in
	// #1791.
	//
	// It runs BEFORE the componentize-py lookup for the same reason as the Rust
	// and Java gates run before their toolchain lookups: a workflow with
	// determinism errors should be refused for that, not for a missing
	// compiler it was never going to reach.
	//
	// THE THREE OUTCOMES ARE WHY THIS IS NOT `if code != 0`. Until cleat#1801
	// runVetPython returned 0 for every violating file, so this gate would have
	// been present, green and inert -- exactly the shape #1770 exists to
	// remove. It now returns 2 when it could not look, and that is a different
	// message rather than a different decision: the build is refused either
	// way, because emitting an unchecked artifact is what this gate exists to
	// prevent, but the reader is told which of the two happened.
	//
	// Refusing on UNMEASURED rather than warning is deliberate. detectEntryFunction
	// above falls back to a line scan when the SDK is missing, with the comment
	// "so the build still works without the SDK", and that is right for entry
	// detection: guessing the entry point wrong fails loudly at deploy.
	// Guessing "deterministic" wrong fails silently in production, on replay,
	// possibly much later. Same absence, opposite consequence.
	switch code := runVetPython(pyFile, false); code {
	case vetExitViolations:
		fmt.Fprintf(os.Stderr, "\nError: determinism check failed for %s -- no artifact was emitted.\n", pyFile)
		fmt.Fprintf(os.Stderr, "Fix the errors above, or run 'cleat vet --lang python %s' to see them again.\n", pyFile)
		return 1
	case vetExitUnmeasured:
		fmt.Fprintf(os.Stderr, "\nError: the determinism check could not run for %s -- no artifact was emitted.\n", pyFile)
		fmt.Fprintf(os.Stderr, "This is a failure of the CHECK, not a finding about your workflow: the file may be fine.\n")
		fmt.Fprintf(os.Stderr, "See the cause above. Refusing rather than building unchecked, because a workflow that\n")
		fmt.Fprintf(os.Stderr, "is not deterministic replays incorrectly and says nothing at the time.\n")
		return 1
	}

	// Check for componentize-py on PATH.
	if _, err := exec.LookPath("componentize-py"); err != nil {
		fmt.Fprintf(os.Stderr, "Error: componentize-py not found.\n")
		fmt.Fprintf(os.Stderr, "Install componentize-py: pip install componentize-py==0.25.1\n")
		fmt.Fprintf(os.Stderr, "Or follow instructions at: https://github.com/bytecodealliance/componentize-py\n")
		return 1
	}

	// The function identifier supplies the deployed workflow name.
	name := strings.ReplaceAll(funcName, "-", "_")

	entry := pyFile + ":" + funcName
	if module != "" {
		entry = module + ":" + funcName
	}

	// cleat#2914. Computed BEFORE the build call (not after, the way Go's
	// buildEntryPointSchemas runs after wasm.WriteMetadata) because the
	// entry point NAME this derives has to reach stamp_metadata.py during
	// THIS SAME componentize-py invocation -- CLEAT_ENTRY_POINTS, read by
	// python-sdk/scripts/build_wasm.py. Without it, wasm.Metadata.EntryPoints
	// stays unstamped for Python (stamp_metadata.py's build_metadata never had
	// an entry_points case before this), and determineEntryPoint
	// (cmd/cleat-worker/setup.go) can never resolve a schema key on its own
	// for a Component Model binary, whose single "run" export never matches
	// its "handle_"-prefixed fallback scan -- the schema below would be
	// computed, stored, and never looked up. See stamp_metadata.py's own
	// comment on entry_points for the full story.
	//
	// A failure here is NOT fatal, mirroring Go's own "an older build, or a
	// language internal/jsonschema has no emitter for yet" tolerance
	// (main.go, around its own buildEntryPointSchemas call): a definition
	// with no schema starts untyped, exactly as every Python definition did
	// before cleat#2914 existed.
	sdkRoot, sdkErr := wasm.PythonSDKBuildRoot()
	entryPointName, schemaJSON, schemaErr := computePythonEntryPointSchema(pyFile, funcName, packageRoot, module, sdkRoot)
	dstWasm := explicitOutput
	if dstWasm == "" {
		if outDir == "" {
			outDir = "."
		}
		basename := name
		if schemaErr == nil {
			basename = entryPointName
		}
		if basename == "" || basename == "." || basename == ".." ||
			strings.ContainsAny(basename, "/\\:") || strings.ContainsFunc(basename, unicode.IsControl) {
			fmt.Fprintf(os.Stderr, "Error: invalid entry point name for an output filename: %q; use --output FILE\n", basename)
			return 1
		}
		dstWasm = filepath.Join(outDir, basename+".wasm")
	}

	buildDir, err := os.MkdirTemp("", "cleat-build-python-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not create a temporary build directory: %v\n", err)
		return 1
	}
	defer os.RemoveAll(buildDir)
	wasmOutput := filepath.Join(buildDir, "workflow.wasm")
	fmt.Printf("  Compiling Python to WASM via componentize-py...\n")
	fmt.Printf("  Entry: %s\n", entry)
	stampEnv := pythonStampEnv(name, workflowVersion, entryPointName, channel)

	// cleat#4545. Computed BEFORE the compile, so the digest is over the files as the
	// build sees them. The SDK root is the BUILD's, not findPythonSDKDir's: that one
	// looks beside the binary and at CWD/python-sdk and never walks up, so from a
	// directory below the repo root it answers "" and this would record the installed
	// cleat-sdk for bytes compiled from the checkout. The build resolves it again
	// through the same function; a checkout appearing or vanishing between the two
	// calls is not a case worth handling.
	//
	// A failure here is NOT fatal (see the warning after the build): an unstamped
	// artifact behaves exactly as every build did before this issue.
	sourceDigest, digestErr := "", sdkErr
	if sdkErr == nil {
		sourceDigest, digestErr = pythonBuildDigest(pyFile, funcName, runtime, sdkRoot, packageRoot)
	}

	if err := wasm.BuildPythonWasmForCLI(entry, wasmOutput, runtime, packageRoot, stampEnv); err != nil {
		fmt.Fprint(os.Stderr, pythonBuildFailureMessage(err))
		return 1
	}

	// After the build, so the warning never precedes the build's own, better failure
	// message (pythonBuildFailureMessage already explains a missing SDK).
	if digestErr != nil {
		fmt.Fprintf(os.Stderr, "  Warning: not stamping a source digest (non-fatal): %v\n", digestErr)
	}

	// Copy the output .wasm to the requested directory. wasmOutput is
	// absolute, so the build script wrote exactly there and there is nowhere
	// else to look -- the two-place search this replaced existed only because
	// a relative output path could land in either.
	srcWasm := wasmOutput

	input, err := os.ReadFile(srcWasm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not read WASM output: %v\n", err)
		fmt.Fprintf(os.Stderr, "Looked in: %s\n", srcWasm)
		fmt.Fprintf(os.Stderr, "Check file permissions and disk space.\n")
		return 1
	}

	// cleat#4545. digestErr is tested as well as the string: today the two cannot
	// disagree, and that is what keeps a future pythonBuildDigest that returns a
	// partial digest alongside an error from being stamped.
	if digestErr == nil && sourceDigest != "" {
		if stamped, serr := stampPythonSourceDigest(input, sourceDigest); serr != nil {
			fmt.Fprintf(os.Stderr, "  Warning: could not stamp the source digest (non-fatal): %v\n", serr)
		} else {
			input = stamped
			fmt.Printf("  Source digest: %s\n", sourceDigest)
		}
	}

	if err := os.MkdirAll(filepath.Dir(dstWasm), 0755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: creating WASM output directory: %v\n", err)
		return 1
	}
	if err := os.WriteFile(dstWasm, input, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error: writing WASM output to %s: %v\n", dstWasm, err)
		return 1
	}

	fmt.Printf("  Wrote %s (%s)\n", dstWasm, formatSize(int64(len(input))))

	// cleat#2914. Same sidecar convention as the Go build path (main.go,
	// next to its own buildEntryPointSchemas call): cleatctl deploy workflow
	// reads <wasm path>.schema.json if present and treats its absence as
	// "no emitter for this language yet", so writing it is purely additive.
	// schemaJSON is already shaped as the map[string]engine.EntryPointSchema
	// cleatctl deploy's own json.Unmarshal expects -- cleat_sdk.jsonschema_emitter
	// prints exactly that document, keyed by the one entry point name this
	// build produces.
	if schemaErr == nil {
		if err := os.WriteFile(dstWasm+".schema.json", schemaJSON, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Error: writing entry point schema to %s.schema.json: %v\n", dstWasm, err)
			return 1
		}
		logBuildProgress("  Wrote %s.schema.json\n", dstWasm)
	}
	if schemaErr != nil {
		fmt.Fprintf(os.Stderr, "  Warning: could not compute an entry point schema for %s (non-fatal): %v\n", dstWasm, schemaErr)
	}
	return 0
}

// computePythonEntryPointSchema shells out to cleat_sdk.jsonschema_emitter
// (cleat#2914) to derive the JSON Schema pair for the @cleat_entry function
// named funcName in pyFile, from its type hints -- the Python counterpart of
// buildEntryPointSchemas (cmd/cleat/entrypoint_schemas.go) on the Go side.
//
// Returns the entry point's own logical name (the @cleat_entry(...) argument,
// or the Python function name if none was given -- see
// cleat_sdk.jsonschema_emitter._find_entry) alongside the schema document
// ALREADY SHAPED as {"<name>": {"params": ..., "result": ...}}, matching
// map[string]engine.EntryPointSchema exactly: the caller can write it
// straight to a ".schema.json" sidecar with no further marshaling.
//
// Shells out rather than re-implementing type-hint introspection in Go for
// the same reason detectEntryFunction does: get_type_hints needs a live
// Python import to resolve annotations, which only python3 itself can do.
func computePythonEntryPointSchema(pyFile, funcName, root, module, sdkDir string) (entryPointName string, schemaJSON []byte, err error) {
	args := []string{"-m", "cleat_sdk.jsonschema_emitter", pyFile, funcName}
	if root != "" {
		args = append(args, "--path", root, "--module", module)
	}
	cmd := exec.Command("python3", args...)
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if sdkDir != "" {
		cmd.Env = append(os.Environ(), "PYTHONPATH="+sdkDir)
	}

	out, err := cmd.Output()
	if err != nil {
		stderr := strings.TrimSpace(stderrBuf.String())
		if (strings.Contains(stderr, "Error finding module specification for") && strings.Contains(stderr, "No module named 'cleat_sdk'")) || strings.HasSuffix(stderr, ": No module named cleat_sdk.jsonschema_emitter") || errors.Is(err, exec.ErrNotFound) {
			return "", nil, errors.New("cleat_sdk not importable (SDK not installed on this machine)")
		}
		if stderr != "" {
			return "", nil, errors.New(stderr)
		}
		return "", nil, err
	}

	var schemas map[string]json.RawMessage
	if err := json.Unmarshal(out, &schemas); err != nil {
		return "", nil, fmt.Errorf("parsing cleat_sdk.jsonschema_emitter output: %w", err)
	}
	if len(schemas) != 1 {
		return "", nil, fmt.Errorf("cleat_sdk.jsonschema_emitter printed %d entry points, want exactly 1", len(schemas))
	}
	for emittedName := range schemas {
		entryPointName = emittedName
	}
	return entryPointName, out, nil
}

// detectEntryFunction uses the proper Python AST-based detector from
// cleat_sdk.vet (“--detect-entry“ flag) to find the “@cleat_entry“
// decorated function in a .py file.
//
// It shells out to “python3 -m cleat_sdk.vet --detect-entry <file>“,
// which handles:
//   - AST-based parsing (not fragile string scanning)
//   - Commented-out decorator filtering
//   - Multi-line decorator arguments
//   - “async def“ detection and rejection
//   - Multiple entry function error reporting
func detectEntryFunction(pyFile string) (string, error) {
	// Find the python-sdk directory so we can set PYTHONPATH.
	// The SDK lives at <binary>/../python-sdk/ or CWD/python-sdk/.
	sdkDir := findPythonSDKDir()

	cmd := exec.Command("python3", "-m", "cleat_sdk.vet", "--detect-entry", pyFile)
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if sdkDir != "" {
		cmd.Env = append(os.Environ(), "PYTHONPATH="+sdkDir)
	}

	out, err := cmd.Output()
	if err != nil {
		stderr := strings.TrimSpace(stderrBuf.String())
		// If the Python vet module is not installed, fall back to simple
		// string scanning so the build still works without the SDK.
		if strings.Contains(stderr, "No module named") || strings.Contains(stderr, "ModuleNotFoundError") || errors.Is(err, exec.ErrNotFound) {
			return detectEntryFunctionFallback(pyFile)
		}
		if stderr != "" {
			return "", fmt.Errorf("in %s: %s", pyFile, stderr)
		}
		return "", fmt.Errorf("Python file analysis failed for %s: %v. Check that the file is valid Python.", pyFile, err)
	}

	name := strings.TrimSpace(string(out))
	if name == "" {
		return "", fmt.Errorf("no @cleat_entry decorated function found in %s", pyFile)
	}

	return name, nil
}

// detectEntryFunctionFallback scans a .py file for a @cleat_entry decorated
// function using simple string scanning. Used when the Python SDK vet module
// is not available.
func detectEntryFunctionFallback(pyFile string) (string, error) {
	data, err := os.ReadFile(pyFile)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", pyFile, err)
	}

	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Skip commented-out decorators.
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "@cleat_entry") {
			for j := i + 1; j < len(lines); j++ {
				next := strings.TrimSpace(lines[j])
				if next == "" || strings.HasPrefix(next, "#") {
					continue
				}
				// Skip continuation lines (decorator args spanning multiple lines).
				if strings.HasPrefix(next, "(") || strings.HasPrefix(next, "\"") || strings.HasPrefix(next, "'") {
					continue
				}
				if strings.HasPrefix(next, "def ") {
					defPart := strings.TrimPrefix(next, "def ")
					parenIdx := strings.Index(defPart, "(")
					if parenIdx > 0 {
						return defPart[:parenIdx], nil
					}
					return "", fmt.Errorf("malformed function definition at line %d: %s", j+1, next)
				}
				if strings.HasPrefix(next, "async def ") {
					defPart := strings.TrimPrefix(next, "async def ")
					parenIdx := strings.Index(defPart, "(")
					name := defPart
					if parenIdx > 0 {
						name = defPart[:parenIdx]
					}
					return "", fmt.Errorf("'%s' in %s is an async function (line %d). Async functions cannot be compiled to WASM. Use cleat's synchronous durable execution model instead.", name, pyFile, j+1)
				}
				// Not a function definition — keep looking past decorator args.
				if !strings.HasPrefix(next, "@") {
					break
				}
			}
		}
	}

	return "", fmt.Errorf("no @cleat_entry decorated function found in %s", pyFile)
}

// findPythonSDKDir locates the python-sdk directory for invoking Python
// analysis tools.  Returns empty string if not found (caller will rely
// on PYTHONPATH or system-installed cleat_sdk package).
func findPythonSDKDir() string {
	// Try relative to the running binary.
	execPath, err := os.Executable()
	if err == nil {
		execDir := filepath.Dir(execPath)
		// Check <bindir>/python-sdk (same-level) and <bindir>/../python-sdk (parent).
		candidates := []string{
			filepath.Join(execDir, "python-sdk"),
			filepath.Join(execDir, "..", "python-sdk"),
		}
		for _, c := range candidates {
			if info, statErr := os.Stat(c); statErr == nil && info.IsDir() {
				return c
			}
		}
	}
	// Fall back to CWD/python-sdk.
	if cwd, err := os.Getwd(); err == nil {
		candidate := filepath.Join(cwd, "python-sdk")
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

// ─────────────────────────────────────────────────────────────
// cleat#4545: the Python source digest
//
// componentize-py is not byte-reproducible -- five builds of unchanged source
// gave five distinct SHA-256s in the cleat#4545 measurement --
// so "did the source change?" cannot be asked of the artifact's bytes. The digest
// below asks it of the inputs instead, and `cleat deploy` treats a redeploy onto a
// version with open runs whose bytes differ but whose digest matches as a no-op
// (engine/workflow_def_replacement.go).
//
// WHAT IT COVERS, and what it does not (stated in docs/reference/cli.md too):
// every *.py under the import root (the entry file's directory in file mode),
// recursively, by content; the entry file's base name (root-relative path in
// package mode) and the entry function; the cleat SDK version of the SDK root
// the BUILD resolved; the Python version; the componentize-py version; and the
// target runtime (--runtime: "" and "wasmtime" name the same component, "wazero"
// names a decomposed core module, so the two shapes get different digests). It
// does NOT cover installed pip dependencies, a module imported from outside the
// import root, a symlinked subdirectory inside the import root (the walk
// reads regular files only), the SDK's own source or the WIT beyond their version
// strings, or a modified SDK checkout whose version was not bumped. A change in
// any of those can therefore produce the same digest. The arm it feeds only ever
// replaces a REFUSAL, so it can never silently drop an ordinary redeploy.
// ─────────────────────────────────────────────────────────────

// pythonSourceDigestVersion is the first line of the hashed text, so a future
// change to the format can never compare a new digest against an old one.
const pythonSourceDigestVersion = "cleat-python-source-v1"

// pythonToolchain is the three version strings the digest binds besides the source.
type pythonToolchain struct {
	SDK            string // cleat-sdk version
	Python         string // the interpreter that runs build_wasm.py
	ComponentizePy string // componentize-py version
}

// pythonDigestRuntime canonicalises --runtime to the artifact KIND it selects.
// build_wasm.py treats "" and "wasmtime" identically (the component), so a build
// that spells the default out and one that omits it must not produce different
// digests, because their bytes are the same kind; "wazero" decomposes to a core
// module and must differ. Any other value is passed through unchanged, so an
// unknown runtime cannot silently share a digest with a known one.
func pythonDigestRuntime(runtime string) string {
	switch runtime {
	case "", "wasmtime":
		return "wasmtime"
	default:
		return runtime
	}
}

// pythonSourceDigestText is the canonical text pythonSourceDigest hashes. Pure: files
// is a map so the canonicalisation is testable without a filesystem.
//
// The file line length-prefixes the path (`file\t<len>\t<path>\t<sha>`) so a path
// containing a tab or a newline cannot make one line ambiguous with another. The
// version fields are trimmed single-line tool output; on the entry line the
// function name is a Python identifier and so contains no colon or tab, which
// makes its last colon an unambiguous separator from the base name. The path is
// the one field that can freely contain the separators, so it is framed. v1 has
// never shipped, which is why the format can still be tightened.
func pythonSourceDigestText(entryBase, funcName, runtime string, tc pythonToolchain, files map[string][]byte) string {
	var b strings.Builder
	b.WriteString(pythonSourceDigestVersion)
	b.WriteByte('\n')
	fmt.Fprintf(&b, "sdk=%s\n", tc.SDK)
	fmt.Fprintf(&b, "python=%s\n", tc.Python)
	fmt.Fprintf(&b, "componentize-py=%s\n", tc.ComponentizePy)
	fmt.Fprintf(&b, "runtime=%s\n", pythonDigestRuntime(runtime))
	fmt.Fprintf(&b, "entry=%s:%s\n", entryBase, funcName)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		sum := sha256.Sum256(files[p])
		fmt.Fprintf(&b, "file\t%d\t%s\t%x\n", len(p), p, sum)
	}
	return b.String()
}

// pythonSourceDigest is pythonSourceDigestText's sha256, lowercase hex.
func pythonSourceDigest(entryBase, funcName, runtime string, tc pythonToolchain, files map[string][]byte) string {
	sum := sha256.Sum256([]byte(pythonSourceDigestText(entryBase, funcName, runtime, tc, files)))
	return fmt.Sprintf("%x", sum)
}

// pythonSourceFiles reads every *.py under dir, recursively. The root is
// symlink-resolved and returned, because the keys are relative to it: the same tree
// reached through a symlink then yields the same keys and the same digest.
//
// Skipped: a directory named __pycache__, venv or node_modules, any dot-prefixed
// entry, and anything that is not a regular file. Entries INSIDE the walk are not
// followed when they are symlinks (WalkDir does not follow them), which also makes
// a cycle impossible.
//
// An empty set is an ERROR, not an empty map: a digest over no files would make two
// different sources compare equal, which is the one failure mode that silently keeps
// old code running.
func pythonSourceFiles(dir string) (files map[string][]byte, root string, err error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "", fmt.Errorf("resolving %s: %w", dir, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, "", fmt.Errorf("reading %s: %w", resolved, err)
	}
	if !info.IsDir() {
		return nil, "", fmt.Errorf("%s is not a directory", resolved)
	}

	files = make(map[string][]byte)
	err = filepath.WalkDir(resolved, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if path != resolved {
			if strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				switch name {
				case "__pycache__", "venv", "node_modules":
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			return nil
		}
		// A symlink inside the walk reports IsDir()==false and is not a regular
		// file: skipped rather than followed, so the scan cannot loop and cannot
		// read outside the tree.
		if !d.Type().IsRegular() {
			return nil
		}
		if filepath.Ext(name) != ".py" {
			return nil
		}
		rel, rerr := filepath.Rel(resolved, path)
		if rerr != nil {
			return rerr
		}
		content, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		files[filepath.ToSlash(rel)] = content
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("scanning %s: %w", resolved, err)
	}
	if len(files) == 0 {
		return nil, "", fmt.Errorf("no *.py files under %s, so there is nothing to digest", resolved)
	}
	return files, resolved, nil
}

// pythonSDKVersionFromPyproject parses the `version = "..."` line out of a
// pyproject.toml. Pure, so it can be tested against the checked-in
// python-sdk/pyproject.toml with no shell-out and no toolchain. Anchored at the start
// of a line so `required-version` in [tool.ruff] is not mistaken for it.
func pythonSDKVersionFromPyproject(toml []byte) (string, error) {
	for _, line := range strings.Split(string(toml), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "version") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "version"))
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "="))
		if len(rest) >= 2 && (rest[0] == '"' || rest[0] == '\'') {
			quote := rest[0]
			if end := strings.IndexByte(rest[1:], quote); end >= 0 {
				v := rest[1 : 1+end]
				if v != "" {
					return v, nil
				}
			}
		}
	}
	return "", errors.New("pyproject.toml has no `version = \"...\"` line")
}

// pythonVersionFrom parses `python3 --version`. An unrecognised string is an error,
// not an empty version: a digest with a missing component could make two different
// toolchains compare equal.
func pythonVersionFrom(out string) (string, error) {
	fields := strings.Fields(out)
	if len(fields) >= 2 && fields[0] == "Python" {
		return fields[1], nil
	}
	return "", fmt.Errorf("cannot read a Python version from %q", strings.TrimSpace(out))
}

// componentizePyVersionFrom parses `componentize-py --version`. The script reads the
// same line with `\s*componentize-py\s+(\S+)` (python-sdk/scripts/build_wasm.py).
func componentizePyVersionFrom(out string) (string, error) {
	fields := strings.Fields(out)
	if len(fields) >= 2 && fields[0] == "componentize-py" {
		return fields[1], nil
	}
	return "", fmt.Errorf("cannot read a componentize-py version from %q", strings.TrimSpace(out))
}

// execPythonToolchain reads the SDK version, the Python version and the
// componentize-py version. Any of the three failing is an error: stamp nothing.
//
// sdkDir is the root the BUILD resolved -- wasm.PythonSDKBuildRoot() -- never
// findPythonSDKDir's answer, which is a different lookup (why: see
// PythonSDKBuildRoot). "" means "the build uses the installed package", the only
// case in which the distribution is authoritative.
//
// A checkout whose pyproject.toml is unreadable does NOT fall back to the installed
// distribution: the build uses the checkout, so the installed version would describe
// a different SDK.
func execPythonToolchain(sdkDir string) (pythonToolchain, error) {
	var tc pythonToolchain

	if sdkDir != "" {
		toml, err := os.ReadFile(filepath.Join(sdkDir, "pyproject.toml"))
		if err != nil {
			return tc, fmt.Errorf("reading the SDK version from %s: %w", filepath.Join(sdkDir, "pyproject.toml"), err)
		}
		v, err := pythonSDKVersionFromPyproject(toml)
		if err != nil {
			return tc, fmt.Errorf("reading the SDK version from %s: %w", filepath.Join(sdkDir, "pyproject.toml"), err)
		}
		tc.SDK = v
	} else {
		out, err := exec.Command("python3", "-c",
			`import importlib.metadata as m; print(m.version("cleat-sdk"))`).Output()
		if err != nil {
			return tc, fmt.Errorf("reading the installed cleat-sdk version: %w", err)
		}
		v := strings.TrimSpace(string(out))
		if v == "" {
			return tc, errors.New("reading the installed cleat-sdk version: empty output")
		}
		tc.SDK = v
	}

	out, err := exec.Command("python3", "--version").CombinedOutput()
	if err != nil {
		return tc, fmt.Errorf("reading the Python version: %w", err)
	}
	if tc.Python, err = pythonVersionFrom(string(out)); err != nil {
		return tc, err
	}

	out, err = exec.Command("componentize-py", "--version").CombinedOutput()
	if err != nil {
		return tc, fmt.Errorf("reading the componentize-py version: %w", err)
	}
	if tc.ComponentizePy, err = componentizePyVersionFrom(string(out)); err != nil {
		return tc, err
	}

	return tc, nil
}

// pythonToolchainLookup is the seam runBuildPython's digest uses. A var so a test
// can drive the WHOLE build-side computation -- the pyproject parse, the file scan,
// the entry-present check and the assembly -- with no componentize-py installed and
// no child process. Production value: execPythonToolchain.
var pythonToolchainLookup = execPythonToolchain

// pythonBuildDigest computes exactly what runBuildPython stamps. runtime is the
// build's own --runtime value, because it selects the artifact's module kind
// (component vs decomposed core module) and is therefore a build input the digest
// must bind.
//
// ON EVERY ERROR IT RETURNS ("", err) -- never a partial digest with a non-nil
// error -- because the call site stamps on the digest STRING, and a future edit that
// kept the error and returned what it had scanned would be stamped by it. A digest
// that omits its own entry file would measure nothing.
func pythonBuildDigest(pyFile, funcName, runtime, sdkDir, sourceRoot string) (string, error) {
	abs, err := filepath.Abs(pyFile)
	if err != nil {
		return "", fmt.Errorf("resolving the entry file %s: %w", pyFile, err)
	}
	entry, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolving the entry file %s: %w", pyFile, err)
	}

	scanDir := sourceRoot
	if scanDir == "" {
		scanDir = filepath.Dir(entry)
	}
	files, root, err := pythonSourceFiles(scanDir)
	if err != nil {
		return "", err
	}
	// The entry file must be one of the scanned files. A symlinked entry file, or
	// one outside the directory its own symlink resolves into, otherwise produces a
	// digest that omits the workflow's own source.
	rel, err := filepath.Rel(root, entry)
	if err != nil {
		return "", fmt.Errorf("locating the entry file %s under %s: %w", entry, root, err)
	}
	rel = filepath.ToSlash(rel)
	if _, ok := files[rel]; !ok {
		return "", fmt.Errorf("the entry file %s (%s) is not among the scanned files under %s, so the digest would omit the workflow's own source", pyFile, rel, root)
	}

	tc, err := pythonToolchainLookup(sdkDir)
	if err != nil {
		return "", err
	}

	// The base name the USER gave, not the resolved target's: build_wasm.py names the
	// component from Path(entry_file).stem, which is the argument it was handed, and it
	// resolves only the directory (entry_dir). A symlinked entry file therefore still
	// records the name it was invoked under.
	entryName := filepath.Base(abs)
	if sourceRoot != "" {
		entryName = rel
	}
	return pythonSourceDigest(entryName, funcName, runtime, tc, files), nil
}

// stampPythonSourceDigest sets cleat.metadata's source_digest and leaves every other
// key as built. SetMetadataField, never a ReadMetadata->WriteMetadata round-trip:
// the latter drops sdk_version, sdk_language and created_at, which stamp_metadata.py
// wrote and wasm.Metadata does not model.
func stampPythonSourceDigest(component []byte, digest string) ([]byte, error) {
	raw, err := json.Marshal(digest)
	if err != nil {
		return nil, err
	}
	return wasm.SetMetadataField(component, "source_digest", raw)
}
