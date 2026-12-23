package guard

import (
	"encoding/json"
	"reflect"
	"slices"
)

// checkSplits is the one place an `only_abi` that the call table does not bear out is certified (design section 3.3, rules S1-S5).
//
// A split is two ordinary cases that run ONE probe and expect DIFFERENT answers on the two ABIs of a call whose every op targets both. Each half
// declares an `only_abi` naming the other in `split`. caseTargets cannot certify that by itself (it only narrows the half to its declared ABIs), so
// this runs BEFORE the per-case loop of checkCaseFile and returns the case ids it rejected: the loop must not credit a rejected half, or a
// violation recorded here would be invisible to the loop's own `before := len(*v)` test and the half would still earn its credit.
func (v *violations) checkSplits(f CaseFile, row CallRow, index indexedCalls) map[string]bool {
	rejected := make(map[string]bool)
	if row.Call == "" {
		return rejected
	}
	byID := make(map[string]Case, len(f.Cases))
	for _, c := range f.Cases {
		byID[c.ID] = c
	}
	var rowABIs []ABI
	for _, abi := range abis {
		if row.Identities.name(abi) != "" {
			rowABIs = append(rowABIs, abi)
		}
	}
	for _, c := range f.Cases {
		if c.OnlyABI == nil || c.OnlyABI.Split == "" {
			continue
		}
		label := f.Call + " case " + c.ID
		fail := func(format string, args ...any) {
			v.add(label+": "+format, args...)
			rejected[c.ID] = true
			if sibling, ok := byID[c.OnlyABI.Split]; ok && sibling.ID != c.ID {
				rejected[sibling.ID] = true
			}
		}
		// S1: a split sits only where only_abi would otherwise be refused as redundant. A case the call table already restricts has no need of one.
		var scratch violations
		bare := c
		bare.OnlyABI = nil
		if len(scratch.caseTargets(label, row, bare, index)) != len(rowABIs) {
			fail("split on an only_abi the call table already bears out: an op of the case has no target on every ABI of the call")
			continue
		}
		// S2: the sibling exists, names this case back, and the two halves are disjoint and together cover the call's ABIs.
		sibling, ok := byID[c.OnlyABI.Split]
		switch {
		case !ok || sibling.ID == c.ID:
			fail("split names %q, which is not another case of this file", c.OnlyABI.Split)
			continue
		case sibling.OnlyABI == nil || sibling.OnlyABI.Split != c.ID:
			fail("split names %s, whose only_abi does not name this case back", sibling.ID)
			continue
		}
		union := make(map[ABI]int)
		for _, abi := range c.OnlyABI.ABIs {
			union[abi]++
		}
		for _, abi := range sibling.OnlyABI.ABIs {
			union[abi]++
		}
		covers := len(union) == len(rowABIs)
		for _, abi := range rowABIs {
			covers = covers && union[abi] == 1
		}
		if !covers {
			fail("split halves %s and %s must name disjoint ABI lists that together are exactly %v", c.ID, sibling.ID, rowABIs)
			continue
		}
		// Each pair is checked once, from the lexically smaller half, so a single defect is reported once and not once per half. S1 and S2 above
		// run from both halves because either half may be the one that is malformed.
		if c.ID > sibling.ID {
			continue
		}
		// S3: the same probe. Wants and credits are what a half may differ in; what runs may not.
		if !sameJSON(probe(c), probe(sibling)) {
			fail("split halves %s and %s run different probes: scaffold, host, steps, replay.steps, limit and wake must be equal", c.ID, sibling.ID)
			continue
		}
		// S4: a real divergence, else the pair is two copies of one case with a restriction nobody needed.
		if sameJSON(c.Want, sibling.Want) {
			fail("split is redundant: %s and %s want the same answer", c.ID, sibling.ID)
			continue
		}
		// S5: the same claim. A split cannot express an outcome one ABI has and the other does not; that is an na.
		if !slices.Equal(creditedIDs(c), creditedIDs(sibling)) {
			fail("split halves %s and %s credit different outcomes: a split cannot express an outcome that exists on one ABI only", c.ID, sibling.ID)
		}
	}
	return rejected
}

// probe is what a case RUNS, as opposed to what it expects. Replay.Steps is the replay variant's script; the rest of replay is an expectation.
func probe(c Case) map[string]any {
	out := map[string]any{"scaffold": c.Scaffold, "host": c.Host, "steps": c.Steps, "limit": c.Limit, "wake": c.Wake}
	if c.Replay != nil {
		out["replay_steps"] = c.Replay.Steps
	}
	return out
}

func creditedIDs(c Case) []string {
	var ids []string
	for _, credit := range c.Credits {
		ids = append(ids, credit.Outcome)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// sameJSON compares two values after decoding both to `any`: Host's fields are json.RawMessage and keep the file's whitespace, so a byte compare
// would call two identical probes different.
func sameJSON(a, b any) bool {
	norm := func(v any) any {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var out any
		if err := json.Unmarshal(data, &out); err != nil {
			return err
		}
		return out
	}
	return reflect.DeepEqual(norm(a), norm(b))
}
