package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	"github.com/cleat-team/cleat/tests/hostcalls/legmeta"
)

// The fixtures of design section 6.2 whose Written-in column names S7a, plus the workflow-coupling fixture that pins
// the job display names the jobs API and the edit gate both use. Every one asserts TEXT, not just the exit: a test
// that checks only "fails" is satisfied by a run that fails for another reason.
//
// The fixtures edit the TREE IN MEMORY (guard.Tree's exported fields) and synthesise the artifacts. No case file on
// disk is rewritten, and no Wasm runs: the aggregate reads JSON and the tree, which is what lets these run inside
// each leg's `go test ./tests/hostcalls/...` with no guest.
const fixtureInvocation = "fixture-invocation"

type fixture struct {
	t       *testing.T
	root    string
	tree    guard.Tree
	results map[string]guard.Results
	jobs    map[string]string
}

func testRepoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("git rev-parse --show-toplevel: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// newFixture is the real tree at the gated milestone with Go's and Python's legs required -- the S7a state -- with
// every required leg's job `success` and a green artifact. A row that targets one SDK changes only what it is about;
// leaving the other green keeps the rest of the run clean, so a finding in the output is the row's own.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: testRepoRoot(t), results: make(map[string]guard.Results), jobs: make(map[string]string)}
	tree, err := guard.LoadTree(f.root)
	if err != nil {
		t.Fatalf("loading the tree: %v", err)
	}
	tree.Milestone = guard.GatedMilestone
	// S3b's flips make the real inventory carry `covered` rows. These fixtures are about what the aggregate does with a KNOWN set of covered
	// rows, so they start from the same tree with the measured coverage reset to `listed` (the state they were written against) and each test
	// marks the rows it is about. The real tree's coverage is measured by the legs, whose artifacts the aggregate reads in CI.
	for name, entry := range tree.Inventory.SDKs {
		ids := make(map[string]guard.Listing, len(entry.Identities))
		for id, listing := range entry.Identities {
			if listing.Status == "covered" {
				// `#1` is a placeholder token, not a real issue: guard.check refuses a pending reason with no issue-shaped token.
				listing = guard.Listing{Status: "listed", Reason: "pending: the aggregate fixture marks the rows it is about #1"}
			}
			ids[id] = listing
		}
		entry.Identities = ids
		tree.Inventory.SDKs[name] = entry
	}
	f.tree = tree
	for sdk, entry := range f.tree.Inventory.SDKs {
		if entry.Leg != "required" {
			continue
		}
		if _, problems := guard.ExpectedSet(f.tree, sdk); len(problems) != 0 {
			t.Fatalf("the base tree's expected set for %s has problems: %v", sdk, problems)
		}
		f.jobs[legJobName(sdk)] = "success"
		f.results[sdk] = f.artifact(sdk)
	}
	return f
}

// artifact builds what a green leg writes: one terminal result per tuple of E, `unsupported` for an identity the SDK
// declares in expected_unsupported, `known` for a tuple the ledger lists with exactly its departures, `pass`
// otherwise. This is the only way the base fixture is clean: a blanket `pass` would make every declared gap stale, and
// a blanket `unsupported` would be undeclared. E's own problems are NOT fatal here -- they are the finding a row
// about a missing case file asserts.
func (f *fixture) artifact(sdk string) guard.Results {
	f.t.Helper()
	expected, _ := guard.ExpectedSet(f.tree, sdk)
	header, err := legmeta.Header(f.root, f.tree, sdk, fixtureInvocation, false)
	if err != nil {
		f.t.Fatalf("header for %s: %v", sdk, err)
	}
	entry := f.tree.Inventory.SDKs[sdk]
	ledger := make(map[guard.Tuple]guard.LedgerEntry, len(f.tree.Ledger.Entries))
	for _, e := range f.tree.Ledger.Entries {
		ledger[e.Tuple()] = e
	}
	tuples := make([]guard.TupleResult, 0, len(expected))
	for _, tuple := range expected {
		tr := guard.TupleResult{Tuple: tuple, Status: guard.StatusPass}
		row, _ := f.tree.RowForCall(tuple.Call)
		if id := row.RowIdentity(entry.ABI); id != "" {
			if _, declared := entry.ExpectedUnsupported[id]; declared {
				// A recorded `unsupported` names the step's op, as a real leg's does; the identity is derived from
				// it, so an empty op would read as "no binding for " and every declared gap would look unexpected.
				tr.Status = guard.StatusUnsupported
				tr.Steps = []guard.StepResult{{Path: f.creditedPath(tuple), Op: opOf(f.tree, tuple.Call), Outcome: guard.Unsupported}}
			}
		}
		if known, ok := ledger[tuple]; ok && tr.Status == guard.StatusPass {
			tr.Status = guard.StatusKnown
			tr.Failed = known.Departures
		}
		if tr.Status == guard.StatusPass {
			// A real leg records the brackets and the dispatch of each step's target; EarnCredit reads them. A fixture that wrote only `pass` would
			// make every covered identity report "no credit whose step dispatched it" -- measured when S3b covered the K1 identities.
			tr.Steps, tr.Raw = f.evidence(tuple)
		}
		tuples = append(tuples, tr)
	}
	return guard.Results{Header: header, Tuples: tuples}
}

// evidence is the trace a passing tuple needs for EarnCredit: one open/close bracket per scripted step with the step's target dispatched
// inside it. A d0 tuple's call under test is the template's step 1 (`x` in the case's credits), so that is the path a d0 credit names.
//
// It is SYNTHESISED from the case files rather than read from a leg's artifact, deliberately: these fixtures measure what the aggregate decides about a
// known set of covered rows. The cost is that a fixture can no longer catch a leg whose artifact stopped recording a bracket or a dispatch; that duty
// belongs to the real aggregate over the real artifacts, which CI runs.
func (f *fixture) evidence(tuple guard.Tuple) ([]guard.StepResult, []guard.Dispatch) {
	file, ok := f.tree.CaseFile(tuple.Call)
	if !ok {
		return nil, nil
	}
	var c guard.Case
	for _, cc := range file.Cases {
		if cc.ID == tuple.Case {
			c = cc
		}
	}
	type scripted struct{ path, op string }
	var steps []scripted
	switch {
	case tuple.Mode == "d0" && len(c.Steps) != 0:
		steps = append(steps, scripted{"1", c.Steps[0].Op})
	case (tuple.Mode == "g1" || tuple.Mode == "g2" || tuple.Mode == "h" || tuple.Mode == "d0reg") && len(c.Steps) != 0:
		// The scaffold modes run X where the template puts it (design section 3.6): step 1.1 inside the registration for g1, g2 and h, and the
		// registration itself, step 1, for d0reg. A credit's `x` names that path, so a fixture that stopped at the case's own steps would report every
		// D1/D2 credit as "step 1.1 was not run". guard.CreditPath is the guard's own answer, so the fixture cannot drift from it.
		steps = append(steps, scripted{guard.CreditPath(tuple.Mode, "x"), c.Steps[0].Op})
	default:
		script := c.Steps
		if tuple.Mode == "replay" && c.Replay != nil && c.Replay.Steps != nil {
			script = c.Replay.Steps
		}
		var walk func([]guard.Step, string)
		walk = func(ss []guard.Step, prefix string) {
			for i, s := range ss {
				path := prefix + fmt.Sprint(i)
				steps = append(steps, scripted{path, s.Op})
				walk(s.Body, path+".")
			}
		}
		walk(script, "")
	}
	var (
		out []guard.StepResult
		raw []guard.Dispatch
	)
	// What the step's credits need to see (design section 5.4): an `I.*` credit a re-entry, a target dispatch answered code 9 with a later one after it
	// (cleat#5183), and a credit whose only layer is the SDK's an empty bracket with a raised outcome (the sibling is the case's own passing tuple).
	needs := func(path string) (reentry, sdkOnly bool) {
		sdkOnly = true
		credited := false
		for _, credit := range c.Credits {
			if guard.CreditPath(tuple.Mode, credit.Step) != path {
				continue
			}
			credited = true
			reentry = reentry || strings.HasPrefix(credit.Outcome, "I.")
			sdkOnly = sdkOnly && len(credit.Layers) == 1 && credit.Layers[0] == "sdk"
		}
		return reentry, sdkOnly && credited
	}
	seq := uint64(0)
	next := func() uint64 { seq++; return seq }
	for _, s := range steps {
		reentry, sdkOnly := needs(s.path)
		outcome := guard.OK
		if sdkOnly {
			outcome = guard.Raised
		}
		out = append(out, guard.StepResult{Path: s.path, Op: s.op, Outcome: outcome})
		raw = append(raw, guard.Dispatch{Seq: next(), Kind: "bracket", Bracket: "open " + s.path})
		target := f.identityForOp(tuple.SDK, s.op)
		switch {
		case sdkOnly:
		case reentry:
			code := uint32(9)
			raw = append(raw,
				guard.Dispatch{Seq: next(), Kind: "dispatch", Identity: target, ABICode: &code, PairOut: &guard.Pair{Deadline: 100, Attempt: 2}},
				guard.Dispatch{Seq: next(), Kind: "dispatch", Identity: target, PairIn: &guard.Pair{Deadline: 100, Attempt: 2}})
		default:
			raw = append(raw, guard.Dispatch{Seq: next(), Kind: "dispatch", Identity: target})
		}
		raw = append(raw, guard.Dispatch{Seq: next(), Kind: "bracket", Bracket: "close " + s.path})
	}
	return out, raw
}

// identityForOp is the identity of the call-table row an op belongs to, on the SDK's ABI: the labeller reads a step's token from the op the
// script gave it, not from the call the tuple names.
func (f *fixture) identityForOp(sdk, op string) string {
	entry := f.tree.Inventory.SDKs[sdk]
	for _, row := range f.tree.Calls.Calls {
		if slices.Contains(row.Ops, op) {
			return row.RowIdentity(entry.ABI)
		}
	}
	return ""
}

// creditedPath is a step path the tuple's case credits, under its mode's scaffold: `x` in a `defer` case is the
// template's step 1, a literal path elsewhere. The op is recorded with it so the artifact names the identity a real
// leg's step would.
func (f *fixture) creditedPath(tuple guard.Tuple) string {
	f.t.Helper()
	file, ok := f.tree.CaseFile(tuple.Call)
	if !ok {
		f.t.Fatalf("%s has no case file", tuple.Call)
	}
	for _, c := range file.Cases {
		if c.ID != tuple.Case || len(c.Credits) == 0 {
			continue
		}
		return guard.CreditPath(tuple.Mode, c.Credits[0].Step)
	}
	f.t.Fatalf("%s has no credits", tuple)
	return ""
}

// rebuild replaces an SDK's artifact after the tree changed, so its header's cases_digest is the tree's.
func (f *fixture) rebuild(sdk string) { f.results[sdk] = f.artifact(sdk) }

func (f *fixture) runAggregate() (string, []finding, int) {
	f.t.Helper()
	var stdout, summary bytes.Buffer
	findings, exit := aggregate(f.root, fixtureInvocation, f.tree, f.results, f.jobs, &stdout, &summary)
	return stdout.String(), findings, exit
}

func texts(findings []finding) string {
	var b strings.Builder
	for _, f := range findings {
		b.WriteString(f.Text)
		b.WriteString("\n")
	}
	return b.String()
}

func (f *fixture) expect(exit int, wants ...string) []finding {
	f.t.Helper()
	out, findings, got := f.runAggregate()
	if got != exit {
		f.t.Errorf("exit = %d, want %d; findings:\n%s", got, exit, texts(findings))
	}
	joined := texts(findings) + out
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			f.t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	return findings
}

func (f *fixture) expectClean(wants ...string) {
	f.t.Helper()
	out, findings, exit := f.runAggregate()
	if exit != 0 {
		f.t.Errorf("exit = %d, want 0; findings:\n%s", exit, texts(findings))
	}
	if len(findings) != 0 {
		f.t.Errorf("findings on a clean run:\n%s", texts(findings))
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			f.t.Errorf("missing %q in stdout:\n%s", want, out)
		}
	}
}

// tupleWithMode returns the first tuple of sdk in mode, which every row naming a mode needs and none may hardcode: the
// case files are the tree's.
func (f *fixture) tupleWithMode(sdk string, mode guard.Mode) guard.Tuple {
	f.t.Helper()
	for _, tr := range f.results[sdk].Tuples {
		if tr.Tuple.Mode == mode {
			return tr.Tuple
		}
	}
	f.t.Fatalf("no %s tuple for %s", mode, sdk)
	return guard.Tuple{}
}

func (f *fixture) dropTuple(sdk string, tuple guard.Tuple) {
	f.t.Helper()
	r := f.results[sdk]
	r.Tuples = slices.DeleteFunc(slices.Clone(r.Tuples), func(tr guard.TupleResult) bool { return tr.Tuple == tuple })
	f.results[sdk] = r
}

func (f *fixture) replaceTuple(sdk string, tr guard.TupleResult) {
	f.t.Helper()
	r := f.results[sdk]
	out := slices.Clone(r.Tuples)
	found := false
	for i := range out {
		if out[i].Tuple == tr.Tuple {
			out[i] = tr
			found = true
		}
	}
	if !found {
		f.t.Fatalf("tuple %s is not in %s's artifact", tr.Tuple, sdk)
	}
	r.Tuples = out
	f.results[sdk] = r
}

// brackets builds the raw dispatch trace of a tuple whose step's own target was dispatched inside the step's
// brackets: the evidence a `host`-layer credit needs.
func brackets(path, identity string) []guard.Dispatch {
	return []guard.Dispatch{
		{Seq: 1, Bracket: "open " + path},
		{Seq: 2, Kind: "dispatch", Identity: identity},
		{Seq: 3, Bracket: "close " + path},
		{Seq: 4, Kind: "end", Status: "completed"},
	}
}

// ---------------------------------------------------------------------------------------------
// Section 6.2's S7a rows.
// ---------------------------------------------------------------------------------------------

// A replay tuple is missing: the artifact is current (its header matches) and the case is intact, so the only thing
// wrong is the tuple set, which guard.Fresh names.
func TestAggregateMissingReplayTuple(t *testing.T) {
	f := newFixture(t)
	tuple := f.tupleWithMode("go", guard.Mode("replay"))
	f.dropTuple("go", tuple)
	f.expect(1, "tuple "+tuple.String()+" missing from the artifact")
}

// A failed leg that still uploaded a CURRENT artifact with a tuple missing: both facts are reported, and the leg's
// conclusion alone fails the run even though its artifact exists.
func TestAggregateFailedLegWithCurrentArtifactMissingATuple(t *testing.T) {
	f := newFixture(t)
	tuple := f.tupleWithMode("go", guard.Mode("replay"))
	f.dropTuple("go", tuple)
	f.jobs[legJobName("go")] = "failure"
	f.expect(1, "leg go concluded failure", "tuple "+tuple.String()+" missing from the artifact")
}

// A leg cancelled with no artifact is UNMEASURED, not a failure: nothing measured it, so the aggregate must not
// report either a pass or a finding about what it saw.
func TestAggregateCancelledLegWithoutAnArtifact(t *testing.T) {
	f := newFixture(t)
	delete(f.results, "go")
	f.jobs[legJobName("go")] = "cancelled"
	findings := f.expect(2, "leg go is UNMEASURED (cancelled)")
	if strings.Contains(texts(findings), "uploaded no artifact") {
		t.Errorf("a non-qualifying leg's absent artifact is already UNMEASURED by the leg rule, and must not also be "+
			"reported as a missing upload:\n%s", texts(findings))
	}
}

// A required leg that concluded success but uploaded nothing is UNMEASURED: the leg may have been killed before
// TestMain wrote its file, and proceeding would credit a run nobody can see.
func TestAggregateQualifyingLegWithoutAnArtifact(t *testing.T) {
	f := newFixture(t)
	delete(f.results, "go")
	f.expect(2, "required SDK go concluded success but uploaded no artifact")
}

// no -results is UNMEASURED (exit 2), never 0: an aggregate that measured nothing agrees with every tree. This is a
// property of run(), not of the core, because the core is handed the results directly.
func TestRunWithoutResultsIsUnmeasured(t *testing.T) {
	for _, args := range [][]string{{}, {"-jobs", "jobs.json"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, func(string) string { return "" }, &stdout, &stderr, io.Discard)
		if code != 2 {
			t.Errorf("run(%v) = %d, want 2 (UNMEASURED)", args, code)
		}
		if !strings.Contains(stdout.String(), "-results not given") {
			t.Errorf("run(%v) stdout does not name the missing flag: %q", args, stdout.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-results", t.TempDir()}, func(string) string { return "" }, &stdout, &stderr, io.Discard); code != 2 {
		t.Errorf("run without -jobs = %d, want 2", code)
	}
	if !strings.Contains(stdout.String(), "-jobs not given") {
		t.Errorf("stdout does not name the missing -jobs: %q", stdout.String())
	}
}

// Two covered rows passing in O: the checked line's text is the assertion, because an aggregate that skipped the loop
// prints a smaller fraction, and "none failed" would read the same as "nothing was checked".
func TestAggregateTwoCoveredRowsPassing(t *testing.T) {
	f := newFixture(t)
	for sdk, id := range map[string]string{"go": "core:cleat_version", "python": "wit:durable-version"} {
		entry := f.tree.Inventory.SDKs[sdk]
		entry.Identities[id] = guard.Listing{Status: "covered"}
		f.tree.Inventory.SDKs[sdk] = entry
		f.results[sdk] = versionEvidence(f.results[sdk], id)
	}
	f.expectClean("checked 2 of 2 covered (identity, SDK) pairs against O")

	// The negative control the line exists for: two covered rows, and one leg's artifact dropped. `m` is counted from
	// the inventory, so it stays 2 while `n` falls to 1 -- and `n < m` is itself a finding, so a loop that skipped a
	// pair cannot print a smaller fraction and pass.
	gapped := newFixture(t)
	for sdk, id := range map[string]string{"go": "core:cleat_version", "python": "wit:durable-version"} {
		entry := gapped.tree.Inventory.SDKs[sdk]
		entry.Identities[id] = guard.Listing{Status: "covered"}
		gapped.tree.Inventory.SDKs[sdk] = entry
	}
	gapped.results["go"] = versionEvidence(gapped.results["go"], "core:cleat_version")
	delete(gapped.results, "python")
	gapped.expect(2,
		"checked 1 of 2 covered (identity, SDK) pairs against O",
		"checked 1 of 2: covered pair wit:durable-version (python) has no result in O",
	)
}

// versionEvidence turns durable-version's tuples into the evidence a `covered` row demands. The case file requires
// S.value and R.recorded (credits at step 0 of version/value, modes fresh and replay) and D3.answers (the defer
// case's credit at the scaffold's step 1, mode d0), so each tuple's step must hold the op's target inside its
// brackets -- which is the `host` layer's rule, re-derived by the guard from the recorded raw trace.
func versionEvidence(r guard.Results, target string) guard.Results {
	out := slices.Clone(r.Tuples)
	for i, tr := range out {
		if tr.Tuple.Call != "durable-version" {
			continue
		}
		path := "0"
		if tr.Tuple.Mode == guard.Mode("d0") {
			path = "1"
		}
		out[i] = guard.TupleResult{
			Tuple:  tr.Tuple,
			Status: guard.StatusPass,
			Steps:  []guard.StepResult{{Path: path, Op: "version", Outcome: guard.OK}},
			Raw:    brackets(path, target),
		}
	}
	return guard.Results{Header: r.Header, Tuples: out}
}

// A working binding removed, its case file kept: the tuples report unsupported and Go declares no such gap. The
// clean twin declares the gap (and the matching inventory listing) and passes -- which proves the finding is about
// the declaration, not about `unsupported` in general.
func TestAggregateUnexpectedUnsupported(t *testing.T) {
	f := newFixture(t)
	unsupportedCall(f, "go", "durable-version")
	f.expect(1, "unexpected unsupported: go has no binding for core:cleat_version")

	clean := newFixture(t)
	declareGap(clean, "go", "core:cleat_version", "the fixture declares the version gap", 4193)
	unsupportedCall(clean, "go", "durable-version")
	clean.expectClean()
}

// unsupportedCall makes every tuple of call report `unsupported` at its case's own credited step, which is what a
// removed guest arm produces.
func unsupportedCall(f *fixture, sdk, call string) {
	f.t.Helper()
	r := f.results[sdk]
	out := slices.Clone(r.Tuples)
	for i, tr := range out {
		if tr.Tuple.Call != call {
			continue
		}
		out[i] = guard.TupleResult{
			Tuple:  tr.Tuple,
			Status: guard.StatusUnsupported,
			Steps:  []guard.StepResult{{Path: f.creditedPath(tr.Tuple), Op: opOf(f.tree, call), Outcome: guard.Unsupported}},
		}
	}
	f.results[sdk] = guard.Results{Header: r.Header, Tuples: out}
}

// declareGap adds an expected_unsupported entry and the matching `listed pending` inventory entry, which CheckTree
// requires to carry the same issue number.
func declareGap(f *fixture, sdk, id, why string, issue int) {
	f.t.Helper()
	entry := f.tree.Inventory.SDKs[sdk]
	reason := fmt.Sprintf("pending: %s #%d", why, issue)
	entry.ExpectedUnsupported[id] = reason
	entry.Identities[id] = guard.Listing{Status: "listed", Reason: reason}
	f.tree.Inventory.SDKs[sdk] = entry
	f.rebuild(sdk)
}

// One core-only row, two ABIs: the deleted file is a finding for Go's E and nothing for Python's, because the row has
// no component identity and Python's E never held it.
func TestAggregateCoreOnlyRowHasNoComponentEquivalent(t *testing.T) {
	f := newFixture(t)
	delete(f.tree.Cases, guard.CasePath("cleat_json_parse"))
	for sdk := range f.results {
		f.rebuild(sdk)
	}
	f.expect(1, "required call cleat_json_parse contributes no tuple to E on core")
	if _, problems := guard.ExpectedSet(f.tree, "python"); len(problems) != 0 {
		t.Errorf("python's expected set reports %v; the row has no component identity, so it must say nothing", problems)
	}
}

// A helper loses its target while another case of the same required call still runs: R.recorded's only credit moves
// into a case whose helper op has no core target, and the case declares `only_abi: component` -- the honest form, so
// the guard's complaint is about the missing core credit and the leg's is that R.recorded contributes no core tuple,
// while version/value still runs.
func TestAggregateHelperLosesItsTarget(t *testing.T) {
	f := newFixture(t)
	addHelperRow(f)
	moveRecordedCreditToHelperCase(f)
	f.rebuild("go")
	f.rebuild("python")
	f.expect(1,
		"required outcome R.recorded of durable-version contributes no tuple to E on core",
		"durable-version: required outcome R.recorded has no credit in a case that applies on core",
	)
	// version/value still contributes its own tuples on core -- the other case of the same call still runs, which is
	// what makes this a fixture about one helper rather than about the call disappearing.
	set, problems := guard.ExpectedSet(f.tree, "go")
	for _, problem := range problems {
		if !strings.Contains(problem, "R.recorded") {
			t.Errorf("unexpected expected-set problem: %s", problem)
		}
	}
	if !slices.ContainsFunc(set, func(tuple guard.Tuple) bool { return tuple.Case == "version/value" }) {
		t.Errorf("version/value stopped running on go: %v", set)
	}
}

// opOf is the op a call's row declares. A call names one op in this tree, which is what a recorded step's Op field
// carries; the aggregate derives the identity from it (tree.OpIdentity), so a fixture must set it or every
// `unsupported` reads as an undeclared gap on an empty identity.
func opOf(tree guard.Tree, call string) string {
	row, ok := tree.RowForCall(call)
	if !ok || len(row.Ops) == 0 {
		return ""
	}
	return row.Ops[0]
}

// addHelperRow adds the fixture call table's `x-helper` row: a call with a component identity only, so an op `x` of
// it has no core target. This is the one way to make a helper lose its target on one ABI, because every real row has
// both identities.
func addHelperRow(f *fixture) {
	f.t.Helper()
	tree := &f.tree
	if tree.Universe[guard.Component] == nil {
		tree.Universe[guard.Component] = make(map[string][]string)
	}
	tree.Universe[guard.Component]["wit:x-helper"] = nil
	tree.Calls.Calls = append(tree.Calls.Calls, guard.CallRow{
		Call:       "x-helper",
		Class:      "K3",
		Identities: guard.CallIdentities{WIT: "x-helper"},
		Ops:        []string{"x"},
		Step:       json.RawMessage("null"),
		DSlot:      &guard.DeferSlot{ID: "D3.answers", By: "no-refusal", Cite: "engine/lifecycle.go:688"},
		Cases:      "pending: fixture helper, no case file #4193",
	})
	for name, entry := range tree.Inventory.SDKs {
		if entry.ABI != guard.Component {
			continue
		}
		entry.Identities["wit:x-helper"] = guard.Listing{Status: "listed", Reason: "pending: fixture helper #4193"}
		tree.Inventory.SDKs[name] = entry
	}
}

// moveRecordedCreditToHelperCase moves durable-version's R.recorded credit out of version/value and into a helper
// case whose step 1 is the fixture op `x`, declaring `only_abi: component` so the case is honestly component-only.
func moveRecordedCreditToHelperCase(f *fixture) {
	f.t.Helper()
	path := guard.CasePath("durable-version")
	file := f.tree.Cases[path]
	for i := range file.Cases {
		if file.Cases[i].ID != "version/value" {
			continue
		}
		file.Cases[i].Credits = slices.DeleteFunc(slices.Clone(file.Cases[i].Credits),
			func(c guard.Credit) bool { return c.Outcome == "R.recorded" })
	}
	sequence := []string{"open 0", "0 version", "close 0", "open 1", "1 x", "close 1", "end completed"}
	file.Cases = append(file.Cases, guard.Case{
		ID:      "version/replay-helper",
		Why:     "fixture: a helper op with no core target credits R.recorded",
		Steps:   []guard.Step{{Op: "version"}, {Op: "x"}},
		Credits: []guard.Credit{{Outcome: "R.recorded", Step: "0"}},
		Replay:  &guard.Replay{Expect: "recorded", Steps: []guard.Step{{Op: "version"}, {Op: "x"}}},
		OnlyABI: &guard.OnlyABI{ABIs: []guard.ABI{guard.Component}, Why: "fixture: op x has no core target"},
		Want: guard.Want{Trace: map[guard.Mode]guard.Trace{
			"fresh":  {Sequence: sequence, Omitted: []string{}},
			"replay": {Sequence: slices.Clone(sequence), Omitted: []string{}},
		}},
	})
	f.tree.Cases[path] = file
}

// A declared gap in a helper: an `unsupported` at a step no credit names fails the tuple instead of reading as
// unsupported, and the wording is guard.CheckResults' (guard/check.go), not the runner's ApplyUnsupported.
func TestAggregateDeclaredGapInAHelper(t *testing.T) {
	f := newFixture(t)
	addHelperCase(f)
	f.rebuild("go")
	tuple := guard.Tuple{SDK: "go", Call: "durable-version", Case: "version/replay-helper", Mode: guard.Mode("fresh")}
	f.replaceTuple("go", guard.TupleResult{
		Tuple:  tuple,
		Status: guard.StatusFail,
		Steps: []guard.StepResult{
			{Path: "0", Op: "version", Outcome: guard.OK},
			{Path: "1", Op: "json_parse", Outcome: guard.Unsupported},
		},
	})
	f.expect(1, "unsupported at step 1 of "+tuple.String()+", which no credit names (op json_parse)")
}

// addHelperCase adds a case of durable-version that credits R.recorded at step 0 and uses json_parse at step 1. The
// real version/value case keeps its own R.recorded credit, so E is unchanged on both ABIs; json_parse has no
// component target, so the case declares `only_abi: core`.
func addHelperCase(f *fixture) {
	f.t.Helper()
	path := guard.CasePath("durable-version")
	file := f.tree.Cases[path]
	sequence := []string{"open 0", "0 version", "close 0", "open 1", "1 json_parse", "close 1", "end completed"}
	file.Cases = append(file.Cases, guard.Case{
		ID:      "version/replay-helper",
		Why:     "fixture: a helper op at a step no credit names",
		Steps:   []guard.Step{{Op: "version"}, {Op: "json_parse"}},
		Credits: []guard.Credit{{Outcome: "R.recorded", Step: "0"}},
		Replay:  &guard.Replay{Expect: "recorded", Steps: []guard.Step{{Op: "version"}, {Op: "json_parse"}}},
		OnlyABI: &guard.OnlyABI{ABIs: []guard.ABI{guard.Core}, Why: "fixture: json_parse has no component target"},
		Want: guard.Want{Trace: map[guard.Mode]guard.Trace{
			"fresh":  {Sequence: sequence, Omitted: []string{}},
			"replay": {Sequence: slices.Clone(sequence), Omitted: []string{}},
		}},
	})
	f.tree.Cases[path] = file
}

// A required case file deleted while the others run: the call table still says required, so the missing file is named
// by call and path even though every identity is still `listed pending`.
func TestAggregateRequiredCaseFileDeleted(t *testing.T) {
	f := newFixture(t)
	delete(f.tree.Cases, guard.CasePath("durable-log"))
	for sdk := range f.results {
		f.rebuild(sdk)
	}
	f.expect(1, "required call durable-log contributes no tuple to E on core: case file tests/hostcalls/cases/durable-log.json is missing")
}

// ---------------------------------------------------------------------------------------------
// Section 8's S8 row: the promotion verdict, printed and never a finding.
// ---------------------------------------------------------------------------------------------

// A green run prints the predicate for every required leg, with its verdict and the count of each unmet clause, and a
// final line carrying the denominator and the promotable names. The text is the assertion: "printed nothing" and
// "printed nobody is promotable" are the same silence otherwise.
func TestAggregatePrintsThePromotionVerdict(t *testing.T) {
	f := newFixture(t)
	out, findings, exit := f.runAggregate()
	if exit != 0 || len(findings) != 0 {
		t.Fatalf("exit = %d, want 0 with no findings; findings:\n%s", exit, texts(findings))
	}
	for _, sdk := range []string{"go", "python"} {
		want := "promotion: " + sdk + ": BLOCKED — "
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in stdout:\n%s", want, out)
		}
	}
	for _, want := range []string{string(guard.ClausePending), "not in tier 1 evaluated", "promotable: none"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in stdout:\n%s", want, out)
		}
	}
}

// A leg that meets the bar prints PROMOTABLE, and the line still carries the denominator and names it in the promotable
// list. This drives writePromotion directly rather than aggregate(), because the tree a promotable required leg needs is
// one where every call has a required case file, and inventing thirty of those would make the fixture about the
// aggregate's tree checks rather than about the verdict.
func TestWritePromotionNamesAPromotableLeg(t *testing.T) {
	root := testRepoRoot(t)
	tree, err := guard.LoadTree(root)
	if err != nil {
		t.Fatalf("loading the tree: %v", err)
	}
	tree.Milestone = guard.GatedMilestone
	clearPromotionBar(t, &tree, "go")
	// rust is the SDK the design's S8 row is really about: a TIER-2 SDK that meets the bar must be NAMED, and its leg is
	// not required, so it appears nowhere else. Each SDK gets an artifact that records nothing known, which is the
	// precondition for any verdict at all; a nil artifact is UNMEASURED and can never be promotable, which is its own
	// fixture in guard/promotion_test.go.
	clearPromotionBar(t, &tree, "rust")
	var out bytes.Buffer
	writePromotion(&out, tree, map[string]guard.Results{
		"go":   {Header: guard.Header{SDK: "go"}},
		"rust": {Header: guard.Header{SDK: "rust"}},
	})
	got := out.String()
	if want := "promotion: go: PROMOTABLE\n"; !strings.Contains(got, want) {
		t.Errorf("missing %q in:\n%s", want, got)
	}
	if want := "promotable: rust"; !strings.Contains(got, want) {
		t.Errorf("a tier-2 SDK meets the bar and the line does not name it (%q):\n%s", want, got)
	}
	// The counts in the denominator are a census of a growing population -- S5 and S6 add four legs -- so the assertion is
	// on the LINE's shape and on the name, not on 2 and 4: a test that pinned those would go red on a correct tree the day
	// a leg is added, which is the census trap this repo has paid for repeatedly.
	if want := "required leg(s) and "; !strings.Contains(got, want) {
		t.Errorf("missing the denominator %q in:\n%s", want, got)
	}
	if want := "SDK(s) not in tier 1 evaluated; promotable: rust"; !strings.Contains(got, want) {
		t.Errorf("missing the denominator tail %q in:\n%s", want, got)
	}
}

// A required leg whose job did not conclude success earns no credit whatever its artifact says, and the promotion
// verdict must not read that artifact either: the same cleared tree reads PROMOTABLE when the job succeeded and
// UNMEASURED when it was skipped, even though the artifact itself is complete and reconciled.
func TestAggregatePromotionIgnoresANonQualifyingLegsArtifact(t *testing.T) {
	f := newFixture(t)
	clearPromotionBar(t, &f.tree, "go")
	f.rebuild("go")
	f.rebuild("python")
	out, _, _ := f.runAggregate()
	if !strings.Contains(out, "promotion: go: PROMOTABLE") {
		t.Fatalf("control: a cleared, qualifying leg does not read PROMOTABLE:\n%s", out)
	}
	f.jobs[legJobName("go")] = "skipped"
	out, _, _ = f.runAggregate()
	if strings.Contains(out, "promotion: go: PROMOTABLE") {
		t.Fatalf("a skipped leg's full artifact still reads PROMOTABLE:\n%s", out)
	}
	if !strings.Contains(out, "promotion: go: UNMEASURED") {
		t.Errorf("a skipped leg's promotion line does not read UNMEASURED:\n%s", out)
	}
}

// An artifact outside the tier-1 required legs that failed a gate -- guard.Fresh (partial, or a missing tuple) or
// reconcileArtifact (a status the aggregate refuses) -- is never evidence for a promotion verdict: the tier-2 SDK it
// names is not named promotable, while the clean control is.
func TestAggregatePromotionIgnoresAnUntrustedTier2Artifact(t *testing.T) {
	clean := func(t *testing.T) (*fixture, string) {
		t.Helper()
		f := newFixture(t)
		clearPromotionBar(t, &f.tree, "rust")
		f.rebuild("go")
		f.rebuild("python")
		f.results["rust"] = f.artifact("rust")
		out, _, _ := f.runAggregate()
		return f, out
	}
	_, out := clean(t)
	if !strings.Contains(out, "promotable: rust") {
		t.Fatalf("control: a cleared tier-2 SDK with a clean artifact is not named promotable:\n%s", out)
	}

	t.Run("partial header", func(t *testing.T) {
		f, _ := clean(t)
		r := f.results["rust"]
		r.Header.Partial = true
		f.results["rust"] = r
		out, findings, _ := f.runAggregate()
		if strings.Contains(out, "promotable: rust") {
			t.Fatalf("a partial tier-2 artifact still names rust promotable:\n%s", out)
		}
		if !strings.Contains(texts(findings), "partial results") {
			t.Errorf("a partial artifact did not fail guard.Fresh:\n%s", texts(findings))
		}
	})

	t.Run("missing tuple", func(t *testing.T) {
		f, _ := clean(t)
		r := f.results["rust"]
		r.Tuples = r.Tuples[1:]
		f.results["rust"] = r
		out, findings, _ := f.runAggregate()
		if strings.Contains(out, "promotable: rust") {
			t.Fatalf("a stale (incomplete) tier-2 artifact still names rust promotable:\n%s", out)
		}
		if !strings.Contains(texts(findings), "missing from the artifact") {
			t.Errorf("a missing tuple did not fail guard.Fresh:\n%s", texts(findings))
		}
	})

	t.Run("refused status", func(t *testing.T) {
		f, _ := clean(t)
		r := f.results["rust"]
		r.Tuples = slices.Clone(r.Tuples)
		r.Tuples[0].Status = guard.Status("skipped")
		f.results["rust"] = r
		out, findings, _ := f.runAggregate()
		if strings.Contains(out, "promotable: rust") {
			t.Fatalf("a tier-2 artifact with a refused status still names rust promotable:\n%s", out)
		}
		if !strings.Contains(texts(findings), "status skipped") {
			t.Errorf("a refused status was not named by reconcileArtifact:\n%s", texts(findings))
		}
	})
}

// The fixture that catches the regression this slice is most likely to cause: the real tree is BLOCKED for both required
// legs and the run still exits 0, because the promotion line is a print and not a finding.
func TestWritePromotionIsNotAFinding(t *testing.T) {
	f := newFixture(t)
	out, findings, exit := f.runAggregate()
	if exit != 0 || len(findings) != 0 {
		t.Fatalf("exit = %d, want 0 with no findings; findings:\n%s", exit, texts(findings))
	}
	if !strings.Contains(out, "promotion: go: BLOCKED") {
		t.Errorf("go does not read blocked:\n%s", out)
	}
	for _, found := range findings {
		if strings.Contains(found.Text, "promotion") {
			t.Errorf("the promotion verdict is a finding: %q", found.Text)
		}
	}
}

// clearPromotionBar resolves one SDK's bar in a fixture tree: every K1-K4 identity that is not a `permanent:` departure
// covered, its `failure_gaps` cleared, its pending `expected_unsupported` entries cleared, and its ledger entries
// dropped. The `permanent:` records stay, so a predicate that counted them would not read this SDK as promotable.
func clearPromotionBar(t *testing.T, tree *guard.Tree, sdk string) {
	t.Helper()
	entry := tree.Inventory.SDKs[sdk]
	byIdentity := make(map[string]guard.CallRow, len(tree.Calls.Calls))
	for _, row := range tree.Calls.Calls {
		if id := row.RowIdentity(entry.ABI); id != "" {
			byIdentity[id] = row
		}
	}
	for id, listing := range entry.Identities {
		if strings.HasPrefix(strings.TrimSpace(listing.Reason), "permanent:") {
			continue
		}
		if row, ok := byIdentity[id]; ok && row.Class == "K5" {
			continue
		}
		entry.Identities[id] = guard.Listing{Status: "covered"}
	}
	for id, reason := range entry.ExpectedUnsupported {
		if strings.Contains(strings.TrimSpace(reason), "pending:") {
			delete(entry.ExpectedUnsupported, id)
		}
	}
	entry.FailureGaps = nil
	tree.Inventory.SDKs[sdk] = entry
	tree.Ledger.Entries = slices.DeleteFunc(slices.Clone(tree.Ledger.Entries), func(e guard.LedgerEntry) bool { return e.SDK == sdk })
}

// ---------------------------------------------------------------------------------------------
// The command's own plumbing.
// ---------------------------------------------------------------------------------------------

// readResults reads only `results-*.json`: the `go test -json` stream the leg uploads beside it is not an artifact,
// and feeding it to guard.ParseResults would exit 2 on a parse error on every run.
func TestRunReadsOnlyResultFiles(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	for sdk, r := range f.results {
		data, err := r.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "results-"+sdk+".json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		stream := `{"Action":"pass","Package":"github.com/cleat-team/cleat/tests/hostcalls","Test":"TestHostCallConformance"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "hostcalls-"+sdk+".json"), []byte(stream), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// One job per required leg, from the fixture itself: this test said go and python by name until the C# leg became required (cleat#4193 S6a),
	// and a hardcoded list reads every leg added since as "no such job in this run attempt".
	var jobs []map[string]string
	for _, name := range slices.Sorted(maps.Keys(f.jobs)) {
		jobs = append(jobs, map[string]string{"name": name, "conclusion": f.jobs[name]})
	}
	jobsData, err := json.Marshal([]map[string]any{{"jobs": jobs}})
	if err != nil {
		t.Fatal(err)
	}
	jobsPath := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(jobsPath, jobsData, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"-results", dir, "-jobs", jobsPath, "-root", f.root, "-invocation", fixtureInvocation},
		func(string) string { return "" }, &stdout, &stderr, io.Discard)
	if code != 0 {
		t.Fatalf("run = %d, want 0; stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	// A predicate, not a count: how many (identity, SDK) pairs the tree has covered grows with every slice, and the point here is that the
	// results-*.json files were read (the go-test stream beside them was not).
	if !strings.Contains(stdout.String(), "covered (identity, SDK) pairs against O") {
		t.Errorf("missing the checked line in:\n%s", stdout.String())
	}
}

// The jobs file is SOFT: a missing or unparseable one leaves every required leg reading "no such job in this run
// attempt" (UNMEASURED by the leg rule), never a crash. The file is written under `|| true` upstream.
func TestReadJobsIsSoft(t *testing.T) {
	if got := readJobs(filepath.Join(t.TempDir(), "absent.json")); len(got) != 0 {
		t.Errorf("an absent file gave %v, want an empty map", got)
	}
	garbage := filepath.Join(t.TempDir(), "garbage.json")
	if err := os.WriteFile(garbage, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readJobs(garbage); len(got) != 0 {
		t.Errorf("garbage gave %v, want an empty map", got)
	}
	// Both shapes the API produces: `--slurp` wraps the pages in one array, and plain `--paginate` streams documents.
	slurped := filepath.Join(t.TempDir(), "slurped.json")
	if err := os.WriteFile(slurped, []byte(`[{"jobs":[{"name":"hostcalls (go)","conclusion":"success"}]}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readJobs(slurped); got["hostcalls (go)"] != "success" {
		t.Errorf("slurped: %v", got)
	}
	streamed := filepath.Join(t.TempDir(), "streamed.json")
	stream := "{\"jobs\":[{\"name\":\"hostcalls (go)\",\"conclusion\":\"failure\"}]}\n" +
		"{\"jobs\":[{\"name\":\"hostcalls (python)\",\"conclusion\":\"success\"}]}\n"
	if err := os.WriteFile(streamed, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readJobs(streamed)
	if got["hostcalls (go)"] != "failure" || got["hostcalls (python)"] != "success" {
		t.Errorf("streamed: %v", got)
	}
}

// The job display names the aggregate reads from the jobs API are the ones the WORKFLOW declares. Renaming a leg's
// `name:` in the YAML now fails here, rather than only as "no such job in this run attempt" on the first live run --
// which stays the behavioural detector, but arrives a CI round-trip later.
//
// The assertion is a SUBSET, not set equality: S5/S6 add the other four legs to this one workflow, and a leg whose
// SDK is not yet `required` is legitimately present without being required here.
func TestWorkflowJobNamesMatchTheAggregate(t *testing.T) {
	root := testRepoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "hostcalls.yml"))
	if err != nil {
		t.Fatalf("reading the workflow: %v", err)
	}
	var doc struct {
		Jobs map[string]struct {
			Name string `yaml:"name"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing the workflow: %v", err)
	}
	names := make(map[string]bool, len(doc.Jobs))
	for _, job := range doc.Jobs {
		if job.Name != "" {
			names[job.Name] = true
		}
	}
	tree, err := guard.LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	for sdk, entry := range tree.Inventory.SDKs {
		if entry.Leg != "required" {
			continue
		}
		if !names[legJobName(sdk)] {
			t.Errorf("SDK %s's leg is required, and no job in the workflow is named %q: %v", sdk, legJobName(sdk), sortedNames(names))
		}
	}
	for _, want := range []string{"hostcalls aggregate", "PR edit gate"} {
		if !names[want] {
			t.Errorf("the workflow has no job named %q: %v", want, sortedNames(names))
		}
	}
}

func sortedNames(names map[string]bool) []string {
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}
