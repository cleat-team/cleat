package typescript

// The per-block data of `fix-number-locale` in packages/cleat-ts/builtins.ts (cleat#4184): the en-US default shape that
// Number#toLocaleString lacked, plus the owner-decision throws (2026-12-17) on the same method — option objects, locale arrays,
// any string locale other than 'en-US'. Kind is "post+throw": the post fix and the loud throws share one Proxy, so the block has
// one sweepFixes entry and every throw it introduces is pinned here, in its own file.
//
// A table entry is registered once and from this file only (a duplicate panics), so no order of init() files can make a last
// writer win. Every label is the full line label, ` {icu}` included, because checkRunSpecs matches the raw line label.

func init() {
	registerFix("fix-number-locale", fixSpec{
		Kind:       "post+throw",
		BroadClass: "Number#toLocaleString on any receiver and any arguments",
		Seeded:     []string{"intl/number/seeded"},
		// Agreeing inputs inside the broad class that the guard must NOT match. Every explicit-default spelling the contract
		// enumerates is here — no argument, locale `undefined`, locale 'en-US', options `undefined` — beside non-object arguments
		// in either position, a Number-object receiver and a BigInt receiver (the fix leaves both alone) and a receiver that is not
		// a number. All of them agree with the block OFF too, which is what makes them controls.
		Controls: []string{
			"intl/number/toLocaleString() on 0 {icu}",
			"intl/number/toLocaleString() on 999 {icu}",
			"intl/number/toLocaleString() on NaN {icu}",
			"intl/number/toLocaleString('en-US') on NaN {icu}",
			"intl/number/toLocaleString('en-US') on 5 {icu}",
			"intl/number/toLocaleString(undefined) on 5 {icu}",
			"intl/number/toLocaleString('en-US', undefined) on 5 {icu}",
			"intl/number/toLocaleString(5 as locale) on 5 {icu}",
			"intl/number/toLocaleString(5n as locale) on 5 {icu}",
			"intl/number/toLocaleString(Symbol() as locale) on 5 {icu}",
			"intl/number/toLocaleString(undefined, 5) on 5 {icu}",
			"intl/number/toLocaleString(undefined, true) on 5 {icu}",
			"intl/number/toLocaleString() on a Number object 5 {icu}",
			"intl/number/toLocaleString() on a BigInt receiver 5 {icu}",
			"intl/number/toLocaleString called on a string throws {icu}",
		},
		// What the block fixes: the seven existing default-shape rows that differ with it off (grouping, the 3-digit rounding, -0,
		// the specials, the exponent magnitude) plus the 'en-US' row, and the region's own rows for the shapes Node ignores.
		Fixed: []string{
			"intl/number/toLocaleString() on 1234.5 {icu}",
			"intl/number/toLocaleString() on 1.0005 {icu}",
			"intl/number/toLocaleString() on -0 {icu}",
			"intl/number/toLocaleString() on Infinity {icu}",
			"intl/number/toLocaleString() on -Infinity {icu}",
			"intl/number/toLocaleString() on 1e21 {icu}",
			"intl/number/toLocaleString() on 1234567.891 {icu}",
			"intl/number/toLocaleString('en-US') on 1234.5 {icu}",
			"intl/number/toLocaleString(5 as locale) on 1234.5 {icu}",
			"intl/number/toLocaleString('en-US', 5) on 1234.5 {icu}",
			"intl/number/toLocaleString(Symbol() as locale) on 1234.5 {icu}",
			"intl/number/toLocaleString() on -0.0004 {icu}",
			"intl/number/toLocaleString() on 999.9995 {icu}",
			"intl/number/toLocaleString() on 1e300 {icu}",
		},
		// Every row the block makes throw: the nine existing rows that now throw by the owner's decision, and the ten region rows
		// added for the same shapes. Each has a sweepAccepted pin below (checkSpecs refuses a Throws label without one).
		Throws: []string{
			"intl/number/toLocaleString('de-DE') on 1234.5 {icu}",
			"intl/number/toLocaleString('de-DE') on 5 {icu}",
			"intl/number/toLocaleString(en-US,{minFD:2}) on 1 {icu}",
			"intl/number/toLocaleString(en-US,{minFD:2}) on NaN {icu}",
			"intl/number/toLocaleString(en-US,{minFD:0}) on 0 {icu}",
			"intl/number/toLocaleString(en-US,{minFD:0}) on 5 {icu}",
			"intl/number/toLocaleString(en-US,{nonenumerable maxFD:5}) on 1.23456 {icu}",
			"intl/number/toLocaleString(en-US,{getter minFD}) on 1 {icu}",
			"intl/number/toLocaleString(['en-US']) on 1234.5 {icu}",
			"intl/number/toLocaleString('en') on 1234.5 {icu}",
			"intl/number/toLocaleString('fr-FR') on 1234.5 {icu}",
			"intl/number/toLocaleString('en-us') on 1234.5 {icu}",
			"intl/number/toLocaleString('tr') on 1234.5 {icu}",
			"intl/number/toLocaleString({} as locale) on 1234.5 {icu}",
			"intl/number/toLocaleString({} as locale) on 5 {icu}",
			"intl/number/toLocaleString(null as locale) on 5 {icu}",
			"intl/number/toLocaleString(undefined, null) on 5 {icu}",
			"intl/number/toLocaleString(undefined, null) on 1234.5 {icu}",
			"intl/number/toLocaleString(['de-DE']) on 1234.5 {icu}",
		},
	})
	// The one patched method, keyed by method. Native is the text of the PATCHED method's toString in the guest (a Proxy of a
	// native function reports the target's own text, name included, and still says [native code]). Traps is the log of one call
	// whose argument 1 is a logging Proxy: the original reads no argument (js_number_toString with magic 1), and the block throws
	// on that shape only after the original has run, so the log is empty with the block on and off — the same pin either way.
	registerPresence("Number.prototype.toLocaleString", sweepPresencePin{Native: "function toLocaleString() {\n    [native code]\n}", Traps: nil})
	// The loud rows, pinned with the outcome on each side. Node's side is measured on 26.4.0 and checked on 24 (see the PR body);
	// the guest always throws the block's RangeError, except where Node throws TypeError first (null in either position), which is
	// why those three pins record Node's kind rather than a value. Each pin's Row is its own case label, which
	// packages/cleat-ts/DIVERGENCES.md carries in backticks in a row of Kind loud (the owner's decision of 2026-12-17).
	for _, p := range []struct{ label, node string }{
		{"intl/number/toLocaleString('de-DE') on 1234.5 {icu}", `v:"1.234,5"`},
		{"intl/number/toLocaleString('de-DE') on 5 {icu}", `v:"5"`},
		{"intl/number/toLocaleString(en-US,{minFD:2}) on 1 {icu}", `v:"1.00"`},
		{"intl/number/toLocaleString(en-US,{minFD:2}) on NaN {icu}", `v:"NaN"`},
		{"intl/number/toLocaleString(en-US,{minFD:0}) on 0 {icu}", `v:"0"`},
		{"intl/number/toLocaleString(en-US,{minFD:0}) on 5 {icu}", `v:"5"`},
		{"intl/number/toLocaleString(en-US,{nonenumerable maxFD:5}) on 1.23456 {icu}", `v:"1.23456"`},
		{"intl/number/toLocaleString(en-US,{getter minFD}) on 1 {icu}", `v:"1.00"`},
		{"intl/number/toLocaleString(['en-US']) on 1234.5 {icu}", `v:"1,234.5"`},
		{"intl/number/toLocaleString('en') on 1234.5 {icu}", `v:"1,234.5"`},
		{"intl/number/toLocaleString('fr-FR') on 1234.5 {icu}", "v:\"1\u202f234,5\""}, // U+202F NARROW NO-BREAK SPACE
		{"intl/number/toLocaleString('en-us') on 1234.5 {icu}", `v:"1,234.5"`},
		{"intl/number/toLocaleString('tr') on 1234.5 {icu}", `v:"1.234,5"`},
		{"intl/number/toLocaleString({} as locale) on 1234.5 {icu}", `v:"1,234.5"`},
		{"intl/number/toLocaleString({} as locale) on 5 {icu}", `v:"5"`},
		{"intl/number/toLocaleString(null as locale) on 5 {icu}", "throws:TypeError/TypeError"},
		{"intl/number/toLocaleString(undefined, null) on 5 {icu}", "throws:TypeError/TypeError"},
		{"intl/number/toLocaleString(undefined, null) on 1234.5 {icu}", "throws:TypeError/TypeError"},
		{"intl/number/toLocaleString(['de-DE']) on 1234.5 {icu}", `v:"1.234,5"`},
	} {
		registerAccepted(p.label, sweepPair{Row: p.label, Guest: "throws:RangeError/RangeError", Node: p.node})
	}
}
