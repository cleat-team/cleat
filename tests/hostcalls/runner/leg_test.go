//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// cloneTree copies the maps a fixture edits, so a mutated tree never leaks into the next test. The copies are shallow below the first level: a test that
// edits a case replaces the slice element with its own copy.
func cloneTree(tree guard.Tree) guard.Tree {
	out := tree
	out.Cases = maps.Clone(tree.Cases)
	out.Inventory = guard.Inventory{SDKs: maps.Clone(tree.Inventory.SDKs)}
	out.Ledger = guard.Ledger{Entries: slices.Clone(tree.Ledger.Entries)}
	return out
}

func legEnv(t *testing.T, tree guard.Tree) *Env {
	t.Helper()
	wasm, err := BuildGoGuest(context.Background())
	if err != nil {
		t.Fatalf("building the Go script guest: %v", err)
	}
	imports, err := ImportsOf(wasm)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{Tree: tree, SDK: "go", Wasm: wasm, Imports: imports}
}

func caseOfFile(t *testing.T, tree guard.Tree, call, id string) (string, guard.CaseFile, int) {
	t.Helper()
	path := "tests/hostcalls/cases/" + call + ".json"
	file, ok := tree.Cases[path]
	if !ok {
		t.Fatalf("no case file for %s", call)
	}
	for i, c := range file.Cases {
		if c.ID == id {
			return path, file, i
		}
	}
	t.Fatalf("no case %s in %s", id, call)
	return "", file, 0
}

// editCase returns a tree in which one case is replaced by edit's result.
func editCase(t *testing.T, tree guard.Tree, call, id string, edit func(*guard.Case)) guard.Tree {
	t.Helper()
	out := cloneTree(tree)
	path, file, i := caseOfFile(t, tree, call, id)
	file.Cases = slices.Clone(file.Cases)
	// A Case's Replay is a pointer, so cloning the slice alone would let an edit to c.Replay reach the tree it was cloned from.
	for j := range file.Cases {
		if file.Cases[j].Replay != nil {
			replay := *file.Cases[j].Replay
			file.Cases[j].Replay = &replay
		}
	}
	edit(&file.Cases[i])
	out.Cases[path] = file
	return out
}

var versionFresh = guard.Tuple{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh"}

func runOne(t *testing.T, tree guard.Tree, tuple guard.Tuple) guard.TupleResult {
	t.Helper()
	return legEnv(t, tree).RunTuple(context.Background(), tuple)
}

// TestReplayVariantIsLabelledByTheScriptItRan: a replay tuple's fresh half runs c.Steps and the replay half c.Replay.Steps, so `equal_across: fresh`
// compares two different calls rather than the variant against itself. This is the leg-level half of TestReplayRunsEachHalfOnItsOwnScript.
func TestReplayVariantIsLabelledByTheScriptItRan(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "replay"}
	variant := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Steps = []guard.Step{{Op: "version"}}
		c.Replay.Steps = []guard.Step{{Op: "now"}}
		c.Want.Outcomes = []guard.Outcome{{Kind: "ok", EqualAcross: []guard.Mode{"fresh"}}}
	})
	got := runOne(t, variant, tuple)
	if !slices.ContainsFunc(got.Failed, func(d guard.Departure) bool {
		return strings.Contains(string(d.Observed), "replayed") && strings.Contains(string(d.Observed), "the fresh run read")
	}) {
		t.Errorf("the fresh half was not observed as having read a different value: %v", got.Failed)
	}
	// The same case with no variant records the two equal values the case asserts, so the departure above is the variant's doing.
	same := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Want.Outcomes = []guard.Outcome{{Kind: "ok", EqualAcross: []guard.Mode{"fresh"}}}
	})
	if got := runOne(t, same, tuple); slices.ContainsFunc(got.Failed, func(d guard.Departure) bool {
		return strings.Contains(string(d.Observed), "the fresh run read")
	}) {
		t.Errorf("clean twin: %v", got.Failed)
	}
}

// TestDivergeReplayIsAsserted: `expect: diverge` runs the replay variant and the tuple fails when no divergence is reported. With a variant that
// swaps the recorded service call the engine reports one; with the recorded script it reports none, so the assertion is not vacuous.
func TestDivergeReplayIsAsserted(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/lookup-then-write", Mode: "replay"}
	const noDivergence = "the replay asked for a different call and the engine reported no divergence"
	diverging := editCase(t, tree, "side-effect-recorded", "side-effect-recorded/lookup-then-write", func(c *guard.Case) {
		c.Replay.Expect = "diverge"
		c.Replay.Steps = []guard.Step{c.Steps[0], {Op: "service", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"other"`)}}}
	})
	if got := runOne(t, diverging, tuple); got.Status == guard.StatusUnmeasured {
		t.Fatalf("the diverging replay did not run: %s", got.Reason)
	} else if slices.ContainsFunc(got.Failed, func(d guard.Departure) bool {
		return d.Assertion == "result" && string(d.Observed) == `"`+noDivergence+`"`
	}) {
		t.Errorf("the swapped call was not reported as a divergence: %v", got.Failed)
	}
	identical := editCase(t, tree, "side-effect-recorded", "side-effect-recorded/lookup-then-write", func(c *guard.Case) {
		c.Replay.Expect = "diverge"
		c.Replay.Steps = c.Steps
	})
	if got := runOne(t, identical, tuple); got.Status != guard.StatusFail || !strings.Contains(got.Reason, noDivergence) {
		t.Errorf("a diverge case whose variant is the recorded script: %s %q", got.Status, got.Reason)
	}
}

// TestDivergeReplayWithoutAMessageIsAsserted: a call whose adapter carries no message (a send answers error 1 and nothing else) reports its
// divergence only as the recorded step failing, so the runner asserts that channel. The negative control is the recorded script as the variant: it
// replays `ok` and the tuple still fails naming no divergence, so the outcome channel is not vacuous.
func TestDivergeReplayWithoutAMessageIsAsserted(t *testing.T) {
	tree := loadTree(t)
	const noDivergence = "the replay asked for a different call and the engine reported no divergence"
	tuple := guard.Tuple{SDK: "go", Call: "durable-send", Case: "send/diverge", Mode: "replay"}
	if got := runOne(t, tree, tuple); got.Status == guard.StatusUnmeasured {
		t.Fatalf("the diverging replay did not run: %s", got.Reason)
	} else if slices.ContainsFunc(got.Failed, func(d guard.Departure) bool { return string(d.Observed) == `"`+noDivergence+`"` }) {
		t.Errorf("the swapped operation was not reported as a divergence: %v", got.Failed)
	}
	identical := editCase(t, tree, "durable-send", "send/diverge", func(c *guard.Case) {
		c.Replay.Steps = c.Steps
	})
	if got := runOne(t, identical, tuple); got.Status != guard.StatusFail || !strings.Contains(got.Reason, noDivergence) {
		t.Errorf("a diverge case whose variant is the recorded script: %s %q", got.Status, got.Reason)
	}
}

// TestDivergeWithoutTextRequiresTheDivergencesOwnCode: the outcome channel is only evidence of a divergence if the failure is the divergence's. A
// divergence is packed as code 1 (engine/replay_divergence.go's reportReplayDivergence), so a dispatch recording 4 -- a typo'd argument refused
// before the replay -- is not a divergence, while an adapter that records no code at all (run_detached, start_detached) is still accepted.
//
// Code 0 is evidence only for a component dispatch (`wit:` identity): a component's err(failed) over a simple word records the call-failure's
// code 0, but on the core ABI code 0 is the success word (engine/wasmtime_hostbudget.go:240-241), so a core dispatch answering 0 must not
// let a guest that raised for another reason pass as a diverged replay (cleat#5176 review).
func TestDivergeWithoutTextRequiresTheDivergencesOwnCode(t *testing.T) {
	fresh := observation{outcomes: []GuestOutcome{{Path: "0", Kind: guard.OK}}}
	replay := func(identity string, abiCode *uint32) observation {
		return observation{
			outcomes: []GuestOutcome{{Path: "0", Kind: guard.Raised}},
			tokens:   guard.TokenResult{Inside: map[string][]guard.Dispatch{"0": {{Kind: "dispatch", Identity: identity, ABICode: abiCode}}}},
		}
	}
	code := func(n uint32) *uint32 { return &n }
	if !divergedWithoutText(fresh, replay("core:cleat_durable_send", code(1))) {
		t.Error("a divergence recorded as code 1 was not accepted")
	}
	if !divergedWithoutText(fresh, replay("core:cleat_run_detached", nil)) {
		t.Error("a divergence whose adapter records no code was not accepted")
	}
	// A component's err(failed) over a simple word records the call-failure's code 0, not the word's 1 (cleat#5176).
	if !divergedWithoutText(fresh, replay("wit:durable-delete-cron", code(0))) {
		t.Error("a divergence a component records as the call-failure's code 0 was not accepted")
	}
	// On the core ABI code 0 is the success word, so a core dispatch answering 0 is not divergence evidence.
	if divergedWithoutText(fresh, replay("core:cleat_durable_send", code(0))) {
		t.Error("a core dispatch answering code 0 (success) was read as a divergence")
	}
	if divergedWithoutText(fresh, replay("core:cleat_durable_send", code(4))) {
		t.Error("a code-4 refusal was read as a divergence")
	}
}

// TestReplayExpectIsNamedNotGuessed: the design's four values map onto the runner's modes, and anything else is UNMEASURED by name rather than run as
// a recorded replay.
func TestReplayExpectIsNamedNotGuessed(t *testing.T) {
	for _, tc := range []struct {
		expect string
		want   ReplayMode
		err    bool
	}{
		{"", Recorded, false}, {"recorded", Recorded, false}, {"reenter", Reenter, false}, {"diverge", Diverge, false},
		{"wake", Wake, false}, {"recored", "", true},
	} {
		got, err := replayMode(&guard.Replay{Expect: tc.expect})
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("replay.expect %q: %q, %v", tc.expect, got, err)
		}
	}
	if got, err := replayMode(nil); err != nil || got != Recorded {
		t.Errorf("no replay block: %q, %v", got, err)
	}
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/lookup-then-write", Mode: "replay"}
	typo := editCase(t, tree, "side-effect-recorded", "side-effect-recorded/lookup-then-write", func(c *guard.Case) { c.Replay.Expect = "recored" })
	if got := runOne(t, typo, tuple); got.Status != guard.StatusUnmeasured || !strings.Contains(got.Reason, `replay.expect "recored"`) {
		t.Errorf("a typo: %s %q", got.Status, got.Reason)
	}
}

// TestEffectsAreCheckedWithoutABlock: a case that names no boundary still has every access checked, so an access it did not anticipate is a named
// difference (section 3.5) rather than silence.
func TestEffectsAreCheckedWithoutABlock(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/lookup-then-write", Mode: "fresh"}
	if got := runOne(t, tree, tuple); got.Status != guard.StatusPass {
		t.Fatalf("the unedited case: %s %s", got.Status, got.Reason)
	}
	blockless := editCase(t, tree, "side-effect-recorded", "side-effect-recorded/lookup-then-write", func(c *guard.Case) { c.Want.Effects = nil })
	got := runOne(t, blockless, tuple)
	if got.Status != guard.StatusFail || !strings.Contains(got.Reason, "effects.service") || !strings.Contains(got.Reason, "boundary service has 1 access the case did not name") {
		t.Errorf("no effects block: %s %q", got.Status, got.Reason)
	}
}

// TestUnrecordedEffectIsUnmeasured: an effect asserted on a boundary with no recorder would be compared against nothing, so the tuple is UNMEASURED
// and never a pass on zero evidence.
func TestUnrecordedEffectIsUnmeasured(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh"}
	clock := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Want.Effects = guard.Effects{"clock": {}}
	})
	got := runOne(t, clock, tuple)
	if got.Status != guard.StatusUnmeasured || !strings.Contains(got.Reason, "boundary clock is named in want.effects and the runner records no accesses to it") {
		t.Errorf("an unrecorded boundary: %s %q", got.Status, got.Reason)
	}
	if got := runOne(t, tree, tuple); got.Status != guard.StatusPass {
		t.Errorf("clean twin: %s %s", got.Status, got.Reason)
	}
}

// TestAssertionDepartures: each want-side assertion that is wrong produces its named departure, on a case that passes unedited.
func TestAssertionDepartures(t *testing.T) {
	tree := loadTree(t)
	if got := runOne(t, tree, versionFresh); got.Status != guard.StatusPass {
		t.Fatalf("the unedited case does not pass: %s %s", got.Status, got.Reason)
	}
	wrongKind := json.RawMessage(`2`)
	cases := []struct {
		name string
		edit func(*guard.Case)
		want string
	}{
		{"value", func(c *guard.Case) {
			c.Want.Outcomes = []guard.Outcome{{Kind: "ok", Value: wrongKind}, c.Want.Outcomes[1]}
		}, "outcome@0.value"},
		{"kind", func(c *guard.Case) { c.Want.Outcomes = []guard.Outcome{{Kind: "raised"}, c.Want.Outcomes[1]} }, "outcome@0.kind"},
		{"effects", func(c *guard.Case) { c.Want.Effects = guard.Effects{"service": {"svc/other"}} }, "effects.service"},
		{"suspended", func(c *guard.Case) { c.Want.Suspended = &guard.Suspension{ReasonContains: "never"} }, "suspended"},
		{"trace", func(c *guard.Case) {
			trace := c.Want.Trace["fresh"]
			trace.Sequence = append([]string{"open 0", "0 version", "close 0"}, "open 9")
			c.Want.Trace = map[guard.Mode]guard.Trace{"fresh": trace, "replay": c.Want.Trace["replay"]}
		}, "trace"},
		{"history", func(c *guard.Case) {
			c.Want.History = []map[string]json.RawMessage{{"n": json.RawMessage(`0`), "event_type": json.RawMessage(`"no_such_event"`)}}
		}, "history.0.event_type"},
		{"shape", func(c *guard.Case) {
			c.Want.Outcomes = []guard.Outcome{{Kind: "ok", Shape: "uuid"}, c.Want.Outcomes[1]}
		}, "result"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runOne(t, editCase(t, tree, "durable-version", "version/value", tc.edit), versionFresh)
			if got.Status != guard.StatusFail || !strings.Contains(got.Reason, tc.want) {
				t.Errorf("status %s, reason %q, want a fail naming %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}

// TestU64ShapeHoldsOnARealGuestAnswer: the Go guest's durable-version answer is an unquoted integer, so the stricter u64 grammar (cleat#5255)
// still passes a real run. The refused rows are in shape_test.go; this is the positive that goes through the guest.
func TestU64ShapeHoldsOnARealGuestAnswer(t *testing.T) {
	tree := loadTree(t)
	edited := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Want.Outcomes = []guard.Outcome{{Kind: "ok", Shape: "u64"}, c.Want.Outcomes[1]}
	})
	if got := runOne(t, edited, versionFresh); got.Status != guard.StatusPass {
		t.Errorf("u64 shape on a real version answer: %s %s", got.Status, got.Reason)
	}
}

// TestLedgerWiredToLeg: a tuple whose failed set equals its ledger entry is known; one extra failure makes it fail.
func TestLedgerWiredToLeg(t *testing.T) {
	tree := loadTree(t)
	wrong := func(c *guard.Case) {
		c.Want.Outcomes = []guard.Outcome{{Kind: "ok", Value: json.RawMessage(`2`)}, c.Want.Outcomes[1]}
	}
	edited := editCase(t, tree, "durable-version", "version/value", wrong)
	entry := guard.LedgerEntry{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh", Issue: 1,
		Departures: []guard.Departure{{Assertion: "outcome@0.value", Observed: json.RawMessage(`1`)}}}
	known := cloneTree(edited)
	known.Ledger.Entries = append(known.Ledger.Entries, entry)
	if got := runOne(t, known, versionFresh); got.Status != guard.StatusKnown {
		t.Errorf("exact match: %s %s", got.Status, got.Reason)
	}
	extra := editCase(t, known, "durable-version", "version/value", func(c *guard.Case) {
		wrong(c)
		c.Want.Effects = guard.Effects{"service": {"svc/other"}}
	})
	got := runOne(t, extra, versionFresh)
	if got.Status != guard.StatusFail || !strings.Contains(got.Reason, "unlisted failure effects.service") {
		t.Errorf("one extra failure: %s %s", got.Status, got.Reason)
	}
}

// TestSideEffectInStepPattern: with the in-step entry the lookup-then-write step passes fresh and replay; with it removed the second dispatch is a
// `!core:cleat_side_effect` token and the tuple fails there.
func TestSideEffectInStepPattern(t *testing.T) {
	tree := loadTree(t)
	fresh := guard.Tuple{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/lookup-then-write", Mode: "fresh"}
	replay := fresh
	replay.Mode = "replay"
	for _, tuple := range []guard.Tuple{fresh, replay} {
		if got := runOne(t, tree, tuple); got.Status != guard.StatusPass {
			t.Errorf("%s: %s %s", tuple, got.Status, got.Reason)
		}
	}
	without := cloneTree(tree)
	goEntry := without.Inventory.SDKs["go"]
	goEntry.Ambient.InStep = nil
	without.Inventory.SDKs["go"] = goEntry
	got := runOne(t, without, fresh)
	if got.Status != guard.StatusFail || !strings.Contains(got.Reason, "!core:cleat_side_effect") {
		t.Errorf("without the in-step entry: %s %s", got.Status, got.Reason)
	}
	// The replay of the same case dispatches the lookup alone, so it needs no entry.
	if got := runOne(t, without, replay); got.Status != guard.StatusPass {
		t.Errorf("replay without the entry: %s %s", got.Status, got.Reason)
	}
}

// TestUnsupportedBeforeTokens: once a tuple is unsupported nothing on the want side is evaluated, so a deliberately wrong `want` still reports
// unsupported, and ApplyUnsupported alone turns it into a failure when the identity was not declared.
func TestUnsupportedBeforeTokens(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "uuid", Case: "uuid/same-seed-same-value", Mode: "fresh"}
	garbage := editCase(t, tree, "uuid", "uuid/same-seed-same-value", func(c *guard.Case) {
		c.Want.Outcomes = []guard.Outcome{{Kind: "raised"}}
		c.Want.Effects = guard.Effects{"service": {"nothing"}}
		c.Want.Suspended = &guard.Suspension{ReasonContains: "x"}
		c.Want.Trace = map[guard.Mode]guard.Trace{"fresh": {Sequence: []string{"open 7", "end failed"}, Omitted: []string{}}}
	})
	got := runOne(t, garbage, tuple)
	if got.Status != guard.StatusUnsupported || len(got.Failed) != 0 {
		t.Fatalf("a wrong want must not be evaluated once the tuple is unsupported: %s %v", got.Status, got.Failed)
	}
	final, violations := ApplyUnsupported(garbage, "go", []guard.TupleResult{got})
	if final[0].Status != guard.StatusUnsupported || len(violations) != 0 {
		t.Errorf("declared: %s %v", final[0].Status, violations)
	}
	undeclared := cloneTree(garbage)
	goEntry := undeclared.Inventory.SDKs["go"]
	goEntry.ExpectedUnsupported = maps.Clone(goEntry.ExpectedUnsupported)
	delete(goEntry.ExpectedUnsupported, "core:cleat_uuid")
	undeclared.Inventory.SDKs["go"] = goEntry
	final, _ = ApplyUnsupported(undeclared, "go", []guard.TupleResult{got})
	if final[0].Status != guard.StatusFail || !strings.Contains(final[0].Reason, "unexpected unsupported: go has no binding for core:cleat_uuid (op uuid, step ") || !strings.Contains(final[0].Reason, ", case uuid/same-seed-same-value)") {
		t.Errorf("undeclared: %s %q", final[0].Status, final[0].Reason)
	}
}

func unsupportedTuple(call, caseID, op, path string, outcome guard.OutcomeKind) guard.TupleResult {
	return guard.TupleResult{Tuple: guard.Tuple{SDK: "go", Call: call, Case: caseID, Mode: "fresh"}, Status: guard.StatusUnsupported,
		Steps: []guard.StepResult{{Path: path, Op: op, Outcome: outcome}}}
}

// TestWorkingBindingRemoved: the Go guest has no `version` arm while cases/durable-version.json and its tuples are present: every tuple reports
// unsupported, and with Go's expected_unsupported empty the leg fails naming the identity, op, step and case. With the entry declared and listed
// pending with the same issue, nothing fails.
func TestWorkingBindingRemoved(t *testing.T) {
	tree := loadTree(t)
	removed := cloneTree(tree)
	goEntry := removed.Inventory.SDKs["go"]
	goEntry.ExpectedUnsupported = map[string]string{}
	removed.Inventory.SDKs["go"] = goEntry
	tr := unsupportedTuple("durable-version", "version/value", "version", "0", guard.Unsupported)
	final, violations := ApplyUnsupported(removed, "go", []guard.TupleResult{tr})
	if final[0].Status != guard.StatusFail || len(violations) != 0 || final[0].Reason != "unexpected unsupported: go has no binding for core:cleat_version (op version, step 0, case version/value)" {
		t.Errorf("%s %q %v", final[0].Status, final[0].Reason, violations)
	}
	declared := cloneTree(tree)
	goEntry = declared.Inventory.SDKs["go"]
	goEntry.ExpectedUnsupported = map[string]string{"core:cleat_version": "pending: the Go guest has no version arm #1"}
	declared.Inventory.SDKs["go"] = goEntry
	if final, violations := ApplyUnsupported(declared, "go", []guard.TupleResult{tr}); final[0].Status != guard.StatusUnsupported || len(violations) != 0 {
		t.Errorf("declared: %s %v", final[0].Status, violations)
	}
}

// TestStaleExpectedGap: Go declares core:cleat_version and its tuples pass, so the declaration is stale.
func TestStaleExpectedGap(t *testing.T) {
	tree := cloneTree(loadTree(t))
	goEntry := tree.Inventory.SDKs["go"]
	goEntry.ExpectedUnsupported = map[string]string{"core:cleat_version": "pending: the Go guest has no version arm #1"}
	tree.Inventory.SDKs["go"] = goEntry
	pass := guard.TupleResult{Tuple: versionFresh, Status: guard.StatusPass}
	_, violations := ApplyUnsupported(tree, "go", []guard.TupleResult{pass})
	if len(violations) != 1 || !strings.Contains(violations[0], "stale: go binds core:cleat_version") || !strings.Contains(violations[0], "delete the expected_unsupported entry") {
		t.Errorf("%v", violations)
	}
}

// TestDeclaredGapInHelper: json_parse is declared unsupported on Go; a case credits `version` at step 0 and uses json_parse at step 1. The tuple
// fails naming the helper, because a declaration excuses a gap in the call under test and never one in the scaffolding around it. With only the
// credited step unsupported and its identity declared, the tuple is unsupported.
func TestDeclaredGapInHelper(t *testing.T) {
	tree := editCase(t, loadTree(t), "durable-version", "version/value", func(c *guard.Case) {
		c.ID = "version/replay-helper"
		c.Steps = []guard.Step{{Op: "version"}, {Op: "json_parse"}}
		c.Credits = []guard.Credit{{Outcome: "R.recorded", Step: "0"}}
	})
	// The edit renamed the case in place, so the file now holds version/replay-helper where version/value was.
	tuple := guard.Tuple{SDK: "go", Call: "durable-version", Case: "version/replay-helper", Mode: "fresh"}
	both := guard.TupleResult{Tuple: tuple, Status: guard.StatusUnsupported, Steps: []guard.StepResult{
		{Path: "0", Op: "version", Outcome: guard.Unsupported}, {Path: "1", Op: "json_parse", Outcome: guard.Unsupported}}}
	goEntry := tree.Inventory.SDKs["go"]
	goEntry.ExpectedUnsupported = maps.Clone(goEntry.ExpectedUnsupported)
	goEntry.ExpectedUnsupported["core:cleat_version"] = "pending: no version arm #1"
	tree.Inventory.SDKs["go"] = goEntry
	final, _ := ApplyUnsupported(tree, "go", []guard.TupleResult{both})
	want := "helper op json_parse is declared unsupported on go (core:cleat_json_parse) and is used by case version/replay-helper step 1, which no credit names; the case's credits (R.recorded of durable-version) cannot be earned on go"
	if final[0].Status != guard.StatusFail || final[0].Reason != want {
		t.Errorf("%s\n got %q\nwant %q", final[0].Status, final[0].Reason, want)
	}
	onlyCredited := guard.TupleResult{Tuple: tuple, Status: guard.StatusUnsupported, Steps: []guard.StepResult{
		{Path: "0", Op: "version", Outcome: guard.Unsupported}, {Path: "1", Op: "json_parse", Outcome: guard.OK}}}
	if final, _ := ApplyUnsupported(tree, "go", []guard.TupleResult{onlyCredited}); final[0].Status != guard.StatusUnsupported {
		t.Errorf("only the credited step unsupported: %s %q", final[0].Status, final[0].Reason)
	}
}

// TestCreditLayerNamed: every credit of a passing tuple yields one CreditResult with the layer that earned it, and a recorded layer that disagrees
// with the raw dispatches is named by the guard.
func TestCreditLayerNamed(t *testing.T) {
	tree := loadTree(t)
	tr := runOne(t, tree, versionFresh)
	if tr.Status != guard.StatusPass {
		t.Fatalf("%s %s", tr.Status, tr.Reason)
	}
	got := ApplyCredits(tree, []guard.TupleResult{tr})
	if len(got[0].Credits) != 2 || got[0].Credits[0] != (guard.CreditResult{Outcome: "S.value", Step: "0", Layer: "host"}) || got[0].Credits[1] != (guard.CreditResult{Outcome: "R.recorded", Step: "0", Layer: "host"}) {
		t.Fatalf("credits = %+v, want S.value and R.recorded at step 0, each earned by the host layer", got[0].Credits)
	}
	bad := got[0]
	bad.Credits = []guard.CreditResult{{Outcome: "S.value", Step: "0", Layer: "sdk"}}
	header := guard.Header{SDK: "go", Schema: guard.ResultsSchema}
	violations := guard.CheckResults(tree, []guard.Results{{Header: header, Tuples: []guard.TupleResult{bad}}})
	if !slices.ContainsFunc(violations, func(v string) bool {
		return strings.Contains(v, "recorded layer sdk disagrees with the raw dispatches (one dispatch inside step 0)")
	}) {
		t.Errorf("a wrong recorded layer was not named: %v", violations)
	}
	clean := guard.CheckResults(tree, []guard.Results{{Header: header, Tuples: got}})
	for _, v := range clean {
		if strings.Contains(v, "layer") {
			t.Errorf("clean twin: %s", v)
		}
	}
	// An unsupported or failing tuple earns nothing.
	unsupported := tr
	unsupported.Status = guard.StatusUnsupported
	if got := ApplyCredits(tree, []guard.TupleResult{unsupported}); len(got[0].Credits) != 0 {
		t.Errorf("an unsupported tuple earned %+v", got[0].Credits)
	}
}

// TestLegFailureSurface: an outcome carrying a field outside the SDK's failure surface fails the tuple by name. The aggregate half is the merged
// TestUnsupportedAndFailureSurface.
func TestLegFailureSurface(t *testing.T) {
	tree := loadTree(t)
	// An SDK whose surface is `text` alone, set on this test's own tree so the test does not depend on which SDK is text-only
	// this month (TypeScript was, until cleat#5196). `typescript` is only the name of the fixture entry.
	text := tree.Inventory.SDKs["typescript"]
	text.FailureSurface = []string{"text"}
	tree.Inventory.SDKs["typescript"] = text
	code, boom := 4, "boom"
	o := observation{outcomes: []GuestOutcome{{Path: "0", Op: "call", Kind: guard.Raised, Code: &code, Text: &boom}}}
	ts := (&Env{Tree: tree, SDK: "typescript"}).failureSurface(o)
	if len(ts) != 1 || ts[0].Assertion != "outcome@0.code" || !strings.Contains(string(ts[0].Observed), "field code outside typescript's failure surface") {
		t.Errorf("a text-only surface: %+v", ts)
	}
	if got := (&Env{Tree: tree, SDK: "go"}).failureSurface(o); len(got) != 0 {
		t.Errorf("go exposes code and text: %+v", got)
	}
}

// TestProbeRealGuestSteps: the probe runs `[log "probe"]` through the real Go guest and passes; the guest asked to drop its brackets on the replay run
// only makes the leg UNMEASURED, naming the missing `open 0`.
func TestProbeRealGuestSteps(t *testing.T) {
	tree := loadTree(t)
	wasm, err := BuildGoGuest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	u, err := RunProbe(context.Background(), tree, "go", wasm, wasm, "probe", ProbeScript("probe", false), ProbeScript("probe", false))
	if err != nil || u != nil {
		t.Fatalf("clean probe: %v %v", u, err)
	}
	u, err = RunProbe(context.Background(), tree, "go", wasm, wasm, "probe", ProbeScript("probe", false), ProbeScript("probe", true))
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || !strings.Contains(u.Reason, "the bracket probe's replay tokens differ") || !strings.Contains(u.Reason, "`open 0`") {
		t.Errorf("brackets dropped on replay: %v", u)
	}
}

// TestFromGuestSide: the guest resolves a `$from` from an `ok` producer, and a non-ok producer makes the step raise the design's text, which the leg
// turns into UNMEASURED naming the path. The runner never resolves a value. It runs through every SDK's script guest this slice has: the case
// edit is guest-agnostic, and the Python and TypeScript guests' `$from` paths need the same red-before as the Go guest's.
func TestFromGuestSide(t *testing.T) {
	for _, sdk := range []string{"go", "python", "csharp", "typescript", "rust"} {
		t.Run(sdk, func(t *testing.T) { fromGuestSide(t, sdk) })
	}
}

func fromGuestSide(t *testing.T, sdk string) {
	t.Helper()
	ctx := context.Background()
	tree := loadTree(t)
	withFrom := func(producer guard.Step) guard.Tree {
		return editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
			c.Steps = []guard.Step{producer, {Op: "service", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"op"`), "request": json.RawMessage(`{"$from":"0"}`)}}}
		})
	}
	var (
		wasm []byte
		err  error
	)
	switch sdk {
	case "go":
		wasm, err = BuildGoGuest(ctx)
	case "python":
		if missing := missingPythonTools(); missing != "" {
			if toolchainRequired("python") {
				t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the Python guest toolchain is not installed: " + missing)
		}
		wasm, err = BuildPythonGuest(ctx)
	case "csharp":
		requireCSharpGuest(t)
		wasm, err = BuildCSharpGuest(ctx)
	case "typescript":
		root, rootErr := RepoRoot()
		if rootErr != nil {
			t.Fatal(rootErr)
		}
		if missing := MissingTypeScriptTools(root); missing != "" {
			if toolchainRequired("typescript") {
				t.Fatalf("the TypeScript guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the TypeScript guest toolchain is not installed: " + missing)
		}
		wasm, err = BuildTypeScriptGuest(ctx)
	case "rust":
		wasm = rustGuestOrSkip(t)
	}
	if err != nil {
		t.Fatalf("building the %s script guest: %v", sdk, err)
	}
	steps := withFrom(guard.Step{Op: "version"}).Cases["tests/hostcalls/cases/durable-version.json"].Cases[0].Steps
	obs, err := Run(ctx, wasm, Input{Nonce: "n", Args: scriptInput("n", false, steps)})
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := ParseOutcomes(obs.Result)
	if err != nil || len(outcomes) != 2 || outcomes[1].Kind != guard.OK {
		t.Fatalf("an ok producer: %+v %v", outcomes, err)
	}
	if got := keysOf(obs.Accesses, "service"); !slices.Equal(got, []string{"svc/op"}) {
		t.Errorf("service accesses %v", got)
	}
	// A producer that is not ok (a poll that found nothing): the guest raises, and the tuple is UNMEASURED.
	bad := withFrom(guard.Step{Op: "poll_signal", Args: map[string]json.RawMessage{"name": json.RawMessage(`"none"`)}})
	got := (&Env{Tree: bad, SDK: sdk, Wasm: wasm}).RunTuple(ctx, guard.Tuple{SDK: sdk, Call: "durable-version", Case: "version/value", Mode: "fresh"})
	if got.Status != guard.StatusUnmeasured || !strings.Contains(got.Reason, "`$from 0` is not ok: step 0 ended not_found") {
		t.Errorf("%s %q", got.Status, got.Reason)
	}
}

// TestRaisedStepIsBracketed: a step whose arm raises records a `raised` outcome and still emits both of its
// brackets, with no dispatch between them (design section 5.4: an SDK-layer refusal dispatches nothing, and "in
// the raw trace there is no dispatch of any kind between open p and close p"). It is the Go guest's behaviour,
// and every SDK guest must match it: S4's refusal and timeout cases run the same shared expectations through
// each guest. The raise here is a `$from` naming a step that ended `not_found`, which is resolved before the
// step dispatches anything.
func TestRaisedStepIsBracketed(t *testing.T) {
	for _, sdk := range []string{"go", "python", "csharp", "typescript", "rust"} {
		t.Run(sdk, func(t *testing.T) { raisedStepIsBracketed(t, sdk) })
	}
}

func raisedStepIsBracketed(t *testing.T, sdk string) {
	t.Helper()
	ctx := context.Background()
	tree := loadTree(t)
	var (
		wasm []byte
		err  error
	)
	switch sdk {
	case "go":
		wasm, err = BuildGoGuest(ctx)
	case "python":
		if missing := missingPythonTools(); missing != "" {
			if toolchainRequired("python") {
				t.Fatalf("the Python guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the Python guest toolchain is not installed: " + missing)
		}
		wasm, err = BuildPythonGuest(ctx)
	case "csharp":
		requireCSharpGuest(t)
		wasm, err = BuildCSharpGuest(ctx)
	case "typescript":
		root, rootErr := RepoRoot()
		if rootErr != nil {
			t.Fatal(rootErr)
		}
		if missing := MissingTypeScriptTools(root); missing != "" {
			if toolchainRequired("typescript") {
				t.Fatalf("the TypeScript guest toolchain is not installed (%s) and %s is declared", missing, envToolchains)
			}
			t.Skip("the TypeScript guest toolchain is not installed: " + missing)
		}
		wasm, err = BuildTypeScriptGuest(ctx)
	case "rust":
		wasm = rustGuestOrSkip(t)
	}
	if err != nil {
		t.Fatalf("building the %s script guest: %v", sdk, err)
	}
	steps := []guard.Step{
		{Op: "poll_signal", Args: map[string]json.RawMessage{"name": json.RawMessage(`"none"`)}},
		{Op: "service", Args: map[string]json.RawMessage{
			"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"op"`), "request": json.RawMessage(`{"$from":"0"}`),
		}},
	}
	obs, err := Run(ctx, wasm, Input{Nonce: "raised", Args: scriptInput("raised", false, steps)})
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := ParseOutcomes(obs.Result)
	if err != nil || len(outcomes) != 2 || outcomes[1].Kind != guard.Raised {
		t.Fatalf("the raising step's outcome: %+v %v", outcomes, err)
	}
	if outcomes[1].Text == nil || !strings.Contains(*outcomes[1].Text, "$from 0 is not ok") {
		t.Errorf("the raised text: %v", outcomes[1].Text)
	}
	tokens := guard.BuildTokens(tree, sdk, []guard.ScriptStep{{Path: "0", Op: "poll_signal"}, {Path: "1", Op: "service"}}, obs.Raw).Tokens
	want := []string{"open 0", "0 poll_signal", "close 0", "open 1", "close 1", "return", "end completed"}
	if !slices.Equal(tokens, want) {
		t.Errorf("raised step tokens = %q, want %q: a raising arm still closes its bracket, with no dispatch in between", tokens, want)
	}
}

// TestLogStepNonceOnlyBracketsNoCredit: a `log` step whose text carries the run's bracket prefix is a bracket carrier and never the step's own
// dispatch, so it earns no durable-log credit.
func TestLogStepNonceOnlyBracketsNoCredit(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "durable-log", Case: "log/emits-once", Mode: "fresh"}
	carrier := editCase(t, tree, "durable-log", "log/emits-once", func(c *guard.Case) {
		c.Steps = []guard.Step{{Op: "log", Args: map[string]json.RawMessage{"message": mustJSON(BracketPrefix(Nonce(tuple)) + "open/9")}}, c.Steps[1]}
	})
	got := runOne(t, carrier, tuple)
	credited := ApplyCredits(carrier, []guard.TupleResult{got})
	if credited[0].Status == guard.StatusPass {
		t.Errorf("a bracket-prefixed log step passed with credits %+v", credited[0].Credits)
	}
	if clean := ApplyCredits(tree, []guard.TupleResult{runOne(t, tree, tuple)}); clean[0].Status != guard.StatusPass || len(clean[0].Credits) != 2 {
		t.Errorf("the plain log step: %s %+v", clean[0].Status, clean[0].Credits)
	}
}

// TestPollNotFound: the host answers a poll with one string and "" is not found on both ABIs, so the guest maps "" to `not_found` and anything else
// to `ok`. The signal and cancellation stores are the only difference between the two answers.
func TestPollNotFound(t *testing.T) {
	wasm, err := BuildGoGuest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	steps := []guard.Step{{Op: "poll_signal", Args: map[string]json.RawMessage{"name": json.RawMessage(`"a"`)}}, {Op: "poll_cancellation"}, {Op: "poll_update"}}
	kinds := func(in Input) []guard.OutcomeKind {
		in.Nonce, in.Args = "n", scriptInput("n", false, steps)
		obs, err := Run(context.Background(), wasm, in)
		if err != nil {
			t.Fatal(err)
		}
		outcomes, err := ParseOutcomes(obs.Result)
		if err != nil {
			t.Fatal(err)
		}
		var out []guard.OutcomeKind
		for _, o := range outcomes {
			out = append(out, o.Kind)
		}
		return out
	}
	if got := kinds(Input{}); !slices.Equal(got, []guard.OutcomeKind{guard.NotFound, guard.NotFound, guard.NotFound}) {
		t.Errorf("nothing pending anywhere: %v", got)
	}
	signals, updates := NewSignalStore(), NewUpdateStore()
	signals.Deliver("a", `{"x":1}`)
	signals.SeedCancel("stop")
	updates.Enqueue("r1", "u", `{}`)
	if got := kinds(Input{Signals: signals, Updates: updates}); !slices.Equal(got, []guard.OutcomeKind{guard.OK, guard.OK, guard.OK}) {
		t.Errorf("everything pending: %v", got)
	}
}

// TestSignalStoreFake: a poll peeks and consumes nothing, an unknown name is not found, and every access is logged under the `signal_store` boundary.
func TestSignalStoreFake(t *testing.T) {
	ctx := context.Background()
	log := &AccessLog{}
	s := NewSignalStore()
	s.Log = log
	s.Deliver("a", "p1")
	s.Deliver("a", "p2")
	for i := 0; i < 2; i++ {
		d, found, err := s.PollSignal(ctx, "w", "a")
		if err != nil || !found || d.Payload != "p1" {
			t.Fatalf("poll %d: %+v %v %v: the oldest delivery, not consumed", i, d, found, err)
		}
	}
	if _, found, _ := s.PollSignal(ctx, "w", "other"); found {
		t.Error("an unknown name was found")
	}
	if cancelled, _, _ := s.PollCancellation(ctx, "w"); cancelled {
		t.Error("cancelled with no cancellation")
	}
	s.SeedCancel("why")
	if cancelled, reason, _ := s.PollCancellation(ctx, "w"); !cancelled || reason != "why" {
		t.Errorf("cancel: %v %q", cancelled, reason)
	}
	want := []string{"a", "a", "other"}
	if got := keysOf(log.All(), "signal_store"); len(got) < 3 || !slices.Equal(got[:3], want) {
		t.Errorf("signal_store accesses = %v, want %v first", got, want)
	}
}

// TestChildSeedThroughTheLeg: the real `durable-poll-child` d0 case. With the fake child store dropping its completion instant the tuple is
// UNMEASURED naming the instant; with the read-back's instant check switched off, as the self-test does, the run proceeds and answer@1 reads `failed`
// where the case states `completed`. Neither is ever a pass.
func TestChildSeedThroughTheLeg(t *testing.T) {
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "durable-poll-child", Case: "poll-child/answers-a-completed-child", Mode: "d0"}
	env := legEnv(t, tree)
	if got := env.RunTuple(context.Background(), tuple); got.Status != guard.StatusPass {
		t.Fatalf("the unmutated case: %s %s", got.Status, got.Reason)
	}
	env.DropCompletedAt = true
	got := env.RunTuple(context.Background(), tuple)
	if got.Status != guard.StatusUnmeasured || !strings.Contains(got.Reason, "GetChildCompletedAtMs ok=false, want S0-1000") {
		t.Errorf("a fake that drops the instant: %s %q", got.Status, got.Reason)
	}
	env.SkipInstantCheck = true
	got = env.RunTuple(context.Background(), tuple)
	if got.Status != guard.StatusFail || !strings.Contains(got.Reason, "answer@1") || !strings.Contains(got.Reason, "child is complete but has no completion timestamp") {
		t.Errorf("with the instant check off: %s %q", got.Status, got.Reason)
	}
}

// TestDropEmptyHostDrain: a host drain that ran no body is not compared, and one with a body is.
func TestDropEmptyHostDrain(t *testing.T) {
	for _, tc := range []struct {
		name         string
		observed, in []string
	}{
		{"empty drain before the end", []string{"open 0", "0 continue_as_new suspends", "close 0", "open 1", "1 service stop", "drain host", "end suspended continue_as_new"},
			[]string{"open 0", "0 continue_as_new suspends", "close 0", "open 1", "1 service stop", "end suspended continue_as_new"}},
		{"an empty drain before another suspension is kept", []string{"open 0", "0 sleep suspends", "close 0", "drain host", "end suspended sleep"},
			[]string{"open 0", "0 sleep suspends", "close 0", "drain host", "end suspended sleep"}},
		{"an empty drain before a completion is kept", []string{"open 0", "0 service", "close 0", "drain host", "end completed"},
			[]string{"open 0", "0 service", "close 0", "drain host", "end completed"}},
		{"no drain", []string{"open 0", "0 service", "close 0", "return", "end completed"}, []string{"open 0", "0 service", "close 0", "return", "end completed"}},
		{"a drain with a body is kept", []string{"open 1", "1 sleep refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended x"},
			[]string{"open 1", "1 sleep refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended x"}},
	} {
		if got := dropEmptyHostDrain(tc.observed); !slices.Equal(got, tc.in) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.in)
		}
	}
}

// TestUnsupportedStepsNeedsNoToolchain pins the three decisions that make a no-arm op `unsupported` on a guest that imports every identity (the
// TypeScript runtime does), with a synthetic observation: no guest is built, so it runs in a job with no TypeScript toolchain and in the Go and Python
// legs, where reverting the shared behaviour would otherwise be seen only by a leg that cannot run there.
//
//   - a defer-body step has no outcome of its own (only top-level steps write one), so a run that completes with ONE outcome still names it;
//   - the guest's own `unsupported` outcome is named first and the import test is not consulted on top of it;
//   - a step that never opened (no `Inside` entry) is never named, whatever the imports say.
func TestUnsupportedStepsNeedsNoToolchain(t *testing.T) {
	tree := loadTree(t)
	env := &Env{Tree: tree, SDK: "go", Imports: map[string]bool{}}
	target := env.target("await_child")
	name, ok := strings.CutPrefix(target, "core:")
	if !ok {
		t.Fatalf("await_child has no core identity on this table (%q): the test needs one", target)
	}
	steps := []guard.ScriptStep{{Path: "0", Op: "log"}, {Path: "1.0", Op: "await_child"}, {Path: "2", Op: "await_child"}}
	one := []GuestOutcome{{Path: "0", Op: "log", Kind: guard.OK}}
	opened := guard.TokenResult{Inside: map[string][]guard.Dispatch{"1.0": {}}}

	got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, outcomes: one, tokens: opened})
	if len(got) != 1 || !strings.Contains(got[0], "step 1.0") {
		t.Errorf("a defer-body step with no outcome, opened, on a module without its import: got %q, want exactly step 1.0 (step 2 never opened)", got)
	}
	env.Imports = map[string]bool{name: true}
	if got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, outcomes: one, tokens: opened}); len(got) != 0 {
		t.Errorf("a module that imports %s cannot be named unsupported for it: got %q", name, got)
	}
	env.Imports = map[string]bool{}
	own := []GuestOutcome{{Path: "0", Op: "log", Kind: guard.OK}, {Path: "2", Op: "await_child", Kind: guard.Unsupported}}
	got = env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, outcomes: own, tokens: opened})
	if len(got) != 1 || !strings.Contains(got[0], "step 2") {
		t.Errorf("the guest's own unsupported outcome decides alone: got %q, want exactly step 2", got)
	}
}

// TestUnsupportedStepsComponentNoArm pins the component half of the same rule (cleat#5206): a component leg has no import set (Imports is nil), so a
// defer-body step of an op the SDK has no arm for is named from NoArm, and only for an SDK that lists the op. Synthetic observation, no toolchain.
// No component SDK lists an op today (C# listed `defer_phase` until cleat#5206 gave it an arm, and `fetch` before cleat#5223), so the mechanism is
// pinned on an INJECTED C# entry, restored by t.Cleanup; the runner package has no t.Parallel(), so the injection is not seen by another test.
//
//   - the real table: C# `defer_phase` in a defer body that opened is NOT named, because C# has an arm (this row runs before the injection);
//   - with `defer_phase` injected: that step is named;
//   - the same step that never opened is not;
//   - an op the SDK has an arm for (`log`) is not, and neither is the injected op on an SDK whose NoArm does not list it.
func TestUnsupportedStepsComponentNoArm(t *testing.T) {
	tree := loadTree(t)
	env := &Env{Tree: tree, SDK: "csharp"}
	steps := []guard.ScriptStep{{Path: "1", Op: "defer_phase"}, {Path: "2", Op: "defer_phase"}, {Path: "3", Op: "log"}}
	opened := guard.TokenResult{Inside: map[string][]guard.Dispatch{"1": {}, "3": {}}}
	if got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, tokens: opened}); len(got) != 0 {
		t.Errorf("C# has a defer_phase arm, so nothing is named on the real table: got %q", got)
	}
	prev, had := NoArm["csharp"]
	t.Cleanup(func() {
		if had {
			NoArm["csharp"] = prev
		} else {
			delete(NoArm, "csharp")
		}
	})
	NoArm["csharp"] = []string{"defer_phase"}
	got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, tokens: opened})
	if len(got) != 1 || !strings.Contains(got[0], "op defer_phase step 1 ") {
		t.Errorf("an injected C# defer_phase that opened, no outcome, nil Imports: got %q, want exactly step 1 (step 2 never opened, log has an arm)", got)
	}
	env.SDK = "python"
	if got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, tokens: opened}); len(got) != 0 {
		t.Errorf("python's NoArm does not list defer_phase, so nothing is named: got %q", got)
	}
}

// TestUnsupportedStepsCoreNoArm pins the core half of the NoArm rule (cleat#5424): a core module can import an identity its guest has no arm for, and
// the step of such an op that opened in a defer body is then named from NoArm, exactly as on a component. Go's resumable arm calls HostCalls.WaitForEvent,
// so its module imports BOTH wait identities (wasm/usage.go:91-92) while the plain op has no arm (a permanent departure); without this rule Go's
// defer-scaffold tuples of the plain wait would read as a failure or UNMEASURED. Synthetic observation, real table, no toolchain.
//
//   - 1.0, the plain wait that opened: named;
//   - 1.1, the same op that never opened: not;
//   - 1.2, the resumable wait that opened: not, because Go has an arm for it (it is not in NoArm) and imports the identity.
func TestUnsupportedStepsCoreNoArm(t *testing.T) {
	tree := loadTree(t)
	env := &Env{Tree: tree, SDK: "go"}
	for _, op := range []string{"wait_for_event", "wait_for_event_resumable"} {
		name, ok := strings.CutPrefix(env.target(op), "core:")
		if !ok {
			t.Fatalf("%s has no core identity on go's table (%q): the test needs one", op, env.target(op))
		}
		if env.Imports == nil {
			env.Imports = map[string]bool{}
		}
		env.Imports[name] = true
	}
	steps := []guard.ScriptStep{{Path: "1.0", Op: "wait_for_event"}, {Path: "1.1", Op: "wait_for_event"}, {Path: "1.2", Op: "wait_for_event_resumable"}}
	opened := guard.TokenResult{Inside: map[string][]guard.Dispatch{"1.0": {}, "1.2": {}}}
	got := env.unsupportedSteps(guard.Tuple{}, guard.Case{}, observation{steps: steps, tokens: opened})
	if len(got) != 1 || !strings.Contains(got[0], "op wait_for_event step 1.0 ") {
		t.Errorf("a plain wait that opened in a defer body on a module that imports it: got %q, want exactly step 1.0", got)
	}
}

// TestParseHostAnswerBlocks: host.plugin, host.fetch and host.schedules each decode, each implies the store it answers through, and each refuses a shape
// the fakes could not honour by the key or member that is wrong. The fetch rows are the load-bearing ones: a bare string or a partial document would
// be raised by every binding's typed decode whether or not the answer was truncated, so the case could not tell the two apart.
func TestParseHostAnswerBlocks(t *testing.T) {
	ok, err := parseHost(guard.Host{
		Plugin:    json.RawMessage(`{"conformance/sized":"x","conformance/down":{"error":"nope"}}`),
		Fetch:     json.RawMessage(`{"GET http://h/a":{"status":200,"headers":{"Content-Type":"text/plain"},"body":"fetched"},"GET http://h/b":{"error":"unreachable"}}`),
		Schedules: json.RawMessage(`{"cron-a":{"workflow_name":"w","cron_expr":"* * * * *","input":"{}"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ok.Plugin || !ok.Fetcher || !ok.WorkflowStore {
		t.Errorf("a block did not imply its store: plugin=%v fetcher=%v workflow-store=%v", ok.Plugin, ok.Fetcher, ok.WorkflowStore)
	}
	if ok.PluginAnswers["conformance/sized"].Response != "x" || ok.PluginAnswers["conformance/down"].Err == nil {
		t.Errorf("plugin answers decoded as %+v", ok.PluginAnswers)
	}
	// The re-marshalled document is FetchAnswer's own bytes, so a fetch case that states the worker's document reads as the fake's default does.
	same, err := parseHost(guard.Host{Fetch: json.RawMessage(`{"GET http://h/a":` + FetchAnswer + `}`)})
	if err != nil || same.FetchAnswers["GET http://h/a"].Response != FetchAnswer {
		t.Errorf("the FetchAnswer literal re-marshalled as %q (%v), want it unchanged", same.FetchAnswers["GET http://h/a"].Response, err)
	}
	if a := ok.FetchAnswers["GET http://h/b"]; a.Err == nil || a.Err.Error() != "unreachable" || a.Response != "" {
		t.Errorf("the fetch error form decoded as %+v", a)
	}
	for _, tc := range []struct {
		name string
		host guard.Host
		want string
	}{
		{"a plugin key with no slash", guard.Host{Plugin: json.RawMessage(`{"noslash":"x"}`)}, `"noslash" is not "<plugin>/<function>"`},
		{"a plugin other than conformance", guard.Host{Plugin: json.RawMessage(`{"other/x":"x"}`)}, `names plugin "other"`},
		{"a canned plugin function", guard.Host{Plugin: json.RawMessage(`{"conformance/echo":"x"}`)}, "one of the runner's canned functions"},
		{"a plugin answer that is null", guard.Host{Plugin: json.RawMessage(`{"conformance/x":null}`)}, "not null"},
		{"a fetch key with no space", guard.Host{Fetch: json.RawMessage(`{"GET":{"status":200,"headers":{},"body":""}}`)}, `is not "<METHOD> <url>"`},
		{"a bare fetch string", guard.Host{Fetch: json.RawMessage(`{"GET http://h/a":"bare"}`)}, "fetch answer must be a reply document"},
		{"a fetch document with no status", guard.Host{Fetch: json.RawMessage(`{"GET http://h/a":{"headers":{},"body":""}}`)}, "needs all of status, headers and body"},
		{"a fetch answer that is null", guard.Host{Fetch: json.RawMessage(`{"GET http://h/a":null}`)}, "not null"},
		{"a schedule with no cron expression", guard.Host{Schedules: json.RawMessage(`{"cron-a":{"workflow_name":"w","input":"{}"}}`)}, "needs a non-empty id, workflow_name and cron_expr"},
		{"an unknown schedule member", guard.Host{Schedules: json.RawMessage(`{"cron-a":{"workflow_name":"w","cron_expr":"* * * * *","enabled":true}}`)}, "unknown field"},
	} {
		if _, err := parseHost(tc.host); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}
