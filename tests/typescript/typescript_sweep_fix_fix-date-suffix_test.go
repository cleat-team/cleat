//go:build sweepwip

package typescript

// The per-block data of `fix-date-suffix` in packages/cleat-ts/builtins.ts (cleat#4184): the ` (Coordinated Universal Time)` suffix
// that Date#toString and Date#toTimeString lack, and with them every conversion that goes through the `toString` property
// (Date + 1, template interpolation, String(date), Symbol.toPrimitive("default")). Kind is "post": nothing here throws, so the block
// has no Throws and no sweepAccepted pin.
//
// A table entry is registered once and from this file only (a duplicate panics), so no order of init() files can make a last writer
// win.

func init() {
	registerFix("fix-date-suffix", fixSpec{
		Kind: "post",
		BroadClass: "Date#toString and Date#toTimeString on any receiver (a valid Date, an Invalid Date, a non-Date that throws), " +
			"and the conversions that reach them through the toString property",
		Seeded: []string{"date/suffix"},
		// Agreeing inputs inside the broad class that the guard must NOT change. Each agrees with the block OFF too (measured with
		// CLEAT_TS_BUILTINS_OFF=fix-date-suffix): an Invalid Date by every route, a receiver that throws, and the neighbouring
		// conversions and hints that never carry the suffix. A valid Date is never a control, since the block does change it.
		Controls: []string{
			"date/toString of Invalid Date",
			"date/toTimeString of Invalid Date",
			"date/Date + 1 of Invalid Date",
			"date/Date template interpolation of Invalid Date",
			"date/Symbol.toPrimitive default of Invalid Date",
			"date/toString called on a non-Date throws",
			"date/toTimeString called on a non-Date throws",
			"date/toUTCString",
			"date/toDateString",
			"date/toJSON",
			"date/Symbol.toPrimitive number",
			"date/Symbol.toPrimitive bad hint throws",
			"date/Symbol.toPrimitive on a plain object",
			"date/Date - Date",
			"date/toISOString of the epoch",
		},
		// What the block fixes: the five rows the sweep found, and the other routes and receivers that reach a valid Date's string
		// form (a time value of -0, an input written in another zone, ignored arguments, a subclass, the `string` hint).
		Fixed: []string{
			"date/toString",
			"date/toTimeString",
			"date/Date(valueOf) of Symbol.toPrimitive default",
			"date/Date + 1",
			"date/Date template interpolation",
			"date/String(Date)",
			"date/Symbol.toPrimitive string",
			"date/toString of a time value of -0",
			"date/toString of an input written at +05:00",
			"date/toString ignores its arguments",
			"date/toTimeString ignores its arguments",
			"date/toString of a Date subclass",
		},
	})
	// The three patched methods, keyed by method. Native is the text of the PATCHED method's toString in the guest (measured: a Proxy of
	// a native function reports the target's own text, name included, and it still says [native code]). Traps is the log of one call
	// made with a logging Proxy, and it is the log of the unpatched method too (CLEAT_TS_BUILTINS_OFF=fix-date-suffix): empty
	// for the two that read nothing from their arguments, and one read of `toString` for Symbol.toPrimitive.
	registerPresence("Date.prototype.toString", sweepPresencePin{Native: "function toString() {\n    [native code]\n}", Traps: nil})
	registerPresence("Date.prototype.toTimeString", sweepPresencePin{Native: "function toTimeString() {\n    [native code]\n}", Traps: nil})
	registerPresence("Date.prototype[Symbol.toPrimitive]", sweepPresencePin{Native: "function [Symbol.toPrimitive]() {\n    [native code]\n}", Traps: []string{"get:toString"}})
}
