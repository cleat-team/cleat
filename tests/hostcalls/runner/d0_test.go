//go:build cgo

package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func slot(id, by string) guard.DeferSlot { return guard.DeferSlot{ID: id, By: by} }

// The templates are pinned literally: an edit to one fails here first.
func TestD0TemplatesPinned(t *testing.T) {
	for _, tc := range []struct {
		name    string
		slot    guard.DeferSlot
		want    []string
		omitted []string
	}{
		{"refused, spec-default", slot("D0.refused", "spec-default"), []string{"open 0", "0 defer", "close 0", "open 1", "1 call refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}, []string{"2"}},
		{"refused, spec-refuse", slot("D0.refused", "spec-refuse"), []string{"open 0", "0 defer", "close 0", "open 1", "1 call refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}, []string{"2"}},
		{"refused, inline has no dispatcher decision", slot("D0.refused", "inline"), []string{"open 0", "0 defer", "close 0", "open 1", "1 call stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}, []string{"2"}},
		{"suspends", slot("D0.suspends", "no-refusal"), []string{"open 0", "0 defer", "close 0", "open 1", "1 call suspends", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}, []string{"2"}},
		{"answers", slot("D3.answers", "no-refusal"), []string{"open 0", "0 defer", "close 0", "open 1", "1 call", "close 1", "open 2", "2 service refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}, nil},
	} {
		got, omitted, err := D0Template(tc.slot, "call")
		if err != nil || !slices.Equal(got, tc.want) || !slices.Equal(omitted, tc.omitted) {
			t.Errorf("%s: %q omitted %q, %v; want %q omitted %q", tc.name, got, omitted, err, tc.want, tc.omitted)
		}
	}
	if _, _, err := D0Template(slot("D1.stop", "x"), "call"); err == nil {
		t.Error("a slot with no d0 template was accepted")
	}
}

// D0.suspends ends the run with the call's OWN reason, not the frontier refusal's: a sleep leaves `cleat_sleep(<n>ms)`. D0TemplateFor takes it,
// and every other slot keeps d0End whatever reason it is handed, so a refused or answered X cannot be given a suspension's terminal token.
func TestD0TemplateForDerivesTheSuspendsReason(t *testing.T) {
	got, omitted, err := D0TemplateFor(slot("D0.suspends", "no-refusal"), "sleep", "cleat_sleep(60000ms)")
	want := []string{"open 0", "0 defer", "close 0", "open 1", "1 sleep suspends", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended cleat_sleep(60000ms)"}
	if err != nil || !slices.Equal(got, want) || !slices.Equal(omitted, []string{"2"}) {
		t.Errorf("%q omitted %q, %v; want %q", got, omitted, err, want)
	}
	for _, id := range []string{"D0.refused", "D3.answers"} {
		tokens, _, err := D0TemplateFor(slot(id, "spec-default"), "call", "cleat_sleep(60000ms)")
		if err != nil || tokens[len(tokens)-1] != d0End {
			t.Errorf("%s took a reason it must not: %q, %v", id, tokens, err)
		}
	}
}

var callSources = map[string]string{"1": "core:cleat_call", "2": "core:cleat_call", "0.0": "core:cleat_call"}

func TestD0RunningPastTheStop(t *testing.T) {
	template, _, _ := D0Template(slot("D0.refused", "spec-default"), "call")
	observed := []string{"open 0", "0 defer", "close 0", "open 1", "1 call refused stop", "close 1", "open 2", "2 service"}
	got := CompareD0(template, observed, callSources, nil)
	if got.Status != "fail" || !strings.Contains(got.Difference, "`close 1` where the template has `drain host`") {
		t.Errorf("%+v", got)
	}
}

func TestD0RefusalThatDidNotHappen(t *testing.T) {
	template, _, _ := D0Template(slot("D0.refused", "spec-default"), "call")
	observed := []string{"open 0", "0 defer", "close 0", "open 1", "1 call", "close 1"}
	got := CompareD0(template, observed, callSources, nil)
	// The first difference is the dispatch token itself, before any close.
	if got.Status != "fail" || !strings.Contains(got.Difference, "`1 call` where the template has `1 call refused stop`") {
		t.Errorf("%+v", got)
	}
}

func TestD0XNeverEnteredTheHost(t *testing.T) {
	template, _, _ := D0Template(slot("D0.refused", "spec-default"), "call")
	got := CompareD0(template, []string{"open 0", "0 defer", "close 0", "open 1"}, callSources, nil)
	if got.Status != "unmeasured" || !strings.Contains(got.Reasons[0], "X did not enter the host") {
		t.Errorf("%+v", got)
	}
}

func TestD0FlagWithNoSource(t *testing.T) {
	const wit = "wit:durable-poll-update"
	steps := map[string]string{"1": wit, "2": "wit:durable-call", "0.0": "wit:durable-call"}
	noStop := map[string]engine.HostCallFlagSources{wit: {Refused: true, Suspends: true}, "wit:durable-call": {Refused: true, Stop: true, Suspends: true}}
	template, _, _ := D0Template(slot("D0.refused", "spec-default"), "poll_update")
	observed := []string{"open 0", "0 defer", "close 0", "open 1", "1 poll_update refused", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}
	// Every other token equal: neither a pass nor a mismatch.
	got := CompareD0(template, observed, steps, noStop)
	if got.Status != "unmeasured" || len(got.Reasons) != 1 || got.Reasons[0] != "`stop` has no source on wit:durable-poll-update at step 1" {
		t.Errorf("%+v", got)
	}
	// With a source it is a mismatch at the dispatch token, so the missing source and the missing refusal are not confused.
	withStop := map[string]engine.HostCallFlagSources{wit: {Refused: true, Stop: true, Suspends: true}}
	if got := CompareD0(template, observed, steps, withStop); got.Status != "fail" || !strings.Contains(got.Difference, "`1 poll_update refused` where the template has `1 poll_update refused stop`") {
		t.Errorf("%+v", got)
	}
}

func TestD0MarkerWithNoSource(t *testing.T) {
	steps := map[string]string{"1": "wit:durable-poll-update", "2": "wit:durable-call", "0.0": "wit:durable-call"}
	sources := map[string]engine.HostCallFlagSources{"wit:durable-call": {Refused: true, Suspends: true}, "wit:durable-poll-update": {Stop: true, Suspends: true}}
	template, _, _ := D0Template(slot("D3.answers", "no-refusal"), "poll_update")
	stopped := []string{"open 0", "0 defer", "close 0", "open 1", "1 poll_update", "close 1", "open 2", "2 service refused", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended workflow suspended"}
	got := CompareD0(template, stopped, steps, sources)
	if got.Status != "unmeasured" || got.Reasons[0] != "`stop` has no source on wit:durable-call at step 2" {
		t.Errorf("%+v", got)
	}
	// Running past the refusal is shown by structural tokens the missing flag does not touch: a failure, not UNMEASURED.
	past := []string{"open 0", "0 defer", "close 0", "open 1", "1 poll_update", "close 1", "open 2", "2 service refused", "close 2", "return", "end completed"}
	got = CompareD0(template, past, steps, sources)
	if got.Status != "fail" || !strings.Contains(got.Difference, "`close 2` where the template has `drain host`") {
		t.Errorf("%+v", got)
	}
}

// The template, the harness and the real engine, together: step 0 registers a defer, X is refused, the host drains, and the observed tokens equal the
// template. The pass is the known-positive for the comparison, and the mutated engine's refusal (here, a guest that ignores the stop) is its twin.
// This is not S1b-2b's TestD0KnownPositive, which runs the Go guest.
func TestD0TemplateAgainstTheRealEngine(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	row := callRow(t, tree, "durable-call")
	template, _, err := D0Template(*row.DSlot, "call")
	if err != nil {
		t.Fatal(err)
	}
	wasm := mustWat(t, d0Wat("d0n"))
	out, err := Run(ctx, wasm, Input{Nonce: "d0n", Extra: []engine.EngineOption{engine.WithDeferPhase()}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("engine error: %s", out.Err)
	}
	steps := []guard.ScriptStep{{Path: "0", Op: "defer"}, {Path: "1", Op: "call"}, {Path: "2", Op: "service"}, {Path: "0.0", Op: "service"}}
	tokens := guard.BuildTokens(tree, "go", steps, out.Raw)
	if len(tokens.Errors) != 0 {
		t.Errorf("undeclared dispatches: %v", tokens.Errors)
	}
	// The terminal token carries the reason the frontier refusal leaves, which the design left unmeasured; it is pinned from this run.
	last := out.Raw[len(out.Raw)-1]
	t.Logf("end: status=%q reason=%q", last.Status, last.Reason)
	id := map[string]string{"1": "core:cleat_call", "2": "core:cleat_call", "0.0": "core:cleat_call"}
	got := CompareD0(template, tokens.Tokens, id, nil)
	if got.Status != "pass" {
		t.Errorf("tokens %q\n%+v", tokens.Tokens, got)
	}
	// The label control: step 1 (call) and step 0.0 (service) dispatch the same identity and take their own step's declared op.
	if !slices.Contains(tokens.Tokens, "1 call refused stop") || !slices.Contains(tokens.Tokens, "0.0 service") {
		t.Errorf("labels: %q", tokens.Tokens)
	}
}

func callRow(t *testing.T, tree guard.Tree, call string) guard.CallRow {
	t.Helper()
	for _, row := range tree.Calls.Calls {
		if row.Call == call {
			return row
		}
	}
	t.Fatalf("no call-table row %s", call)
	return guard.CallRow{}
}

func TestAStopWhereFlagSourcesSaysNone(t *testing.T) {
	raw := []guard.Dispatch{{Seq: 3, Kind: "dispatch", Identity: "wit:durable-poll-update", Stop: true}, {Seq: 4, Kind: "dispatch", Identity: "core:cleat_call", Stop: true}}
	none := map[string]engine.HostCallFlagSources{"wit:durable-poll-update": {Suspends: true}}
	assertViolations(t, CheckStopSources(raw, none), "flag_sources says no `stop` source for wit:durable-poll-update, and the hook recorded one at seq 3")
	if got := CheckStopSources(raw, none); len(got) != 1 {
		t.Errorf("a core identity always has a source: %v", got)
	}
	assertViolations(t, CheckStopSources(raw, map[string]engine.HostCallFlagSources{"wit:durable-poll-update": {Stop: true}}))
}
