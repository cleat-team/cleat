//go:build cgo

package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cleatwasm "github.com/cleat-team/cleat/wasm"
)

// envToolchains is the leg's declaration that a missing toolchain is a failure, not a skip (the convention
// engine/python_wasm_e2e_test.go and cmd/cleat-worker's a_real_python_fixture_validates_start_input_test.go use). The conformance package
// reads the same variable for its own gate; these are the runner package's copy, for the tests that build a guest themselves.
const envToolchains = "CLEAT_REQUIRE_TOOLCHAINS"

// toolchainRequired reports whether this job declared that it provides the named toolchain. The value is a
// comma-separated list (e2e-cross-language.yml sets rust,python,java; full-matrix.yml sets
// typescript,postgres,python), so membership is the question -- a job that declared csharp has said nothing
// about python, and a non-empty variable is not a declaration of this leg's toolchain. When it did declare
// python, a missing toolchain is a FAILURE, not a skip: a job that promised python and silently skipped
// would report green while measuring nothing. The same helper and convention live in
// cmd/cleat-worker/a_real_python_fixture_validates_start_input_test.go.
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

// TestLanguageCheckRejectsAGoGuestOnAPythonLeg: the ABI version word check (section 5.2). The control is the same bytes read for the leg they
// belong to; the negative is the Go guest handed to the python leg, which must be UNMEASURED by name rather than run -- a leg that silently ran
// another SDK's guest would measure that SDK twice.
func TestLanguageCheckRejectsAGoGuestOnAPythonLeg(t *testing.T) {
	wasm, err := BuildGoGuest(context.Background())
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	if u := CheckLanguage(wasm, "go", "core"); u != nil {
		t.Fatalf("the Go guest does not pass its own leg's check: %s", u.Reason)
	}
	u := CheckLanguage(wasm, "python", "component")
	if u == nil {
		t.Fatal("the Go guest passed the python leg's ABI check: a core module on a component leg must be UNMEASURED")
	}
	if !strings.Contains(u.Reason, "version word") || !strings.Contains(u.Reason, "python") {
		t.Errorf("the refusal does not name the version word and the leg: %s", u.Reason)
	}
}

// TestDeclaredLanguageRejectsAGoGuestOnAPythonLeg: the declared-language half (section 5.2). It is a separate reading from the version word --
// the Go guest's metadata says "go" -- so it names a disagreement the ABI check cannot: two component SDKs.
func TestDeclaredLanguageRejectsAGoGuestOnAPythonLeg(t *testing.T) {
	wasm, err := BuildGoGuest(context.Background())
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	if u := CheckDeclaredLanguage(wasm, "go"); u != nil {
		t.Fatalf("the Go guest does not declare its own SDK: %s", u.Reason)
	}
	u := CheckDeclaredLanguage(wasm, "python")
	if u == nil {
		t.Fatal("the Go guest passed the python leg's declared-language check")
	}
	if !strings.Contains(u.Reason, `"go"`) || !strings.Contains(u.Reason, `"python"`) {
		t.Errorf("the refusal does not name both languages: %s", u.Reason)
	}
	// A guest whose metadata cannot be read is UNMEASURED too: silence there would read as agreement.
	if u := CheckDeclaredLanguage([]byte{0, 1, 2, 3}, "python"); u == nil || !strings.Contains(u.Reason, "cannot be read") {
		t.Errorf("unreadable metadata: %v", u)
	}
}

// TestCheckDeclaredLanguageMapsTypeScript: a TypeScript module is built by the JavaScript toolchain and stamps "javascript", so the typescript leg
// accepts that and refuses both "go" (another SDK's guest) and "typescript" (the inventory's name, which no build writes). The fixtures are the bare
// 8-byte module header with a metadata section (as wasm/metadata_test.go builds them), so no toolchain is needed and nothing here can skip.
func TestCheckDeclaredLanguageMapsTypeScript(t *testing.T) {
	header := []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}
	stamped := func(language string) []byte {
		out, err := cleatwasm.WriteMetadata(header, &cleatwasm.Metadata{Language: language})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if u := CheckDeclaredLanguage(stamped("javascript"), "typescript"); u != nil {
		t.Errorf("the typescript leg refused a module declaring javascript: %s", u.Reason)
	}
	for _, language := range []string{"go", "typescript"} {
		u := CheckDeclaredLanguage(stamped(language), "typescript")
		if u == nil {
			t.Errorf("the typescript leg accepted a module declaring %q", language)
			continue
		}
		if !strings.Contains(u.Reason, `"`+language+`"`) || !strings.Contains(u.Reason, `"javascript"`) {
			t.Errorf("the refusal does not name both the declared language and the wanted one: %s", u.Reason)
		}
	}
	// The map is for typescript only: an SDK absent from it still has to declare its own name.
	if u := CheckDeclaredLanguage(stamped("javascript"), "go"); u == nil {
		t.Error("the go leg accepted a module declaring javascript: the map must not widen other SDKs")
	}
}

// missingCSharpTools says what the C# guest's build needs and this machine lacks, or "" when it is there: docker on PATH, and a daemon that answers
// (`cleat build --target csharp` builds in the pinned .NET SDK container). A docker that is installed and not running is as missing as one that is not.
func missingCSharpTools() string {
	if _, err := exec.LookPath("docker"); err != nil {
		return "docker"
	}
	if err := exec.Command("docker", "info").Run(); err != nil { //nolint:gosec // G204: fixed binary and arguments, no variable part.
		return "docker (installed, but `docker info` fails: no daemon is reachable)"
	}
	return ""
}

// requireCSharpGuest gates a test's C# arm. The C# guest builds in a docker container that the go and python legs' runners have too, so a presence
// gate would make each of those legs pay a cold C# build for an arm the csharp leg runs; the arm therefore runs only where the job DECLARED csharp
// in CLEAT_REQUIRE_TOOLCHAINS, and is skipped by name everywhere else (the skip-ledger names each). A declared leg with no usable docker is a
// FAILURE, as a declared python with no componentize-py is: a job that promised csharp and skipped would report green while measuring nothing.
func requireCSharpGuest(t *testing.T) {
	t.Helper()
	if !toolchainRequired("csharp") {
		t.Skip(envToolchains + " does not declare csharp: the C# guest builds in a container, and the hostcalls (csharp) leg runs this arm")
	}
	if missing := missingCSharpTools(); missing != "" {
		t.Fatalf("the C# guest toolchain is not available (%s) and %s declares csharp", missing, envToolchains)
	}
}

// rustGuestOrSkip builds the Rust script guest for a test's rust arm. This is the arm's one skip site: a toolchain that is absent is a skip only when
// the job did not declare rust (CLEAT_REQUIRE_TOOLCHAINS), and a failure when it did, as a declared python with no componentize-py is. A build that
// fails is a failure in every case, never a skip.
func rustGuestOrSkip(t *testing.T) []byte {
	t.Helper()
	if missing := MissingRustTools(); missing != "" {
		if toolchainRequired("rust") {
			t.Fatalf("the Rust guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
		}
		t.Skip("the Rust guest toolchain is not installed: " + missing)
	}
	wasm, err := BuildRustGuest(context.Background())
	if err != nil {
		t.Fatalf("building the Rust script guest: %v", err)
	}
	return wasm
}

// TestBuildGuestExitStatusIsKept: `cleat build --target csharp` exits 1 when the PROJECT was refused and 2 when the toolchain could not run, and
// buildCSharpGuest keeps the two apart as ErrBuildFailed and ErrBuildUnmeasured. It builds against a stub toolchain through CLEAT_CSHARP_DIR, so it
// needs no docker and measures the exit-status mapping on its own; a `go run` build, or a mapping that sends every non-zero status one way, fails it.
func TestBuildGuestExitStatusIsKept(t *testing.T) {
	stub := func(t *testing.T, body string) []string {
		t.Helper()
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, "build.sh"), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return []string{"CLEAT_CSHARP_DIR=" + dir}
	}
	cases := []struct {
		name string
		env  []string
		want error
		not  error
	}{
		{"exit 1 is a finding about the project", stub(t, "echo refused >&2; exit 1"), ErrBuildFailed, ErrBuildUnmeasured},
		{"exit 2 is UNMEASURED", stub(t, "echo toolchain >&2; exit 2"), ErrBuildUnmeasured, ErrBuildFailed},
		{"a status that is neither is UNMEASURED too", stub(t, "exit 7"), ErrBuildUnmeasured, ErrBuildFailed},
		{"no build.sh is UNMEASURED", stub(t, ""), ErrBuildUnmeasured, ErrBuildFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wasm, err := buildCSharpGuest(context.Background(), c.env)
			if err == nil {
				t.Fatalf("a stub toolchain that exits non-zero built %d bytes", len(wasm))
			}
			if !errors.Is(err, c.want) || errors.Is(err, c.not) {
				t.Errorf("got %v, want %v and not %v", err, c.want, c.not)
			}
		})
	}
}

// TestDeclaredLanguageNamesTheCSharpLeg: the C# guest declares `csharp`, and the Go guest handed to the csharp leg is refused by name. Needs the built
// C# guest, so it is gated like the other C# arms.
func TestDeclaredLanguageNamesTheCSharpLeg(t *testing.T) {
	requireCSharpGuest(t)
	wasm, err := BuildCSharpGuest(context.Background())
	if err != nil {
		t.Fatalf("building the C# script guest: %v", err)
	}
	if u := CheckDeclaredLanguage(wasm, "csharp"); u != nil {
		t.Fatalf("the C# guest does not declare its own SDK: %s", u.Reason)
	}
	if u := CheckLanguage(wasm, "csharp", "component"); u != nil {
		t.Fatalf("the C# guest is not a component: %s", u.Reason)
	}
	if u := CheckDeclaredLanguage(wasm, "python"); u == nil || !strings.Contains(u.Reason, `"csharp"`) {
		t.Errorf("a C# guest handed to the python leg was not refused by name: %v", u)
	}
	meta, err := cleatwasm.ReadMetadata(wasm)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range meta.EntryPoints {
		found = found || e == CSharpEntry
	}
	if !found {
		t.Errorf("the C# guest's entry points %v do not include %q: the leg would run an entry that does not exist", meta.EntryPoints, CSharpEntry)
	}
}

// TestDefaultEntry: the entry an Input with no Entry runs through is chosen from the module's own language stamp, so every runner path (tuples, the
// bracket probe, d0, d0reg, the wake pair, the replay fixtures) reaches the C# guest's `conformance_script` and every other module keeps `run`.
func TestDefaultEntry(t *testing.T) {
	core := []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}
	stamped := func(language string) []byte {
		b, err := cleatwasm.WriteMetadata(core, &cleatwasm.Metadata{Language: language})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, c := range []struct {
		name string
		wasm []byte
		want string
	}{
		{"a module stamped csharp", stamped("csharp"), CSharpEntry},
		{"a module stamped python", stamped("python"), "run"},
		{"a module stamped go", stamped("go"), "run"},
		{"a core module with no stamp (a hand-built test module)", core, "run"},
		{"bytes that are not a module", []byte{1, 2, 3, 4}, "run"},
	} {
		if got := defaultEntry(c.wasm); got != c.want {
			t.Errorf("%s: defaultEntry = %q, want %q", c.name, got, c.want)
		}
	}
}
