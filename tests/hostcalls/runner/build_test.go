//go:build cgo

package runner

import (
	"context"
	"os"
	"os/exec"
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
