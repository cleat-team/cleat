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

// TestD0KnownPositive is the d0 harness's known-positive on `durable-call` (section 3.6). It is a Go test and not a case file, because the K1 case
// file does not exist yet and a file holding one d0 case would be partial (section 3.3). One script, built in Go and run through the Go script guest:
// `0 defer` with body `0.0 service cleanup`, `1 call`, `2 service after`, with X's flags taken from `durable-call`'s call-table row. Step 1 and the
// drain's step 0.0 dispatch the same identity and take their own step's declared op, so this is also the in-tree positive control for labelling. It
// never skips: the guest is built here, and a build failure is a failure.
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
	wasm, err := BuildGoGuest(ctx)
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	steps := []guard.Step{
		{Op: "defer", Body: []guard.Step{serviceStep("cleanup")}},
		{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`)}},
		serviceStep("after"),
	}
	obs, err := Run(ctx, wasm, Input{Nonce: "d0kp", Args: scriptInput("d0kp", false, steps), Extra: []engine.EngineOption{engine.WithDeferPhase()}})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Err != "" {
		t.Fatalf("engine error: %s", obs.Err)
	}
	tokens := guard.BuildTokens(tree, "go", flatten(steps), obs.Raw)
	for _, e := range tokens.Errors {
		t.Errorf("undeclared dispatch: %s", e)
	}
	id := map[string]string{"0": "core:cleat_defer", "1": "core:cleat_call", "2": "core:cleat_call", "0.0": "core:cleat_call"}
	verdict := CompareD0(template, tokens.Tokens, id, nil)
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
