package guard

import (
	"fmt"
	"slices"
	"strings"
)

func walkSteps(steps []Step, prefix string, visit func(string, Step)) {
	for i, step := range steps {
		path := fmt.Sprintf("%s%d", prefix, i)
		visit(path, step)
		walkSteps(step.Body, path+".", visit)
	}
}

func caseModes(c Case) map[Mode]bool {
	modes := make(map[Mode]bool)
	for _, credit := range c.Credits {
		for _, rule := range ModesForOutcome(credit.Outcome) {
			modes[rule.Mode] = true
		}
	}
	return modes
}

func (v *violations) caseTargets(label string, row CallRow, c Case, index indexedCalls) map[ABI]bool {
	targets := make(map[ABI]bool)
	for _, abi := range abis {
		if row.Identities.name(abi) != "" {
			targets[abi] = true
		}
	}
	initialCount := len(targets)
	declared := make(map[ABI]bool)
	if c.OnlyABI != nil {
		if !substantive(c.OnlyABI.Why) || len(c.OnlyABI.ABIs) == 0 {
			v.add("%s: only_abi needs a nonempty ABI list and a reason of at least 16 characters", label)
		}
		for _, abi := range c.OnlyABI.ABIs {
			if declared[abi] || !targets[abi] {
				v.add("%s: only_abi names repeated or unavailable ABI %s", label, abi)
			}
			declared[abi] = true
		}
	}
	check := func(path, op string) {
		target, ok := index.ops[op]
		if !ok {
			v.add("%s step %s op %q is in no call-table row", label, path, op)
			return
		}
		for _, abi := range abis {
			if row.Identities.name(abi) == "" || target.Identities.name(abi) != "" {
				continue
			}
			delete(targets, abi)
			switch {
			case c.OnlyABI == nil:
				v.add("%s step %s op %s has no target on %s, and the case declares no only_abi", label, path, op, abi)
			case declared[abi]:
				v.add("%s step %s op %s has no target on %s declared by only_abi", label, path, op, abi)
			}
		}
	}
	walkSteps(c.Steps, "", func(path string, step Step) { check(path, step.Op) })
	if c.Replay != nil {
		walkSteps(c.Replay.Steps, "replay ", func(path string, step Step) { check(path, step.Op) })
	}
	for mode := range caseModes(c) {
		if !scaffoldMode(mode) {
			continue
		}
		if c.Scaffold != "defer" || len(c.Steps) != 1 {
			v.add("%s: %s needs a defer scaffold with a single X step", label, mode)
		}
		check(string(mode)+" scaffold", "defer")
		check(string(mode)+" scaffold", "service")
	}
	if len(targets) == 0 && row.Call != "" {
		v.add("%s: case has no applicable ABI", label)
	}
	if c.OnlyABI != nil && c.OnlyABI.Split != "" {
		// A split half is narrowed to the ABIs it declares. checkSplits (splits.go) is what certifies it, so none of the call-table refusals below
		// apply: the table cannot bear a split out, which is the whole reason the declaration exists.
		for abi := range targets {
			if !declared[abi] {
				delete(targets, abi)
			}
		}
	} else if c.OnlyABI != nil && componentOnlyCase(c) {
		// A case whose every credit is one a core SDK has no tuple for (componentOnlyOutcomes) is the same kind of narrowing as the d0reg tuple's: the
		// call table cannot bear it out, because the reason is the outcome and not an op. It is admitted and narrowed to the component ABI.
		for abi := range targets {
			if !declared[abi] {
				delete(targets, abi)
			}
		}
	} else if c.OnlyABI != nil {
		if len(targets) == initialCount {
			v.add("%s: only_abi is redundant; all ops target every ABI of the call", label)
		}
		for abi := range targets {
			if !declared[abi] {
				v.add("%s: only_abi not borne out by the call table: every op of the case has a %s target", label, abi)
			}
		}
	}
	return targets
}

// componentOnlyOutcomes is the outcomes that exist on the component ABI only, each with the reason (design section 3.3). A core SDK has no tuple for
// one, so the three places that require every required outcome to be credited on every ABI read this table instead of naming an outcome:
// ExpectedSet, the cases check and the covered check. A case whose credits are all in it may declare `only_abi: [component]` with no split.
var componentOnlyOutcomes = map[string]string{
	"D0.registration": "a registration is never the stop point on a core module (engine/stop_at_last_stoppable.go:144-148)",
	"L.timeout.wrap":  "a component timeout is a u64 and a core one an i64, so a value above 2^63-1 has no core spelling (cleat#5182)",
}

func componentOnly(outcome string) bool {
	_, ok := componentOnlyOutcomes[outcome]
	return ok
}

// componentOnlyCase says whether a case is narrowed to the component ABI by what it credits rather than by its ops: exactly `only_abi: [component]`,
// no split, and every credit in componentOnlyOutcomes. A case that also credits an outcome a core SDK has is judged as any other only_abi.
func componentOnlyCase(c Case) bool {
	if c.OnlyABI == nil || c.OnlyABI.Split != "" || len(c.OnlyABI.ABIs) != 1 || c.OnlyABI.ABIs[0] != Component || len(c.Credits) == 0 {
		return false
	}
	for _, credit := range c.Credits {
		if !componentOnly(credit.Outcome) {
			return false
		}
	}
	return true
}

func scaffoldMode(mode Mode) bool {
	return !slices.Contains([]Mode{"fresh", "replay", "wake"}, mode)
}

// tupleTargets is the set of ABIs an individual TUPLE applies to: caseTargets' answer narrowed by the one place a scaffold mode is
// component-only. d0reg is that place (design section 3.6): armStopAtLastStoppable returns at once on a core module
// (engine/stop_at_last_stoppable.go:144-148), so a registration is never the stop point there and a core d0reg tuple would measure an
// option that did nothing. It narrows the d0reg TUPLE only — the same case often carries credits a core leg earns in another mode, and
// dropping Core for the whole case (as caseTargets would have to, since it answers per case) silently removes those tuples.
func tupleTargets(caseTargets map[ABI]bool, mode Mode) map[ABI]bool {
	if mode != "d0reg" {
		return caseTargets
	}
	out := make(map[ABI]bool, len(caseTargets))
	for abi, ok := range caseTargets {
		if abi != Core {
			out[abi] = ok
		}
	}
	return out
}

func (v *violations) checkSlotCredit(label string, row CallRow, c Case, credit Credit) {
	slot := row.DSlot
	if slot == nil {
		return
	}
	if credit.Outcome != slot.ID {
		if credit.Outcome == "D0.refused" || credit.Outcome == "D0.suspends" || credit.Outcome == "D3.answers" {
			v.add("%s: credit %s disagrees with d_slot %s", label, credit.Outcome, slot.ID)
		}
		return
	}
	var op string
	walkSteps(c.Steps, "", func(path string, step Step) {
		if path == credit.Step || (credit.Step == "x" && path == "0") {
			op = step.Op
		}
	})
	if !slices.Contains(row.Ops, op) {
		v.add("%s: d_slot %s credits step %s op %q outside the call row", label, slot.ID, credit.Step, op)
	}
	if slot.When == nil {
		return
	}
	if store := slot.When.Store; store != "" && !slices.Contains(c.Host.Stores, store) {
		v.add("%s: slot %s needs when: {store: %s}", label, slot.ID, store)
	}
	if armed := slot.When.StopArmed; armed != nil {
		if *armed || c.Scaffold != "defer" || !strings.HasPrefix(slot.ID, "D3.") {
			v.add("%s: slot %s needs when: {stop_armed: false} in d0", label, slot.ID)
		}
	}
}
