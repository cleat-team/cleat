package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4545. The digest is what makes a Python rebuild of unchanged source a no-op
// instead of a 409, so these tests pin its canonicalisation, its scan and its stamp.
// None of them needs componentize-py or a database.

func digestFixtureToolchain() pythonToolchain {
	return pythonToolchain{SDK: "0.6.1", Python: "3.12.15", ComponentizePy: "0.25.1"}
}

func TestPythonSourceDigestTextIsCanonical(t *testing.T) {
	tc := digestFixtureToolchain()
	one := map[string][]byte{"hello_workflow.py": []byte("print('hi')\n"), "pkg/mod.py": []byte("x = 1\n")}
	// A second map with the same contents: Go map iteration order is unspecified, so
	// equal TEXT for two maps is the proof that the canonicalisation sorts.
	two := map[string][]byte{"pkg/mod.py": []byte("x = 1\n"), "hello_workflow.py": []byte("print('hi')\n")}

	a := pythonSourceDigestText("hello_workflow.py", "hello", "", tc, one)
	b := pythonSourceDigestText("hello_workflow.py", "hello", "", tc, two)
	if a != b {
		t.Fatalf("the canonical text depends on map order:\n%q\n%q", a, b)
	}
	if !strings.HasPrefix(a, pythonSourceDigestVersion+"\n") {
		t.Errorf("the canonical text does not start with %q: %q", pythonSourceDigestVersion, a)
	}

	changed := map[string][]byte{"hello_workflow.py": []byte("print('bye')\n"), "pkg/mod.py": []byte("x = 1\n")}
	if got := pythonSourceDigest("hello_workflow.py", "hello", "", tc, changed); got == pythonSourceDigest("hello_workflow.py", "hello", "", tc, one) {
		t.Error("a changed file byte did not change the digest")
	}
	for _, c := range []struct {
		name string
		tc   pythonToolchain
	}{
		{"sdk", pythonToolchain{SDK: "0.6.2", Python: tc.Python, ComponentizePy: tc.ComponentizePy}},
		{"python", pythonToolchain{SDK: tc.SDK, Python: "3.12.16", ComponentizePy: tc.ComponentizePy}},
		{"componentize-py", pythonToolchain{SDK: tc.SDK, Python: tc.Python, ComponentizePy: "0.25.2"}},
	} {
		if got := pythonSourceDigest("hello_workflow.py", "hello", "", c.tc, one); got == pythonSourceDigest("hello_workflow.py", "hello", "", tc, one) {
			t.Errorf("a changed %s version did not change the digest", c.name)
		}
	}
	if got := pythonSourceDigest("hello_workflow.py", "goodbye", "", tc, one); got == pythonSourceDigest("hello_workflow.py", "hello", "", tc, one) {
		t.Error("a changed entry function did not change the digest")
	}

	// The target runtime selects the artifact's module kind, so it is a build input
	// the digest must bind: a --runtime wazero rebuild of unchanged source onto a
	// version deployed as a component must NOT read as "same source".
	if got := pythonSourceDigest("hello_workflow.py", "hello", "wazero", tc, one); got == pythonSourceDigest("hello_workflow.py", "hello", "", tc, one) {
		t.Error("--runtime wazero did not change the digest; a core module and a component would compare equal")
	}
	// "" and "wasmtime" name the same component (build_wasm.py sets the same flags for
	// both), so they must NOT diverge -- an operator who spells out the default must not
	// be told the source changed.
	if got := pythonSourceDigest("hello_workflow.py", "hello", "wasmtime", tc, one); got != pythonSourceDigest("hello_workflow.py", "hello", "", tc, one) {
		t.Error("the default runtime and --runtime wasmtime produced different digests, but they build the same component")
	}
}

// TestPythonSourceDigestPathIsLengthFramed pins the file line's framing: a path that
// contains a tab cannot make one line ambiguous with another. The collision this rules
// out is a path whose own text contains the separator; a length prefix makes the path
// boundary explicit whatever it contains.
func TestPythonSourceDigestPathIsLengthFramed(t *testing.T) {
	tc := digestFixtureToolchain()
	line := func(files map[string][]byte) string {
		for _, l := range strings.Split(pythonSourceDigestText("e.py", "f", "", tc, files), "\n") {
			if strings.HasPrefix(l, "file\t") {
				return l
			}
		}
		t.Fatalf("no file line in the canonical text")
		return ""
	}
	// A path with a tab in it must not be reported as if the tab were the field
	// separator: the length prefix fixes where the path ends.
	withTab := line(map[string][]byte{"a\tb.py": []byte("x")})
	if !strings.Contains(withTab, "\t6\ta\tb.py\t") {
		t.Errorf("the file line does not length-prefix the path: %q", withTab)
	}
}

func TestPythonSourceFilesSkipsCachesAndDotDirs(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	write("main.py", "m\n")
	write("pkg/mod.py", "p\n")
	write("nested/pkg2/z.py", "z\n")
	write("__pycache__/cached.py", "c\n")
	write("venv/lib.py", "v\n")
	write("node_modules/x.py", "n\n")
	write(".hidden/secret.py", "s\n")
	write(".dotfile.py", "d\n")
	write("notes.txt", "t\n")
	// A directory whose name ends in .py must not be read as a file.
	if err := os.MkdirAll(filepath.Join(dir, "dir.py"), 0o755); err != nil {
		t.Fatalf("mkdir dir.py: %v", err)
	}
	// A symlink inside the walk is skipped, not followed.
	if err := os.Symlink(filepath.Join(dir, "main.py"), filepath.Join(dir, "link.py")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	files, root, err := pythonSourceFiles(dir)
	if err != nil {
		t.Fatalf("pythonSourceFiles: %v", err)
	}
	if !filepath.IsAbs(root) {
		t.Errorf("root = %q, want an absolute path (the keys are relative to it)", root)
	}
	got := make([]string, 0, len(files))
	for k := range files {
		got = append(got, k)
		if filepath.IsAbs(k) {
			t.Errorf("key %q is absolute; keys must be relative to the scan root", k)
		}
	}
	sort.Strings(got)
	want := []string{"main.py", "nested/pkg2/z.py", "pkg/mod.py"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scanned files = %v, want %v", got, want)
	}
}

func TestPythonSourceFilesRefusesAnEmptyScan(t *testing.T) {
	files, _, err := pythonSourceFiles(t.TempDir())
	if err == nil {
		t.Fatalf("an empty scan returned %d files and no error; a digest over nothing would make two different sources compare equal", len(files))
	}
	if files != nil {
		t.Errorf("an empty scan returned a non-nil map %v alongside its error", files)
	}
}

func TestPythonSourceFilesFollowsASymlinkedEntryDirectory(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "a.py"), []byte("a = 1\n"), 0o644); err != nil {
		t.Fatalf("write a.py: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	viaLink, linkRoot, err := pythonSourceFiles(link)
	if err != nil {
		t.Fatalf("pythonSourceFiles(link): %v", err)
	}
	viaReal, realRoot, err := pythonSourceFiles(real)
	if err != nil {
		t.Fatalf("pythonSourceFiles(real): %v", err)
	}
	if linkRoot != realRoot {
		t.Errorf("scanning a symlink resolved root %q, want %q", linkRoot, realRoot)
	}
	if len(viaLink) != 1 || len(viaReal) != 1 {
		t.Fatalf("scanned %d and %d files through a symlink and the real path, want 1 and 1", len(viaLink), len(viaReal))
	}
	tc := digestFixtureToolchain()
	if a, b := pythonSourceDigest("a.py", "f", "", tc, viaLink), pythonSourceDigest("a.py", "f", "", tc, viaReal); a != b {
		t.Errorf("the same tree through a symlink gave digest %s and through its real path %s", a, b)
	}
}

func TestPythonSDKVersionFromPyproject(t *testing.T) {
	toml, err := os.ReadFile(filepath.Join("..", "..", "python-sdk", "pyproject.toml"))
	if err != nil {
		t.Fatalf("reading the checked-in python-sdk/pyproject.toml: %v", err)
	}
	got, err := pythonSDKVersionFromPyproject(toml)
	if err != nil {
		t.Fatalf("pythonSDKVersionFromPyproject on the checked-in file: %v", err)
	}
	// Assert the SHAPE and the discrimination, not the digits: a hardcoded version
	// rots at the next release.
	if !strings.Contains(got, ".") {
		t.Errorf("parsed version %q does not look like a version", got)
	}
	if got == ">=0.16,<0.17" || strings.HasPrefix(got, ">=") {
		t.Errorf("parsed %q, which is [tool.ruff]'s required-version, not the project version", got)
	}

	twoTables := []byte("[project]\nname = \"cleat-sdk\"\nversion = \"9.9.9\"\n\n[tool.ruff]\nrequired-version = \">=0.16,<0.17\"\n")
	if v, err := pythonSDKVersionFromPyproject(twoTables); err != nil || v != "9.9.9" {
		t.Errorf("two-table fixture parsed %q (err %v), want 9.9.9", v, err)
	}

	if _, err := pythonSDKVersionFromPyproject([]byte("[project]\nname = \"x\"\n")); err == nil {
		t.Error("a pyproject.toml with no version line did not produce an error")
	}
}

func TestToolchainVersionParsers(t *testing.T) {
	if v, err := pythonVersionFrom("Python 3.12.15\n"); err != nil || v != "3.12.15" {
		t.Errorf("pythonVersionFrom = %q, %v; want 3.12.15", v, err)
	}
	if v, err := componentizePyVersionFrom("componentize-py 0.25.1\n"); err != nil || v != "0.25.1" {
		t.Errorf("componentizePyVersionFrom = %q, %v; want 0.25.1", v, err)
	}
	for _, junk := range []string{"", "command not found", "componentize-py"} {
		if v, err := componentizePyVersionFrom(junk); err == nil {
			t.Errorf("componentizePyVersionFrom(%q) = %q and no error; an unreadable version must be an error, not an empty string", junk, v)
		}
	}
	for _, junk := range []string{"", "3.12.15", "python 3.12"} {
		if v, err := pythonVersionFrom(junk); err == nil {
			t.Errorf("pythonVersionFrom(%q) = %q and no error; an unreadable version must be an error", junk, v)
		}
	}
}

// TestPythonBuildDigestOverTheRealExample drives the whole build-side computation over
// the checked-in example through the seam, so it needs no componentize-py and no child
// process. It reads files through "..", which go test does not cache on, so every
// recorded run passes -count=1.
func TestPythonBuildDigestOverTheRealExample(t *testing.T) {
	orig := pythonToolchainLookup
	t.Cleanup(func() { pythonToolchainLookup = orig })

	const example = "../../examples/python-hello/hello_workflow.py"
	const sdkDir = "../../python-sdk"

	var received string
	pythonToolchainLookup = func(got string) (pythonToolchain, error) {
		received = got
		return digestFixtureToolchain(), nil
	}

	d, err := pythonBuildDigest(example, "hello", "", sdkDir, "")
	if err != nil {
		t.Fatalf("pythonBuildDigest: %v", err)
	}
	if len(d) != 64 {
		t.Fatalf("digest = %q (%d chars), want 64 lowercase hex", d, len(d))
	}
	// The seam's input is part of what is being tested: the call site must pass the
	// root the BUILD resolved, not a second lookup's answer.
	if received != sdkDir {
		t.Errorf("pythonToolchainLookup received sdkDir %q, want %q", received, sdkDir)
	}
	again, err := pythonBuildDigest(example, "hello", "", sdkDir, "")
	if err != nil {
		t.Fatalf("pythonBuildDigest (second call): %v", err)
	}
	if again != d {
		t.Errorf("two calls over unchanged source gave %s and %s", d, again)
	}

	pythonToolchainLookup = func(string) (pythonToolchain, error) {
		return pythonToolchain{SDK: "9.9.9", Python: "3.12.15", ComponentizePy: "0.25.1"}, nil
	}
	other, err := pythonBuildDigest(example, "hello", "", sdkDir, "")
	if err != nil {
		t.Fatalf("pythonBuildDigest with a different SDK: %v", err)
	}
	if other == d {
		t.Error("a different SDK version did not change the digest")
	}

	pythonToolchainLookup = func(string) (pythonToolchain, error) {
		return pythonToolchain{}, errors.New("no componentize-py")
	}
	got, err := pythonBuildDigest(example, "hello", "", sdkDir, "")
	if err == nil {
		t.Fatal("a failing toolchain lookup returned no error")
	}
	if got != "" {
		t.Errorf("a failing toolchain lookup returned digest %q as well as an error; the call site stamps on the string", got)
	}

	// An entry file that is not one of the scanned files would make the digest omit the
	// workflow's own source. A symlink to a .txt file realizes exactly that.
	tmp := t.TempDir()
	txt := filepath.Join(tmp, "real.txt")
	if err := os.WriteFile(txt, []byte("not python\n"), 0o644); err != nil {
		t.Fatalf("write real.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "other.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatalf("write other.py: %v", err)
	}
	entry := filepath.Join(tmp, "entry.py")
	if err := os.Symlink(txt, entry); err != nil {
		t.Fatalf("symlink entry: %v", err)
	}
	pythonToolchainLookup = func(string) (pythonToolchain, error) { return digestFixtureToolchain(), nil }
	if got, err := pythonBuildDigest(entry, "hello", "", sdkDir, ""); err == nil {
		t.Errorf("an entry file that resolves outside the *.py scan returned digest %q and no error", got)
	}
}

// cleatMetadataFields decodes cleat.metadata's JSON payload WITHOUT going through
// wasm.Metadata, so this package can see the keys that struct does not model:
// sdk_version, sdk_language and created_at are exactly the three a stamp must leave
// alone, and wasm.ReadMetadata cannot report them (cleat#4545). Section framing: id,
// LEB128 size, content; a custom section's content is a LEB128 name length, the name,
// then the payload. t.Fatal if the section is absent, so a broken walker fails on the
// unmutated tree instead of reporting "no keys" -- which is what the mutant looks like.
func cleatMetadataFields(t *testing.T, module []byte) map[string]json.RawMessage {
	t.Helper()
	const want = "cleat.metadata"
	offset := 8
	for offset < len(module) {
		id := module[offset]
		offset++
		size, n := readULEB128(t, module[offset:])
		offset += n
		if offset+int(size) > len(module) {
			t.Fatalf("section %d claims %d bytes but only %d remain", id, size, len(module)-offset)
		}
		body := module[offset : offset+int(size)]
		offset += int(size)
		if id != 0 {
			continue
		}
		nameLen, m := readULEB128(t, body)
		if int(nameLen) > len(body)-m {
			t.Fatalf("custom section name length %d exceeds its %d-byte body", nameLen, len(body))
		}
		if string(body[m:m+int(nameLen)]) != want {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body[m+int(nameLen):], &fields); err != nil {
			t.Fatalf("%s payload is not a JSON object: %v", want, err)
		}
		return fields
	}
	t.Fatalf("no %s custom section in the module", want)
	return nil
}

func readULEB128(t *testing.T, b []byte) (uint32, int) {
	t.Helper()
	var result uint32
	var shift uint
	for i := 0; i < len(b); i++ {
		result |= uint32(b[i]&0x7f) << shift
		if b[i]&0x80 == 0 {
			return result, i + 1
		}
		shift += 7
		if shift > 28 {
			t.Fatalf("ULEB128 value does not terminate")
		}
	}
	t.Fatalf("truncated ULEB128 value")
	return 0, 0
}

func TestStampingASourceDigestKeepsEveryOtherKey(t *testing.T) {
	base := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	// WriteMetadata first: SetMetadataField reads the section, so a bare header has
	// nothing to patch.
	a, err := wasm.WriteMetadata(base, &wasm.Metadata{
		WorkflowName: "d", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	originals := map[string]string{
		"sdk_version":  `"0.6.1"`,
		"sdk_language": `"python"`,
		"created_at":   `"2026-12-04T00:00:00Z"`,
	}
	for k, v := range originals {
		if a, err = wasm.SetMetadataField(a, k, json.RawMessage(v)); err != nil {
			t.Fatalf("SetMetadataField(%s): %v", k, err)
		}
	}

	// KNOWN-POSITIVE, before the operation under test: the reader must already see all
	// three, or a "still there" afterwards would prove nothing.
	before := cleatMetadataFields(t, a)
	for k := range originals {
		if _, ok := before[k]; !ok {
			t.Fatalf("the raw reader does not see %q before the stamp, so it cannot prove the stamp preserves it", k)
		}
	}

	stamped, err := stampPythonSourceDigest(a, "digest-1")
	if err != nil {
		t.Fatalf("stampPythonSourceDigest: %v", err)
	}

	meta, err := wasm.ReadMetadata(stamped)
	if err != nil {
		t.Fatalf("ReadMetadata after the stamp: %v", err)
	}
	if meta.SourceDigest != "digest-1" {
		t.Errorf("SourceDigest = %q, want digest-1", meta.SourceDigest)
	}

	after := cleatMetadataFields(t, stamped)
	for k, want := range originals {
		got, ok := after[k]
		if !ok {
			t.Errorf("the stamp dropped %q", k)
			continue
		}
		if string(got) != want {
			t.Errorf("%q = %s after the stamp, want %s", k, got, want)
		}
	}
}

// TestReportDeployCheckError pins the cleat#4545 branch `cleat deploy` takes: a
// no-op is a SUCCESS (returns true, prints to stdout, exits 0), and every refusal keeps
// today's stderr + exit 1. Without this, a branch placed after the refusal's os.Exit is
// unreachable and a branch forgotten entirely still compiles and still exits 1, leaving
// every other test in this package green.
func TestReportDeployCheckError(t *testing.T) {
	t.Run("the no-op is a success that names the digest and the remedy", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		unchanged := &engine.WorkflowDefUnchangedError{Name: "wf", Version: 1, Digest: "digest-1"}
		if got := reportDeployCheckError(&stdout, &stderr, unchanged); !got {
			t.Fatalf("reportDeployCheckError returned false for a no-op; the caller would exit 1")
		}
		for _, want := range []string{"No change", `"wf"`, "version 1", "digest-1", "same source digest", "--force"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout %q does not mention %q", stdout.String(), want)
			}
		}
		if stderr.Len() != 0 {
			t.Errorf("a no-op wrote to stderr: %q", stderr.String())
		}
	})

	t.Run("the no-op is recognized when wrapped, as a store returns it", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		wrapped := errors.New("outer: " + (&engine.WorkflowDefUnchangedError{Name: "wf", Version: 2, Digest: "d"}).Error())
		if reportDeployCheckError(&stdout, &stderr, wrapped) {
			t.Error("a plain error containing the same text was treated as the typed no-op")
		}
		if !reportDeployCheckError(&stdout, &stderr, errors.Join(errors.New("x"), &engine.WorkflowDefUnchangedError{Name: "wf", Version: 2, Digest: "d"})) {
			t.Error("a wrapped *WorkflowDefUnchangedError was not recognized")
		}
	})

	t.Run("a refusal keeps today's error and advice", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if reportDeployCheckError(&stdout, &stderr, &engine.WorkflowDefInUseError{Name: "wf", Version: 1, OpenRuns: 3}) {
			t.Fatal("reportDeployCheckError returned true for a refusal; the caller would exit 0")
		}
		if !strings.Contains(stderr.String(), "Error:") || !strings.Contains(stderr.String(), "3 run(s)") {
			t.Errorf("stderr %q does not carry the refusal", stderr.String())
		}
		if !strings.Contains(stderr.String(), engine.WorkflowDefInUseCLIAdvice) {
			t.Errorf("stderr %q does not carry the advice", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("a refusal wrote to stdout: %q", stdout.String())
		}
	})
}
