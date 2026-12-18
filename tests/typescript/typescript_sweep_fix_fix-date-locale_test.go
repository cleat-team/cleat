//go:build sweepwip

package typescript

// The per-block data of `fix-date-locale` in packages/cleat-ts/builtins.ts (cleat#4184): the default-shape fix for
// Date#toLocaleString, Date#toLocaleDateString and Date#toLocaleTimeString, and the owner-decision (2026-12-17) loud refusals on
// the same three methods. Kind is "post+throw".
//
// Every row a block makes THROW is pinned here, in sweepAccepted, with the guest's RangeError and the value Node 26.4.0 prints for
// the same source, checked against Node 24.24.0 (the two agree on every outcome below; a Node-version split goes to the finishing
// change, not here). A pin's Row is `pending-finish` because the DIVERGENCES.md rows land with the finishing change.
//
// A table entry is registered once and from this file only (a duplicate panics), so no order of init() files can make a last
// writer win.

func init() {
	const (
		rangeErr = "throws:RangeError/RangeError"
		icu      = " {icu}"
	)
	methods := []string{"toLocaleString", "toLocaleDateString", "toLocaleTimeString"}

	var fixed, controls []string
	for _, m := range methods {
		base := "intl/date/" + m
		// The default spellings, the instants whose padded fields the block removes, the primitive arguments Node ignores (the
		// block lets those through to the rewrite) and the three routes that reach the block with no argument.
		fixed = append(fixed,
			base+"() at d1"+icu, base+"() at d2"+icu,
			base+"('en-US') at d1"+icu,
			base+"(undefined) at d1"+icu,
			base+"(undefined, undefined) at d1"+icu,
			base+"('en-US', undefined) at d1"+icu,
			base+"('en-US', undefined, an ignored third argument) at d1"+icu,
			base+"(empty string locale) at d1"+icu,
			base+"(5) at d1"+icu,
			base+"('en-US', 5) at d1"+icu,
			base+"('en-US', 'x') at d1"+icu,
			base+"() at midnight"+icu,
			base+"() at noon"+icu,
			base+"() at a single-digit month, day and hour"+icu,
			base+"() at Jan 1"+icu,
			base+"() at a leap day"+icu,
			base+"() at year 1"+icu,
			base+"() at year 24"+icu,
			base+"() at year 99"+icu,
			base+"() at year 999"+icu,
			base+"() at year 1000"+icu,
			base+"() at year 9999"+icu,
			base+"() at year 10000"+icu,
		)
		// An Invalid Date by every AGREEING spelling (an owner-decision shape on an Invalid Date throws, and is in Throws), a
		// receiver that is not a Date (the original's TypeError propagates through P1), and the d3 rows that already agreed.
		controls = append(controls,
			base+"() on Invalid Date"+icu,
			base+"(undefined) on Invalid Date"+icu,
			base+"('en-US') on Invalid Date"+icu,
			base+"(5) on Invalid Date"+icu,
			base+"(undefined, undefined) on Invalid Date"+icu,
			base+"('en-US', undefined) on Invalid Date"+icu,
			base+"('en-US', 5) on Invalid Date"+icu,
			base+"() at d3"+icu,
			base+" called on a non-Date throws",
		)
	}
	fixed = append(fixed,
		"intl/date/toLocaleString() of a Date subclass"+icu,
		"intl/date/toLocaleString() of a time value of -0"+icu,
		"intl/date/toLocaleString() of an input written at +05:00"+icu,
	)
	// The neighbouring conversions the block must not touch (they live in the date area and agree there).
	controls = append(controls, "date/toUTCString", "date/toDateString", "date/toJSON")

	// Every row the block makes throw: the owner-decision shapes on each method and on an Invalid Date receiver, the two time-zone
	// option rows that were already in the core list (re-classified as throws, not renamed), and the year fields Node folds by era.
	// The guest side is the same RangeError for all of them; the Node side is the value Node 26.4.0 prints (Node 24.24.0 agreed on
	// every one, measured 2026-12-18).
	throws := []struct{ label, node string }{
		{"intl/date/toLocaleString(non-default locale 'de-DE') at d1" + icu, `v:"2.1.2024, 03:04:05"`},
		{"intl/date/toLocaleString(non-default locale 'en-GB') at d1" + icu, `v:"02/01/2024, 03:04:05"`},
		{"intl/date/toLocaleString(non-default locale 'tr') at d1" + icu, `v:"02.01.2024 03:04:05"`},
		{"intl/date/toLocaleString(non-default locale 'en-us') at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString(locale array ['en-US']) at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString(empty locale array) at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString(options object or locale array) at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString(options {hour12:false}) at d1" + icu, `v:"1/2/2024, 03:04:05"`},
		{"intl/date/toLocaleString(non-default locale 'de-DE') on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleString(options object or locale array) on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleString(non-null object in locale position) at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString() at year 0000" + icu, `v:"1/2/1, 3:04:05 AM"`},
		{"intl/date/toLocaleString() at year -0001" + icu, `v:"1/2/2, 3:04:05 AM"`},
		{"intl/date/toLocaleString() at year -1200" + icu, `v:"1/2/1201, 3:04:05 AM"`},
		// These two rows were in the core list before the block and are now throws; their labels are unchanged on purpose.
		{"intl/date/toLocaleString('en-US',{timeZone:UTC}) at d1" + icu, `v:"1/2/2024, 3:04:05 AM"`},
		{"intl/date/toLocaleString('en-US',{timeZone:America/New_York}) at d1" + icu, `v:"1/1/2024, 10:04:05 PM"`},

		{"intl/date/toLocaleDateString('de-DE') at d1" + icu, `v:"2.1.2024"`},
		{"intl/date/toLocaleDateString(non-default locale 'de-DE') at d1" + icu, `v:"2.1.2024"`},
		{"intl/date/toLocaleDateString(non-default locale 'en-GB') at d1" + icu, `v:"02/01/2024"`},
		{"intl/date/toLocaleDateString(non-default locale 'tr') at d1" + icu, `v:"02.01.2024"`},
		{"intl/date/toLocaleDateString(non-default locale 'en-us') at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(locale array ['en-US']) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(empty locale array) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(options object or locale array) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(options {hour12:false}) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(options {timeZone:'UTC'}) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString(options {timeZone:'America/New_York'}) at d1" + icu, `v:"1/1/2024"`},
		{"intl/date/toLocaleDateString(non-default locale 'de-DE') on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleDateString(options object or locale array) on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleDateString(non-null object in locale position) at d1" + icu, `v:"1/2/2024"`},
		{"intl/date/toLocaleDateString() at year 0000" + icu, `v:"1/2/1"`},
		{"intl/date/toLocaleDateString() at year -0001" + icu, `v:"1/2/2"`},
		{"intl/date/toLocaleDateString() at year -1200" + icu, `v:"1/2/1201"`},

		{"intl/date/toLocaleTimeString(non-default locale 'de-DE') at d1" + icu, `v:"03:04:05"`},
		{"intl/date/toLocaleTimeString(non-default locale 'en-GB') at d1" + icu, `v:"03:04:05"`},
		{"intl/date/toLocaleTimeString(non-default locale 'tr') at d1" + icu, `v:"03:04:05"`},
		{"intl/date/toLocaleTimeString(non-default locale 'en-us') at d1" + icu, `v:"3:04:05 AM"`},
		{"intl/date/toLocaleTimeString(locale array ['en-US']) at d1" + icu, `v:"3:04:05 AM"`},
		{"intl/date/toLocaleTimeString(empty locale array) at d1" + icu, `v:"3:04:05 AM"`},
		{"intl/date/toLocaleTimeString(options object or locale array) at d1" + icu, `v:"3:04:05 AM"`},
		{"intl/date/toLocaleTimeString(options {hour12:false}) at d1" + icu, `v:"03:04:05"`},
		{"intl/date/toLocaleTimeString(options {timeZone:'UTC'}) at d1" + icu, `v:"3:04:05 AM"`},
		{"intl/date/toLocaleTimeString(options {timeZone:'America/New_York'}) at d1" + icu, `v:"10:04:05 PM"`},
		{"intl/date/toLocaleTimeString(non-default locale 'de-DE') on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleTimeString(options object or locale array) on Invalid Date" + icu, `v:"Invalid Date"`},
		{"intl/date/toLocaleTimeString(non-null object in locale position) at d1" + icu, `v:"3:04:05 AM"`},
	}
	// toLocaleTimeString has no year in its output, so year 0 and a negative year AGREE with Node there ("3:04:05 AM") and are Fixed
	// rows, not throws. The block's year refusal fires only for the two methods that print a year.

	threw := make([]string, len(throws))
	for i, p := range throws {
		threw[i] = p.label
		registerAccepted(p.label, sweepPair{Row: pendingFinish, Guest: rangeErr, Node: p.node})
	}

	registerFix("fix-date-locale", fixSpec{
		Kind: "post+throw",
		BroadClass: "Date#toLocaleString, Date#toLocaleDateString and Date#toLocaleTimeString on any receiver (a valid Date, " +
			"an Invalid Date, a non-Date that throws), with any arguments: the default shape is rewritten and the owner-decision " +
			"shapes (an options object, a locale array, a non-default locale spelling) are refused with a RangeError",
		// One family per method, so the harness's >=2,000 floor is enforced on each method and not once for a pool of three.
		Seeded:   []string{"intl/date/locale", "intl/date/locale-date", "intl/date/locale-time"},
		Controls: controls,
		Fixed:    fixed,
		Throws:   threw,
	})
	// The three patched methods, keyed by method. Native is the text of the PATCHED method's toString in the guest (a Proxy of a
	// native function keeps the target's own text, name included). Traps is the log of one call made with a logging Proxy as its
	// locale: the original ignores every argument and reads nothing, with the block on and off, so the pin is empty.
	registerPresence("Date.prototype.toLocaleString", sweepPresencePin{Native: "function toLocaleString() {\n    [native code]\n}", Traps: nil})
	registerPresence("Date.prototype.toLocaleDateString", sweepPresencePin{Native: "function toLocaleDateString() {\n    [native code]\n}", Traps: nil})
	registerPresence("Date.prototype.toLocaleTimeString", sweepPresencePin{Native: "function toLocaleTimeString() {\n    [native code]\n}", Traps: nil})
}
