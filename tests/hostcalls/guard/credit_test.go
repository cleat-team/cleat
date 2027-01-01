package guard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// trace builds raw dispatches from lines: a bracket (`open 1`, `close 1`, `return`), `drain host`, `end <status> [reason]`, or an identity followed by
// flags (`refused`, `stop`, `suspends`, `code=<n>`, `pair_in=D,K`, `pair_out=D,K`). Seq is the line's position, from 1.
func trace(lines ...string) []Dispatch {
	out := make([]Dispatch, len(lines))
	for i, line := range lines {
		d := Dispatch{Seq: uint64(i + 1), Kind: "dispatch"}
		fields := strings.Fields(line)
		switch {
		case line == "drain host":
			d.Kind = "drain host"
		case fields[0] == "end":
			d.Kind, d.Status = "end", fields[1]
			d.Reason = strings.Join(fields[2:], " ")
		case fields[0] == "open" || fields[0] == "close" || fields[0] == "return":
			d.Identity, d.Bracket = "core:cleat_log", line
		default:
			d.Identity = fields[0]
			for _, f := range fields[1:] {
				switch {
				case f == "refused":
					yes := true
					d.Refused = &yes
				case f == "stop":
					d.Stop = true
				case f == "suspends":
					d.Suspends = true
				case strings.HasPrefix(f, "code="):
					n, _ := strconv.Atoi(strings.TrimPrefix(f, "code="))
					code := uint32(n)
					d.ABICode = &code
				case strings.HasPrefix(f, "pair_in="), strings.HasPrefix(f, "pair_out="):
					name, value, _ := strings.Cut(f, "=")
					var p Pair
					fmt.Sscanf(value, "%d,%d", &p.Deadline, &p.Attempt)
					if name == "pair_in" {
						d.PairIn = &p
					} else {
						d.PairOut = &p
					}
				}
			}
		}
		out[i] = d
	}
	return out
}

func steps(pairs ...string) []ScriptStep {
	var out []ScriptStep
	for _, p := range pairs {
		path, op, _ := strings.Cut(p, "=")
		out = append(out, ScriptStep{path, op})
	}
	return out
}

func TestTokenLabelComesFromTheStepsDeclaredOp(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	want := []string{"open 0", "0 call", "close 0", "open 1", "1 service", "close 1", "return", "end completed"}
	raw := trace("open 0", "core:cleat_call", "close 0", "open 1", "core:cleat_call", "close 1", "return", "end completed")
	got := BuildTokens(tree, "go", steps("0=call", "1=service"), raw)
	// Asserted literally: a labeller that looked the identity up among the case's ops would say `1 call` at step 1, or `0 service` at step 0.
	if !slices.Equal(got.Tokens, want) {
		t.Fatalf("tokens %q, want %q", got.Tokens, want)
	}
	assertViolations(t, diffs(FirstDifference("sequence", want, got.Tokens)))
	raw = trace("open 0", "core:cleat_call", "close 0", "open 1", "core:cleat_send", "close 1", "return", "end completed")
	got = BuildTokens(tree, "go", steps("0=call", "1=service"), raw)
	assertViolations(t, diffs(FirstDifference("sequence", want, got.Tokens)), "`1 !core:cleat_send` where the sequence has `1 service`")
}

func TestHelperMasksAWrongBinding(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	raw := trace("open 1", "core:cleat_run_detached", "close 1", "open 0.0", "core:cleat_start_detached", "close 0.0", "end completed")
	got := BuildTokens(tree, "go", steps("1=start_detached", "0.0=service"), raw)
	want := []string{"open 1", "1 start_detached", "close 1", "open 0.0", "0.0 service", "close 0.0", "end completed"}
	assertViolations(t, diffs(FirstDifference("sequence", want, got.Tokens)), "`1 !core:cleat_run_detached` where the sequence has `1 start_detached`")
	if !slices.Contains(got.Tokens, "0.0 !core:cleat_start_detached") {
		t.Errorf("step 0.0 holds core:cleat_start_detached under op service and must be a ! token: %q", got.Tokens)
	}
}

func TestRuntimeSuppliesTheTarget(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	raw := trace("open 1", "close 1", "core:cleat_defer_phase", "open 2", "close 2", "end completed")
	sc := steps("1=service", "2=defer_phase")
	got := BuildTokens(tree, "go", sc, raw)
	want := []string{"open 2", "2 defer_phase", "close 2"}
	assertViolations(t, diffs(FirstDifference("sequence", want, got.Tokens[2:5])), "`close 2` where the sequence has `2 defer_phase`")
	if len(got.Ambient) != 1 || got.Ambient[0].Seq != 3 || len(got.Errors) != 0 {
		t.Errorf("the declared ambient dispatch must be listed at its seq and attributed to no step: ambient=%v errors=%v", got.Ambient, got.Errors)
	}
	if slices.Contains(got.Tokens, "2 defer_phase") || slices.ContainsFunc(got.Tokens, func(s string) bool { return strings.Contains(s, "cleat_defer_phase") }) {
		t.Errorf("the ambient dispatch is not a token and earns nothing: %q", got.Tokens)
	}
	// The credit for step 2 is refused by name.
	step := []StepResult{{Path: "1", Op: "service", Outcome: OK}, {Path: "2", Op: "defer_phase", Outcome: OK}}
	_, problems := EarnCredit(tree, nil, TupleResult{Tuple: Tuple{"go", "durable-defer-phase", "c", "fresh"}, Status: StatusPass, Steps: step, Raw: raw}, Credit{Outcome: "S.value", Step: "2"})
	assertViolations(t, problems, "step 2 made no dispatch of core:cleat_defer_phase")
	// The same fixture with the dispatch undeclared.
	sdk := tree.Inventory.SDKs["go"]
	sdk.Ambient.Outside = nil
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, BuildTokens(tree, "go", sc, raw).Errors, "undeclared dispatch outside every step: core:cleat_defer_phase at seq 3")
}

// refusalTree is the fixture for the SDK-side refusal: durable-version's op `version` is the step, V.timeout-ms the credited outcome.
func refusalTree(t *testing.T) (Tree, []TupleResult) {
	tree := treeFor(t, GatedMilestone)
	f := requiredCase(t, &tree, "durable-version")
	f.Requires = []string{"S.value", "V.timeout-ms"}
	f.Cases = []Case{
		{ID: "version/value", Credits: []Credit{{Outcome: "S.value", Step: "0"}}, Steps: []Step{{Op: "version"}}},
		{ID: "version/refuse", Credits: []Credit{{Outcome: "V.timeout-ms", Step: "0", Layers: []string{"sdk"}}}, Steps: []Step{{Op: "version"}}},
	}
	tree.Cases[casePath(f.Call)] = f
	sdk := tree.Inventory.SDKs["go"]
	sdk.Identities["core:cleat_version"] = Listing{Status: "covered"}
	tree.Inventory.SDKs["go"] = sdk
	var out []TupleResult
	for _, mode := range []Mode{"fresh", "replay"} {
		out = append(out,
			TupleResult{Tuple: Tuple{"go", "durable-version", "version/value", mode}, Status: StatusPass,
				Steps: []StepResult{{Path: "0", Op: "version", Outcome: OK}}, Raw: trace("open 0", "core:cleat_version", "close 0", "end completed")},
			TupleResult{Tuple: Tuple{"go", "durable-version", "version/refuse", mode}, Status: StatusPass,
				Steps: []StepResult{{Path: "0", Op: "version", Outcome: Raised}}, Raw: trace("open 0", "close 0", "end completed"),
				Credits: []CreditResult{{Outcome: "V.timeout-ms", Step: "0", Layer: "sdk", Sibling: "go/durable-version/version/value/" + string(mode), SiblingStep: "0"}}})
	}
	return tree, out
}

func results(tuples []TupleResult) []Results {
	return []Results{{Header: Header{SDK: "go"}, Tuples: tuples}}
}

func TestSDKSideRefusal(t *testing.T) {
	tree, tuples := refusalTree(t)
	refusal := tuples[1]
	got, problems := EarnCredit(tree, tuples, refusal, refusal.Credits0())
	assertViolations(t, problems)
	if got.Layer != "sdk" || got.Sibling != "go/durable-version/version/value/fresh" {
		t.Errorf("credit %+v: want the sdk layer with the sibling named", got)
	}
	t.Run("through reconciliation", func(t *testing.T) {
		assertViolations(t, CheckResults(tree, results(tuples)))
	})
	t.Run("sibling is known", func(t *testing.T) {
		known := slices.Clone(tuples)
		for i := range known {
			if known[i].Tuple.Case == "version/value" {
				known[i].Status = StatusKnown
				known[i].Failed = []Departure{dep("trace", `["x"]`)}
			}
		}
		tree := tree
		tree.Ledger.Entries = []LedgerEntry{
			{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh", Issue: 5, Departures: []Departure{dep("trace", `["x"]`)}},
			{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "replay", Issue: 5, Departures: []Departure{dep("trace", `["x"]`)}},
		}
		_, problems := EarnCredit(tree, known, known[1], refusal.Credits0())
		assertViolations(t, problems, "sdk-layer credit for V.timeout-ms has no passing sibling in O (sibling status known)")
		assertViolations(t, CheckResults(tree, results(known)), "covered with a known failure")
	})
	t.Run("recorded layer disagrees with the raw dispatches", func(t *testing.T) {
		bad := slices.Clone(tuples)
		bad[1].Raw = trace("open 0", "core:cleat_version", "close 0", "end completed")
		assertViolations(t, CheckResults(tree, results(bad)), "recorded layer sdk disagrees with the raw dispatches (one dispatch inside step 0)")
	})
	t.Run("an ambient dispatch inside the step", func(t *testing.T) {
		tree := tree
		sdk := tree.Inventory.SDKs["go"]
		sdk.Ambient.Outside = map[string]string{"core:cleat_poll_update": "declared ambient for the fixture, outside steps only"}
		tree.Inventory.SDKs["go"] = sdk
		inside := tuples[1]
		inside.Raw = trace("open 0", "core:cleat_poll_update", "close 0", "end completed")
		_, problems := EarnCredit(tree, tuples, inside, refusal.Credits0())
		assertViolations(t, problems, "its brackets hold core:cleat_poll_update at seq 2", "the ambient.outside declaration does not apply inside a step")
	})
	t.Run("no passing sibling", func(t *testing.T) {
		_, problems := EarnCredit(tree, []TupleResult{refusal}, refusal, refusal.Credits0())
		assertViolations(t, problems, "no evidence the binding reaches the host")
	})
	t.Run("outcome is not raised", func(t *testing.T) {
		ok := refusal
		ok.Steps = []StepResult{{Path: "0", Op: "version", Outcome: OK}}
		_, problems := EarnCredit(tree, tuples, ok, refusal.Credits0())
		assertViolations(t, problems, "step 0 made no dispatch of core:cleat_version")
	})
}

// Credits0 is the credit the fixture's refusal tuple earns, written as the case file declares it.
func (tr TupleResult) Credits0() Credit {
	return Credit{Outcome: "V.timeout-ms", Step: "0", Layers: []string{"sdk"}}
}

func TestCoveredNeedsACreditWhoseStepDispatchedIt(t *testing.T) {
	tree := treeFor(t, GatedMilestone)
	for _, call := range []string{"durable-run-detached", "cleat_start_detached"} {
		f := requiredCase(t, &tree, call)
		f.Cases[0].Credits[0].Step = "0"
		tree.Cases[casePath(call)] = f
	}
	cover := func(startDetached string) Tree {
		tree := tree
		sdk := tree.Inventory.SDKs["go"]
		sdk.Identities = maps_clone(sdk.Identities)
		sdk.Identities["core:cleat_run_detached"] = Listing{Status: "covered"}
		sdk.Identities["core:cleat_start_detached"] = Listing{Status: startDetached}
		if startDetached != "covered" {
			sdk.Identities["core:cleat_start_detached"] = Listing{Status: "listed", Reason: "pending: fixture reason for this identity #1"}
		}
		tree.Inventory.SDKs["go"] = sdk
		return tree
	}
	every := func(op string) TupleResult {
		call := map[string]string{"run_detached": "durable-run-detached", "start_detached": "cleat_start_detached"}[op]
		return TupleResult{Tuple: Tuple{"go", call, call + "/d0", "d0"}, Status: StatusPass,
			Steps: []StepResult{{Path: "0", Op: op, Outcome: OK}},
			// every step's brackets hold run_detached, whatever the op was
			Raw: trace("open 0", "core:cleat_run_detached refused stop", "end completed")}
	}
	tuples := []TupleResult{every("run_detached"), every("start_detached")}
	assertViolations(t, CheckResults(cover("covered"), results(tuples)), "core:cleat_start_detached covered with no credit whose step dispatched it")
	assertViolations(t, CheckResults(cover("listed"), results(tuples)))
}

func maps_clone(m map[string]Listing) map[string]Listing {
	out := make(map[string]Listing, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func TestCoveredWithAKnownFailureOrNoPassingCredit(t *testing.T) {
	tree, tuples := refusalTree(t)
	assertViolations(t, CheckResults(tree, results(tuples)))
	// Fixture 42: the same row, one of its required credits' tuples known.
	known := slices.Clone(tuples)
	known[0].Status = StatusKnown
	known[0].Failed = []Departure{dep("trace", `["x"]`)}
	tree.Ledger.Entries = []LedgerEntry{{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh", Issue: 9, Departures: []Departure{dep("trace", `["x"]`)}}}
	assertViolations(t, CheckResults(tree, results(known)), "core:cleat_version (go) covered with a known failure: required S.value: go/durable-version/version/value/fresh (known failure #9)")
	// Fixture 45: the case for a required ID was skipped.
	skipped := slices.Clone(tuples)
	skipped[0].Status = StatusSkipped
	tree.Ledger.Entries = nil
	assertViolations(t, CheckResults(tree, results(skipped)), "covered with no passing credit for the ID S.value: tuple go/durable-version/version/value/fresh is skipped")
	// A required ID no case credits at all.
	f := tree.Cases[casePath("durable-version")]
	f.Requires = append(f.Requires, "R.recorded")
	tree.Cases[casePath("durable-version")] = f
	assertViolations(t, CheckResults(tree, results(tuples)), "covered with no passing credit for the ID R.recorded: no case that applies on core credits it")
}

func TestUnsupportedAndFailureSurface(t *testing.T) {
	tree, tuples := refusalTree(t)
	gone := slices.Clone(tuples)
	for i := range gone {
		gone[i].Status = StatusUnsupported
		gone[i].Steps = []StepResult{{Path: "0", Op: "version", Outcome: Unsupported}}
		gone[i].Raw, gone[i].Credits = nil, nil
	}
	sdk := tree.Inventory.SDKs["go"]
	sdk.Identities["core:cleat_version"] = Listing{Status: "listed", Reason: "pending: the guest has no version arm #1"}
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, CheckResults(tree, results(gone)), "unexpected unsupported: go has no binding for core:cleat_version (op version, step 0, case version/value)")
	sdk.ExpectedUnsupported = map[string]string{"core:cleat_version": "pending: the guest has no version arm #1"}
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, CheckResults(tree, results(gone)))
	// A stale expected gap: the declared identity's tuples pass.
	assertViolations(t, CheckResults(tree, results(tuples)), "stale: go binds core:cleat_version")
	// A gap in a helper no credit names is a failure, not an unsupported.
	helper := slices.Clone(gone)
	helper[0].Steps = []StepResult{{Path: "0", Op: "version", Outcome: OK}, {Path: "1", Op: "version", Outcome: Unsupported}}
	assertViolations(t, CheckResults(tree, results(helper)), "unsupported at step 1 of go/durable-version/version/value/fresh, which no credit names")
	// An SDK whose failure surface is `text` alone: a raised outcome carrying a code is outside it. The surface is set on this
	// test's own tree, not read from the inventory, so the test names the departure mechanism and not whichever SDK happens to be
	// text-only this month (TypeScript was, until cleat#5196; Java and Rust have an open gap each). The fixture SDK is `typescript`
	// only because its identities are the ones the real tree gives results for.
	text := tree.Inventory.SDKs["typescript"]
	text.FailureSurface = []string{"text"}
	text.FailureGaps = map[string]string{"code": "pending: the fixture exposes no code #1", "retryable": "pending: the fixture exposes no retryable flag #1"}
	tree.Inventory.SDKs["typescript"] = text
	ts := []Results{{Header: Header{SDK: "typescript"}, Tuples: []TupleResult{{Tuple: Tuple{"typescript", "durable-version", "version/value", "fresh"}, Status: StatusPass,
		Steps: []StepResult{{Path: "0", Op: "version", Outcome: Raised, Code: ptr(4)}}}}}}
	assertViolations(t, CheckResults(tree, ts), "field code outside typescript's failure surface")
	ts[0].Tuples[0].Steps[0].Code, ts[0].Tuples[0].Steps[0].Text = nil, ptr("boom")
	assertViolations(t, CheckResults(tree, ts))
}

func TestLedgerAtTheAggregate(t *testing.T) {
	tree, tuples := refusalTree(t)
	tree.Ledger.Entries = []LedgerEntry{{SDK: "go", Call: "durable-version", Case: "version/value", Mode: "fresh", Issue: 5, Departures: []Departure{dep("trace", `["x"]`)}}}
	assertViolations(t, CheckResults(tree, results(tuples)), "go/durable-version/version/value/fresh: the listed tuple passed: delete the entry")
	known := slices.Clone(tuples)
	known[0].Status, known[0].Failed = StatusKnown, []Departure{dep("trace", `["y"]`)}
	assertViolations(t, CheckResults(tree, results(known)), "recorded known, and the ledger says fail")
}

// Only a passing tuple earns credit: a known or failed tuple with the right dispatches in its brackets earns none.
func TestOnlyAPassingTupleEarnsCredit(t *testing.T) {
	tree, tuples := refusalTree(t)
	clean := tuples[1]
	if _, problems := EarnCredit(tree, tuples, clean, clean.Credits0()); len(problems) != 0 {
		t.Fatalf("clean twin: %v", problems)
	}
	for _, status := range []Status{StatusFail, StatusKnown} {
		failed := clean
		failed.Status = status
		_, problems := EarnCredit(tree, tuples, failed, failed.Credits0())
		assertViolations(t, problems, "is "+string(status)+", not pass: only a passing tuple earns credit")
	}
}

func TestPlacedRepeat(t *testing.T) {
	const op = "wait_for_event_resumable"
	for _, abi := range []ABI{Core, Component} {
		sdkName, target, secondaryID, other := "go", "core:cleat_wait_for_event_resumable", "core:cleat_poll_update", "core:cleat_poll_signal"
		if abi == Component {
			sdkName, target, secondaryID, other = "python", "wit:durable-wait-for-event-resumable", "wit:durable-poll-update", "wit:durable-poll-signal"
		}
		t.Run(string(abi), func(t *testing.T) {
			tree := treeFor(t, InventoryMilestone)
			sdk := tree.Inventory.SDKs[sdkName]
			sdk.Ambient.Pattern = map[string]string{op: "(target code=9 (@durable-poll-update)*)* target"}
			sdk.Ambient.InStep = map[string][]AmbientDispatch{op: {{Op: "@durable-poll-update", Reason: "the binding polls updates around the wait"}}}
			tree.Inventory.SDKs[sdkName] = sdk
			assertViolations(t, CheckPatterns(tree))
			// One expected sequence for both ABIs, written with the role.
			sequence := []string{"open 1", "1 " + op + " code=9", "1 " + op + "/@durable-poll-update", "1 " + op + "#2", "close 1"}
			resolved, errs := ResolveSequence(tree, abi, sequence)
			assertViolations(t, errs)
			if resolved[2] != "1 "+op+"/"+secondaryID {
				t.Fatalf("role resolved to %q", resolved[2])
			}
			sc := steps("1=" + op)
			clean := trace("open 1", target+" code=9 pair_out=100,2", secondaryID, target+" pair_in=100,2", "close 1")
			assertViolations(t, diffs(FirstDifference("sequence", resolved, BuildTokens(tree, sdkName, sc, clean).Tokens)))
			if got := ForwardedPairs(BuildTokens(tree, sdkName, sc, clean).Inside["1"], target); len(got) != 0 {
				t.Errorf("clean placed repeat: %v", got)
			}
			// The wrong role fails at that token, in no pattern element.
			wrong := trace("open 1", target+" code=9", other, target, "close 1")
			assertViolations(t, diffs(FirstDifference("sequence", resolved, BuildTokens(tree, sdkName, sc, wrong).Tokens)),
				"`1 !"+other+"` where the sequence has `1 "+op+"/"+secondaryID+"`")
			// The two kinds swapped: a re-entry without code 9.
			swapped := trace("open 1", target, secondaryID, target+" code=9", "close 1")
			assertViolations(t, diffs(FirstDifference("sequence", resolved, BuildTokens(tree, sdkName, sc, swapped).Tokens)),
				"`1 "+op+"` where the sequence has `1 "+op+" code=9`")
			// The forwarded attempt is K+1 instead of K.
			skewed := trace("open 1", target+" code=9 pair_out=100,2", secondaryID, target+" pair_in=100,3", "close 1")
			assertViolations(t, ForwardedPairs(BuildTokens(tree, sdkName, sc, skewed).Inside["1"], target),
				"pair_in of target dispatch #2 is (100, 3), pair_out of the re-entry was (100, 2); I.deadline-unchanged is not earned")
			// A re-entry that recorded no pair_out is a named finding, not a pair that silently matched.
			bare := trace("open 1", target+" code=9", secondaryID, target+" pair_in=100,2", "close 1")
			assertViolations(t, ForwardedPairs(BuildTokens(tree, sdkName, sc, bare).Inside["1"], target),
				"target dispatch #1 answered code 9 without a pair_out, so the pair forwarded to dispatch #2 cannot be checked")
		})
	}
	t.Run("a raw identity in the sequence is not a role", func(t *testing.T) {
		tree := treeFor(t, InventoryMilestone)
		_, errs := ResolveSequence(tree, Core, []string{"1 x/wit:durable-poll-update"})
		assertViolations(t, errs, `"wit:durable-poll-update" names a raw identity, not a role`)
		_, errs = ResolveSequence(tree, Core, []string{"1 x/@no-such-call"})
		assertViolations(t, errs, "role @no-such-call names no call-table row (core)")
		_, errs = ResolveSequence(tree, Core, []string{"1 x/@durable-call-nope"})
		assertViolations(t, errs, "names no call-table row")
		_, err := ResolveRole(tree, "@durable-await-child", Core)
		if err != nil {
			t.Errorf("a row with a core identity must resolve on core: %v", err)
		}
	})
}

func TestUnplacedRepeatIsAmbiguous(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-call")
	c := scriptCase("call/twice", "S.value", "service", "call")
	c.Want.Trace["fresh"] = Trace{Sequence: []string{"open 1", "1 call", "1 call#2", "close 1", "end completed"}, Omitted: []string{"0"}}
	f.Cases = append(f.Cases, c)
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckPatterns(tree), "credit on ambiguous pair go/call: step 1 holds target core:cleat_call 2 times, the declared pattern places it 1")
	sdk := tree.Inventory.SDKs["go"]
	sdk.Ambient.Pattern = map[string]string{"call": "target (@durable-send)* target"}
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, CheckPatterns(tree), "the pattern for go/call repeats its target without re-entry markers")
	sdk.Ambient.Pattern = map[string]string{"call": "(target code=9 (@durable-send)*)* target"}
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, CheckPatterns(tree), "credit on ambiguous pair rust/call")
	// Observed: the same fixture in the results.
	raw := trace("open 1", "core:cleat_call", "core:cleat_call", "close 1")
	tr := TupleResult{Tuple: Tuple{"typescript", "durable-call", "call/twice", "fresh"}, Status: StatusPass, Steps: []StepResult{{Path: "1", Op: "call", Outcome: OK}}, Raw: raw}
	assertViolations(t, CheckResults(tree, []Results{{Header: Header{SDK: "typescript"}, Tuples: []TupleResult{tr}}}),
		"credit on ambiguous pair typescript/call: step 1 holds target core:cleat_call 2 times, the declared pattern places it 1")
}

func TestRecordedTokensMustMatchTheRawDispatches(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	tr := TupleResult{Tuple: Tuple{"go", "durable-version", "c", "fresh"}, Status: StatusPass, Steps: []StepResult{{Path: "0", Op: "version", Outcome: OK}},
		Raw: trace("open 0", "core:cleat_version", "close 0", "end completed"), Tokens: []string{"open 0", "0 version", "close 0", "end completed"}}
	assertViolations(t, CheckResults(tree, results([]TupleResult{tr})))
	tr.Tokens = []string{"open 0", "close 0", "end completed"}
	assertViolations(t, CheckResults(tree, results([]TupleResult{tr})), "recorded tokens differ from the raw dispatches: `close 0` where the raw dispatches has `0 version`")
}

func ptr[T any](v T) *T { return &v }

func diffs(msg string) []string {
	if msg == "" {
		return nil
	}
	return []string{msg}
}

// A case or a pattern written with a raw identity where a role belongs, or with a role an ABI cannot resolve, is a guard error before any run.
func TestRolesAreCheckedBeforeAnyRun(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-call")
	c := scriptCase("call/secondary", "S.value", "service", "call")
	c.Want.Trace["fresh"] = Trace{Sequence: []string{"open 1", "1 call/wit:durable-poll-update", "close 1", "end completed"}, Omitted: []string{"0"}}
	f.Cases = append(f.Cases, c)
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckPatterns(tree), `names a raw identity, not a role`)
	f.Cases[1].Want.Trace["fresh"] = Trace{Sequence: []string{"open 1", "1 call/@cleat-call-no-such-row", "close 1", "end completed"}, Omitted: []string{"0"}}
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckPatterns(tree), "role @cleat-call-no-such-row names no call-table row")
	sdk := tree.Inventory.SDKs["python"]
	sdk.Ambient.InStep = map[string][]AmbientDispatch{"call": {{Op: "@cleat_json_parse", Reason: "a core-only row named by a component leg's pattern"}}}
	tree.Inventory.SDKs["python"] = sdk
	assertViolations(t, CheckPatterns(tree), "SDK python in-step pattern for call: role @cleat_json_parse names a row with no identity on component")
}

// The text of an op's declared pattern gets the role checks the in-step list gets (section 5.4), before any run: a role that names no call-table row, a
// role whose row has no identity on the SDK's ABI, an element that is not a role, an op that is not in the call table, and a role the op's in-step list
// does not declare. Each fixture has its clean twin: the same pattern with the role resolved and declared.
func TestPatternRolesAreCheckedBeforeAnyRun(t *testing.T) {
	const op = "wait_for_event_resumable"
	for _, tc := range []struct {
		name, pattern, op string
		sdk               string
		declare           bool
		want              string
	}{
		{"no such row", "(target code=9 (@no-such-call)*)* target", op, "go", true, "role @no-such-call names no call-table row (core)"},
		{"no identity on the ABI", "(target code=9 (@cleat_json_parse)*)* target", op, "python", true, "role @cleat_json_parse names a row with no identity on component"},
		{"a raw identity", "(target code=9 (core:cleat_poll_update)*)* target", op, "go", true, `element "core:cleat_poll_update" is not a role`},
		{"an undeclared role", "(target code=9 (@durable-poll-update)*)* target", op, "go", false, "role @durable-poll-update is not declared in the op's in-step list"},
		{"an op in no row", "target", "no_such_op", "go", true, "no_such_op is not an op of any call-table row"},
		{"an op whose row has no identity on the ABI", "target", "json_parse", "python", true, "its row cleat_json_parse has no identity on component"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := treeFor(t, InventoryMilestone)
			sdk := tree.Inventory.SDKs[tc.sdk]
			sdk.Ambient.Pattern = map[string]string{tc.op: tc.pattern}
			if tc.declare {
				sdk.Ambient.InStep = map[string][]AmbientDispatch{tc.op: {{Op: "@durable-poll-update", Reason: "x"}}}
			}
			tree.Inventory.SDKs[tc.sdk] = sdk
			assertViolations(t, CheckPatterns(tree), tc.want)
			// The clean twin: a resolvable, declared role.
			sdk.Ambient.Pattern = map[string]string{op: "(target code=9 (@durable-poll-update)*)* target"}
			sdk.Ambient.InStep = map[string][]AmbientDispatch{op: {{Op: "@durable-poll-update", Reason: "the binding polls updates around the wait"}}}
			tree.Inventory.SDKs[tc.sdk] = sdk
			assertViolations(t, CheckPatterns(tree))
		})
	}
}

// TestUnwindAfterAStopIsAmbient: the guest unwinds through its SDK's entry wrapper after a stop, which reports the suspension with cleat_complete
// (measured with the real Go guest, 2026-12-18: `1 call refused stop`, then a core:cleat_complete dispatch with the bracket still open, then `drain host`).
// That dispatch is the SDK runtime's, not the step's: declared in ambient.outside it is listed and is no token, so the d0 template's `1 call refused
// stop`, `drain host` holds; undeclared, it is an error naming it; and it earns nothing, because it is not in Inside.
func TestUnwindAfterAStopIsAmbient(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	raw := trace("open 0", "core:cleat_defer", "close 0", "open 1", "core:cleat_call refused stop", "core:cleat_complete", "drain host", "open 0.0", "core:cleat_call", "close 0.0", "end suspended")
	got := BuildTokens(tree, "go", steps("0=defer", "1=call", "0.0=service"), raw)
	want := []string{"open 0", "0 defer", "close 0", "open 1", "1 call refused stop", "drain host", "open 0.0", "0.0 service", "close 0.0", "end suspended"}
	if !slices.Equal(got.Tokens, want) || len(got.Errors) != 0 || len(got.Ambient) != 1 || got.Ambient[0].Identity != "core:cleat_complete" {
		t.Fatalf("tokens %q errors %v ambient %v", got.Tokens, got.Errors, got.Ambient)
	}
	if len(got.Inside["1"]) != 1 {
		t.Errorf("step 1's brackets hold %d dispatches, want only its own call", len(got.Inside["1"]))
	}
	undeclared := treeFor(t, InventoryMilestone)
	goEntry := undeclared.Inventory.SDKs["go"]
	goEntry.Ambient.Outside = map[string]string{"core:cleat_defer_phase": "declared for the control, not the unwind"}
	undeclared.Inventory.SDKs["go"] = goEntry
	got = BuildTokens(undeclared, "go", steps("0=defer", "1=call", "0.0=service"), raw)
	assertViolations(t, got.Errors, "undeclared dispatch after the step unwound at 1: core:cleat_complete at seq 6")
	// A dispatch that is not after a stop is still a token inside its step: the rule is not a filter.
	noStop := trace("open 1", "core:cleat_call", "core:cleat_complete", "close 1", "end completed")
	got = BuildTokens(tree, "go", steps("1=call"), noStop)
	if !slices.Contains(got.Tokens, "1 !core:cleat_complete") {
		t.Errorf("a dispatch inside a step with no stop before it must stay a token: %q", got.Tokens)
	}
}

// TestCreditPlacementForARepeatedTarget is the position rule of section 5.4 (cleat#5183): an `I.*` credit needs a re-entry (a target dispatch answered
// code 9 with a later one after it), every other credit needs the LAST target dispatch not to be a code-9 answer, and an L credit with `layers: ["sdk"]`
// is earned by empty brackets, a raised outcome and a passing sibling, exactly as a V credit is.
func TestCreditPlacementForARepeatedTarget(t *testing.T) {
	tree := treeFor(t, GatedMilestone)
	const op, target = "wait_for_event_resumable", "core:cleat_wait_for_event_resumable"
	sdk := tree.Inventory.SDKs["go"]
	sdk.Identities[target] = Listing{Status: "covered"}
	tree.Inventory.SDKs["go"] = sdk
	mk := func(raw []Dispatch, outcome OutcomeKind) TupleResult {
		return TupleResult{Tuple: Tuple{"go", "durable-wait-for-event-resumable", "c", "wake"}, Status: StatusPass, Steps: []StepResult{{Path: "0", Op: op, Outcome: outcome}}, Raw: raw}
	}
	placed := mk(trace("open 0", target+" code=9 pair_out=100,2", target+" pair_in=100,2", "close 0", "end completed"), OK)
	single := mk(trace("open 0", target, "close 0", "end completed"), OK)
	finalNine := mk(trace("open 0", target+" code=9 pair_out=100,2", "close 0", "end completed"), OK)
	for _, tc := range []struct {
		name    string
		tuple   TupleResult
		outcome string
		want    string
	}{
		{"a placed repeat earns an I credit", placed, "I.update-inside-slice", ""},
		{"a placed repeat earns an S credit at its final dispatch", placed, "S.value", ""},
		{"an I credit with no code 9 is not earned", single, "I.update-inside-slice", "I.update-inside-slice needs a re-entry"},
		{"an I credit whose only dispatch answered code 9 has no later dispatch", finalNine, "I.update-pending-at-start", "I.update-pending-at-start needs a re-entry"},
		{"an S credit on a step whose last dispatch answered code 9 is not earned", finalNine, "S.value", "S.value is earned at a step's final"},
		{"a single dispatch earns an S credit", single, "S.value", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := EarnCredit(tree, []TupleResult{tc.tuple}, tc.tuple, Credit{Outcome: tc.outcome, Step: "0"})
			if tc.want == "" {
				assertViolations(t, problems)
			} else {
				assertViolations(t, problems, problems...)
				if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
					t.Errorf("problems %q, want one containing %q", problems, tc.want)
				}
			}
		})
	}
	t.Run("an L credit with the sdk layer is earned at empty brackets with a passing sibling", func(t *testing.T) {
		refusal := mk(trace("open 0", "close 0", "end completed"), Raised)
		refusal.Tuple.Case, refusal.Tuple.Mode = "zero-core", "fresh"
		sibling := mk(trace("open 0", target, "close 0", "end completed"), OK)
		sibling.Tuple.Case, sibling.Tuple.Mode = "claimed", "fresh"
		got, problems := EarnCredit(tree, []TupleResult{refusal, sibling}, refusal, Credit{Outcome: "L.timeout.zero", Step: "0", Layers: []string{"sdk"}})
		assertViolations(t, problems)
		if got.Layer != "sdk" {
			t.Errorf("credit %+v: want the sdk layer", got)
		}
		_, problems = EarnCredit(tree, []TupleResult{refusal, sibling}, refusal, Credit{Outcome: "L.timeout.zero", Step: "0"})
		assertViolations(t, problems, problems...)
		if len(problems) == 0 {
			t.Error("an L credit with no layers (host only) was earned by empty brackets")
		}
	})
}
