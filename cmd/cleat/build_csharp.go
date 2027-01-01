package main

// `cleat build --target csharp`: compile a C# workflow project to a Component Model component and stamp it (cleat#4080, C# PR 2).
//
// C# is a TIER-2 language (tiers.yaml, entry sdk-csharp): this target builds it, on a PRERELEASE toolchain, and tiers.yaml says what is
// claimed and what is not. The build runs in a digest-pinned Linux .NET SDK container (native arm64 on an arm64 host,
// amd64 elsewhere; the compiler only runs on Linux): packages/cleat-csharp/build.sh does that, from the lock in packages/cleat-csharp/toolchain.env
// and toolchain.packages.tsv. This file finds the toolchain, runs the script, and does the one step that must not be skippable:
// the cleat.metadata stamp. A C# component that carries no stamp is detected as Python and routed as a Python guest (measured in the
// cleat#4077 spike), so a build that cannot stamp fails and writes nothing, instead of emitting an artifact that runs as the wrong
// language.
//
// Exit statuses, the same three the TypeScript build keeps:
//
//	0  built and stamped
//	1  a finding: the project was refused (it does not build, it names no entry points, or an argument was malformed)
//	2  UNMEASURED: the toolchain, docker, the network or a pin failed, so nothing was learned about the project
//
// The logic is in csharpBuild, which returns the exit code and writes to a writer, so it is tested without docker.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/jsonschema"
	"github.com/cleat-team/cleat/wasm"
)

// csharpToolchainSubdir is where the build chain lives in a checkout.
var csharpToolchainSubdir = filepath.Join("packages", "cleat-csharp")

// csharpEntryPointsFile is what build.sh copies out of the project: the names the SDK's generator wrote to obj/cleat-entry-points.txt
// (WS-cleat3's contract, cleat#4080): UTF-8 without a BOM, LF line endings, one name per line, no blank lines, a final newline.
const csharpEntryPointsFile = "entry-points.txt"

// csharpEntrySchemasFile is the params schema of every entry, which the SDK's generator writes beside the entry-point list (cleat#5320) and
// build.sh copies out when it exists. It is OPTIONAL: a build without it, or with one this file refuses, writes no <wasm>.schema.json and the
// entries start untyped, which is how a C# build behaved before the schemas existed.
const csharpEntrySchemasFile = "entry-schemas.json"

// The limits the worker's deploy applies to a stored schema document (cmd/cleat-worker/definition_upload_fields.go: maxStoredJSONDepth,
// mysqlMaxKeyBytes, maxStoredSchemaBytes). A sidecar over one is refused HERE, so the build says why and the module stays deployable; at
// deploy time the same document would fail the whole upload.
const (
	csharpSchemaMaxDepth    = 100
	csharpSchemaMaxKeyBytes = 65535
	csharpSchemaMaxBytes    = 16 << 20
)

// readCSharpEntrySchemas validates the generator's schema file against the entry list the stamp will carry, and returns the canonical text of
// <wasm>.schema.json: {name: {"params": ..., "result": {}}} with the entry names as keys, sorted, indented, ending in a newline, and no
// exposure key (a C# entry declares none). It returns nil and the reason when the file must not be shipped: absent, unreadable, not UTF-8,
// carrying a NUL or a surrogate escape the stores refuse, not the shape below, naming other entries than the stamp, a params that is not a
// JSON Schema object, a result that is not {}, or deeper, wider or larger than the deploy accepts. A violation of the schema by the empty
// instance is normal and is not a reason; an error from the validator is (the worker could not read it either).
func readCSharpEntrySchemas(path string, entries []string) (out []byte, why string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "the build wrote no entry-point schemas"
		}
		return nil, fmt.Sprintf("could not read the entry-point schemas: %v", err)
	}
	if !utf8.Valid(raw) {
		return nil, "the entry-point schemas are not valid UTF-8"
	}
	if why := csharpSchemaEscapes(raw); why != "" {
		return nil, "the entry-point schemas " + why
	}
	var doc map[string]struct {
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Sprintf("the entry-point schemas are not the {name: {params, result}} document: %v", err)
	}
	if dec.More() {
		return nil, "the entry-point schemas hold more than one JSON document"
	}
	want := map[string]bool{}
	for _, e := range entries {
		want[e] = true
	}
	var extra, missing []string
	for k := range doc {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	for _, e := range entries {
		if _, ok := doc[e]; !ok {
			missing = append(missing, e)
		}
	}
	if len(extra) > 0 || len(missing) > 0 {
		sort.Strings(extra)
		return nil, fmt.Sprintf("the entry-point schemas' keys do not equal the entry points (not in the list: %q, without a schema: %q)", extra, missing)
	}
	schemas := make(map[string]engine.EntryPointSchema, len(doc))
	for name, e := range doc {
		if p := bytes.TrimSpace(e.Params); len(p) == 0 || p[0] != '{' {
			return nil, fmt.Sprintf("the params schema of %q is not a JSON object", name)
		}
		if _, err := jsonschema.Validate(e.Params, json.RawMessage(`{}`)); err != nil {
			return nil, fmt.Sprintf("the params schema of %q cannot be read by the worker: %v", name, err)
		}
		var compact bytes.Buffer
		if json.Compact(&compact, e.Result) != nil || compact.String() != "{}" {
			return nil, fmt.Sprintf("the result schema of %q is not {}", name)
		}
		schemas[name] = engine.EntryPointSchema{Params: e.Params, Result: json.RawMessage(`{}`)}
	}
	canon, err := json.Marshal(schemas)
	if err != nil {
		return nil, fmt.Sprintf("could not re-encode the entry-point schemas: %v", err)
	}
	if why := csharpSchemaShape(canon); why != "" {
		return nil, "the entry-point schemas " + why
	}
	out, err = json.MarshalIndent(schemas, "", "  ")
	if err != nil {
		return nil, fmt.Sprintf("could not re-encode the entry-point schemas: %v", err)
	}
	return append(out, '\n'), ""
}

// csharpSchemaEscapes finds what the stores refuse in JSON TEXT: a \u0000 escape or a surrogate escape (none of the stores keeps either
// faithfully). It walks string contents tracking the backslash, so `\\u0000` (an escaped backslash then the letters) is not one.
func csharpSchemaEscapes(b []byte) string {
	in := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !in {
			in = c == '"'
			continue
		}
		switch c {
		case '"':
			in = false
		case '\\':
			i++
			if i >= len(b) || b[i] != 'u' {
				continue
			}
			if i+4 >= len(b) {
				return "end inside a \\u escape"
			}
			r, err := strconv.ParseUint(string(b[i+1:i+5]), 16, 16)
			if err != nil {
				return "have a malformed \\u escape"
			}
			i += 4
			if r == 0 {
				return "contain a NUL (\\u0000), which the stores refuse"
			}
			if r >= 0xD800 && r <= 0xDFFF {
				return fmt.Sprintf("contain a surrogate escape (\\u%04X), which the stores refuse", r)
			}
		}
	}
	return ""
}

// csharpSchemaShape walks the canonical text as tokens, so brackets inside strings are text, and reports a depth, key or size over what the
// deploy accepts.
func csharpSchemaShape(b []byte) string {
	if len(b) > csharpSchemaMaxBytes {
		return fmt.Sprintf("are %d bytes; the deploy accepts %d", len(b), csharpSchemaMaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var open []bool // true for an object
	wantKey := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return ""
		}
		if err != nil {
			return fmt.Sprintf("are not JSON the store can read: %v", err)
		}
		if k, ok := tok.(string); ok && wantKey {
			if len(k) > csharpSchemaMaxKeyBytes || strings.ContainsRune(k, 0) {
				return "have an object key the store cannot hold (over 65535 bytes, or holding NUL)"
			}
			wantKey = false
			continue
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				if open = append(open, d == '{'); len(open) > csharpSchemaMaxDepth {
					return fmt.Sprintf("nest %d deep; the deploy accepts %d", len(open), csharpSchemaMaxDepth)
				}
				wantKey = d == '{'
				continue
			}
			open = open[:len(open)-1]
		}
		wantKey = len(open) > 0 && open[len(open)-1]
	}
}

// parseCSharpEntryPoints reads the entry-point list strictly. It REFUSES what the contract forbids rather than tolerating it: a BOM
// would turn the first name into "U+FEFF Hello", a stamp that names an entry nothing can call, with no error anywhere; a CRLF would do
// the same to every name. Names are returned in file order and all of them are kept (the file may hold several; Python stamps one).
func parseCSharpEntryPoints(b []byte) ([]string, error) {
	if len(b) == 0 {
		return nil, errors.New("the entry-point list is empty: the project declares no [CleatEntry] method")
	}
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return nil, errors.New("the entry-point list starts with a UTF-8 byte-order mark; the contract is UTF-8 without a BOM (a BOM would make the first name unreachable)")
	}
	if b[len(b)-1] != '\n' {
		return nil, errors.New("the entry-point list does not end with a newline; it may be truncated")
	}
	var names []string
	seen := map[string]bool{}
	for i, line := range strings.Split(string(b[:len(b)-1]), "\n") {
		if line == "" {
			return nil, fmt.Errorf("the entry-point list has an empty line at line %d (the contract has none)", i+1)
		}
		if strings.ContainsRune(line, '\r') {
			return nil, fmt.Errorf("the entry-point list has a carriage return at line %d; the contract is LF line endings", i+1)
		}
		for _, r := range line {
			if unicode.IsSpace(r) || r == ',' || unicode.IsControl(r) || r == 0xFEFF {
				return nil, fmt.Errorf("entry name %q (line %d) contains whitespace, a comma or a control character", line, i+1)
			}
		}
		if seen[line] {
			return nil, fmt.Errorf("entry name %q appears twice", line)
		}
		seen[line] = true
		names = append(names, line)
	}
	return names, nil
}

// findCSharpToolchain locates packages/cleat-csharp: $CLEAT_CSHARP_DIR, else the nearest ancestor of the working directory or of this
// executable that holds packages/cleat-csharp/build.sh.
func findCSharpToolchain() (string, error) {
	if d := os.Getenv("CLEAT_CSHARP_DIR"); d != "" {
		if _, err := os.Stat(filepath.Join(d, "build.sh")); err != nil {
			return "", fmt.Errorf("CLEAT_CSHARP_DIR=%s has no build.sh", d)
		}
		return d, nil
	}
	var starts []string
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, s := range starts {
		for d := s; ; d = filepath.Dir(d) {
			if _, err := os.Stat(filepath.Join(d, csharpToolchainSubdir, "build.sh")); err == nil {
				return filepath.Join(d, csharpToolchainSubdir), nil
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	return "", fmt.Errorf("cannot find %s/build.sh from the working directory or the cleat executable (set CLEAT_CSHARP_DIR to it)", csharpToolchainSubdir)
}

// csharpProject resolves the build argument to a project directory: a directory holding exactly one .csproj, or a path to a .csproj.
func csharpProject(spec string) (dir string, err error) {
	abs, err := filepath.Abs(spec)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		if !strings.HasSuffix(abs, ".csproj") {
			return "", fmt.Errorf("%s is not a directory or a .csproj file", spec)
		}
		return filepath.Dir(abs), nil
	}
	m, _ := filepath.Glob(filepath.Join(abs, "*.csproj"))
	if len(m) != 1 {
		return "", fmt.Errorf("%s must hold exactly one .csproj, found %d", spec, len(m))
	}
	return abs, nil
}

// csharpMountRoot is the directory mounted into the container: the nearest ancestor of the project that is a git checkout (a project
// refers to the WIT file and the SDK sources by relative path, which sit elsewhere in the repository), else the project directory.
func csharpMountRoot(projectDir string) string {
	for d := projectDir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return projectDir
		}
	}
}

// csharpBuild runs the build and returns the exit code: 0, 1 (the project was refused) or 2 (UNMEASURED). Any status build.sh ends with
// that is not 0, 1 or 2, and a signal, mean it did not run to the end, so they are 2 as well.
func csharpBuild(spec, outDir string, workflowVersion int, stderr io.Writer) int {
	if spec == "" {
		fmt.Fprintf(stderr, "Error: --target csharp wants a project: cleat build --target csharp <dir-or-.csproj>\n")
		return 1
	}
	projectDir, err := csharpProject(spec)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	// Determinism gate (cleat#4080, PR 6). Placed AFTER the project is found and BEFORE the toolchain is looked for, like the Java and Rust
	// gates, because runVetCSharp is pure Go and needs no toolchain: a project that reaches something a component cannot run or cannot
	// replay is refused on a machine that could not have built it, and without a container start. Its three statuses are this build's:
	// 1 a finding, 2 UNMEASURED (the vet could not read the project), and neither writes an artifact.
	if code := runVetCSharp(projectDir, false, stderr, stderr); code != 0 {
		if code == 1 {
			fmt.Fprintf(stderr, "\nError: determinism check failed for %s -- no artifact was emitted.\n", spec)
			fmt.Fprintf(stderr, "Fix the errors above, or run 'cleat vet --lang csharp %s' to see them again.\n", spec)
		} else {
			fmt.Fprintf(stderr, "\nNo artifact was emitted: the determinism check could not run (this is a failure of the check, not a finding about %s).\n", spec)
		}
		return code
	}
	dir, err := findCSharpToolchain()
	if err != nil {
		fmt.Fprintf(stderr, "UNMEASURED: %v.\nThis is a failure of the environment, not a finding about %s.\n", err, spec)
		return 2
	}
	root := csharpMountRoot(projectDir)
	rel, err := filepath.Rel(root, projectDir)
	if err != nil || strings.HasPrefix(rel, "..") {
		fmt.Fprintf(stderr, "Error: the project %s is not under its mount root %s\n", projectDir, root)
		return 1
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	// The build writes into a staging directory, and nothing reaches outDir unless every step succeeded: a failed build must not
	// leave an artifact behind that an earlier build's stamp or a missing stamp would make misleading.
	stage, err := os.MkdirTemp("", "cleat-csharp-build-")
	if err != nil {
		fmt.Fprintf(stderr, "UNMEASURED: cannot create a staging directory: %v\n", err)
		return 2
	}
	defer os.RemoveAll(stage)

	fmt.Fprintf(stderr, "  C# is a tier-2 target on a prerelease toolchain (see tiers.yaml for what is claimed).\n")
	fmt.Fprintf(stderr, "  Building %s in the pinned .NET SDK container (needs docker; the first build downloads the toolchain)...\n", spec)
	cmd := exec.Command("bash", filepath.Join(dir, "build.sh"), root, rel, stage) //nolint:gosec // G204: fixed interpreter, arguments passed as an array, no shell; the variable parts are the toolchain directory found by walking up (or $CLEAT_CSHARP_DIR), the project path the developer just typed, and a temp directory.
	cmd.Stdout, cmd.Stderr = stderr, stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if code := ee.ExitCode(); code == 1 || code == 2 {
				fmt.Fprintf(stderr, "\nError: the C# build failed (exit %d); no artifact was emitted.\n", code)
				return code
			}
			fmt.Fprintf(stderr, "\nUNMEASURED: the C# build did not run to the end (%v); no artifact was emitted.\n"+
				"  (this is a failure of the setup, not a finding about the project)\n", ee)
			return 2
		}
		fmt.Fprintf(stderr, "UNMEASURED: could not run the C# build: %v\n", err)
		return 2
	}

	wasms, _ := filepath.Glob(filepath.Join(stage, "*.wasm"))
	if len(wasms) != 1 {
		fmt.Fprintf(stderr, "UNMEASURED: the build reported success but produced %d .wasm files, want exactly 1; no artifact was emitted.\n", len(wasms))
		return 2
	}
	component, err := os.ReadFile(wasms[0])
	if err != nil {
		fmt.Fprintf(stderr, "UNMEASURED: %v\n", err)
		return 2
	}
	list, err := os.ReadFile(filepath.Join(stage, csharpEntryPointsFile))
	if err != nil {
		fmt.Fprintf(stderr, "Error: the build wrote no entry-point list: %v\n", err)
		return 1
	}
	entries, err := parseCSharpEntryPoints(list)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	// The optional start-input schema (cleat#5320), judged BEFORE anything is written so a refusal can only mean "untyped", never a half-write.
	schemaDoc, schemaWhy := readCSharpEntrySchemas(filepath.Join(stage, csharpEntrySchemasFile), entries)

	// The mandatory stamp. Unlike the Rust and Java builds, a failure here is NOT tolerated: see this file's header.
	name := strings.TrimSuffix(filepath.Base(wasms[0]), ".wasm")
	scan, scanErr := scanCSharpPluginDeps(projectDir)
	if scanErr != nil {
		fmt.Fprintf(stderr, "UNMEASURED: could not read the project's sources for plugin calls: %v\n"+
			"  This is a failure of the scan, not a finding about the project; nothing was written.\n", scanErr)
		return 2
	}
	stamped, err := wasm.WriteMetadata(component, nonGoMetadataWithScan(component, "csharp", name, workflowVersion, entries, scan))
	if err != nil {
		fmt.Fprintf(stderr, "UNMEASURED: could not stamp cleat.metadata on the component: %v\n"+
			"  An unstamped C# component runs as a Python guest, so nothing was written.\n", err)
		return 2
	}
	// Read it back the way the engine will, rather than trust the write.
	if got := wasm.DetectLanguage(stamped); got != "csharp" {
		fmt.Fprintf(stderr, "UNMEASURED: the stamped component is detected as %q, not \"csharp\"; nothing was written.\n", got)
		return 2
	}
	meta, err := wasm.ReadMetadata(stamped)
	if err != nil || strings.Join(meta.EntryPoints, "\n") != strings.Join(entries, "\n") {
		fmt.Fprintf(stderr, "UNMEASURED: the stamp does not read back with the entry points that were written (%v); nothing was written.\n", err)
		return 2
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	dst := filepath.Join(absOut, name+".wasm")
	if err := os.WriteFile(dst, stamped, 0o644); err != nil {
		fmt.Fprintf(stderr, "Error: writing %s: %v\n", dst, err)
		return 1
	}
	fmt.Fprintf(stderr, "  Wrote %s (%s), entry points: %s\n", dst, formatSize(int64(len(stamped))), strings.Join(entries, ", "))
	// A schema from an earlier build must not outlive the module it described: remove it first, then write this one's, if there is one.
	sidecar := dst + ".schema.json"
	if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "  Warning: could not remove the old %s: %v; entries may be validated against an earlier build's schema\n", sidecar, err)
	}
	if schemaDoc == nil {
		fmt.Fprintf(stderr, "  Warning: %s; building without a schema (entries start untyped)\n", schemaWhy)
	} else if err := os.WriteFile(sidecar, schemaDoc, 0o644); err != nil {
		os.Remove(sidecar)
		fmt.Fprintf(stderr, "  Warning: writing %s: %v; building without a schema (entries start untyped)\n", sidecar, err)
	} else {
		fmt.Fprintf(stderr, "  Wrote %s\n", sidecar)
	}
	return 0
}

func runBuildCSharp(spec, outDir string, workflowVersion int) {
	os.Exit(csharpBuild(spec, outDir, workflowVersion, os.Stderr))
}
