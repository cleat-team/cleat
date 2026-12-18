//go:build sweepwip

package typescript

// The sweep's pins for differences that need no fix: the guest has no such built-in, so the call THROWS where Node answers
// (cleat#4184). Nothing here was changed to make them throw; each is pinned with the exact outcome on both sides, measured on Node
// 26.4.0 and 24.24.0 (the same on both, 2026-12-17), so a change in either - the guest starting to answer, or Node answering
// differently - turns the row red as "pair changed" and a case that begins to agree turns it red as a stale pin.
//
// Every pin's Row is its own case label, which packages/cleat-ts/DIVERGENCES.md carries in backticks in a row of Kind loud. The
// silent differences are NOT here: each belongs to the block that fixes it, and a pin for a throw a block introduces is written by
// that block's own file (tests/typescript/typescript_sweep_fix_<block>_test.go).

func init() {
	const (
		typeErr = "throws:TypeError/TypeError"
		refErr  = "throws:ReferenceError/ReferenceError"
		synErr  = "throws:SyntaxError/SyntaxError"
		domErr  = "throws:DOMException/Error"
	)
	for _, p := range []struct{ label, guest, node string }{
		{"web/atob padding", typeErr, `v:["a","a","a"]`},
		{"web/atob invalid throws", typeErr, domErr},
		{"web/atob bad char throws", typeErr, domErr},
		{"web/btoa non-latin1 throws", typeErr, domErr},
		{"web/btoa latin1", typeErr, `v:"/wBh"`},
		{"web/structuredClone Date/Map", typeErr, `v:{"d":Date(5),"m":Map{1=>Set{2}}}`},
		{"web/structuredClone cycle", typeErr, `v:true`},
		{"web/structuredClone function throws", typeErr, domErr},
		{"web/structuredClone Error", typeErr, `v:[true,"x"]`},
		{"web/AbortController abort reason", typeErr, `v:[true,"AbortError"]`},
		{"web/Event / EventTarget", typeErr, `v:1`},
		{"binary/Atomics add", refErr, `v:[1,6]`},
		{"intl/intl/Intl.NumberFormat use {icu}", typeErr, `v:"1,234.5"`},
		{"regex/v-flag class set {ucd}", synErr, `v:"D"`},
		{"regex/duplicate named groups across alternatives", synErr, `v:{"a":"y"}`},
	} {
		registerAccepted(p.label, sweepPair{Row: p.label, Guest: p.guest, Node: p.node})
	}
	// The guest's own outcome for each case that needs a global some Node lacks. Node 24 has Float16Array and JSON.rawJSON and lacks
	// Uint8Array.fromBase64 and .toHex; the guest answers all four, and these are what it answers.
	for label, guest := range map[string]string{
		"json/parse reviver context source [needs JSON.rawJSON]":     `v:"1.0"`,
		"binary/Float16Array [needs Float16Array]":                   `v:Float16Array:003e007c0000`,
		"binary/Uint8Array.fromBase64 [needs Uint8Array.fromBase64]": `v:Uint8Array:010203`,
		"binary/toHex [needs Uint8Array.prototype.toHex]":            `v:"01ff"`,
	} {
		registerNeedsPin(label, guest)
	}
}
