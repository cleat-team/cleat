package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

// deployCapturing runs `cleatctl deploy workflow dep-wf <binary declaring v2Deps>` over a store
// holding the given existing rows, and returns the row written. A refusal exits through
// withExitPanic, so it fails a named test rather than the test binary.
func deployCapturing(t *testing.T, existing []engine.WorkflowDef, v1Bytes []byte, v2Deps map[string]string) *engine.WorkflowDef {
	t.Helper()
	withPluginSource(t, &recordingRegistry{known: map[string]bool{"a": true, "b": true, "x": true}})
	var got *engine.WorkflowDef
	store := &mockStore{
		listWorkflowDefsFn: func(context.Context, string) ([]engine.WorkflowDef, error) { return existing, nil },
		loadWASMFn:         func(context.Context, string, int) ([]byte, error) { return v1Bytes, nil },
		deployWorkflowDefFn: func(_ context.Context, d *engine.WorkflowDef) error {
			got = d
			return nil
		},
	}
	path := binaryDeclaring(t, v2Deps)
	withExitPanic(t, func() {
		captureStdout(t, func() {
			deployWorkflow(context.Background(), store, nil, []string{"dep-wf", path})
		})
	})
	if got == nil {
		t.Fatal("the deploy did not reach the store")
	}
	return got
}

// redeployOver deploys a v2 binary declaring v2Deps over a v1 row (and v1 binary) declaring v1Deps.
func redeployOver(t *testing.T, v1Deps, v2Deps map[string]string) *engine.WorkflowDef {
	t.Helper()
	v1Bytes, err := os.ReadFile(binaryDeclaring(t, v1Deps))
	if err != nil {
		t.Fatal(err)
	}
	v1 := engine.WorkflowDef{Name: "dep-wf", Version: 1, ABIVersion: 1, MinVersion: 1, PluginDeps: v1Deps, CreatedAt: time.Now()}
	return deployCapturing(t, []engine.WorkflowDef{v1}, v1Bytes, v2Deps)
}

// cleat#4856: the new row records the plugin names its own binary carries, not the previous
// version's.
func TestCleatctlRedeployRecordsTheNewBinarysPluginDepsNotThePreviousVersions(t *testing.T) {
	cases := []struct {
		name   string
		v1, v2 map[string]string
		want   map[string]string
	}{
		{"a_different_set", map[string]string{"a": ">=1"}, map[string]string{"b": ">=2"}, map[string]string{"b": ">=2"}},
		{"same_name_new_constraint", map[string]string{"a": ">=1"}, map[string]string{"a": ">=2"}, map[string]string{"a": ">=2"}},
		{"binary_names_none", map[string]string{"a": ">=1"}, nil, map[string]string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row := redeployOver(t, c.v1, c.v2)
			if row.PluginDeps == nil || !reflect.DeepEqual(row.PluginDeps, c.want) {
				t.Errorf("row plugin_deps = %#v, want %#v (v1 row had %v)", row.PluginDeps, c.want, c.v1)
			}
		})
	}
}

// The worker's replay check (cmd/cleat-worker/setup.go:4743-4749) compares a version's own row
// with the binary serving that version (the pre-flight at setup.go:4495 releases any other
// pairing). Run that comparison on the row cleatctl wrote and its stored, restamped binary.
func TestCleatctlRedeployedRowAndItsStoredBinaryPassTheWorkersReplayCheck(t *testing.T) {
	row := redeployOver(t, map[string]string{"a": ">=1"}, map[string]string{"b": ">=2"})
	meta, err := wasm.ReadMetadata(row.WASMBytes)
	if err != nil || meta == nil {
		t.Fatalf("ReadMetadata of the stored binary: %v, %v", meta, err)
	}
	newDef := &engine.WorkflowDef{
		Name: meta.WorkflowName, Version: meta.WorkflowVersion, ABIVersion: meta.ABIVersion,
		MinVersion: meta.MinCompatibleVersion, PluginDeps: meta.PluginDeps,
	}
	if row.Version != newDef.Version {
		t.Fatalf("row v%d vs stored binary stamped v%d: not the same-version replay pair", row.Version, newDef.Version)
	}
	if err := engine.ValidateVersionCompatibility(row, newDef); err != nil {
		t.Errorf("replay check refused the row cleatctl wrote: %v", err)
	}

	// Known-positive: the carried-forward row is refused by this same check on this fixture.
	old := *row
	old.PluginDeps = map[string]string{"a": ">=1"}
	err = engine.ValidateVersionCompatibility(&old, newDef)
	if err == nil || !strings.Contains(err.Error(), `missing plugin dependency "a"`) {
		t.Errorf("the carried-forward row should be refused for a missing plugin, got %v", err)
	}
}

func TestCleatctlFirstDeployRecordsTheBinarysPluginDeps(t *testing.T) {
	t.Run("names_a_plugin", func(t *testing.T) {
		row := deployCapturing(t, nil, nil, map[string]string{"x": ">=1"})
		if !reflect.DeepEqual(row.PluginDeps, map[string]string{"x": ">=1"}) {
			t.Errorf("row plugin_deps = %#v, want {x:>=1}", row.PluginDeps)
		}
	})
	t.Run("metadata_without_deps", func(t *testing.T) {
		row := deployCapturing(t, nil, nil, nil)
		if row.PluginDeps == nil || len(row.PluginDeps) != 0 {
			t.Errorf("row plugin_deps = %#v, want non-nil empty", row.PluginDeps)
		}
	})
	t.Run("no_metadata", func(t *testing.T) {
		withPluginSource(t, &recordingRegistry{})
		var got *engine.WorkflowDef
		store := &mockStore{deployWorkflowDefFn: func(_ context.Context, d *engine.WorkflowDef) error { got = d; return nil }}
		path := writeWASM(t, t.TempDir(), []byte("\x00asm\x01\x00\x00\x00"))
		withExitPanic(t, func() {
			captureStdout(t, func() { deployWorkflow(context.Background(), store, nil, []string{"dep-wf", path}) })
		})
		if got == nil || got.PluginDeps == nil || len(got.PluginDeps) != 0 {
			t.Errorf("row = %+v, want non-nil empty plugin_deps", got)
		}
	})
}
