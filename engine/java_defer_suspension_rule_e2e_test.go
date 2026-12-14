//go:build cgo

package engine

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// The defer-suspension rule (ABI.md section 2.10c, cleat#4183) on a Java guest, through the shared harness in
// defer_suspension_rule_test.go, and on the generated wrapper's two ERROR paths.
//
// Why this file has its own checks as well as the shared assertion: the shared assertDeferSuspensionRule expects
// G2's result to be {"result":"done"}. The error-path fixtures throw after the body's call, so their wake ends in
// the body's error, and what the three arms measure is the same except for that last outcome.
//
// Both tests are named TestJava... because that is the prefix e2e-cross-language.yml's E2E_SELECTOR selects, and
// both are in tiers.yaml's tier 1 exclude_tests because they build the Java module (a JDK and Gradle), which the
// tier-1 gate does not provision.
//
// What the error-path arm G1 can and cannot see: the engine reports a recorded suspension even when the wrapper
// returns an error code (executor.go fails a run only when callErr != nil && session.suspendErr == nil), so G1 does
// not see the wrapper's raw return. What it does see is the continuing-drain hazard, OLDER running in G1. The raw
// return is guarded by CleatEntryProcessorTest's text pin.

// javaDeferSuspensionSetupMarker is carried by the fixture's refused defer registration. MoneyTransfer.java is the
// other copy of it.
const javaDeferSuspensionSetupMarker = "defer-suspension-rule setup:"

// javaDeferSuspensionWasm builds examples/saga-java-port through buildJavaWasm (once per test process), reads it,
// and asserts that it declares "java": a module that declared another language would be routed elsewhere.
func javaDeferSuspensionWasm(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(buildJavaWasm(t))
	if err != nil {
		t.Fatalf("read Java WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(b); lang != "java" {
		t.Fatalf("the built module declares language %q, not \"java\", so this test would measure another code path", lang)
	}
	return b
}

// javaDeferSuspensionSetupOK fails the test as UNMEASURED if any arm carries the fixture's setup marker: a refused
// deferFunc means a defer was never registered, and what follows would be a setup failure that reads as a departure.
// It runs after runDeferSuspensionArms has logged every arm.
func javaDeferSuspensionSetupOK(t *testing.T, path string, arms ...deferSuspensionArm) {
	t.Helper()
	for _, a := range arms {
		text := a.RawResult
		if a.Err != nil {
			text += " " + a.Err.Error()
		}
		if strings.Contains(text, javaDeferSuspensionSetupMarker) {
			t.Fatalf("PRECONDITION FAILED (UNMEASURED): java %s arm %s: %s ... (a defer registration was refused, so the fixture did not set up)", path, a.Name, text)
		}
	}
}

func TestJavaDeferSuspensionRule(t *testing.T) {
	b := javaDeferSuspensionWasm(t)
	h, g1, g2 := runDeferSuspensionArms(t, b, WasmtimeLanguages, "defer_suspends_in_drain", []byte(`{}`))
	javaDeferSuspensionSetupOK(t, "success path", h, g1, g2)
	assertDeferSuspensionRule(t, "java", h, g1, g2)
}

func TestJavaDeferSuspensionRuleOnErrorPaths(t *testing.T) {
	b := javaDeferSuspensionWasm(t)
	for _, c := range []struct{ name, entry, msg string }{
		{"terminal_error", "defer_suspends_in_drain_after_terminal_error", "defer-suspension-rule: terminal"},
		{"exception", "defer_suspends_in_drain_after_exception", "defer-suspension-rule: exception"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, g1, g2 := runDeferSuspensionArms(t, b, WasmtimeLanguages, c.entry, []byte(`{}`))
			javaDeferSuspensionSetupOK(t, c.name, h, g1, g2)
			assertJavaErrorPathDeferSuspension(t, c.name, c.msg, h, g1, g2)
		})
	}
}

// assertJavaErrorPathDeferSuspension: observe (done by the caller), preconditions, then one t.Errorf per departure.
func assertJavaErrorPathDeferSuspension(t *testing.T, path, msg string, h, g1, g2 deferSuspensionArm) {
	t.Helper()

	var pre []string
	if slices.Contains(h.Ops, "body") {
		pre = append(pre, fmt.Sprintf("java %s arm H: the body's call was not refused (ops=%v contain \"body\"), so arm H did not reach a host drain", path, h.Ops))
	}
	if !slices.Contains(g1.Ops, "newer_before") {
		pre = append(pre, fmt.Sprintf("java %s arm G1: ops=%v lack newer_before, so the drain never reached NEWER", path, g1.Ops))
	}
	if slices.Contains(g1.Ops, "newer_after") {
		pre = append(pre, fmt.Sprintf("java %s arm G1: ops=%v contain newer_after, so the sleep completed and nothing was measured", path, g1.Ops))
	}
	if len(pre) > 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): %s", strings.Join(pre, "; "))
	}

	fail := func(a deferSuspensionArm, rule, format string, args ...any) {
		t.Errorf("java %s arm %s (%s): %s", path, a.Name, rule, fmt.Sprintf(format, args...))
	}

	// H (R2): the host export. The refused body call raises SuspendSignal before the throw, so the error handler is
	// not reached, and this is the shared table.
	if h.Err != nil {
		fail(h, "R2", "err = %v, want nil", h.Err)
	}
	if h.Suspended == nil {
		fail(h, "R2", "not suspended, want a suspension with reason %q", deferSuspensionWantReason)
	} else if h.reason() != deferSuspensionWantReason {
		fail(h, "R2", "reason = %q, want %q (the sleep in NEWER was not reached)", h.reason(), deferSuspensionWantReason)
	}
	if !slices.Equal(h.Ops, deferSuspensionWantH) {
		fail(h, "R2", "ops = %v, want %v", h.Ops, deferSuspensionWantH)
	}

	// G1 (R1): the error handler's drain stops at NEWER.
	if g1.Err != nil {
		fail(g1, "R1", "err = %v, want nil", g1.Err)
	}
	if g1.Suspended == nil {
		fail(g1, "R1", "not suspended, reported the body's error: the error handler swallowed the suspension and the engine did not let it win (result=%q)", g1.RawResult)
	} else if g1.reason() != deferSuspensionWantReason {
		fail(g1, "R1", "reason = %q, want %q", g1.reason(), deferSuspensionWantReason)
	}
	if !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		extra := ""
		if slices.Contains(g1.Ops, "older") {
			extra = ": the error handler's drain continued past the suspending body (the continuing-drain hazard)"
		}
		fail(g1, "R1", "ops = %v, want %v%s", g1.Ops, deferSuspensionWantG1, extra)
	}

	// G2 (R1): the wake finishes NEWER, then runs OLDER, and reports the body's error.
	if g2.Suspended != nil {
		fail(g2, "R1", "suspended again (reason %q), want a completed run", g2.reason())
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		fail(g2, "R1", "ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}
	if g2.Err == nil {
		fail(g2, "R1", "the wake reported no error (result=%q); the replayed body threw %q and that error must be reported on the wake", g2.RawResult, msg)
	} else if !strings.Contains(g2.Err.Error(), msg) {
		fail(g2, "R1", "err = %q does not carry the thrown message %q", g2.Err.Error(), msg)
	}

	if all := append(slices.Clone(g1.Ops), g2.Ops...); !slices.Equal(all, deferSuspensionWantAll) {
		fail(g2, "R1", "G1 ops then G2 ops = %v, want %v (each call once across the two segments)", all, deferSuspensionWantAll)
	}
}
