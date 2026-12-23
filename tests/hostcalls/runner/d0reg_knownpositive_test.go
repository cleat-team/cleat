//go:build cgo

package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// TestD0RegKnownPositive is the d0reg template's known-positive (design section 3.6, contract item 7): the Python component
// script guest registers a defer and is then cut, and the cut history is replayed with WithDeferPhase() and WithStopAtLastStoppable(). The
// template, the harness and the real engine together, so the terminal reason and the registration's flags are MEASURED rather than copied.
//
// It is component-only: armStopAtLastStoppable returns at once on a core module (engine/stop_at_last_stoppable.go:144-148), so a core guest
// cannot arm the stop and a core d0reg tuple must never be in E (guard's tupleTargets). The python arm skips only for an absent toolchain, under
// the repo's CLEAT_REQUIRE_TOOLCHAINS convention (a declared python makes the absence a failure, not a skip).
func TestD0RegKnownPositive(t *testing.T) {
	if missing := missingPythonTools(); missing != "" {
		if toolchainRequired("python") {
			t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
		}
		t.Skip("the Python guest toolchain is not installed: " + missing)
	}
	ctx := context.Background()
	tree := loadTree(t)
	wasm, err := BuildPythonGuest(ctx)
	if err != nil {
		t.Fatalf("building the Python script guest: %v", err)
	}
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	sources, returnsWord, err := ComponentSources(root)
	if err != nil {
		t.Fatalf("deriving the component trace sources: %v", err)
	}
	e := &Env{Tree: tree, SDK: "python", Wasm: wasm, Sources: sources, ReturnsWord: returnsWord}

	// X is the registration itself; the scaffold supplies the body it drains.
	x := guard.Step{Op: "defer"}
	script, err := ScaffoldScript("d0reg", x)
	if err != nil {
		t.Fatal(err)
	}
	steps, _, err := substituteHandles(script, "d0reg/kp", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := guard.Case{ID: "d0reg/kp"}
	run, u, err := e.runD0Reg(ctx, c, steps, "d0regkp")
	if err != nil {
		t.Fatal(err)
	}
	if u != nil {
		t.Fatalf("UNMEASURED: %s", u.Reason)
	}
	if run.Replay.Err != "" {
		t.Fatalf("engine error: %s", run.Replay.Err)
	}
	tokens := guard.BuildTokens(tree, "python", flatten(steps), run.Replay.Raw)
	for _, msg := range tokens.Errors {
		t.Errorf("undeclared dispatch: %s", msg)
	}
	template, omitted, err := D0RegTemplate("defer", d0RegReason)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(omitted, []string{"2"}) {
		t.Errorf("omitted = %v, want [2]", omitted)
	}
	verdict := e.CompareScaffold("1", "defer", template, tokens.Tokens, e.scaffoldIdentity("d0reg", "defer"), sources)
	if verdict.Status != "pass" {
		t.Fatalf("d0reg template: %s %s\nobserved: %s\ntemplate: %s", verdict.Status, verdict.Difference,
			strings.Join(tokens.Tokens, " | "), strings.Join(template, " | "))
	}
	// The terminal reason is the measurement this test exists for: the engine's fallback, not a wait's own text.
	if run.Replay.Suspension == nil || run.Replay.Suspension.Reason != d0RegReason {
		t.Errorf("end reason = %+v, want %q", run.Replay.Suspension, d0RegReason)
	}
	// The replay ran the registration's body from a defer body, so the token template alone cannot pass on a run that ignored the option.
	if !deferPhaseMarked(run.Replay.History) {
		t.Error("no `cleanup` call is stamped in_defer_phase: the replay did not run the registration's body from a defer body")
	}
	// The effects column: the drain's cleanup, and nothing the fresh run made.
	if got := keysOf(run.Replay.Accesses, "service"); !slices.Equal(got, []string{"svc/cleanup"}) {
		t.Errorf("replay service accesses = %v, want [svc/cleanup]", got)
	}
	// The registration's flags are measured, not copied: the component dispatcher refuses it with a stop.
	if !slices.Contains(tokens.Tokens, "1 defer refused stop") {
		t.Errorf("the registration token is not `1 defer refused stop`: %q", tokens.Tokens)
	}

	// And the same mode through RunTuple: the leg's own d0reg arm (leg.go), its template/reason block and ScaffoldScript's wiring, none of which
	// the direct runD0Reg call above touches. The toolchain gate is already here, so this adds no skip site.
	armCase := guard.Case{ID: "d0reg/arm", Scaffold: "defer", Steps: []guard.Step{{Op: "defer"}}}
	armEnv := &Env{Tree: withCase(tree, "durable-defer", armCase), SDK: "python", Wasm: wasm, Sources: sources, ReturnsWord: returnsWord}
	got := armEnv.RunTuple(ctx, guard.Tuple{SDK: "python", Call: "durable-defer", Case: "d0reg/arm", Mode: "d0reg"})
	if got.Status != guard.StatusPass {
		t.Fatalf("the d0reg tuple through RunTuple is %s, want pass: %s\nfailed: %v", got.Status, got.Reason, got.Failed)
	}
}
