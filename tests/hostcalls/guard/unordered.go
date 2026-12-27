package guard

import (
	"fmt"
	"slices"
)

// concurrentReads is the closed list of (call, effect key) pairs whose accesses the engine makes concurrently, so that the ORDER of two of them is
// not stable from one run to the next. Only these may be stated in `effects_unordered` (rule U3): everywhere else the ordered comparison is
// the assertion, and an unordered list would quietly stop checking an order that is deterministic. The value is the engine site that reads
// concurrently, and a reason to re-read before adding a pair.
//
// durable-await-all-children reads each child in its own goroutine and joins them (engine/children.go, the `go func(idx int, rid string)` loop
// of await_all_children), so a two-child await makes two `get` accesses in either order: measured as [c2,c1] and then [c1,c2] on consecutive
// runs (cleat#5187). await_any_child is NOT here: it reads sequentially, in sorted order.
var concurrentReads = map[string]map[string]string{
	"durable-await-all-children": {
		"child": "engine/children.go: await_all_children reads each child in its own goroutine",
	},
}

// checkUnordered is rules U1-U4 for one case's `effects_unordered` lists (the want block's and the replay block's), design section 3.3:
//
//	U1  every named key is a key of the SAME block's effects (else the entry compares nothing);
//	U2  the named key's list has at least two entries (one entry has no order to relax, and the "*" wildcard is one entry);
//	U3  the (call, key) pair is in concurrentReads;
//	U4  no key is named twice.
func (v *violations) checkUnordered(label string, f CaseFile, c Case) {
	check := func(block string, effects Effects, unordered []string) {
		seen := make(map[string]bool)
		for _, key := range unordered {
			where := fmt.Sprintf("%s: %s.effects_unordered %q", label, block, key)
			if seen[key] {
				v.add("%s: named twice", where)
				continue
			}
			seen[key] = true
			list, ok := effects[key]
			switch {
			case !ok:
				v.add("%s: not in %s.effects, so it would compare nothing", where, block)
			case len(list) < 2:
				v.add("%s: has fewer than two entries in %s.effects, so there is no order to relax", where, block)
			}
			if _, concurrent := concurrentReads[f.Call][key]; !concurrent {
				v.add("%s: not a concurrent read of %s; its order is deterministic, so the ordered comparison stays (concurrentReads, guard/unordered.go)", where, f.Call)
			}
		}
	}
	check("want", c.Want.Effects, c.Want.EffectsUnordered)
	if c.Replay != nil {
		check("replay", c.Replay.Effects, c.Replay.EffectsUnordered)
	}
}

// IsUnordered says whether key is named in an effects_unordered list.
func IsUnordered(unordered []string, key string) bool { return slices.Contains(unordered, key) }
