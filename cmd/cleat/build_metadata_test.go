package main

import (
	"testing"

	"github.com/cleat-team/cleat/internal/plugindeps"
	"github.com/cleat-team/cleat/wasm"
)

// TestNonGoMetadataPassesValidate is the regression test for cleat#1077.
//
// The Rust, Java and AssemblyScript build paths (the last since removed) wrote
// `&wasm.Metadata{Language: "..."}` and nothing else, so every other field
// took its zero value. `cleat deploy` then rejected the binary that
// `cleat build` had just produced, because runDeploy calls Validate() and
// exits 1 -- measured on a real AssemblyScript guest:
//
//	lang="assemblyscript" abi=0 minCompat=0 name="" wfVersion=0
//	Validate() -> metadata: workflow_name is empty
//
// Validate() is the exact predicate that failed, so it is what this asserts:
// not a field-by-field restatement, which would pass while disagreeing with
// the thing that actually rejects the binary.
func TestNonGoMetadataPassesValidate(t *testing.T) {
	for _, lang := range []string{"rust", "java"} {
		t.Run(lang, func(t *testing.T) {
			m := nonGoMetadata(lang, "my_workflow", 3, []string{"place_order"}, nil, nil)
			if err := m.Validate(); err != nil {
				t.Fatalf("metadata for %s does not validate: %v\n\n"+
					"`cleat deploy` runs exactly this check and exits 1 on failure, "+
					"so a binary built with it cannot be deployed. See cleat#1077.", lang, err)
			}
			if m.Language != lang {
				t.Errorf("Language = %q, want %q", m.Language, lang)
			}
			if m.WorkflowName != "my_workflow" {
				t.Errorf("WorkflowName = %q, want %q", m.WorkflowName, "my_workflow")
			}
			if m.WorkflowVersion != 3 {
				t.Errorf("WorkflowVersion = %d, want 3: the --version flag is threaded "+
					"through to non-Go targets, not defaulted away", m.WorkflowVersion)
			}
			// The field cleat#1054 will compare. It was 0 on every non-Go guest,
			// so enforcement would have rejected all of them.
			if m.ABIVersion != wasm.CurrentABIVersion {
				t.Errorf("ABIVersion = %d, want %d (wasm.CurrentABIVersion)",
					m.ABIVersion, wasm.CurrentABIVersion)
			}
		})
	}
}

// A non-positive version must not silently produce metadata that fails at
// deploy time. `cleat build` defaults --version to 1, but the guard is here
// rather than trusted from the caller: the whole defect in #1077 was a value
// that was wrong at build time and only rejected by a later command.
func TestNonGoMetadataRejectsNonPositiveVersion(t *testing.T) {
	for _, v := range []int{0, -1} {
		m := nonGoMetadata("rust", "wf", v, nil, nil, nil)
		if err := m.Validate(); err != nil {
			t.Errorf("version %d produced metadata that fails Validate(): %v", v, err)
		}
		if m.WorkflowVersion <= 0 {
			t.Errorf("version %d was carried through as %d", v, m.WorkflowVersion)
		}
	}
}

// cleat#4526. The scan's findings reach the section, and an empty scan leaves both keys off it (omitempty),
// so a plugin-free workflow's bytes are what they were.
func TestNonGoMetadataCarriesThePluginScan(t *testing.T) {
	m := nonGoMetadata("rust", "wf", 1, nil, map[string]string{"audit-log": "*"}, []string{"a.rs: plugin_call(name)"})
	if m.PluginDeps["audit-log"] != "*" || len(m.PluginDepsUnknown) != 1 {
		t.Errorf("PluginDeps=%v PluginDepsUnknown=%v: the scan was dropped", m.PluginDeps, m.PluginDepsUnknown)
	}
	empty := nonGoMetadata("rust", "wf", 1, nil, nil, nil)
	if empty.PluginDeps != nil || empty.PluginDepsUnknown != nil {
		t.Errorf("an empty scan must leave both nil, got %v / %v", empty.PluginDeps, empty.PluginDepsUnknown)
	}
}

// A constraint a declaration already wrote (Rust's inject_metadata, for one) survives the scan: the scan adds
// names, it does not loosen a constraint someone chose.
func TestScanDoesNotOverwriteADeclaredConstraint(t *testing.T) {
	declared, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), &wasm.Metadata{
		WorkflowName: "w", WorkflowVersion: 1, ABIVersion: wasm.CurrentABIVersion, MinCompatibleVersion: wasm.CurrentABIVersion,
		PluginDeps: map[string]string{"llm": ">=1.2.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	scan := plugindeps.Result{Names: map[string]bool{"llm": true, "notifications": true}}
	m := nonGoMetadataWithScan(declared, "rust", "wf", 1, nil, scan)
	if m.PluginDeps["llm"] != ">=1.2.0" || m.PluginDeps["notifications"] != "*" {
		t.Errorf("PluginDeps = %v, want llm kept at >=1.2.0 and notifications added at *", m.PluginDeps)
	}
}
