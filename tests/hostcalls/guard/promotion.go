package guard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Clause names one part of #4185's bar, as design section 8's S8 row writes it: no `pending:` entry in K1-K4 for this
// SDK, no known failure in D0-D2, R or L, no `failure_gaps`, no `pending:` `expected_unsupported` entry.
type Clause string

const (
	ClausePending      Clause = "pending: entries in K1-K4"
	ClauseKnownFailure Clause = "known failures in D0-D2, R or L"
	ClauseFailureGaps  Clause = "failure_gaps"
	ClauseExpectedGap  Clause = "pending: expected_unsupported entries"
)

// clauseOrder is the order the bar is reported in, so two Bars that differ only in map iteration order print the same.
var clauseOrder = []Clause{ClausePending, ClauseKnownFailure, ClauseFailureGaps, ClauseExpectedGap}

// exampleCap bounds the names carried for one unmet clause: the line is read by a person, and the count beside it says
// how many there are.
const exampleCap = 3

// barPrefixes are the outcome-ID families #4185's bar names for a known failure: D0-D2, R and L. `D3.` is deliberately
// absent: D3 ("answered in a defer segment") is the outcome a call is FOR, not a refusal, a suspension, a failure or a
// lost call, so a case that credits D3 records a call that worked. Fifteen of the seventeen K3 calls have a case whose
// credit names D3 and nothing else; durable-poll-update and side-effect-recorded have no D3 case at all (their two
// cases credit S.value + R.recorded and D0.refused). The prefix is read from the case's own `credits`, never from its
// mode: `modeTable` maps `D0.refused`, `D0.suspends` and `D3.answers` to the same mode, and `R.*` to the same modes as
// `S.*` and `F.*`.
var barPrefixes = []string{"D0.", "D1.", "D2.", "R.", "L."}

// Unmet is one clause of the bar an SDK does not meet: how many entries block it, and up to exampleCap of their names.
type Unmet struct {
	Clause   Clause
	Count    int
	Examples []string
}

// Bar is one SDK's promotion verdict (design section 8, row S8). It is a coverage verdict, never a tier or leg
// decision: #4185 owns those.
type Bar struct {
	SDK        string
	Tier2      bool // not in tiers.yaml's tier1.languages; a derivation, because nothing in Go parses its tier2 block
	Promotable bool // len(Unmet) == 0 and len(Unmeasured) == 0
	Unmet      []Unmet
	Unmeasured []string // what the predicate could not establish, so a verdict is never reported over a gap
}

// PromotionBar is #4185's bar for one SDK, over the tree and (optionally) this run's artifact for that SDK. It reads
// nothing from the environment; the aggregate and the tests hand it the same data.
//
// `o == nil` means this run has no artifact for the SDK, and is reported in Unmeasured rather than read as clean: an
// artifact that is absent and one that records no known failure are different facts, and only the second supports a
// verdict. The ledger is consulted either way -- it is a claim the tree carries, not an observation of this run -- and
// an observed `known` tuple is unioned with it, so a run that saw a bar failure blocks promotion even with an empty
// ledger.
//
// An identity or case the predicate cannot look up is Unmeasured, never counted as absent: a check that cannot
// establish its precondition says so. K5 listings are excluded from clause 1 (the design's bar is "in K1-K4"), and a
// `permanent:` reason never blocks, in either the inventory or `expected_unsupported` (design section 3.4, which says so
// for both).
//
// A caller must pass only an artifact its leg qualified with and that passed guard.Fresh and reconcileArtifact, or nil
// for anything else: the aggregate builds that set and hands PromotionBar nothing but it. The predicate cannot re-run
// those gates on its own (Fresh needs the run header and the expected set), so it checks the two facts the artifact's
// own header carries -- `partial` and a header SDK that names another SDK -- and treats either as no usable artifact;
// an untrusted artifact is never evidence that a bar is clear.
func PromotionBar(t Tree, sdk string, o *Results) Bar {
	bar := Bar{SDK: sdk, Tier2: !slices.Contains(t.Tier1, sdk)}
	entry, ok := t.Inventory.SDKs[sdk]
	if !ok {
		bar.Unmeasured = []string{"SDK " + sdk + " is not in the inventory"}
		return bar
	}
	b := barBuilder{unmet: make(map[Clause]*clauseTally)}
	if o != nil {
		switch {
		case o.Header.Partial:
			b.unmeasuredf("the results for %s are partial (the run was filtered with -run), so they cannot support a verdict", sdk)
			o = nil
		case o.Header.SDK != sdk:
			b.unmeasuredf("the results handed for %s are for sdk %q", sdk, o.Header.SDK)
			o = nil
		}
	}
	b.pendingEntries(t, sdk, entry)
	b.knownFailures(t, sdk, o)
	b.failureGaps(entry)
	b.expectedGaps(t, sdk, entry)
	for _, clause := range clauseOrder {
		tally, ok := b.unmet[clause]
		if !ok {
			continue
		}
		slices.Sort(tally.examples)
		var examples []string
		if len(tally.examples) > exampleCap {
			examples = tally.examples[:exampleCap]
		} else {
			examples = tally.examples
		}
		bar.Unmet = append(bar.Unmet, Unmet{Clause: clause, Count: tally.count, Examples: examples})
	}
	slices.Sort(b.unmeasured)
	bar.Unmeasured = slices.Compact(b.unmeasured)
	bar.Promotable = len(bar.Unmet) == 0 && len(bar.Unmeasured) == 0
	return bar
}

type clauseTally struct {
	count    int
	examples []string
}

type barBuilder struct {
	unmet      map[Clause]*clauseTally
	unmeasured []string
}

func (b *barBuilder) block(clause Clause, example string) {
	tally, ok := b.unmet[clause]
	if !ok {
		tally = &clauseTally{}
		b.unmet[clause] = tally
	}
	tally.count++
	tally.examples = append(tally.examples, example)
}

func (b *barBuilder) unmeasuredf(format string, args ...any) {
	b.unmeasured = append(b.unmeasured, fmt.Sprintf(format, args...))
}

// pendingEntries is clause 1: a `listed` identity with a `pending:` reason in class K1-K4. A `permanent:` reason does not
// block -- those are departures the tree records and the engine deliberately has no binding for -- and neither does a
// K5 row, which is not guest-reachable by construction.
//
// A listing whose reason is neither a parseable `pending:` nor a `permanent:` is Unmeasured rather than skipped, and
// so is a status other than `covered` or `listed` (an empty or misspelled status is not a covered row). CheckTree names
// the same row as a violation, but a predicate asked on its own must not read "I cannot classify this" as "this does
// not block": that is the one direction in which a promotion verdict can be wrong in its own favour.
func (b *barBuilder) pendingEntries(t Tree, sdk string, entry SDK) {
	ids := make([]string, 0, len(entry.Identities))
	for id := range entry.Identities {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	rows := identityRows(t, entry.ABI)
	for _, id := range ids {
		listing := entry.Identities[id]
		switch listing.Status {
		case "covered":
			continue
		case "listed":
		default:
			b.unmeasuredf("%s (%s): status %q is neither covered nor listed, so it cannot be classified as pending or not", id, sdk, listing.Status)
			continue
		}
		switch {
		case pendingIssue(listing.Reason) == "":
			if !strings.HasPrefix(strings.TrimSpace(listing.Reason), "permanent:") {
				b.unmeasuredf("%s (%s): its listed reason is neither a parseable pending: nor a permanent: record", id, sdk)
			}
			continue
		}
		row, ok := rows[id]
		if !ok {
			b.unmeasuredf("%s (%s): no call-table row, so its pending entry cannot be placed in K1-K4 or K5", id, sdk)
			continue
		}
		if row.Class == "K5" {
			continue
		}
		b.block(ClausePending, id)
	}
}

// knownFailures is clause 2: a ledger entry for this SDK, or a tuple this run recorded `known`, whose case credits a bar
// dimension. Case-level, not per tuple: a case that credits a bar dimension and another dimension blocks, and the ledger
// cannot say which of the case's arcs failed. A STALE entry (its tuple passed) still blocks here, deliberately: the
// ledger is a claim the tree carries until it is deleted, and CheckResults names the same entry as stale, so the run
// reports both rather than having this predicate quietly discount an entry it cannot verify.
func (b *barBuilder) knownFailures(t Tree, sdk string, o *Results) {
	issued := make(map[string]int, len(t.Ledger.Entries))
	for _, e := range t.Ledger.Entries {
		if e.SDK != sdk {
			continue
		}
		if !b.inBarDimension(t, e.Call, e.Case, sdk) {
			continue
		}
		issued[e.Tuple().String()] = e.Issue
	}
	// The union, not two lists: a ledger entry and this run's observation of the same tuple are one known failure, and
	// counting it twice would make the line's count disagree with the number of things a person has to fix.
	seen := make(map[string]int, len(issued))
	for tuple, issue := range issued {
		seen[tuple] = issue
	}
	if o == nil {
		b.unmeasuredf("no usable artifact for %s in this run: the ledger is the only evidence, and an observed known failure "+
			"outside it would be invisible", sdk)
	} else {
		for _, tr := range o.Tuples {
			if tr.Status != StatusKnown {
				continue
			}
			if !b.inBarDimension(t, tr.Tuple.Call, tr.Tuple.Case, sdk) {
				continue
			}
			seen[tr.Tuple.String()] = issued[tr.Tuple.String()]
		}
	}
	tuples := make([]string, 0, len(seen))
	for tuple := range seen {
		tuples = append(tuples, tuple)
	}
	slices.Sort(tuples)
	for _, tuple := range tuples {
		blocked := tuple
		if issue := seen[tuple]; issue > 0 {
			blocked += " (#" + strconv.Itoa(issue) + ")"
		}
		b.block(ClauseKnownFailure, blocked)
	}
}

// inBarDimension says whether the named case credits an outcome in the bar's dimensions. A case file or case ID the tree
// does not hold is Unmeasured -- the predicate cannot classify the entry, and "cannot tell" must not read as "not in the
// bar", which would silently pass a real D0/R/L failure.
func (b *barBuilder) inBarDimension(t Tree, call, caseID, sdk string) bool {
	file, ok := t.CaseFile(call)
	if !ok {
		b.unmeasuredf("%s (%s): case file %s is missing, so the entry's dimension cannot be established", call, sdk, casePath(call))
		return false
	}
	for _, c := range file.Cases {
		if c.ID != caseID {
			continue
		}
		for _, credit := range c.Credits {
			if barDimension(credit.Outcome) {
				return true
			}
		}
		return false
	}
	b.unmeasuredf("%s (%s): case %s is not in %s, so the entry's dimension cannot be established", call, sdk, caseID, casePath(call))
	return false
}

// barDimension is the outcome-ID rule, on its own so the prefix list is written once.
func barDimension(outcome string) bool {
	for _, prefix := range barPrefixes {
		if strings.HasPrefix(outcome, prefix) {
			return true
		}
	}
	return false
}

// failureGaps is clause 3: any `failure_gaps` entry blocks, because a gap there is a failure field the SDK cannot be
// relied on to report, and the design says the predicate counts each one until it is fixed or #4185 accepts it.
func (b *barBuilder) failureGaps(entry SDK) {
	fields := make([]string, 0, len(entry.FailureGaps))
	for field := range entry.FailureGaps {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	for _, field := range fields {
		b.block(ClauseFailureGaps, field)
	}
}

// expectedGaps is clause 4: a `pending:` `expected_unsupported` entry. A `permanent:` record is not a gap -- it is a
// departure the tree records -- so only the pending ones block. An entry whose reason is neither is Unmeasured for the
// same reason clause 1's is: the predicate must not read "cannot classify" as "does not block".
//
// The counts are per clause and may overlap: the inventory's form rule requires an expected gap to be listed with the
// same pending reason, so the same identity is counted once here and once by clause 1. Each line says which clause it
// is counting for, and the fixtures assert a clause by name rather than an exact total across clauses.
func (b *barBuilder) expectedGaps(t Tree, sdk string, entry SDK) {
	ids := make([]string, 0, len(entry.ExpectedUnsupported))
	for id := range entry.ExpectedUnsupported {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		reason := entry.ExpectedUnsupported[id]
		switch {
		case pendingIssue(reason) != "":
			b.block(ClauseExpectedGap, id)
		case !strings.HasPrefix(strings.TrimSpace(reason), "permanent:"):
			b.unmeasuredf("%s (%s): its expected_unsupported reason is neither a parseable pending: nor a permanent: record", id, sdk)
		}
	}
}

// identityRows indexes the call table by the identity a row carries on abi, through the exported RowIdentity so the
// lookup cannot drift from the derivation CheckResults and the aggregate already use.
func identityRows(t Tree, abi ABI) map[string]CallRow {
	rows := make(map[string]CallRow, len(t.Calls.Calls))
	for _, row := range t.Calls.Calls {
		if id := row.RowIdentity(abi); id != "" {
			rows[id] = row
		}
	}
	return rows
}
