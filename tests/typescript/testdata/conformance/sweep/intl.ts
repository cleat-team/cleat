import type { Case, Rng, Seeded } from "./lib";

const G: any = globalThis;
const d1 = () => new Date(Date.UTC(2024, 0, 2, 3, 4, 5, 6));
const d2 = () => new Date(Date.UTC(2024, 6, 15, 15, 30, 0, 0));
const d3 = () => new Date(Date.UTC(1999, 11, 31, 23, 59, 59, 999));
const nonEnum = () => { const o = {}; Object.defineProperty(o, "maximumFractionDigits", { value: 5, enumerable: false }); return o; };
const getterOpt = () => ({ get minimumFractionDigits() { return 2; } });

export const core: Case[] = [
  // Number#toLocaleString, default shapes
  ...([["0", 0], ["999", 999], ["1234.5", 1234.5], ["1.0005", 1.0005], ["-0", -0], ["NaN", NaN], ["Infinity", Infinity],
    ["-Infinity", -Infinity], ["1e21", 1e21], ["1234567.891", 1234567.891]] as [string, number][]).map(([n, v]): Case =>
    ({ name: "number/toLocaleString() on " + n, run: () => v.toLocaleString(), dep: "icu" })),
  { name: "number/toLocaleString('en-US') on 1234.5", run: () => (1234.5).toLocaleString("en-US"), dep: "icu" },
  { name: "number/toLocaleString('en-US') on NaN", run: () => NaN.toLocaleString("en-US"), dep: "icu" },
  { name: "number/toLocaleString('de-DE') on 1234.5", run: () => (1234.5).toLocaleString("de-DE"), dep: "icu" },
  { name: "number/toLocaleString('de-DE') on 5", run: () => (5).toLocaleString("de-DE"), dep: "icu" },
  { name: "number/toLocaleString(en-US,{minFD:2}) on 1", run: () => (1).toLocaleString("en-US", { minimumFractionDigits: 2 }), dep: "icu" },
  { name: "number/toLocaleString(en-US,{minFD:2}) on NaN", run: () => NaN.toLocaleString("en-US", { minimumFractionDigits: 2 }), dep: "icu" },
  { name: "number/toLocaleString(en-US,{minFD:0}) on 0", run: () => (0).toLocaleString("en-US", { minimumFractionDigits: 0 }), dep: "icu" },
  { name: "number/toLocaleString(en-US,{minFD:0}) on 5", run: () => (5).toLocaleString("en-US", { minimumFractionDigits: 0 }), dep: "icu" },
  { name: "number/toLocaleString(en-US,{nonenumerable maxFD:5}) on 1.23456", run: () => (1.23456).toLocaleString("en-US", nonEnum()), dep: "icu" },
  { name: "number/toLocaleString(en-US,{getter minFD}) on 1", run: () => (1).toLocaleString("en-US", getterOpt()), dep: "icu" },
  { name: "number/toLocaleString(['en-US']) on 1234.5", run: () => (1234.5).toLocaleString(["en-US"] as any), dep: "icu" },
  // Date#toLocale*String
  ...([["d1", d1], ["d2", d2], ["d3", d3]] as [string, () => Date][]).flatMap(([n, mk]): Case[] => [
    { name: "date/toLocaleString() at " + n, run: () => mk().toLocaleString(), dep: "icu" },
    { name: "date/toLocaleDateString() at " + n, run: () => mk().toLocaleDateString(), dep: "icu" },
    { name: "date/toLocaleTimeString() at " + n, run: () => mk().toLocaleTimeString(), dep: "icu" },
  ]),
  { name: "date/toLocaleDateString('de-DE') at d1", run: () => d1().toLocaleDateString("de-DE"), dep: "icu" },
  { name: "date/toLocaleString('en-US',{timeZone:UTC}) at d1", run: () => d1().toLocaleString("en-US", { timeZone: "UTC" }), dep: "icu" },
  { name: "date/toLocaleString('en-US',{timeZone:America/New_York}) at d1", run: () => d1().toLocaleString("en-US", { timeZone: "America/New_York" }), dep: "icu" },
  { name: "date/toLocaleString() on Invalid Date", run: () => new Date(NaN).toLocaleString(), dep: "icu" },
  // localeCompare
  { name: "compare/a vs B", run: () => "a".localeCompare("B"), dep: "icu" },
  { name: "compare/a vs A", run: () => "a".localeCompare("A"), dep: "icu" },
  { name: "compare/a-b vs ab", run: () => "a-b".localeCompare("ab"), dep: "icu" },
  { name: "compare/10 vs 9", run: () => "10".localeCompare("9"), dep: "icu" },
  { name: "compare/ASCII95 sorted", run: () => { const a: string[] = []; for (let i = 32; i < 127; i++) a.push(String.fromCharCode(i)); return a.sort((x, y) => x.localeCompare(y)).join(""); }, dep: "icu" },
  { name: "compare/e-acute vs f", run: () => "é".localeCompare("f"), dep: "icu" },
  { name: "compare/e-acute vs e-circ", run: () => "é".localeCompare("ê"), dep: "icu" },
  { name: "compare/sharp-s vs ss", run: () => "ß".localeCompare("ss"), dep: "icu" },
  { name: "compare/identity", run: () => "abc".localeCompare("abc"), dep: "icu" },
  { name: "string/toLocaleUpperCase('tr') on i", run: () => "i".toLocaleUpperCase("tr"), dep: "icu" },
  { name: "string/toLocaleLowerCase('tr') on I", run: () => "I".toLocaleLowerCase("tr"), dep: "icu" },
  // The use of Intl (a typeof probe is guest-only, sweepPresence()).
  { name: "intl/Intl.NumberFormat use", run: () => new G["Intl"].NumberFormat("en-US").format(1234.5), dep: "icu" },
  // The regions below are reserved, one pair per block that adds rows here (the rows of its fix, its controls and its loud cases).
  // Each child edits only its own, so two of them never touch the same lines. A region is plain case literals.
  // <region fix-number-locale>
  // fix-number-locale (cleat#4184), Kind post+throw. The first ten are the owner-decision LOUD rows: each is pinned in
  // sweepAccepted with the guest side throws:RangeError, and Node's outcome is the value below. The two after them throw on BOTH
  // sides (Node's RangeError for a malformed or object-in-array language tag equals the block's), so neither needs a pin. The next group is
  // FIXED by the block (they differ with it off and agree with it on). The last group are CONTROLS: agreeing inputs inside the
  // broad class that the guard must not match — every explicit-default spelling (no argument, undefined, 'en-US', undefined
  // options), a non-number receiver, a Number-object receiver, and non-object arguments in either position.
  { name: "number/toLocaleString('en') on 1234.5", run: () => (1234.5).toLocaleString("en"), dep: "icu" },
  { name: "number/toLocaleString('fr-FR') on 1234.5", run: () => (1234.5).toLocaleString("fr-FR"), dep: "icu" },
  { name: "number/toLocaleString('en-us') on 1234.5", run: () => (1234.5).toLocaleString("en-us"), dep: "icu" },
  { name: "number/toLocaleString('tr') on 1234.5", run: () => (1234.5).toLocaleString("tr"), dep: "icu" },
  { name: "number/toLocaleString({} as locale) on 1234.5", run: () => (1234.5).toLocaleString({} as any), dep: "icu" },
  { name: "number/toLocaleString({} as locale) on 5", run: () => (5).toLocaleString({} as any), dep: "icu" },
  { name: "number/toLocaleString(null as locale) on 5", run: () => (5).toLocaleString(null as any), dep: "icu" },
  { name: "number/toLocaleString(undefined, null) on 5", run: () => (5).toLocaleString(undefined, null as any), dep: "icu" },
  { name: "number/toLocaleString(undefined, null) on 1234.5", run: () => (1234.5).toLocaleString(undefined, null as any), dep: "icu" },
  { name: "number/toLocaleString(['de-DE']) on 1234.5", run: () => (1234.5).toLocaleString(["de-DE"]), dep: "icu" },
  // Agree as throws: Node raises RangeError for a malformed or object-in-array language tag, and the block's RangeError matches
  // it. The tag is '!' and not the empty string on purpose: V8 caches the default formatter after a no-argument call, and from
  // then on `(x).toLocaleString("")` returns the default text instead of throwing (measured, Node 24 and 26) — a row whose Node
  // side depended on which cases ran before it. '!' throws either way.
  { name: "number/toLocaleString('!') on 1234.5", run: () => (1234.5).toLocaleString("!"), dep: "icu" },
  { name: "number/toLocaleString([{}]) on 1234.5", run: () => (1234.5).toLocaleString([{}] as any), dep: "icu" },
  // Fixed by the block: a non-string locale is ignored by Node, and these differ with the block off.
  { name: "number/toLocaleString(5 as locale) on 1234.5", run: () => (1234.5).toLocaleString(5 as any), dep: "icu" },
  { name: "number/toLocaleString('en-US', 5) on 1234.5", run: () => (1234.5).toLocaleString("en-US", 5 as any), dep: "icu" },
  { name: "number/toLocaleString(Symbol() as locale) on 1234.5", run: () => (1234.5).toLocaleString(Symbol() as any), dep: "icu" },
  { name: "number/toLocaleString() on -0.0004", run: () => (-0.0004).toLocaleString(), dep: "icu" },
  { name: "number/toLocaleString() on 999.9995", run: () => (999.9995).toLocaleString(), dep: "icu" },
  { name: "number/toLocaleString() on 1e300", run: () => (1e300).toLocaleString(), dep: "icu" },
  // Controls (agree with the block OFF too): the four explicit-default spellings, primitives in either argument position, a
  // Number-object receiver (it behaves as before: the fix does not read its value), and a receiver that is not a number.
  { name: "number/toLocaleString('en-US') on 5", run: () => (5).toLocaleString("en-US"), dep: "icu" },
  { name: "number/toLocaleString(undefined) on 5", run: () => (5).toLocaleString(undefined), dep: "icu" },
  { name: "number/toLocaleString('en-US', undefined) on 5", run: () => (5).toLocaleString("en-US", undefined), dep: "icu" },
  { name: "number/toLocaleString(5 as locale) on 5", run: () => (5).toLocaleString(5 as any), dep: "icu" },
  { name: "number/toLocaleString(5n as locale) on 5", run: () => (5).toLocaleString(5n as any), dep: "icu" },
  { name: "number/toLocaleString(Symbol() as locale) on 5", run: () => (5).toLocaleString(Symbol() as any), dep: "icu" },
  { name: "number/toLocaleString(undefined, 5) on 5", run: () => (5).toLocaleString(undefined, 5 as any), dep: "icu" },
  { name: "number/toLocaleString(undefined, true) on 5", run: () => (5).toLocaleString(undefined, true as any), dep: "icu" },
  { name: "number/toLocaleString() on a Number object 5", run: () => Object(5).toLocaleString(), dep: "icu" },
  { name: "number/toLocaleString() on a BigInt receiver 5", run: () => (5n).toLocaleString(), dep: "icu" },
  { name: "number/toLocaleString called on a string throws", run: () => (Number.prototype.toLocaleString as any).call("x"), dep: "icu" },
  // </region fix-number-locale>
  // <region fix-date-locale>
  // </region fix-date-locale>
  // <region fix-compare>
  // </region fix-compare>
];
export const more: Case[] = [];

// The seeded families of those blocks (plan rule P4), in the same delimited form.
// The seeded family of fix-number-locale (plan rule P4): 2,400 generated doubles over the whole class the block's predicate
// accepts — every bit pattern (NaN, ±Infinity and subnormals included), scaled integers, half ties at every fraction position,
// the boundary magnitudes, 17-digit integers and 1e20..1e300 — each formatted by the patch and compared with Node. Every member
// must equal Node, so the family is the evidence for the block's equivalence argument (P3), not an addition to it.
//
// The helpers are prefixed `nl` because two siblings add families to this same file. Powers of ten are built by repeated
// multiplication, not Math.pow: IEEE multiplication is exactly specified, so the guest and Node assemble the same double from
// the same generator state, and no last-ulp difference between two pow implementations can make a member disagree for a reason
// that has nothing to do with the block.
const nlP10: number[] = [];
{ let p = 1; for (let k = 0; k <= 330; k++) { nlP10.push(p); p = p * 10; } }
const nlBoundaries = [999.9995, 0.9995, -0.0004, 5e-324, -5e-324, 1e-7, 1e-6, 9.999999e-7, 1e21, 1e22, 1e20, 0.0005, -0.0005];
function nlGen(r: Rng, i: number): number {
  switch (i % 8) {
    case 0: return r.f64bits();
    case 1: return (r.int(2) ? 1 : -1) * r.int(1000000) / nlP10[r.int(13)];
    case 2: return (r.int(2) ? 1 : -1) * (r.int(100000) + 0.5) / nlP10[1 + r.int(8)];
    case 3: return nlBoundaries[r.int(nlBoundaries.length)];
    case 4: return (r.int(2) ? 1 : -1) * (9007199254740000 + r.int(1000000));
    case 5: return (r.int(2) ? 1 : -1) * (r.int(1000000) + 1) * nlP10[20 + r.int(4)];
    case 6: return (r.int(2) ? 1 : -1) * (r.int(1000000) + 1) * nlP10[r.int(30)] / nlP10[r.int(25)];
    default: { const v = r.int(6); return v === 0 ? 0 : v === 1 ? -0 : v === 2 ? NaN : v === 3 ? Infinity : v === 4 ? -Infinity : r.int(1000000); }
  }
}
export const seeded: Seeded[] = [
  // <seeded fix-number-locale>
  { name: "number/seeded", seed: 20261218, count: 2400, dep: "icu", make: (r, i) => { const v = nlGen(r, i); return () => v.toLocaleString(); } },
  // </seeded fix-number-locale>
  // <seeded fix-date-locale>
  // </seeded fix-date-locale>
  // <seeded fix-compare>
  // </seeded fix-compare>
];
