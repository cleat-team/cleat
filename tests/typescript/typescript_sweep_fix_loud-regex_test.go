//go:build sweepwip

package typescript

// The per-block data of `loud-regex` in packages/cleat-ts/builtins.ts (cleat#4184): a pure `loud-` wrapper with no default-shape
// fix, so its entry is a sweepWrappers one (BroadClass, Controls, Divergent) and there is no sweepFixes entry. The block replaces the
// global `RegExp` binding through installConstruct and refuses a v-flag pattern with an unescaped set-operation token (&& or --)
// inside a character class, because the guest's parser has no set operations and would read the class as a union.
//
// A wrapper's Divergent row is a case the wrapper makes throw: each is pinned here in sweepAccepted with the guest's RangeError and
// Node 26.4.0's outcome for the same source (checked against Node 24.24.0; a Node-version split goes to the finishing change). The
// Controls are the near misses the scan must not match, and they agree on both sides. A pin's Row is `pending-finish` because the
// DIVERGENCES.md rows land with the finishing change.

func init() {
	registerWrapper("loud-regex", wrapperSpec{
		BroadClass: "the global RegExp binding in every form that goes through it (new, the call form, and a v-flag literal that " +
			"esbuild lowers into the call form): a v-flag pattern with an unescaped && or -- inside a character class throws a " +
			"RangeError, because the guest has no set-operation parser and would read the class as a union",
		// Agreeing inputs the guard must not match: a v flag without a set operation, an operator outside a class (depth 0) with
		// and without the v flag, an operator in a class without the v flag, an escaped \& on both paths (the scan's `\`-skip), and
		// the two shapes both engines reject, where the original's native SyntaxError propagates before the scan.
		Controls: []string{
			"regex/v-flag without a set operation",
			"regex/&& outside a class under v",
			"regex/&& outside a class without v",
			"regex/-- outside a class under v",
			"regex/&& in a class without v",
			"regex/-- in a class without v",
			"regex/-- in a u-flag class throws",
			"regex/empty class operand throws",
			"regex/escaped ampersand in a class without a flag",
			"regex/v-flag escaped ampersand",
		},
		// The set-operation shapes the wrapper makes throw. Each is a case where the guest's class is a union and Node computes an
		// intersection or subtraction (or, for the nested-class subtraction, Node rejects the pattern while the guest accepts it).
		Divergent: []string{
			"regex/v-flag intersection",
			"regex/v-flag subtraction",
			"regex/v-flag subtraction of a nested class",
			"regex/v-flag intersection of nested classes",
			"regex/v-flag intersection of single characters",
			"regex/v-flag intersection via the call form",
		},
	})
	// The one patched binding, keyed by the global name. Native is the text of the PATCHED binding's toString in the guest (a Proxy
	// of a native function keeps the target's own text). Traps is the log of `new RegExp(<logging Proxy>)`: the wrapper forwards a
	// non-primitive pattern untouched, and the original's ToString reads the pattern's @@match, @@toPrimitive, toString and
	// @@toStringTag, with the block on and off (measured 2026-12-18; the four gets are the same on both builds).
	registerPresence("RegExp", sweepPresencePin{Native: "function RegExp() {\n    [native code]\n}",
		Traps: []string{"get:Symbol(Symbol.match)", "get:Symbol(Symbol.toPrimitive)", "get:toString", "get:Symbol(Symbol.toStringTag)"}})
	for _, p := range []struct{ label, node string }{
		{"regex/v-flag intersection", `v:"12"`},
		{"regex/v-flag subtraction", `v:"ab"`},
		{"regex/v-flag subtraction of a nested class", "throws:SyntaxError/SyntaxError"},
		{"regex/v-flag intersection of nested classes", `v:"a"`},
		{"regex/v-flag intersection of single characters", "v:null"},
		{"regex/v-flag intersection via the call form", `v:"12"`},
	} {
		registerAccepted(p.label, sweepPair{Row: pendingFinish, Guest: "throws:RangeError/RangeError", Node: p.node})
	}
}
