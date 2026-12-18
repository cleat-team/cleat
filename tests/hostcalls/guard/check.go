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
	"wit:durable-register-query-handler": true,
	"core:cleat_poll_work":               true,
	"core:cleat_complete":                true,
	"core:cleat_register_query_handler":  true,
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
		v.checkSDK(t.Milestone, t.Universe[abi], name, sdk)
	}
	for name := range t.Inventory.SDKs {
		if _, ok := sdkABIs[name]; !ok {
			v.add("SDK %s not in the universe", name)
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

func (v *violations) checkSDK(m Milestone, universe map[string][]string, name string, sdk SDK) {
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
			switch {
			case strings.TrimSpace(row.Reason) == "":
				v.add("%s: listed without reason", label)
			case isPermanent:
				if !permanent[id] || !substantive(rest) {
					v.add("%s: permanent requires a K5 identity and a substantive reason", label)
				}
			case pendingIssue(row.Reason) == "":
				v.add("%s: listed reason needs a pending or permanent prefix, a substantive reason and an issue for pending", label)
			}
		default:
			v.add("%s: invalid status %q", label, row.Status)
		}
	}
	for id, reason := range sdk.ExpectedUnsupported {
		issue := pendingIssue(reason)
		row := sdk.Identities[id]
		rowIssue := pendingIssue(row.Reason)
		if _, ok := universe[id]; !ok {
			v.add("%s (%s): expected gap not in the universe", id, name)
		}
		switch {
		case row.Status == "covered":
			v.add("%s (%s): expected gap for a covered identity", id, name)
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
				v.checkCovered(t, sdkName, sdk, row, id, r, byTuple, entries)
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
func (v *violations) checkCovered(t Tree, sdkName string, sdk SDK, row CallRow, id string, r Results, byTuple map[Tuple]TupleResult, entries map[Tuple]*LedgerEntry) {
	file, ok := t.Cases[casePath(row.Call)]
	if !ok {
		return
	}
	for _, outcome := range file.Requires {
		if sdk.ABI == Core && outcome == "D0.registration" {
			continue
		}
		var known, missing, noEvidence []string
		for _, c := range file.Cases {
			for _, credit := range c.Credits {
				if credit.Outcome != outcome {
					continue
				}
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
		case !credited(file, outcome):
			v.add("%s (%s) covered with no passing credit for the ID %s: no case credits it", id, sdkName, outcome)
		}
	}
}

func credited(file CaseFile, outcome string) bool {
	for _, c := range file.Cases {
		for _, credit := range c.Credits {
			if credit.Outcome == outcome {
				return true
			}
		}
	}
	return false
}
