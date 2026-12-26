package typescript

// The per-block data of `fix-compare` in packages/cleat-ts/builtins.ts (cleat#4184): the ASCII localeCompare default shape, plus the
// owner-decision (2026-12-17) loud refusals on String#localeCompare, String#toLocaleUpperCase and String#toLocaleLowerCase. Kind is
// "post+throw": the post fix and the throws share one Proxy per method, so the block has one sweepFixes entry and every throw it
// introduces is pinned here, in its own file.
//
// Every row the block makes THROW is pinned in sweepAccepted with the guest's RangeError and the value Node 26.4.0 answers for the
// same source, checked against Node 24.24.0 (the two agree on every outcome below; a Node-version split goes to the finishing change,
// not here). Each pin's Row is its own case label, which packages/cleat-ts/DIVERGENCES.md carries in backticks in a row of Kind loud.
//
// A table entry is registered once and from this file only (a duplicate panics), so no order of init() files can make a last writer
// win. Every label is the full line label, ` {icu}` included, because checkRunSpecs matches the raw line label.

func init() {
	registerFix("fix-compare", fixSpec{
		Kind: "post+throw",
		BroadClass: "String#localeCompare, String#toLocaleUpperCase and String#toLocaleLowerCase on any receiver and any " +
			"arguments: localeCompare's default shape is computed for two ASCII primitive strings, and the owner-decision shapes " +
			"(a non-default locale, a locale array or options object, a defined options argument, a non-ASCII operand) are refused " +
			"with a RangeError; the two case methods refuse a non-default locale",
		Seeded: []string{"intl/compare/ascii"},
		// Agreeing inputs inside the broad class that the guard must NOT match: every explicit-default spelling in EACH case method
		// (no argument, undefined, 'en-US', undefined options), a non-finite receiver per method, a String-object receiver per
		// method, and an object argument the original converts. A control is never one of the owner-decision shapes, because those
		// throw.
		Controls: []string{
			"intl/compare/a-b vs ab {icu}",
			"intl/compare/10 vs 9 {icu}",
			"intl/compare/identity {icu}",
			"intl/compare/no argument {icu}",
			"intl/compare/undefined locale {icu}",
			"intl/compare/'en-US' locale {icu}",
			"intl/compare/undefined options {icu}",
			"intl/compare/object argument with a toString {icu}",
			"intl/compare/on a String object receiver {icu}",
			"intl/compare/on a number receiver (NaN) {icu}",
			"intl/string/toLocaleUpperCase() on i {icu}",
			"intl/string/toLocaleUpperCase('en-US') on i {icu}",
			"intl/string/toLocaleUpperCase(undefined) on i {icu}",
			"intl/string/toLocaleLowerCase() on I {icu}",
			"intl/string/toLocaleLowerCase('en-US') on I {icu}",
			"intl/string/toLocaleLowerCase(undefined) on I {icu}",
			"intl/string/toLocaleUpperCase on a number receiver (NaN) {icu}",
			"intl/string/toLocaleLowerCase on a number receiver (NaN) {icu}",
			"intl/string/toLocaleUpperCase on a String object receiver {icu}",
			"intl/string/toLocaleLowerCase on a String object receiver {icu}",
		},
		// What the block fixes: the four existing rows that differ with it off (ICU order, not code-unit order), plus the two
		// region rows for the code-point/ICU disagreements at the ends of the printable order.
		Fixed: []string{
			"intl/compare/a vs B {icu}",
			"intl/compare/a vs A {icu}",
			"intl/compare/ASCII95 sorted {icu}",
			"intl/compare/'Z' vs 'a' {icu}",
			"intl/compare/'_' vs '0' {icu}",
		},
		// Every row the block makes throw: the five existing rows that now throw by the owner's decision, and the fifteen region
		// rows added for the same shapes. Each has a sweepAccepted pin below (checkSpecs refuses a Throws label without one).
		Throws: []string{
			"intl/compare/e-acute vs f {icu}",
			"intl/compare/e-acute vs e-circ {icu}",
			"intl/compare/sharp-s vs ss {icu}",
			"intl/string/toLocaleUpperCase('tr') on i {icu}",
			"intl/string/toLocaleLowerCase('tr') on I {icu}",
			"intl/compare/non-ASCII argument 'e-acute' on 'a' {icu}",
			"intl/compare/non-default locale 'de-DE' on ASCII {icu}",
			"intl/compare/non-default locale 'en-us' on ASCII {icu}",
			"intl/compare/locale array ['en-US'] on ASCII {icu}",
			"intl/compare/options object {numeric:true} on ASCII {icu}",
			"intl/compare/number locale 5 on ASCII {icu}",
			"intl/compare/boolean locale true on ASCII {icu}",
			"intl/compare/null locale on ASCII {icu}",
			"intl/compare/defined options 'x' on ASCII {icu}",
			"intl/string/toLocaleUpperCase(non-default locale 'de-DE') on i {icu}",
			"intl/string/toLocaleLowerCase(non-default locale 'de-DE') on I {icu}",
			"intl/string/toLocaleUpperCase(number locale 5) on i {icu}",
			"intl/string/toLocaleUpperCase(locale array []) on i {icu}",
			"intl/string/toLocaleUpperCase(options object {}) on i {icu}",
			"intl/string/toLocaleUpperCase(null locale) on i {icu}",
		},
	})
	// The three patched methods, keyed by method. Native is the text of the PATCHED method's toString in the guest (a Proxy of a
	// native function keeps the target's own text, name included). Traps is the log of one call with a logging Proxy in the locale
	// slot: QuickJS's localeCompare and case methods ignore every argument, with the block on and off, so the pin is empty.
	registerPresence("String.prototype.localeCompare", sweepPresencePin{Native: "function localeCompare() {\n    [native code]\n}", Traps: nil})
	registerPresence("String.prototype.toLocaleUpperCase", sweepPresencePin{Native: "function toLocaleUpperCase() {\n    [native code]\n}", Traps: nil})
	registerPresence("String.prototype.toLocaleLowerCase", sweepPresencePin{Native: "function toLocaleLowerCase() {\n    [native code]\n}", Traps: nil})
	// The loud rows, pinned with the outcome on each side (Node 26.4.0 measured, 24.24.0 checked). The guest throws the block's
	// RangeError; where Node throws first (a null locale), the pin records Node's kind rather than a value. Each pin's Row is its
	// own case label, which packages/cleat-ts/DIVERGENCES.md carries in backticks in a row of Kind loud (owner decision 2026-12-17).
	for _, p := range []struct{ label, node string }{
		{"intl/compare/e-acute vs f {icu}", `v:-1`},
		{"intl/compare/e-acute vs e-circ {icu}", `v:-1`},
		{"intl/compare/sharp-s vs ss {icu}", `v:1`},
		{"intl/string/toLocaleUpperCase('tr') on i {icu}", "v:\"\u0130\""},
		{"intl/string/toLocaleLowerCase('tr') on I {icu}", "v:\"\u0131\""},
		{"intl/compare/non-ASCII argument 'e-acute' on 'a' {icu}", `v:-1`},
		{"intl/compare/non-default locale 'de-DE' on ASCII {icu}", `v:-1`},
		{"intl/compare/non-default locale 'en-us' on ASCII {icu}", `v:-1`},
		{"intl/compare/locale array ['en-US'] on ASCII {icu}", `v:-1`},
		{"intl/compare/options object {numeric:true} on ASCII {icu}", `v:-1`},
		{"intl/compare/number locale 5 on ASCII {icu}", `v:-1`},
		{"intl/compare/boolean locale true on ASCII {icu}", `v:-1`},
		{"intl/compare/null locale on ASCII {icu}", "throws:TypeError/TypeError"},
		{"intl/compare/defined options 'x' on ASCII {icu}", `v:-1`},
		{"intl/string/toLocaleUpperCase(non-default locale 'de-DE') on i {icu}", `v:"I"`},
		{"intl/string/toLocaleLowerCase(non-default locale 'de-DE') on I {icu}", `v:"i"`},
		{"intl/string/toLocaleUpperCase(number locale 5) on i {icu}", `v:"I"`},
		{"intl/string/toLocaleUpperCase(locale array []) on i {icu}", `v:"I"`},
		{"intl/string/toLocaleUpperCase(options object {}) on i {icu}", `v:"I"`},
		{"intl/string/toLocaleUpperCase(null locale) on i {icu}", "throws:TypeError/TypeError"},
	} {
		registerAccepted(p.label, sweepPair{Row: p.label, Guest: "throws:RangeError/RangeError", Node: p.node})
	}
}
