//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// TestR1StopProbe measures the three Go adapters that do not unwind on a stop: DurableSend, ScheduleInvoke and SignalWorkflow. All three are
// refused in a defer segment (the dispatcher's default for send and signal, inline for schedule_invoke) and answer the suspend sentinel; an
// adapter without withSuspendCheck reads it as errCode 0x80000000 and the guest runs on. The d0 template is the discrimination: a run that
// carried on shows `close 1` where the template has `drain host`, and the `after` service reaches the boundary, failing checkD0's exact
// ["svc/cleanup"].
//
// It ASSERTS: a non-`pass` verdict is a t.Fatalf, because the batch's 13-file end state needs all three to unwind. If the review refuses the two
// files this measures the need for, this test is deleted and its measurement filed on the fork issue -- it cannot stay and skip.
//
// The Go arm never skips; the Python arm skips only for an absent toolchain (CLEAT_REQUIRE_TOOLCHAINS turns that into a failure). The SDK loop is
// OUTER and the skip lives in r1StopProbe, so the skip site is one per SDK (`TestR1StopProbe/python`), matching the skip-budget line.
func TestR1StopProbe(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	for _, sdk := range []string{"go", "python", "csharp"} {
		t.Run(sdk, func(t *testing.T) {
			r1StopProbe(t, ctx, tree, sdk)
		})
	}
}

// r1StopProbe holds the three-op probe for one SDK. Its name is load-bearing: scripts/check-skips.sh keys a t.Skip site as
// `<package dir> <enclosing func> <count>`, and scripts/skip-baseline.txt carries `tests/hostcalls/runner  r1StopProbe  1`.
func r1StopProbe(t *testing.T, ctx context.Context, tree guard.Tree, sdk string) {
	t.Helper()
	var (
		wasm    []byte
		sources map[string]engine.HostCallFlagSources
		in      Input
		err     error
	)
	env := &Env{Tree: tree, SDK: sdk}
	switch sdk {
	case "go":
		if wasm, err = BuildGoGuest(ctx); err != nil {
			t.Fatalf("building the Go script guest: %v", err)
		}
	case "python", "csharp":
		if sdk == "csharp" {
			requireCSharpGuest(t)
			if wasm, err = BuildCSharpGuest(ctx); err != nil {
				t.Fatalf("building the C# script guest: %v", err)
			}
		} else {
			if missing := missingPythonTools(); missing != "" {
				if toolchainRequired("python") {
					t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
				}
				t.Skip("the Python guest toolchain is not installed: " + missing)
			}
			if wasm, err = BuildPythonGuest(ctx); err != nil {
				t.Fatalf("building the Python script guest: %v", err)
			}
		}
		root, err := RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		var returnsWord map[string]bool
		if sources, returnsWord, err = ComponentSources(root); err != nil {
			t.Fatalf("deriving the component trace sources: %v", err)
		}
		in.ReturnsWord = returnsWord
	}
	env.Wasm = wasm
	for _, call := range []string{"durable-send", "durable-schedule-invoke", "durable-signal-workflow"} {
		t.Run(call, func(t *testing.T) {
			row := callRow(t, tree, call)
			if row.DSlot == nil {
				t.Fatalf("%s has no d_slot in the call table", call)
			}
			op := row.Ops[0]
			template, omitted, err := D0Template(*row.DSlot, op)
			if err != nil {
				t.Fatal(err)
			}
			script := []guard.Step{
				{Op: "defer", Body: []guard.Step{serviceStep("cleanup")}},
				{Op: op, Args: stopProbeArgs(op)},
				serviceStep("after"),
			}
			in.Nonce = "r1probe"
			in.Args = scriptInput("r1probe", false, script)
			in.Extra = []engine.EngineOption{engine.WithDeferPhase()}
			in.FlagSources = sources
			obs, err := Run(ctx, wasm, in)
			if err != nil {
				t.Fatal(err)
			}
			if obs.Err != "" {
				t.Fatalf("engine error: %s", obs.Err)
			}
			tokens := guard.BuildTokens(tree, sdk, flatten(script), obs.Raw)
			for _, e := range tokens.Errors {
				t.Errorf("undeclared dispatch: %s", e)
			}
			identity := map[string]string{"0": env.target("defer"), "1": env.target(op), "2": env.target("service"), "0.0": env.target("service")}
			verdict := CompareD0(template, tokens.Tokens, identity, sources)
			if verdict.Status != "pass" {
				t.Fatalf("%s: d0 template for %s: %s: %s\nobserved: %s\ntemplate: %s", call, sdk, verdict.Status, verdict.Difference,
					strings.Join(tokens.Tokens, " | "), strings.Join(template, " | "))
			}
			if !slices.Equal(omitted, []string{"2"}) {
				t.Errorf("omitted = %v, want [2]", omitted)
			}
			if got := keysOf(obs.Accesses, "service"); !slices.Equal(got, []string{"svc/cleanup"}) {
				t.Errorf("service accesses = %v, want only svc/cleanup (step 1 was refused and step 2 never opened)", got)
			}
		})
	}
}

// stopProbeArgs is the minimum an arm needs to reach the host: the three fire-and-forget ops take the same service triple, and schedule_invoke
// also needs a delay.
func stopProbeArgs(op string) map[string]json.RawMessage {
	args := map[string]json.RawMessage{
		"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`"{}"`),
		"target": json.RawMessage(`"target-run"`), "signal_name": json.RawMessage(`"go"`), "payload": json.RawMessage(`"{}"`),
	}
	if op == "schedule_invoke" {
		args["delay_ms"] = json.RawMessage(`1000`)
	}
	return args
}
