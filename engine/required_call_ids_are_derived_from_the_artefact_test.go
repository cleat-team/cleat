package engine

// cleat#4946 slice 3b: RequiredCallIDs, the one required-set derivation the deploy gate and
// slice 3c's claim check both call. No database, no skips.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/contract/validate"
	"github.com/cleat-team/cleat/wasm"
)

// ---- a synthetic core module, since contract/validate's builder is unexported ----

func rcLeb(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func rcName(s string) []byte { return append(rcLeb(uint32(len(s))), []byte(s)...) }

func rcCoreHeader() []byte { return []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00} }

func rcImport(module, name string) []byte {
	out := rcName(module)
	out = append(out, rcName(name)...)
	out = append(out, 0x00) // function
	return append(out, rcLeb(0)...)
}

func rcCoreModule(entries ...[]byte) []byte {
	content := rcLeb(uint32(len(entries)))
	for _, e := range entries {
		content = append(content, e...)
	}
	out := append(rcCoreHeader(), 0x02)
	out = append(out, rcLeb(uint32(len(content)))...)
	return append(out, content...)
}

// rcComponentHeader is the exact header of a real componentize-py artifact (version 13,
// layer 1), the bytes wasm/component_header_test.go measures.
func rcComponentHeader() []byte { return []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00} }

// TestTheSyntheticModuleBuilderBuildsWhatTheReaderReads is the builder's own control: a broken
// builder would make every expectation below pass over a module the reader cannot read.
func TestTheSyntheticModuleBuilderBuildsWhatTheReaderReads(t *testing.T) {
	b := rcCoreModule(rcImport("env", "cleat_sleep"), rcImport("env", "cleat_now"))
	got, err := wasm.StrictImportList(b)
	if err != nil {
		t.Fatalf("the builder produced a module the reader rejects: %v", err)
	}
	if len(got) != 2 || got[0].Name != "cleat_sleep" || got[1].Name != "cleat_now" {
		t.Fatalf("builder/reader disagree: %+v", got)
	}
}

func TestRequiredCallIDsAreDerivedFromTheArtefact(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatalf("load the embedded registry: %v", err)
	}

	t.Run("a core module yields its call ids, sorted", func(t *testing.T) {
		b := rcCoreModule(rcImport("env", "cleat_sleep"), rcImport("env", "cleat_now"))
		ids, reason, err := RequiredCallIDs(reg, b)
		if err != nil || reason != "" {
			t.Fatalf("err = %v, reason = %q, want neither", err, reason)
		}
		if strings.Join(ids, ",") != "call.cleat_now,call.cleat_sleep" {
			t.Fatalf("ids = %v, want the two call ids sorted", ids)
		}
	})

	t.Run("a component is unmeasured, never an empty required set", func(t *testing.T) {
		ids, reason, err := RequiredCallIDs(reg, rcComponentHeader())
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if reason == "" {
			t.Fatal("a component returned no unmeasured reason; an empty reason with no ids would read as 'requires nothing'")
		}
		if len(ids) != 0 {
			t.Fatalf("a component returned ids %v with reason %q; ids and reason are never both non-empty", ids, reason)
		}
	})

	t.Run("a truncated file is unmeasured", func(t *testing.T) {
		ids, reason, err := RequiredCallIDs(reg, append(rcCoreHeader(), 0x02))
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if reason == "" || len(ids) != 0 {
			t.Fatalf("ids = %v, reason = %q; want unmeasured with no ids", ids, reason)
		}
	})

	t.Run("a newer artefact ABI reports the newer-ABI sentence, not the component sentence", func(t *testing.T) {
		b, err := wasm.WriteMetadata(rcComponentHeader(), &wasm.Metadata{
			WorkflowName: "newer", WorkflowVersion: 1,
			ABIVersion: reg.ABIVersion + 1, MinCompatibleVersion: 1,
		})
		if err != nil {
			t.Fatalf("WriteMetadata: %v", err)
		}
		ids, reason, err := RequiredCallIDs(reg, b)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if len(ids) != 0 {
			t.Fatalf("ids = %v with a newer ABI, want none", ids)
		}
		if !strings.Contains(reason, "older than the artefact") {
			t.Fatalf("reason = %q, want the newer-ABI sentence; the component sentence here means the ABI rule ran after the form's own reason", reason)
		}
	})

	t.Run("an env import the contract does not define contributes call.<name>", func(t *testing.T) {
		synthetic := "test_synthetic_" + strings.Repeat("x", 4)
		b := rcCoreModule(rcImport("env", "cleat_sleep"), rcImport("env", synthetic))
		ids, reason, err := RequiredCallIDs(reg, b)
		if err != nil || reason != "" {
			t.Fatalf("err = %v, reason = %q, want neither", err, reason)
		}
		want := "call." + synthetic
		found := false
		for _, id := range ids {
			found = found || id == want
		}
		if !found {
			t.Fatalf("ids = %v, want %q among them: an id the contract does not define can never be served, so it must be required", ids, want)
		}
	})

	t.Run("zero imports is an empty answer", func(t *testing.T) {
		ids, reason, err := RequiredCallIDs(reg, rcCoreHeader())
		if err != nil || reason != "" || len(ids) != 0 {
			t.Fatalf("ids = %v, reason = %q, err = %v; want nothing at all", ids, reason, err)
		}
	})

	t.Run("a nil registry is an error, not a panic", func(t *testing.T) {
		if _, _, err := RequiredCallIDs(nil, rcCoreHeader()); err == nil {
			t.Fatal("a nil registry returned no error")
		}
	})

	// The reason is the one literal duplicated from validate.Check. This asserts the two agree
	// for the same bytes, so a reworded sentence in one place cannot leave `cleat
	// capability-check` and the deploy POST describing the same artefact differently.
	t.Run("the reason agrees with validate.Check for the same bytes", func(t *testing.T) {
		newer, err := wasm.WriteMetadata(rcComponentHeader(), &wasm.Metadata{
			WorkflowName: "newer", WorkflowVersion: 1,
			ABIVersion: reg.ABIVersion + 1, MinCompatibleVersion: 1,
		})
		if err != nil {
			t.Fatalf("WriteMetadata: %v", err)
		}
		for name, b := range map[string][]byte{"component": rcComponentHeader(), "newer-abi": newer} {
			dir := t.TempDir()
			p := filepath.Join(dir, name+".wasm")
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
			_, reason, err := RequiredCallIDs(reg, b)
			if err != nil {
				t.Fatalf("%s: err = %v", name, err)
			}
			res := validate.Check(validate.Options{ArtifactPath: p})
			if reason != res.Unmeasured {
				t.Errorf("%s: RequiredCallIDs reason %q != validate.Check unmeasured %q", name, reason, res.Unmeasured)
			}
		}
	})
}
