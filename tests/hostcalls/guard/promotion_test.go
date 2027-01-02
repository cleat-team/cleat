package guard

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The fixtures of design section 8's S8 row: one SDK that meets #4185's bar, one that misses each clause with its named
// violation, a tier-2 SDK that meets the bar named for promotion, and a tier-1 SDK already promoted.
//
// Every fixture mutates the REAL tree in memory (guard.Tree's exported fields), exactly as this package's other
// fixtures do, so a clause is proved against the inventory that exists rather than against a shape written here. Each
// one asserts the clause by NAME and the entry by name: `len(Unmet) == 1` would be satisfied by the wrong clause.

// promotionTree is the real tree at the gated milestone: the milestone a promotion verdict is asked at, because the
// inventory only carries `covered` rows there (CheckTree's own rule).
func promotionTree(t *testing.T) Tree {
	t.Helper()
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatalf("loading the tree: %v", err)
	}
	tree.Milestone = GatedMilestone
	return tree
}

// clearBar makes one SDK meet the bar: every K1-K4 identity that is not a recorded `permanent:` departure covered, its
// failure gaps cleared, and its `pending:` expected gaps cleared.
//
// The `permanent:` listings are deliberately LEFT IN PLACE, and that is load-bearing rather than tidy. Go's five (six until cleat#5192)
// `permanent:` listings are themselves K1-K4 class rows, so covering them too would remove the only evidence that the
// predicate exempts `permanent:` at all -- and with no fixture reading them, a version of the predicate that treated
// them as blocking would turn no test red. Left in place, this fixture goes red on exactly that mutation, and the
// same holds for the five `permanent:` `expected_unsupported` records clause 4 must not count.
func clearBar(t *testing.T, tree *Tree, sdk string) {
	t.Helper()
	entry, ok := tree.Inventory.SDKs[sdk]
	if !ok {
		t.Fatalf("SDK %s is not in the inventory", sdk)
	}
	rows := identityRows(*tree, entry.ABI)
	for id, listing := range entry.Identities {
		if strings.HasPrefix(strings.TrimSpace(listing.Reason), "permanent:") {
			continue
		}
		if row, ok := rows[id]; ok && row.Class == "K5" {
			continue // K5 is not guest-reachable; the real tree still lists it pending and the predicate must skip it
		}
		entry.Identities[id] = Listing{Status: "covered"}
	}
	for id, reason := range entry.ExpectedUnsupported {
		if pendingIssue(reason) == "" {
			continue
		}
		delete(entry.ExpectedUnsupported, id)
	}
	entry.FailureGaps = nil
	tree.Inventory.SDKs[sdk] = entry
	tree.Ledger.Entries = slices.DeleteFunc(slices.Clone(tree.Ledger.Entries), func(e LedgerEntry) bool { return e.SDK == sdk })
}

// artifact is an artifact for one SDK that records nothing known: the predicate's precondition for a verdict at all is
// that this run produced one (PromotionBar's nil case is UNMEASURED, and its own fixture below).
func artifact(sdk string) *Results { return &Results{Header: Header{SDK: sdk}} }

// unmetClause returns the named clause's entry and whether it is present.
func unmetClause(bar Bar, clause Clause) (Unmet, bool) {
	for _, unmet := range bar.Unmet {
		if unmet.Clause == clause {
			return unmet, true
		}
	}
	return Unmet{}, false
}

func assertUnmet(t *testing.T, bar Bar, clause Clause, name string) {
	t.Helper()
	unmet, ok := unmetClause(bar, clause)
	if !ok {
		t.Fatalf("%s: %s is unmet and the bar does not say so: %+v", bar.SDK, clause, bar)
	}
	if unmet.Count < 1 {
		t.Errorf("%s: %s has count %d, want at least 1", bar.SDK, clause, unmet.Count)
	}
	if name != "" && !slices.Contains(unmet.Examples, name) {
		t.Errorf("%s: %s does not name %q, examples %v", bar.SDK, clause, name, unmet.Examples)
	}
}

func assertPromotable(t *testing.T, bar Bar) {
	t.Helper()
	if !bar.Promotable {
		t.Fatalf("%s is not promotable: %+v", bar.SDK, bar)
	}
	if len(bar.Unmet) != 0 || len(bar.Unmeasured) != 0 {
		t.Fatalf("%s is promotable and carries entries: %+v", bar.SDK, bar)
	}
}

// The control the clean fixture is measured against: on the real tree some required SDK is not promotable, and the reason is its own pending
// coverage. Without this, "promotable after the mutation" would not say the mutation did anything.
//
// This asserts a property of TODAY's tree, so it is meant to be edited rather than deleted the day it stops holding: S3-S6 resolve the pending
// entries, and the SDK that gets there is promotable on the real tree, which is the outcome the bar exists to report.
//
// Go became promotable on the real tree when its last pending identities left the set: the plain wait_for_event is a recorded permanent departure
// (cleat#5181) and the resumable wait is covered (cleat#5183). Python joined it when the plain wait was measured (cleat#5424), its last pending
// row, so those two are asserted promotable here. TypeScript is tier 1 as well (tiers.yaml lists go, python and typescript), and it is still
// blocked: its resumable wait has no arm, because it departs on the core timeout halves with an SDK-produced departure that tier 1 cannot carry as
// a known failure (cleat#5437). Java and Rust are blocked on the same pending resumable wait (cleat#5437, four known failures each), and C# left the
// blocked set when cleat#5442 armed both waits. So the control still has blocked SDKs to measure the fixtures against. The loop reads every required
// SDK, not only tier 1, so that a tier-2 or component SDK that gets there is not asserted either way. The day cleat#5437 lands, this is the test to edit.
func TestPromotionBarRealTreeIsBlocked(t *testing.T) {
	tree := promotionTree(t)
	blocked := 0
	for _, sdk := range slices.Sorted(maps.Keys(tree.Inventory.SDKs)) {
		if tree.Inventory.SDKs[sdk].Leg != "required" {
			continue
		}
		bar := PromotionBar(tree, sdk, artifact(sdk))
		if sdk == "go" || sdk == "python" {
			assertPromotable(t, bar)
			continue
		}
		if bar.Promotable {
			// Promotable and not asserted above: a tier-2 SDK that got there. It is no control, and it is not a failure.
			continue
		}
		blocked++
		if _, ok := unmetClause(bar, ClausePending); !ok {
			t.Fatalf("%s's real-tree bar is not promotable with no unmet pending clause, so the fixtures that clear pending coverage and "+
				"expect PROMOTABLE no longer prove anything: %+v", sdk, bar)
		}
	}
	if blocked == 0 {
		t.Fatal("no required SDK is blocked on the real tree, so the fixtures that clear pending coverage prove nothing")
	}
}

// The clean fixture: a tier-1 SDK meets the bar once its pending coverage is resolved, and it is still tier 1.
func TestPromotionBarCleanTier1SDKIsPromotable(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	bar := PromotionBar(tree, "go", artifact("go"))
	assertPromotable(t, bar)
	if bar.Tier2 {
		t.Errorf("go is in tiers.yaml's tier1.languages and the bar calls it tier 2")
	}
}

// A tier-2 SDK meeting the bar is promotable, which is the field the aggregate's final line reads. Rust also carries
// three K5 `pending:` rows the clean mutation cannot cover, so this fixture pins the K5 exclusion as well as the verdict.
func TestPromotionBarCleanTier2SDKIsNamedPromotable(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "rust")
	entry := tree.Inventory.SDKs["rust"]
	k5 := 0
	rows := identityRows(tree, entry.ABI)
	for id, listing := range entry.Identities {
		if row, ok := rows[id]; ok && row.Class == "K5" && pendingIssue(listing.Reason) != "" {
			k5++
		}
	}
	if k5 == 0 {
		t.Fatalf("rust on this tree has no K5 pending rows the clean mutation leaves behind, so this fixture no longer "+
			"pins the K5 exclusion: %+v", entry.Identities)
	}
	bar := PromotionBar(tree, "rust", artifact("rust"))
	assertPromotable(t, bar)
	if !bar.Tier2 {
		t.Errorf("rust is not in tiers.yaml's tier1.languages and the bar does not call it tier 2")
	}
}

// Clause 1: one K1-K4 identity back to a `listed pending:` row, and the bar names that identity and that clause.
func TestPromotionBarMissesPendingEntry(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	const id = "core:cleat_call"
	entry.Identities[id] = Listing{Status: "listed", Reason: "pending: the call family has no conformance case yet #4193"}
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	assertUnmet(t, bar, ClausePending, id)
	if bar.Promotable {
		t.Error("a K1-K4 pending entry blocks promotion and the bar says promotable")
	}
}

// Clause 2: a ledger entry whose case credits D0, which is one of the bar's dimensions, blocks and names both the tuple
// and its issue.
func TestPromotionBarMissesKnownFailureInABarDimension(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := LedgerEntry{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/refused-in-a-defer-segment", Mode: "d0", Issue: 4193}
	tree.Ledger.Entries = append(tree.Ledger.Entries, entry)
	bar := PromotionBar(tree, "go", artifact("go"))
	assertUnmet(t, bar, ClauseKnownFailure, entry.Tuple().String()+" (#4193)")
}

// An observed `known` tuple blocks even with an empty ledger: the ledger is a claim the tree carries, and this run's own
// observation is evidence that must not need a second entry to count.
func TestPromotionBarBlocksOnAnObservedKnownFailure(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	tuple := Tuple{SDK: "go", Call: "side-effect-recorded", Case: "side-effect-recorded/refused-in-a-defer-segment", Mode: "d0"}
	o := artifact("go")
	o.Tuples = []TupleResult{{Tuple: tuple, Status: StatusKnown}}
	bar := PromotionBar(tree, "go", o)
	assertUnmet(t, bar, ClauseKnownFailure, tuple.String())
}

// The discriminating fixture: a known failure whose case credits only D3 (here `now/answered-in-a-defer-segment`) does
// not block. Every other clause-2 fixture passes a predicate that blocks on ANY known failure; this one does not, which
// is what makes the dimension derivation a measurement rather than a claim.
func TestPromotionBarKnownFailureOutsideTheBarDoesNotBlock(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	const call, caseID = "durable-now", "now/answered-in-a-defer-segment"
	file, ok := tree.CaseFile(call)
	if !ok {
		t.Fatalf("%s has no case file; this fixture needs a real D3-only case", call)
	}
	var credits []string
	for _, c := range file.Cases {
		if c.ID != caseID {
			continue
		}
		for _, credit := range c.Credits {
			credits = append(credits, credit.Outcome)
		}
	}
	if len(credits) == 0 || !slices.Equal(credits, []string{"D3.answers"}) {
		t.Fatalf("%s credits %v, so it is not the D3-only case this fixture needs", caseID, credits)
	}
	tree.Ledger.Entries = append(tree.Ledger.Entries, LedgerEntry{SDK: "go", Call: call, Case: caseID, Mode: "d0", Issue: 4193})
	bar := PromotionBar(tree, "go", artifact("go"))
	assertPromotable(t, bar)
}

// A ledger entry whose case file the tree does not hold is UNMEASURED, never "not in the bar": the predicate cannot
// classify the entry, and a verdict over a gap would be a claim it did not establish.
func TestPromotionBarMissingCaseFileIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	tree.Ledger.Entries = append(tree.Ledger.Entries, LedgerEntry{SDK: "go", Call: "durable-now", Case: "now/value", Mode: "fresh", Issue: 4193})
	delete(tree.Cases, CasePath("durable-now"))
	bar := PromotionBar(tree, "go", artifact("go"))
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("a missing case file is not reported as UNMEASURED: %+v", bar)
	}
	if bar.Promotable {
		t.Error("the bar is promotable over an entry it could not classify")
	}
	if _, ok := unmetClause(bar, ClauseKnownFailure); ok {
		t.Error("an entry that could not be classified is counted as a known failure")
	}
}

// Clause 3: a `failure_gaps` entry blocks and the field is named.
func TestPromotionBarMissesFailureGaps(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	entry.FailureGaps = map[string]string{"code": "pending: the guest reports only the message string #4193"}
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	assertUnmet(t, bar, ClauseFailureGaps, "code")
}

// Clause 4: a `pending:` expected_unsupported entry blocks and the identity is named. A real tree lists the same
// identity `listed pending:` -- the guard's form rule requires the two to match -- so clause 1 fires beside it, and that
// is the honest reading of a tree in this state rather than a defect in the fixture.
func TestPromotionBarMissesPendingExpectedGap(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	const id = "core:cleat_fetch"
	reason := "pending: the Go SDK's Fetch methods map to cleat_call #4193"
	entry.Identities[id] = Listing{Status: "listed", Reason: reason}
	entry.ExpectedUnsupported[id] = reason
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	assertUnmet(t, bar, ClauseExpectedGap, id)
}

// A `listed` reason the predicate cannot classify -- neither a parseable `pending:` nor a `permanent:` record -- is
// UNMEASURED, not skipped. CheckTree names the same row as a violation; this asserts the predicate does not
// independently read "cannot classify" as "does not block", which is the direction that flatters a verdict.
func TestPromotionBarUnclassifiableListingIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	const id = "core:cleat_call"
	entry.Identities[id] = Listing{Status: "listed", Reason: "blocked for now"} // below pendingIssue's 16-character bar
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	if bar.Promotable {
		t.Fatalf("an unclassifiable listed reason reads as promotable: %+v", bar)
	}
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("an unclassifiable listed reason is not reported as UNMEASURED: %+v", bar)
	}
	if _, ok := unmetClause(bar, ClausePending); ok {
		t.Error("an unclassifiable listed reason is counted as a pending entry")
	}
}

// The same rule for clause 4: an `expected_unsupported` reason that is neither `pending:` nor `permanent:` is
// UNMEASURED, not an entry that silently does not block. The identity is left as `clearBar` made it, so clause 1 has
// nothing to say and the verdict turns on clause 4 alone.
func TestPromotionBarUnclassifiableExpectedGapIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	entry.ExpectedUnsupported["core:cleat_fetch"] = "known gap"
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	if bar.Promotable {
		t.Fatalf("an unclassifiable expected_unsupported reason reads as promotable: %+v", bar)
	}
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("an unclassifiable expected_unsupported reason is not reported as UNMEASURED: %+v", bar)
	}
	if _, ok := unmetClause(bar, ClauseExpectedGap); ok {
		t.Error("an unclassifiable expected_unsupported reason is counted as a pending gap")
	}
	if _, ok := unmetClause(bar, ClausePending); ok {
		t.Errorf("clause 1 fired on a covered identity, so this fixture is not isolating clause 4: %+v", bar)
	}
}

// A partial artifact -- the run was filtered with -run, so tuples are missing by construction -- is UNMEASURED: it is
// not evidence that a cleared bar is clear, and a predicate handed one directly must say so rather than read the
// tuples it happens to hold.
func TestPromotionBarPartialArtifactIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	o := artifact("go")
	o.Header.Partial = true
	bar := PromotionBar(tree, "go", o)
	if bar.Promotable {
		t.Fatalf("a partial artifact reads as promotable: %+v", bar)
	}
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("a partial artifact is not reported as UNMEASURED: %+v", bar)
	}
}

// An artifact whose header names another SDK is not this SDK's result, and the predicate must not read its empty
// tuple list as "no known failures".
func TestPromotionBarArtifactForAnotherSDKIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	bar := PromotionBar(tree, "go", artifact("python"))
	if bar.Promotable {
		t.Fatalf("another SDK's artifact reads as promotable: %+v", bar)
	}
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("another SDK's artifact is not reported as UNMEASURED: %+v", bar)
	}
}

// A listing status other than covered or listed (an empty or misspelled status) is UNMEASURED, not silently skipped:
// skipping it is the same "cannot classify reads as does not block" failure as an unclassifiable reason.
func TestPromotionBarUnknownListingStatusIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	entry := tree.Inventory.SDKs["go"]
	const id = "core:cleat_call"
	entry.Identities[id] = Listing{Status: "partially-covered", Reason: "pending: fixture status #4193"}
	tree.Inventory.SDKs["go"] = entry
	bar := PromotionBar(tree, "go", artifact("go"))
	if bar.Promotable {
		t.Fatalf("an unknown listing status reads as promotable: %+v", bar)
	}
	if len(bar.Unmeasured) == 0 {
		t.Fatalf("an unknown listing status is not reported as UNMEASURED: %+v", bar)
	}
	if _, ok := unmetClause(bar, ClausePending); ok {
		t.Error("an unknown listing status is counted as a pending entry")
	}
}

// The absence of an artifact is UNMEASURED, not clean: a run that recorded nothing cannot support a verdict, and the
// ledger alone is not evidence about this run.
func TestPromotionBarWithoutAnArtifactIsUnmeasured(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	bar := PromotionBar(tree, "go", nil)
	if bar.Promotable {
		t.Error("the bar is promotable with no artifact for this run")
	}
	if len(bar.Unmeasured) == 0 {
		t.Errorf("no artifact is not reported: %+v", bar)
	}
}

// The ledger's own entry is per SDK: python's #5145 entry must not block go, whose case set is a different one.
func TestPromotionBarCountsOnlyItsOwnSDKsLedgerEntries(t *testing.T) {
	tree := promotionTree(t)
	clearBar(t, &tree, "go")
	// The real ledger has been empty since cleat#5185 closed its last entries (the child awaits' g1 and h tuples), so the per-SDK counting is
	// pinned with two SYNTHETIC Python entries on a case that credits the bar's dimensions. They are never written to known-failures.json.
	for _, mode := range []Mode{"g1", "h"} {
		tree.Ledger.Entries = append(tree.Ledger.Entries, LedgerEntry{SDK: "python", Call: "durable-await-child",
			Case: "await-child/defer-scaffold", Mode: mode, Issue: 5185})
	}
	bar := PromotionBar(tree, "go", artifact("go"))
	assertPromotable(t, bar)

	// Every Python entry of the ledger counts against Python's bar, and none counts against Go's. The examples a bar names are the first few in
	// sorted order, so the count is what says that all of them were read: pinning one entry's name stopped holding the day a sixth Python entry
	// sorted ahead of it (S4c's three child awaits).
	python := PromotionBar(tree, "python", artifact("python"))
	assertUnmet(t, python, ClauseKnownFailure, "")
	// The same predicate PromotionBar applies, not every python entry: an entry whose case credits no D0-D2, R or L outcome is not on the bar.
	want := 0
	counter := &barBuilder{}
	for _, entry := range tree.Ledger.Entries {
		if entry.SDK == "python" && counter.inBarDimension(tree, entry.Call, entry.Case, "python") {
			want++
		}
	}
	if want == 0 {
		t.Fatal("no python ledger entry is in the bar's dimensions, so the count below would compare nothing")
	}
	unmet, _ := unmetClause(python, ClauseKnownFailure)
	if unmet.Count != want {
		t.Errorf("python's known-failure count is %d, want the %d python entries in the ledger", unmet.Count, want)
	}
}
