package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4545. reportDeployError is the branch `deploy-workflow` takes after the store
// returns. A no-op is a SUCCESS (returns true -> the caller returns 0 having written
// nothing); every refusal keeps today's stderr + exit 1. Without a test the branch
// sits after the refusal's os.Exit and is unreachable, so a forgotten arm still
// compiles and every other test in this package stays green.
//
// This command DOES take --force, so unlike cleatctl it prints the remedy. The two
// helpers are deliberately not shared: the advice differs, and a shared one would
// either offer cleatctl a flag it lacks or hide this command's only escape hatch.
func TestDeployWorkflowReportDeployError(t *testing.T) {
	t.Run("the no-op is a success that names the digest and the --force remedy", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		unchanged := &engine.WorkflowDefUnchangedError{Name: "wf", Version: 1, Digest: "digest-1"}
		if got := reportDeployError(&stdout, &stderr, unchanged, "wf", 1); !got {
			t.Fatalf("reportDeployError returned false for a no-op; the caller would exit 1")
		}
		for _, want := range []string{"No change", `"wf"`, "version 1", "digest-1", "same source digest", "Pass --force to deploy the new bytes anyway."} {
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
		if reportDeployError(&stdout, &stderr, wrapped, "wf", 2) {
			t.Error("a plain error containing the same text was treated as the typed no-op")
		}
		if !reportDeployError(&stdout, &stderr, errors.Join(errors.New("x"), &engine.WorkflowDefUnchangedError{Name: "wf", Version: 2, Digest: "d"}), "wf", 2) {
			t.Error("a wrapped *WorkflowDefUnchangedError was not recognized")
		}
	})

	t.Run("a refusal keeps today's error and advice", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if reportDeployError(&stdout, &stderr, &engine.WorkflowDefInUseError{Name: "wf", Version: 1, OpenRuns: 3}, "wf", 1) {
			t.Fatal("reportDeployError returned true for a refusal; the caller would exit 0")
		}
		if !strings.Contains(stderr.String(), "error deploying") || !strings.Contains(stderr.String(), "3 run(s)") {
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
