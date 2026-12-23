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

// TestD0KnownPositive is the d0 harness's known-positive on `durable-call` (section 3.6), run through each SDK's script guest that this slice
// has. It is a test and not a case file, because the K1 case file does not exist yet and a file holding one d0 case would be partial (section
// 3.3). One script, built in the SDK's own guest: `0 defer` with body `0.0 service cleanup`, `1 call`, `2 service after`, with X's flags taken
// from `durable-call`'s call-table row. Step 1 and the drain's step 0.0 dispatch the same identity and take their own step's declared op, so
// this is also the in-tree positive control for labelling.
//
// The go arm never skips: its guest is built here, and a build failure is a failure. The python arm skips only for an absent toolchain, under the
// repo's CLEAT_REQUIRE_TOOLCHAINS convention (a declared python makes the absence a failure, not a skip). The csharp arm runs only where the job
// DECLARED csharp (requireCSharpGuest): the guest builds in a docker container, which the go and python legs' runners have too, so a presence gate
// would make each of them pay a cold C# build for an arm the csharp leg runs.
func TestD0KnownPositive(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	row := callRow(t, tree, "durable-call")
	if row.DSlot == nil {
		t.Fatal("durable-call has no d_slot in the call table")
	}
	template, omitted, err := D0Template(*row.DSlot, "call")
	if err != nil {
		t.Fatal(err)
	}
	for _, sdk := range []string{"go", "python", "csharp", "rust"} {
		t.Run(sdk, func(t *testing.T) {
			knownPositiveD0(t, ctx, tree, template, omitted, sdk)
		})
	}
}

func knownPositiveD0(t *testing.T, ctx context.Context, tree guard.Tree, template, omitted []string, sdk string) {
	t.Helper()
	var (
		wasm    []byte
		id      map[string]string
		in      Input
		sources map[string]engine.HostCallFlagSources
	)
	switch sdk {
	case "go":
		var err error
		wasm, err = BuildGoGuest(ctx)
		if err != nil {
			t.Fatalf("building the Go script guest: %v", err)
		}
		id = map[string]string{"0": "core:cleat_defer", "1": "core:cleat_call", "2": "core:cleat_call", "0.0": "core:cleat_call"}
	case "rust":
		// A core guest like Go's: the same identities, and the host's drain runs the defer body (`__cleat_run_deferred`) on the same instance, which is
		// what makes this arm the one that exercises the guest's stale-flag clearing.
		wasm = rustGuestOrSkip(t)
		id = map[string]string{"0": "core:cleat_defer", "1": "core:cleat_call", "2": "core:cleat_call", "0.0": "core:cleat_call"}
	case "python", "csharp":
		var err error
		if sdk == "csharp" {
			requireCSharpGuest(t)
			wasm, err = BuildCSharpGuest(ctx)
		} else {
			if missing := missingPythonTools(); missing != "" {
				if toolchainRequired("python") {
					t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
				}
				t.Skip("the Python guest toolchain is not installed: " + missing)
			}
			wasm, err = BuildPythonGuest(ctx)
		}
		if err != nil {
			t.Fatalf("building the %s script guest: %v", sdk, err)
		}
		root, err := RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		var returnsWord map[string]bool
		sources, returnsWord, err = ComponentSources(root)
		if err != nil {
			t.Fatalf("deriving the component trace sources: %v", err)
		}
		in.ReturnsWord = returnsWord
		// Python and C# have no core identities: the same two bindings are the WIT ones on a component.
		id = map[string]string{"0": "wit:durable-defer", "1": "wit:durable-call", "2": "wit:durable-call", "0.0": "wit:durable-call"}
	default:
		t.Fatalf("%s has no d0 known-positive arm in this slice", sdk)
	}
	// One script, used both as the guest's input and for the token labelling below: two literals could
	// drift, and the tokens would then describe a script the guest did not run.
	script := []guard.Step{
		{Op: "defer", Body: []guard.Step{serviceStep("cleanup")}},
		{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`)}},
		serviceStep("after"),
	}
	in.Nonce = "d0kp"
	in.Args = scriptInput("d0kp", false, script)
	in.Extra = []engine.EngineOption{engine.WithDeferPhase()}
	in.FlagSources = sources
	steps := flatten(script)
	obs, err := Run(ctx, wasm, in)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Err != "" {
		t.Fatalf("engine error: %s", obs.Err)
	}
	tokens := guard.BuildTokens(tree, sdk, steps, obs.Raw)
	for _, e := range tokens.Errors {
		t.Errorf("undeclared dispatch: %s", e)
	}
	verdict := CompareD0(template, tokens.Tokens, id, sources)
	if verdict.Status != "pass" {
		t.Fatalf("d0 template for durable-call: %s: %s\nobserved: %s\ntemplate: %s", verdict.Status, verdict.Difference, strings.Join(tokens.Tokens, " | "), strings.Join(template, " | "))
	}
	if !slices.Equal(omitted, []string{"2"}) {
		t.Errorf("omitted = %v, want [2]", omitted)
	}
	// The labelling control: the refused step 1 and the drain's step 0.0 are one identity and two ops.
	for _, want := range []string{"1 call refused stop", "0.0 service"} {
		if !slices.Contains(tokens.Tokens, want) {
			t.Errorf("token %q missing from %q", want, tokens.Tokens)
		}
	}
	// The step the template omits did not run: no `after` reached the service, only the cleanup did.
	if got := keysOf(obs.Accesses, "service"); !slices.Equal(got, []string{"svc/cleanup"}) {
		t.Errorf("service accesses = %v, want only svc/cleanup (step 1 was refused and step 2 never opened)", got)
	}
	// What the engine leaves in SuspendResult for a frontier refusal is the template's own end token, pinned from the measurement in
	// TestD0TemplateAgainstTheRealEngine; the last raw event repeats it here.
	if last := obs.Raw[len(obs.Raw)-1]; last.Kind != "end" || last.Status != "suspended" || last.Reason != "workflow suspended" {
		t.Errorf("end event = %+v, want suspended with reason `workflow suspended`", last)
	}
}
