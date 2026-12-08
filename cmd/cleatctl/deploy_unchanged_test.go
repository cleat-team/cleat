package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4545. reportDeployError is the branch `cleatctl deploy workflow` takes after
// the store returns. A no-op is a SUCCESS (returns true -> the caller exits 0 having
// written nothing); every refusal keeps today's stderr + exit 1. Without a test the
// branch sits after the refusal's osExit and is unreachable, so a forgotten arm still
// compiles and every other test in this package stays green.
//
// The command has no --force and no --version escape hatch of its own: it always
// assigns MAX+1, so a same-version redeploy cannot reach this path in practice. That
// is exactly why the branch prints NO remedy line -- telling its user to pass a flag
// that does not exist would be worse than saying nothing.
func TestCleatctlReportDeployError(t *testing.T) {
	t.Run("the no-op is a success that names the digest and prints no --force line", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		unchanged := &engine.WorkflowDefUnchangedError{Name: "wf", Version: 1, Digest: "digest-1"}
		if got := reportDeployError(&stdout, &stderr, unchanged, "wf", 1); !got {
			t.Fatalf("reportDeployError returned false for a no-op; the caller would exit 1")
		}
		for _, want := range []string{"No change", `"wf"`, "version 1", "digest-1", "same source digest"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("stdout %q does not mention %q", stdout.String(), want)
			}
		}
		if strings.Contains(stdout.String(), "--force") {
			t.Errorf("stdout %q offers --force, but cleatctl deploy has no such flag", stdout.String())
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

	t.Run("a refusal keeps today's error and prints no --force advice", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if reportDeployError(&stdout, &stderr, &engine.WorkflowDefInUseError{Name: "wf", Version: 1, OpenRuns: 3}, "wf", 1) {
			t.Fatal("reportDeployError returned true for a refusal; the caller would exit 0")
		}
		if !strings.Contains(stderr.String(), "error deploying") || !strings.Contains(stderr.String(), "3 run(s)") {
			t.Errorf("stderr %q does not carry the refusal", stderr.String())
		}
		// WorkflowDefInUseCLIAdvice names --force, which this command does not take.
		if strings.Contains(stderr.String(), engine.WorkflowDefInUseCLIAdvice) {
			t.Errorf("stderr %q offers the shared --force advice, but cleatctl deploy has no such flag", stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("a refusal wrote to stdout: %q", stdout.String())
		}
	})
}
