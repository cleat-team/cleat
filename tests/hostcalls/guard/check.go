package guard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var sdkABIs = map[string]ABI{
	"go": Core, "rust": Core, "java": Core, "typescript": Core,
	"python": Component, "csharp": Component,
}

var permanent = map[string]bool{
	"core:cleat_poll_work": true,
	"core:cleat_complete":  true,
}

// permanentFor records, per SDK, the identities that SDK deliberately never dispatches, each cited to
// the tracked tree line that says why. The cite is not decoration: it is what keeps this record and
// the guard that owns the reason (`notDeclaredForGo`, wasm/hostfunctions_completeness_test.go) from
// drifting apart, and a cite that stops carrying the export name is a named violation rather than a
// silent pass. Per SDK because the answer is per SDK: Rust, Java, TypeScript and C# bind most of the
// identities Go reaches another way.
//
// The map is checked in both directions, as `notDeclaredForGo`'s own test checks it. A `permanent:`
// listing for an SDK with no entry here is a departure nobody recorded; an entry here that its SDK's
// inventory no longer lists as a permanent departure is a grant covering nothing.
var permanentFor = map[string]map[string]string{
	"go": {
		"core:cleat_uuid":                "wasm/hostfunctions_completeness_test.go:44",
		"core:cleat_json_parse":          "wasm/hostfunctions_completeness_test.go:45",
		"core:cleat_json_stringify":      "wasm/hostfunctions_completeness_test.go:46",
		"core:cleat_interrupt_requested": "wasm/hostfunctions_completeness_test.go:40",
		"core:cleat_fetch":               "wasm/hostfunctions_completeness_test.go:49",
		// The plain wait is never dispatched from a Go module: the adapter sets both hooks and HostCallsImpl.WaitForEvent takes the resumable one first.
		// The cite is the assertion that the build pairs the two imports, not a comment in runtime_signals.go, so it fails the day that stops being true.
		"core:cleat_wait_for_event": "wasm/wait_for_event_hooks_test.go:13",
	},
	// TypeScript's permanent identities. interrupt_requested: the plugin's own interrupt handler polls it and no `__cleat_*` global does, so there is
	// no binding to measure; the cite is the host-calls.json line that records the export unbound. The other five (cleat#5200, #5201, #5239) are
	// dispatched only through the SDK's intended path, and each cite is the line of that path which carries the export's binding: `ctx.child` (starts
	// AND awaits), `dispatchUpdates` (polls and completes), and `drainDefers` (the drain bracket).
	"typescript": {
		"core:cleat_interrupt_requested": "packages/cleat-ts/host-calls.json:61",
		"core:cleat_child_workflow":      "packages/cleat-ts/index.ts:357",
		"core:cleat_await_child":         "packages/cleat-ts/index.ts:357",
		"core:cleat_poll_update":         "packages/cleat-ts/groups/updates.ts:103",
		"core:cleat_complete_update":     "packages/cleat-ts/groups/updates.ts:144",
		"core:cleat_defer_phase":         "packages/cleat-ts/index.ts:446",
		// The plain wait is declared and not called since cleat#4539: waitForEvent runs the resumable import, and the declaration stays for a test fixture's
		// "old" mode. The cite is that declaration, which carries the export name (cleat#5424).
		"core:cleat_wait_for_event": "packages/cleat-ts/groups/plugins.ts:17",
	},
	// Java's one permanent identity is the same plain wait: the import is declared and no longer called (cleat#4539), kept because a guest built before
	// that change links only it. The cite is the declaration's own @Import line (cleat#5424).
	"java": {
		"core:cleat_wait_for_event": "crates/cleat-java/src/main/java/cleat/HostCalls.java:276",
	},
}

var pending = regexp.MustCompile(`^pending:\s+(.+?)\s+#([1-9][0-9]*)$`)

func pendingIssue(reason string) string {
	parts := pending.FindStringSubmatch(strings.TrimSpace(reason))
	if len(parts) != 0 && substantive(parts[1]) {
		return parts[2]
	}
	return ""
}

func substantive(reason string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(reason)) >= 16
}

// permanentCite resolves an allowlist cite and requires the cited line to carry the export name the
// identity is built from (`core:` plus the export, as tree.go builds the universe keys), so a cite
// that moves to an unrelated line is refused by name instead of vouching for nothing.
func (t Tree) permanentCite(id, cite string) error {
	line, err := t.citationLine(cite)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(id, "core:")
	if !strings.Contains(line, name) {
		return fmt.Errorf("%s does not carry %s", cite, name)
	}
	return nil
}

type violations []string

func (v *violations) add(format string, args ...any) {
	*v = append(*v, fmt.Sprintf(format, args...))
}

// CheckTree checks tree inputs at either milestone. Result-based coverage is
// checked separately by the aggregate once results exist.
func CheckTree(t Tree) []string {
	var v violations
	for name, abi := range sdkABIs {
		sdk, exists := t.Inventory.SDKs[name]
		if !exists {
			v.add("SDK %s missing from inventory", name)
			continue
		}
		if sdk.ABI != abi {
			v.add("SDK %s ABI %q, want %q", name, sdk.ABI, abi)
		}
		v.checkSDK(t, t.Milestone, t.Universe[abi], name, sdk)
	}
	for name := range t.Inventory.SDKs {
		if _, ok := sdkABIs[name]; !ok {
			v.add("SDK %s not in the universe", name)
		}
	}
	// The allowlist's reverse direction: an entry no inventory row carries is a grant covering
	// nothing, and it would survive the day the recorded departure is fixed.
	for name, ids := range permanentFor {
		sdk, ok := t.Inventory.SDKs[name]
		if !ok {
			continue // reported above as an SDK outside the universe
		}
		for id := range ids {
			label := fmt.Sprintf("%s (%s)", id, name)
			if _, ok := t.Universe[sdk.ABI][id]; !ok {
				v.add("%s: permanentFor names an identity not in the universe", label)
			}
			_, listed := strings.CutPrefix(strings.TrimSpace(sdk.Identities[id].Reason), "permanent:")
			_, declared := strings.CutPrefix(strings.TrimSpace(sdk.ExpectedUnsupported[id]), "permanent:")
			if !listed || !declared {
				v.add("%s: permanentFor records a departure the inventory does not list permanently; delete the entry", label)
			}
		}
	}
	if t.Milestone == GatedMilestone {
		for _, name := range t.Tier1 {
			if t.Inventory.SDKs[name].Leg != "required" {
				v.add("tier-1 SDK %s leg not required", name)
			}
		}
	}
	index := v.checkCallTable(t)
	v = append(v, CheckLedger(t, t.Ledger.Entries)...)
	v = append(v, CheckPatterns(t)...)
	if len(t.Cases) != 0 {
		codes, err := loadCodes(t)
		if err != nil {
			v.add("code declarations: %v", err)
		}
		for path, file := range t.Cases {
			var found violations
			row, ok := index.names[file.Call]
			switch {
			case !ok:
				found.add("%s: case file has no call-table row", file.Call)
			case row.Class != file.Class:
				found.add("%s: case class %s disagrees with call-table class %s", file.Call, file.Class, row.Class)
			}
			if path != casePath(file.Call) || row.Cases != "required" {
				found.add("%s: case file requires a required row and canonical path %s", file.Call, casePath(file.Call))
			}
			found.checkCaseFile(t, file, codes, row, index)
			for _, msg := range found {
				v.add("%s: %s", path, msg)
			}
		}
	}
	slices.Sort(v)
	return v
}

func (v *violations) checkSDK(t Tree, m Milestone, universe map[string][]string, name string, sdk SDK) {
	if sdk.Leg != "required" && pendingIssue(sdk.Leg) == "" {
		v.add("SDK %s leg needs required or a pending reason and issue", name)
	}
	for id := range universe {
		if _, ok := sdk.Identities[id]; !ok {
			v.add("%s (%s): identity missing from the inventory", id, name)
		}
	}
	for id, row := range sdk.Identities {
		label := fmt.Sprintf("%s (%s)", id, name)
		if _, ok := universe[id]; !ok {
			v.add("%s: identity not in the universe", label)
		}
		switch row.Status {
		case "covered":
			if m == InventoryMilestone {
				v.add("%s: covered before the gated milestone", label)
			}
		case "listed":
			rest, isPermanent := strings.CutPrefix(row.Reason, "permanent:")
			cite, allowlisted := permanentFor[name][id]
			switch {
			case strings.TrimSpace(row.Reason) == "":
				v.add("%s: listed without reason", label)
			case isPermanent && !allowlisted && !permanent[id]:
				v.add("%s: permanent is not a recorded departure for this SDK", label)
			case isPermanent && !substantive(rest):
				v.add("%s: permanent reason is under 16 characters", label)
			case isPermanent && allowlisted && !strings.HasPrefix(id, "core:"):
				v.add("%s: permanentFor requires a core identity", label)
			case isPermanent && allowlisted:
				if err := t.permanentCite(id, cite); err != nil {
					v.add("%s: permanent cite %v", label, err)
				}
			case isPermanent:
				// A K5 name: the existing rule, unchanged, with no cite.
			case pendingIssue(row.Reason) == "":
				v.add("%s: listed reason needs a pending or permanent prefix, a substantive reason and an issue for pending", label)
			}
		default:
			v.add("%s: invalid status %q", label, row.Status)
		}
	}
	for id, reason := range sdk.ExpectedUnsupported {
		if _, ok := universe[id]; !ok {
			v.add("%s (%s): expected gap not in the universe", id, name)
		}
		row := sdk.Identities[id]
		gap, gapPermanent := strings.CutPrefix(strings.TrimSpace(reason), "permanent:")
		listed, listedPermanent := strings.CutPrefix(strings.TrimSpace(row.Reason), "permanent:")
		issue, rowIssue := pendingIssue(reason), pendingIssue(row.Reason)
		switch {
		case row.Status == "covered":
			v.add("%s (%s): expected gap for a covered identity", id, name)
		case gapPermanent != listedPermanent || (gapPermanent && row.Status != "listed"):
			v.add("expected gap does not match the inventory: %s (%s), one half is a permanent record and the other is not", id, name)
		case gapPermanent:
			_, allowlisted := permanentFor[name][id]
			if !allowlisted && !permanent[id] {
				v.add("expected gap does not match the inventory: %s (%s), a permanent record with no allowlist entry", id, name)
			}
			if strings.TrimSpace(gap) != strings.TrimSpace(listed) {
				v.add("expected gap does not match the inventory: %s (%s), the permanent reasons differ (%q and %q)", id, name, gap, listed)
			}
		case issue == "" || row.Status != "listed" || issue != rowIssue:
			v.add("expected gap does not match the inventory: %s (%s), issues #%s and #%s", id, name, issue, rowIssue)
		}
	}
	for field, gap := range sdk.FailureGaps {
		if pendingIssue(gap) == "" {
			v.add("SDK %s failure gap %s needs a pending reason and issue", name, field)
		}
		if slices.Contains(sdk.FailureSurface, field) {
			v.add("SDK %s field %s in both failure_surface and failure_gaps", name, field)
		}
	}
	for op, reason := range sdk.Ambient.Outside {
		if !substantive(reason) {
			v.add("SDK %s ambient outside %s without reason", name, op)
		}
	}
	for id, reason := range sdk.Ambient.Anywhere {
		if !substantive(reason) {
			v.add("SDK %s ambient anywhere %s without reason", name, id)
		}
		if _, also := sdk.Ambient.Outside[id]; also {
			v.add("SDK %s ambient anywhere %s is also in ambient outside: one grant, not two", name, id)
		}
		// A declared gap can never be pass or earn credit, and runner.ApplyUnsupported refuses a declared gap whose tuple ran, so hiding the
		// identity hides no credited dispatch. An identity an op can target would have its own dispatches dropped from the tokens.
		if _, gap := sdk.ExpectedUnsupported[id]; !gap {
			v.add("SDK %s ambient anywhere %s is not in expected_unsupported: an identity a step can target cannot be dropped from its tokens", name, id)
		}
	}
	for op, pattern := range sdk.Ambient.InStep {
		for _, dispatch := range pattern {
			if !substantive(dispatch.Reason) {
				v.add("SDK %s ambient in-step %s dispatch %s without reason", name, op, dispatch.Op)
			}
		}
	}
}

// CheckResults is the second entry point (section 6.5): it reads the result files of this run, one per leg, and checks what only results can show.
// CheckTree never reads them, so a leg's own test, which has no results of other legs, calls CheckTree alone. CheckResults checks, per tuple, the
// ledger (a known tuple matches its entry exactly; a passing tuple has none), the recorded evidence against the raw dispatches (tokens, layer,
// an ambiguous repeat, an undeclared ambient dispatch, a field outside the SDK's failure surface) and unsupported against expected_unsupported;
// and, per `covered` identity, that every required outcome ID has a credit earned in the results under the evidence rule of the layer that refused.
func CheckResults(t Tree, o []Results) []string {
	var v violations
	index := callIndex(t)
	byIdentity := make(map[ABI]map[string]CallRow)
	for _, abi := range abis {
		byIdentity[abi] = make(map[string]CallRow)
		for _, row := range t.Calls.Calls {
			if id := row.Identities.name(abi); id != "" {
				byIdentity[abi][id] = row
			}
		}
	}
	entries := make(map[Tuple]*LedgerEntry)
	for i := range t.Ledger.Entries {
		entries[t.Ledger.Entries[i].Tuple()] = &t.Ledger.Entries[i]
	}
	for _, r := range o {
		sdkName := r.Header.SDK
		sdk, ok := t.Inventory.SDKs[sdkName]
		if !ok {
			v.add("results for SDK %s, which is not in the inventory", sdkName)
			continue
		}
		byTuple := make(map[Tuple]TupleResult, len(r.Tuples))
		for _, tr := range r.Tuples {
			byTuple[tr.Tuple] = tr
		}
		for _, tr := range r.Tuples {
			v.checkTupleResult(t, sdk, index, entries, r.Tuples, tr)
		}
		for id := range sdk.ExpectedUnsupported {
			row, ok := byIdentity[sdk.ABI][id]
			if !ok {
				continue
			}
			for _, tr := range r.Tuples {
				if tr.Tuple.Call == row.Call && tr.Status != StatusUnsupported {
					v.add("stale: %s binds %s: tuple %s is %s; delete the expected_unsupported entry", sdkName, id, tr.Tuple, tr.Status)
					break
				}
			}
		}
		if sdk.Leg != "required" {
			continue
		}
		ids := make([]string, 0, len(sdk.Identities))
		for id, listing := range sdk.Identities {
			if listing.Status == "covered" {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			if row, ok := byIdentity[sdk.ABI][id]; ok {
				v.checkCovered(t, index, sdkName, sdk, row, id, r, byTuple, entries)
			}
		}
	}
	slices.Sort(v)
	return slices.Compact(v)
}

func (v *violations) checkTupleResult(t Tree, sdk SDK, index indexedCalls, entries map[Tuple]*LedgerEntry, all []TupleResult, tr TupleResult) {
	name := tr.Tuple.String()
	entry := entries[tr.Tuple]
	switch tr.Status {
	case StatusPass:
		if entry != nil {
			v.add("%s: the listed tuple passed: delete the entry from known-failures.json", name)
		}
	case StatusKnown:
		if verdict := MatchLedger(entry, tr.Failed); verdict.Status != "known" {
			v.add("%s: recorded known, and the ledger says %s: %s", name, verdict.Status, verdict.Message)
		}
	}
	steps := make([]ScriptStep, len(tr.Steps))
	for i, s := range tr.Steps {
		steps[i] = ScriptStep{s.Path, s.Op}
	}
	if len(tr.Raw) != 0 {
		tokens := BuildTokens(t, tr.Tuple.SDK, steps, tr.Raw)
		for _, e := range tokens.Errors {
			v.add("%s: %s", name, e)
		}
		if tr.Tokens != nil && !slices.Equal(tr.Tokens, tokens.Tokens) {
			v.add("%s: recorded tokens differ from the raw dispatches: %s", name, FirstDifference("raw dispatches", tokens.Tokens, tr.Tokens))
		}
		for _, s := range tr.Steps {
			allowed := 1
			if text, ok := sdk.Ambient.Pattern[s.Op]; ok {
				if p := parsePattern(text); p.loop {
					continue
				} else {
					allowed = p.places
				}
			}
			if n := tokens.Targets[s.Path]; n > allowed {
				v.add("%s: credit on ambiguous pair %s/%s: step %s holds target %s %d times, the declared pattern places it %d",
					name, tr.Tuple.SDK, s.Op, s.Path, index.ops[s.Op].Identities.name(sdk.ABI), n, allowed)
			}
		}
	}
	for _, c := range tr.Credits {
		for _, msg := range recordedLayerProblems(t, tr, c) {
			v.add("%s: credit %s: %s", name, c.Outcome, msg)
		}
	}
	file := t.Cases[casePath(tr.Tuple.Call)]
	for _, s := range tr.Steps {
		surface := map[string]bool{}
		for _, field := range sdk.FailureSurface {
			surface[field] = true
		}
		if s.Outcome == Raised {
			for field, present := range map[string]bool{"code": s.Code != nil, "retryable": s.Retryable != nil, "text": s.Text != nil} {
				if present && !surface[field] {
					v.add("%s step %s: field %s outside %s's failure surface", name, s.Path, field, tr.Tuple.SDK)
				}
			}
		}
		if s.Outcome != Unsupported {
			continue
		}
		id := index.ops[s.Op].Identities.name(sdk.ABI)
		if _, declared := sdk.ExpectedUnsupported[id]; !declared {
			v.add("unexpected unsupported: %s has no binding for %s (op %s, step %s, case %s)", tr.Tuple.SDK, id, s.Op, s.Path, tr.Tuple.Case)
		}
		if !creditedStep(file, tr.Tuple, s.Path) {
			v.add("unsupported at step %s of %s, which no credit names (op %s): a helper or marker gap fails the tuple instead of reading as unsupported", s.Path, name, s.Op)
		}
	}
}

func creditedStep(file CaseFile, tuple Tuple, path string) bool {
	for _, c := range file.Cases {
		if c.ID != tuple.Case {
			continue
		}
		for _, credit := range c.Credits {
			if creditPath(tuple.Mode, credit.Step) == path {
				return true
			}
		}
	}
	return false
}

// checkCovered requires, for a covered identity, that each required outcome ID has every tuple its credits derive passing with evidence.
func (v *violations) checkCovered(t Tree, index indexedCalls, sdkName string, sdk SDK, row CallRow, id string, r Results, byTuple map[Tuple]TupleResult, entries map[Tuple]*LedgerEntry) {
	file, ok := t.Cases[casePath(row.Call)]
	if !ok {
		return
	}
	for _, outcome := range file.Requires {
		if sdk.ABI == Core && componentOnly(outcome) {
			continue
		}
		var known, missing, noEvidence []string
		appliesHere := false // some case that applies on this SDK's ABI credits the outcome
		for _, c := range file.Cases {
			// A case that does not apply on this SDK's ABI (one half of a split, or any only_abi case) derives no tuple on its leg, so the leg's
			// results cannot hold one. ExpectedSet filters the same way; without this a covered identity would report the OTHER half's tuples as
			// "not in O".
			var scratch violations
			if !scratch.caseTargets(file.Call+" case "+c.ID, row, c, index)[sdk.ABI] {
				continue
			}
			for _, credit := range c.Credits {
				if credit.Outcome != outcome {
					continue
				}
				appliesHere = true
				for _, rule := range ModesForOutcome(outcome) {
					tuple := Tuple{sdkName, row.Call, c.ID, rule.Mode}
					tr, present := byTuple[tuple]
					switch {
					case !present:
						missing = append(missing, fmt.Sprintf("tuple %s is not in O", tuple))
					case tr.Status == StatusKnown:
						issue := 0
						if entries[tuple] != nil {
							issue = entries[tuple].Issue
						}
						known = append(known, fmt.Sprintf("%s (known failure #%d)", tuple, issue))
					case tr.Status != StatusPass:
						missing = append(missing, fmt.Sprintf("tuple %s is %s", tuple, tr.Status))
					default:
						if _, problems := EarnCredit(t, r.Tuples, tr, credit); len(problems) != 0 {
							noEvidence = append(noEvidence, fmt.Sprintf("tuple %s: %s", tuple, strings.Join(problems, "; ")))
						}
					}
				}
			}
		}
		switch {
		case len(known) != 0:
			v.add("%s (%s) covered with a known failure: required %s: %s", id, sdkName, outcome, strings.Join(known, ", "))
		case len(noEvidence) != 0:
			v.add("%s covered with no credit whose step dispatched it (%s, required %s): %s", id, sdkName, outcome, strings.Join(noEvidence, "; "))
		case len(missing) != 0:
			v.add("%s (%s) covered with no passing credit for the ID %s: %s", id, sdkName, outcome, strings.Join(missing, "; "))
		case !appliesHere:
			v.add("%s (%s) covered with no passing credit for the ID %s: no case that applies on %s credits it", id, sdkName, outcome, sdk.ABI)
		}
	}
}
