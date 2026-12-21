//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// GoSleepFixturePath is the cross-check's hand-built Go guest, relative to the repository root. It is a deliberate second copy of
// engine/testdata/deferfunc's DeferSuspendsInDrain: the engine's fixture lives in the engine's module and is not reachable from
// tests/hostcalls, and the contract forbids using it, so the two disagreeing is the signal.
const GoSleepFixturePath = "tests/hostcalls/runner/testdata/deferfixture"

var (
	sleepFixtureOnce sync.Once
	sleepFixtureWasm []byte
	sleepFixtureErr  error
)

// BuildSleepFixture builds the cross-check guest once per process, the way BuildGoGuest builds the script guest.
func BuildSleepFixture(ctx context.Context) ([]byte, error) {
	sleepFixtureOnce.Do(func() {
		root, err := RepoRoot()
		if err != nil {
			sleepFixtureErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hostcalls-sleep-fixture-")
		if err != nil {
			sleepFixtureErr = err
			return
		}
		defer os.RemoveAll(dir)
		cmd := exec.CommandContext(ctx, "go", "run", "./cmd/cleat", "build", "--target", "go", "-o", dir, "./"+GoSleepFixturePath)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			sleepFixtureErr = fmt.Errorf("building the sleep fixture in %s: %v\n%s", root, err, out)
			return
		}
		sleepFixtureWasm, sleepFixtureErr = os.ReadFile(filepath.Join(dir, "workflow.wasm"))
	})
	return sleepFixtureWasm, sleepFixtureErr
}

// TestGoSleepCrossCheck is the design's two-derivations check (section 3.6, `:716-718`): the templates are a written copy of
// deferSuspensionWantG1/G2/H, and this runs the same shape of fixture TestGoDeferSuspensionRule runs — one `cleat_sleep(60000)` in a defer
// body — through g1, g2 and h. A template that is wrong fails here while the rule test passes, and the disagreement is the signal.
//
// X is `durable-sleep(60000)`, whose reason the templates carry as `cleat_sleep(60000ms)` (the rule test's deferSuspensionWantReason, `:40`).
func TestGoSleepCrossCheck(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	wasm, err := BuildSleepFixture(ctx)
	if err != nil {
		t.Fatalf("%v", err)
	}
	e := &Env{Tree: tree, SDK: "go", Wasm: wasm}
	x := guard.Step{Op: "sleep", Args: map[string]json.RawMessage{"duration_ms": json.RawMessage("60000")}}
	script, err := ScaffoldScript("g1", x)
	if err != nil {
		t.Fatal(err)
	}
	steps, _, err := substituteHandles(script, "crosscheck", nil)
	if err != nil {
		t.Fatal(err)
	}
	stepsFor := func() []guard.Step { return steps }

	// The reason the templates carry must be the one the engine actually produces, or the terminal token would differ for the wrong reason.
	reason, err := ReasonOf("go", "sleep", x, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason != "cleat_sleep(60000ms)" {
		t.Fatalf("ReasonOf(sleep 60000) = %q, want cleat_sleep(60000ms)", reason)
	}

	// g1: a fresh first segment that suspends in X's body.
	g1 := runScaffold(t, ctx, e, stepsFor(), "xs-g1", nil)
	g1Template, _, _ := G1Template("sleep", reason)
	assertScaffold(t, "g1", e, g1, steps, "1.1", "sleep", g1Template, guard.Effects{"service": {"svc/body", "svc/newer_before"}})
	if g1.Suspension == nil || g1.Suspension.Reason != reason {
		t.Fatalf("g1 suspension = %+v, want reason %q", g1.Suspension, reason)
	}

	// g2: the wake of g1's history, an hour on.
	g2 := runScaffoldWake(t, ctx, e, stepsFor(), "xs-g2")
	g2Template, _, _ := G2Template("sleep")
	assertScaffold(t, "g2", e, g2, steps, "1.1", "sleep", g2Template, guard.Effects{"service": {"svc/newer_after", "svc/older"}})
	if g2.Suspension != nil {
		t.Fatalf("g2 suspended again: %+v", g2.Suspension)
	}

	// h: a defer segment whose host drain runs past the suspending body.
	h := runScaffold(t, ctx, e, stepsFor(), "xs-h", []engine.EngineOption{engine.WithDeferPhase()})
	hTemplate, _, _ := HTemplate("sleep", reason)
	assertScaffold(t, "h", e, h, steps, "1.1", "sleep", hTemplate, guard.Effects{"service": {"svc/newer_before", "svc/older"}})

	// The effects columns, as the rule test's want-lists state them: g1 then g2 is deferSuspensionWantAll, each call once across the two segments.
	g1Ops := keysOf(g1.Accesses, "service")
	g2Ops := keysOf(g2.Accesses, "service")
	if all := append(slices.Clone(g1Ops), g2Ops...); !slices.Equal(all, ScaffoldDrainEffects()) {
		t.Errorf("g1 ops then g2 ops = %v, want %v (deferSuspensionWantAll)", all, ScaffoldDrainEffects())
	}
	if got := keysOf(h.Accesses, "service"); !slices.Equal(got, []string{"svc/newer_before", "svc/older"}) {
		t.Errorf("h ops = %v, want [svc/newer_before svc/older] (deferSuspensionWantH)", got)
	}
	if g2.Result != `{"result":"done"}` {
		t.Errorf("g2 result = %q, want the fixture's {\"result\":\"done\"}", g2.Result)
	}
}

// assertScaffold compares one cross-check run with its template and names every difference with the mode on it.
func assertScaffold(t *testing.T, mode guard.Mode, e *Env, obs Observed, steps []guard.Step, xPath, xOp string, template []string, effects guard.Effects) {
	t.Helper()
	tokens := guard.BuildTokens(e.Tree, "go", flatten(steps), obs.Raw)
	for _, msg := range tokens.Errors {
		t.Errorf("%s: undeclared dispatch: %s", mode, msg)
	}
	// The poll the binding dispatches inside X's bracket is measured, not merely tolerated: exactly one, at X's path.
	polls := 0
	for _, d := range tokens.Inside[xPath] {
		if d.Identity == e.target("poll_update") {
			polls++
		}
	}
	if polls != 1 {
		t.Errorf("%s: %d update polls inside %s, want exactly 1", mode, polls, xPath)
	}
	verdict := e.CompareScaffold(xPath, xOp, template, tokens.Tokens, e.scaffoldIdentity(mode, xOp), e.Sources)
	if verdict.Status != "pass" {
		t.Errorf("%s: %s %s\nobserved: %s\ntemplate: %s", mode, verdict.Status, verdict.Difference,
			strings.Join(tokens.Tokens, " | "), strings.Join(template, " | "))
	}
	if len(verdict.Notes) != 1 || !strings.Contains(verdict.Notes[0], "update poll") {
		t.Errorf("%s: the poll tolerance is not noted: %v", mode, verdict.Notes)
	}
	if got := keysOf(obs.Accesses, "service"); !slices.Equal(got, effects["service"]) {
		t.Errorf("%s: service accesses = %v, want %v", mode, got, effects["service"])
	}
}

func runScaffold(t *testing.T, ctx context.Context, e *Env, steps []guard.Step, nonce string, extra []engine.EngineOption) Observed {
	t.Helper()
	out, err := Run(ctx, e.Wasm, Input{Nonce: nonce, Args: scriptInput(nonce, false, steps), Extra: extra})
	if err != nil {
		t.Fatalf("%s: %v", nonce, err)
	}
	if out.Err != "" {
		t.Fatalf("%s: engine error: %s", nonce, out.Err)
	}
	return out
}

func runScaffoldWake(t *testing.T, ctx context.Context, e *Env, steps []guard.Step, nonce string) Observed {
	t.Helper()
	run, u, err := e.runWakeRules(ctx, guard.Case{}, steps, nonce, g2ModeRules, g2ClockMs)
	if err != nil {
		t.Fatalf("%s: %v", nonce, err)
	}
	if u != nil {
		t.Fatalf("%s: UNMEASURED: %s", nonce, u.Reason)
	}
	if run.Fresh.Suspension == nil {
		t.Fatalf("%s: the fresh half did not suspend, so the replay resumed a run that never waited", nonce)
	}
	return run.Replay
}

// TestScaffoldModesDriveTheRealArm drives each of the four scaffold modes through RunTuple — the leg's own switch, not the helpers the
// cross-check calls — with an in-memory case for the fixture guest. It is what keeps the ARM's code under a test: the cross-check above
// builds the runs itself, so a mutation inside the arm (a missing engine option, a WakeMs of zero, a precondition dropped) would not be seen
// there. The case carries no want block, so the comparison is the template's alone.
func TestScaffoldModesDriveTheRealArm(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	wasm, err := BuildSleepFixture(ctx)
	if err != nil {
		t.Fatalf("%v", err)
	}
	cases := map[guard.Mode]guard.Case{
		"g1":    {ID: "scaffold/arm", Scaffold: "defer", Steps: []guard.Step{{Op: "sleep", Args: map[string]json.RawMessage{"duration_ms": json.RawMessage("60000")}}}},
		"g2":    {ID: "scaffold/arm", Scaffold: "defer", Steps: []guard.Step{{Op: "sleep", Args: map[string]json.RawMessage{"duration_ms": json.RawMessage("60000")}}}},
		"h":     {ID: "scaffold/arm", Scaffold: "defer", Steps: []guard.Step{{Op: "sleep", Args: map[string]json.RawMessage{"duration_ms": json.RawMessage("60000")}}}},
		"d0reg": {ID: "scaffold/arm", Scaffold: "defer", Steps: []guard.Step{{Op: "defer"}}},
	}
	// g2's second half answers because the fresh half's sleep has elapsed under arm G2's clock; the wake block is therefore empty and the
	// mode supplies the hour (leg.go's g2 arm), which is the thing this test measures. d0reg needs the component guest, so it skips with the
	// known-positive when the python toolchain is absent.
	for _, mode := range []guard.Mode{"g1", "g2", "h"} {
		t.Run(string(mode), func(t *testing.T) {
			tuple := guard.Tuple{SDK: "go", Call: "durable-sleep", Case: "scaffold/arm", Mode: mode}
			env := &Env{Tree: withCase(tree, "durable-sleep", cases[mode]), SDK: "go", Wasm: wasm}
			got := env.RunTuple(ctx, tuple)
			if got.Status != guard.StatusPass {
				t.Fatalf("the %s tuple is %s, want pass: %s\nfailed: %v", mode, got.Status, got.Reason, got.Failed)
			}
		})
	}
}

// withCase returns tree with one in-memory case appended to a call's file, so a fixture needs no case file on disk (the wake arm's own pattern).
func withCase(tree guard.Tree, call string, c guard.Case) guard.Tree {
	out := cloneTree(tree)
	path := "tests/hostcalls/cases/" + call + ".json"
	file, ok := out.Cases[path]
	if !ok {
		file = guard.CaseFile{Call: call}
	}
	file.Cases = append(slices.Clone(file.Cases), c)
	out.Cases[path] = file
	return out
}
