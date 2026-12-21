package guard

import (
	"cmp"
	"slices"
	"strings"
)

// Tuple names one run of the suite: an SDK, a call, a case of that call's file, and a mode derived from the case's credits.
// It is the unit E (the expected set), the result file and the known-failures ledger all use, so the order and the duplicate key are written once:
// the order is sdk, call, case, mode (Compare), and two tuples are the same tuple when all four fields are equal.
type Tuple struct {
	SDK  string `json:"sdk"`
	Call string `json:"call"`
	Case string `json:"case"`
	Mode Mode   `json:"mode"`
}

// modeOrder is the order modes.go's table lists them in; a mode outside it sorts after, by name.
var modeOrder = []Mode{"fresh", "replay", "wake", "d0", "d0reg", "g1", "g2", "h"}

func modeRank(m Mode) int {
	if i := slices.Index(modeOrder, m); i >= 0 {
		return i
	}
	return len(modeOrder)
}

// Compare orders tuples by sdk, call, case and mode.
func (a Tuple) Compare(b Tuple) int {
	for _, c := range []int{strings.Compare(a.SDK, b.SDK), strings.Compare(a.Call, b.Call), strings.Compare(a.Case, b.Case)} {
		if c != 0 {
			return c
		}
	}
	if c := cmp.Compare(modeRank(a.Mode), modeRank(b.Mode)); c != 0 {
		return c
	}
	return strings.Compare(string(a.Mode), string(b.Mode))
}

func (a Tuple) String() string { return a.SDK + "/" + a.Call + "/" + a.Case + "/" + string(a.Mode) }

// callIndex indexes the call table the way checkCallTable does, without reporting on it: CheckTree has already said what is wrong with the table.
func callIndex(t Tree) indexedCalls {
	index := indexedCalls{make(map[string]CallRow), make(map[string]CallRow)}
	for _, row := range t.Calls.Calls {
		index.names[row.Call] = row
		for _, op := range row.Ops {
			index.ops[op] = row
		}
	}
	return index
}

// ExpectedSet is E for one SDK (section 7.4, step 1): one tuple per mode derived from the credits of every case that applies on the SDK's ABI, for
// every call whose row is required and has an identity on that ABI. The applicability derivation is the guard's own (caseTargets), called, not
// copied, so the two cannot disagree on a text or on a verdict; what it reports is returned as errors, never filtered out of E. Errors:
// a case whose derivation and only_abi disagree, an op with no target on the ABI, a required call or required outcome ID that contributes no tuple,
// a duplicate tuple, and an empty E.
func ExpectedSet(tree Tree, sdk string) ([]Tuple, []string) {
	var v violations
	entry, ok := tree.Inventory.SDKs[sdk]
	if !ok {
		v.add("SDK %s is not in the inventory", sdk)
		return nil, v
	}
	abi := entry.ABI
	index := callIndex(tree)
	var set []Tuple
	seen := make(map[Tuple]bool)
	for _, row := range tree.Calls.Calls {
		if row.Cases != "required" || row.Identities.name(abi) == "" {
			continue
		}
		file, ok := tree.Cases[casePath(row.Call)]
		if !ok {
			v.add("required call %s contributes no tuple to E on %s: case file %s is missing", row.Call, abi, casePath(row.Call))
			continue
		}
		credited := make(map[string]bool)
		before := len(set)
		for _, c := range file.Cases {
			label := file.Call + " case " + c.ID
			caseTargets := v.caseTargets(label, row, c, index)
			if !caseTargets[abi] {
				continue
			}
			for _, credit := range c.Credits {
				credited[credit.Outcome] = true
			}
			var modes []Mode
			for mode := range caseModes(c) {
				modes = append(modes, mode)
			}
			for _, mode := range modes {
				// tupleTargets narrows a single tuple's ABIs: d0reg is component-only, and only the d0reg tuple is dropped so a case
				// that pairs it with a mode core can run still contributes that mode's core tuple.
				if !tupleTargets(caseTargets, mode)[abi] {
					continue
				}
				tuple := Tuple{sdk, file.Call, c.ID, mode}
				if seen[tuple] {
					v.add("expected tuple %s appears twice", tuple)
					continue
				}
				seen[tuple] = true
				set = append(set, tuple)
			}
		}
		if len(set) == before {
			v.add("required call %s contributes no tuple to E on %s", row.Call, abi)
		}
		for _, id := range file.Requires {
			// The runner's per-ABI na: registration is a component-only mode (section 3.6), so a core leg has no tuple that carries it.
			if !credited[id] && !(abi == Core && id == "D0.registration") {
				v.add("required outcome %s of %s contributes no tuple to E on %s", id, row.Call, abi)
			}
		}
	}
	if len(set) == 0 {
		v.add("empty expected set for %s", sdk)
	}
	slices.SortFunc(set, Tuple.Compare)
	slices.Sort(v)
	return set, v
}
