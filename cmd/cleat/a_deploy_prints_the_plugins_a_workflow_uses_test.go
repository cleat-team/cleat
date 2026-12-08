package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#4526. Every deploy printed `plugins: map[]`, because no build recorded which plugins a workflow calls.
// This builds the fixtures in testdata/plugindeps with the real CLI and reads what `cleat deploy --dry-run`
// prints. It needs no database: --dry-run prints the Plugin deps line before it stops.
func TestADeployPrintsThePluginsAWorkflowUses(t *testing.T) {
	needBinary(t)
	build := func(t *testing.T, fixture string) string {
		t.Helper()
		// -o names an OUTPUT DIRECTORY; the module is <dir>/<package name>.wasm.
		dir := t.TempDir()
		o, code := runCleat(t, "build", "-o", dir, "./"+filepath.Join("..", "..", "testdata", "plugindeps", fixture))
		if code != 0 {
			t.Fatalf("cleat build %s exited %d:\n%s", fixture, code, o)
		}
		return filepath.Join(dir, fixture+".wasm")
	}
	dryRun := func(t *testing.T, wasmPath string) string {
		t.Helper()
		cmd := exec.Command(cleatBinary, "deploy", "--dry-run", "--name", "plugdeps", wasmPath)
		cmd.Env = append(os.Environ(), "CLEAT_DATABASE_URL=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cleat deploy --dry-run: %v\n%s", err, out)
		}
		return string(out)
	}

	t.Run("literal names are printed", func(t *testing.T) {
		out := dryRun(t, build(t, "literal"))
		if !strings.Contains(out, "Plugin deps: audit-log, notifications\n") {
			t.Errorf("dry-run output lacks the literal plugins:\n%s", out)
		}
		if strings.Contains(out, "map[") {
			t.Errorf("dry-run output prints a raw map:\n%s", out)
		}
	})

	t.Run("a name chosen at run time is unknown, never an empty list", func(t *testing.T) {
		out := dryRun(t, build(t, "nonliteral"))
		var line string
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "Plugin deps:") {
				line = l
			}
		}
		if !strings.Contains(line, "audit-log") || !strings.Contains(line, "unknown:") {
			t.Errorf("Plugin deps line = %q, want the named plugin and an `unknown:` part", line)
		}
		if strings.Contains(out, "map[") {
			t.Errorf("dry-run output prints a raw map:\n%s", out)
		}
	})
}
