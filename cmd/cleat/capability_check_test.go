package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	ccJavaFixture = "../../tests/plugin-harness/testdata/javaworkflow/prebuilt/workflow.wasm"
	ccShippedTier = "../../deploy/capabilities/database.yaml"
)

func runCapabilityCheckForTest(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runCapabilityCheck(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCapabilityCheckPassesTheJavaFixture(t *testing.T) {
	code, stdout, stderr := runCapabilityCheckForTest(t,
		"--deployment-tier", ccShippedTier, ccJavaFixture)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "verdict: pass  (exit 0)") {
		t.Errorf("stdout has no pass verdict:\n%s", stdout)
	}
	for _, want := range []string{
		"  artefact        form=core",
		"  target          source=file " + ccShippedTier,
		"  required  call.plugin_call  kind=call",
		"NOTICE  support-import  teavm.logString",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout is missing %q:\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Errorf("a passing run wrote to stderr: %q", stderr)
	}
}

func TestCapabilityCheckJSONMatchesTheDeclaredSchema(t *testing.T) {
	code, stdout, _ := runCapabilityCheckForTest(t,
		"--deployment-tier", ccShippedTier, "--json", ccJavaFixture)
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, stdout)
	}
	if obj["verdict"] != "pass" || obj["exit"] != float64(0) {
		t.Errorf("verdict/exit = %v/%v", obj["verdict"], obj["exit"])
	}
	req, ok := obj["required"].([]any)
	if !ok || len(req) != 2 {
		t.Errorf("required = %v, want the two ids", obj["required"])
	}
	if _, present := obj["unmeasured"]; present {
		t.Error("unmeasured is present on a pass")
	}
}

func TestCapabilityCheckReportsTierLacksCapability(t *testing.T) {
	dir := t.TempDir()
	tier := filepath.Join(dir, "tier.yaml")
	writeFileForTest(t, tier, "schema_version: 1\ndeployment_tier: test\nimplementation: test\nregistry_version: 1\ncapabilities:\n  - call.cleat_sleep\n")

	code, stdout, _ := runCapabilityCheckForTest(t, "--deployment-tier", tier, ccJavaFixture)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "FINDING tier-lacks-capability call.plugin_call") {
		t.Errorf("no tier-lacks-capability finding:\n%s", stdout)
	}
	if !strings.Contains(stdout, "    via import env.plugin_call (function)") {
		t.Errorf("the finding does not name its import:\n%s", stdout)
	}
}

// The trailing-flag check runs BEFORE the positional-count check, and this
// test asserts on the suggestion TEXT: with the checks in the other order the
// input still exits 2, through the generic "more than one positional" branch,
// which prints no suggestion. A status-only assertion could not tell them
// apart.
func TestCapabilityCheckRefusesAFlagAfterThePathWithASuggestion(t *testing.T) {
	code, stdout, stderr := runCapabilityCheckForTest(t, "workflow.wasm", "--deployment-tier", "f")
	if code != 2 {
		t.Fatalf("exit = %d, want 2\nstderr:\n%s", code, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error wrote to stdout: %q", stdout)
	}
	for _, want := range []string{
		"was given after the path",
		"Flags must come before the path. Write:",
		"cleat capability-check --deployment-tier f workflow.wasm",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr is missing %q:\n%s", want, stderr)
		}
	}
}

func TestCapabilityCheckHelpExitsZero(t *testing.T) {
	code, stdout, stderr := runCapabilityCheckForTest(t, "-h")
	if code != 0 {
		t.Errorf("exit = %d, want 0: a help request is not a usage error", code)
	}
	if stdout != "" {
		t.Errorf("help wrote to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "cleat capability-check") {
		t.Errorf("help text is missing:\n%s", stderr)
	}
}

func TestCapabilityCheckUsageErrorsAreShapeIndependent(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no target", []string{ccJavaFixture}},
		{"both targets", []string{"--deployment-tier", "a", "--worker-url", "http://x", ccJavaFixture}},
		{"no positional", []string{"--deployment-tier", "a"}},
		{"two positionals", []string{"--deployment-tier", "a", "one.wasm", "two.wasm"}},
		{"json does not change a usage error", []string{"--json", ccJavaFixture}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCapabilityCheckForTest(t, tc.args...)
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("usage error wrote to stdout: %q (a usage error is stderr only; --json affects the report, never the usage text)", stdout)
			}
			if stderr == "" {
				t.Error("usage error wrote nothing to stderr")
			}
		})
	}
}

func TestCapabilityCheckUnmeasuredGoesToBothStreams(t *testing.T) {
	dir := t.TempDir()
	artefact := filepath.Join(dir, "garbage.wasm")
	writeFileForTest(t, artefact, "not wasm")

	code, stdout, stderr := runCapabilityCheckForTest(t, "--deployment-tier", ccShippedTier, artefact)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stdout, "verdict: unmeasured  (exit 2)") {
		t.Errorf("the report is not on stdout:\n%s", stdout)
	}
	// The reason rides in the body too, so a captured stdout is not a verdict
	// with no explanation.
	if !strings.Contains(stdout, "UNMEASURED: not a wasm binary") {
		t.Errorf("stdout carries no unmeasured reason:\n%s", stdout)
	}
	for _, want := range []string{"UNMEASURED:", "not a wasm binary", "This is a failure of the check, not a finding about the workflow."} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr is missing %q:\n%s", want, stderr)
		}
	}
}

// The bare form cannot be seen in-process: main's pre-switch dispatch is what
// makes it reach runCapabilityCheck at all, and main refuses len(args) < 2 with
// exit 1 before the switch. Only the binary exercises that path.
func TestABareCapabilityCheckIsAUsageErrorThroughTheBinary(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	cmd := exec.Command(cleatBinary, "capability-check")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatalf("`cleat capability-check` exited 0; want a usage error (2)\nstderr:\n%s", stderr.String())
	}
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
		t.Fatalf("exit = %v, want 2 (1 is main's missing-argument status, which the pre-switch dispatch exists to avoid)", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "exactly one of --deployment-tier") {
		t.Errorf("stderr does not carry the usage text:\n%s", stderr.String())
	}
}

func writeFileForTest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
