import type { Case, Rng, Seeded } from "./lib";

const G: any = globalThis;
const d1 = () => new Date(Date.UTC(2024, 0, 2, 3, 4, 5, 6));
const d2 = () => new Date(Date.UTC(2024, 6, 15, 15, 30, 0, 0));
const d3 = () => new Date(Date.UTC(1999, 11, 31, 23, 59, 59, 999));
const nonEnum = () => { const o = {}; Object.defineProperty(o, "maximumFractionDigits", { value: 5, enumerable: false }); return o; };
const getterOpt = () => ({ get minimumFractionDigits() { return 2; } });

// ---- fix-date-locale (the date-locale block of packages/cleat-ts/builtins.ts, cleat#4184) --------------------------------
//
// The block rewrites QuickJS's zero-padded en-US default shape into Node's, and REFUSES the owner-decision shapes (an options
// object, a locale array, a non-default locale spelling) and the two year fields Node prints in a form the guest does not (year
// zero and a negative year, which Node folds by era). The rows below are grouped by disposition, and the Go side
// (typescript_sweep_fix_fix-date-locale_test.go) names every one of them.
//
// The seeded families are built with setUTCFullYear and never Date.UTC: Date.UTC folds a year of 0..99 to 1900+y (quickjs.c:56533,
// the blind spot of date.ts's genTime kind 6), which would silently seed year 2024 while the label claimed year 24.
const localeMethods = ["toLocaleString", "toLocaleDateString", "toLocaleTimeString"];
const localeAt = (y: number, mo: number, day: number, h: number, mi: number, s: number): Date => {
  const d = new Date(0);
  d.setUTCFullYear(y, mo, day);
  d.setUTCHours(h, mi, s, 0);
  return d;
};
// The agreeing default spellings. The empty-string locale is here because Node throws RangeError for it too (measured on 24 and 26,
// only the message differs), so the block's refusal makes the two agree rather than depart.
const localeSpellings: Array<[string, any[]]> = [
  ["('en-US')", ["en-US"]],
  ["(undefined)", [undefined]],
  ["(undefined, undefined)", [undefined, undefined]],
  ["('en-US', undefined)", ["en-US", undefined]],
  ["('en-US', undefined, an ignored third argument)", ["en-US", undefined, {}]],
  ["(empty string locale)", [""]],
];
// Instants whose every padded field the block removes (month, day and hour below 10) and the year boundaries. Each agrees with Node
// after the rewrite, so each is a Fixed row.
const localeInstants: Array<[string, () => Date]> = [
  ["midnight", () => localeAt(2024, 0, 2, 0, 0, 0)],
  ["noon", () => localeAt(2024, 0, 2, 12, 0, 0)],
  ["a single-digit month, day and hour", () => localeAt(2024, 1, 3, 4, 5, 6)],
  ["Jan 1", () => localeAt(2000, 0, 1, 0, 0, 0)],
  ["a leap day", () => localeAt(2024, 1, 29, 12, 0, 0)],
  ["year 1", () => localeAt(1, 0, 2, 3, 4, 5)],
  ["year 24", () => localeAt(24, 0, 2, 3, 4, 5)],
  ["year 99", () => localeAt(99, 0, 2, 3, 4, 5)],
  ["year 999", () => localeAt(999, 0, 2, 3, 4, 5)],
  ["year 1000", () => localeAt(1000, 0, 2, 3, 4, 5)],
  ["year 9999", () => localeAt(9999, 0, 2, 3, 4, 5)],
  ["year 10000", () => localeAt(10000, 0, 2, 3, 4, 5)],
];
// The agreeing spellings of an Invalid Date receiver: Node ignores every one of them and prints "Invalid Date", and the block
// returns the original's result untouched for a primitive argument.
const localeInvalidSpellings: Array<[string, any[]]> = [
  ["()", []],
  ["(undefined)", [undefined]],
  ["('en-US')", ["en-US"]],
  ["(5)", [5]],
  ["(undefined, undefined)", [undefined, undefined]],
  ["('en-US', undefined)", ["en-US", undefined]],
  ["('en-US', 5)", ["en-US", 5]],
];
const localeArgs = (m: string, d: Date, args: any[]): unknown => (d as any)[m](...args);
// Generated Fixed rows: the default spellings, the padded instants, the primitive arguments Node ignores, and the three routes that
// reach the block without an argument.
function dateLocaleFixed(): Case[] {
  const out: Case[] = [];
  for (const m of localeMethods) {
    for (const [tok, args] of localeSpellings) {
      out.push({ name: "date/" + m + tok + " at d1", run: () => localeArgs(m, d1(), args), dep: "icu" });
    }
    for (const [tok, mk] of localeInstants) {
      out.push({ name: "date/" + m + "() at " + tok, run: () => (mk() as any)[m](), dep: "icu" });
    }
    out.push({ name: "date/" + m + "(5) at d1", run: () => (d1() as any)[m](5), dep: "icu" });
    out.push({ name: "date/" + m + "('en-US', 5) at d1", run: () => (d1() as any)[m]("en-US", 5), dep: "icu" });
    out.push({ name: "date/" + m + "('en-US', 'x') at d1", run: () => (d1() as any)[m]("en-US", "x"), dep: "icu" });
  }
  out.push({ name: "date/toLocaleString() of a Date subclass", run: () => { class D extends Date {} return new (D as any)(d1().getTime()).toLocaleString(); }, dep: "icu" });
  out.push({ name: "date/toLocaleString() of a time value of -0", run: () => new Date(-0).toLocaleString(), dep: "icu" });
  out.push({ name: "date/toLocaleString() of an input written at +05:00", run: () => new Date("2020-01-01T00:00:00+05:00").toLocaleString(), dep: "icu" });
  return out;
}
// Generated Controls: an Invalid Date by every agreeing spelling, and a receiver that is not a Date (the original's TypeError
// propagates through P1). A control is never one of the owner-decision shapes, because those throw.
function dateLocaleControls(): Case[] {
  const out: Case[] = [];
  for (const m of localeMethods) {
    for (const [tok, args] of localeInvalidSpellings) {
      if (m === "toLocaleString" && tok === "()") continue; // the core row "toLocaleString() on Invalid Date" names it
      out.push({ name: "date/" + m + tok + " on Invalid Date", run: () => localeArgs(m, new Date(NaN), args), dep: "icu" });
    }
    out.push({ name: "date/" + m + " called on a non-Date throws", run: () => (Date.prototype as any)[m].call({}) });
  }
  return out;
}
// The three seeded families (one per patched method, so the harness's >=2,000 floor is checked per method and not once for a pool
// of three). Every member is an instant built through setUTCFullYear, over years 1..9999 and the boundary kinds, called through
// one of the agreeing spellings. The requested year is carried with the Date and checked when the member runs, so a silent
// Date.UTC-style fold would show as a different string on that member.
const localeMonthDays = [31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
const localeLeap = (y: number): boolean => y % 4 === 0 && (y % 100 !== 0 || y % 400 === 0);
const localeBoundaryYears = [1, 24, 99, 100, 999, 1000, 2024, 9999];
function localeSeedDate(r: Rng, i: number): [Date, number] {
  let y = 1 + r.int(9999);
  let mo = r.int(12);
  let day = 1 + r.int(31);
  let h = r.int(24);
  const mi = r.int(60);
  const s = r.int(60);
  switch (i % 10) {
    case 1: y = localeBoundaryYears[r.int(localeBoundaryYears.length)]; break;
    case 2: mo = 0; day = 1 + r.int(9); h = 1 + r.int(9); break;
    case 3: y = 9999; mo = 11; day = 31; h = 23; break;
    case 4: mo = r.int(2) ? 11 : 0; day = 1 + r.int(31); break;
    case 5: h = 0; break;
    case 6: h = 12; break;
    case 7: y = [1996, 2000, 2024, 2400][r.int(4)]; mo = 1; day = 29; break;
    case 8: y = 1970 + r.int(131); break;
    default: break;
  }
  const max = mo === 1 && localeLeap(y) ? 29 : localeMonthDays[mo];
  if (day > max) day = max;
  const d = new Date(0);
  d.setUTCFullYear(y, mo, day);
  d.setUTCHours(h, mi, s, 0);
  return [d, y];
}
function localeSeededMethod(kind: "both" | "date" | "time", seed: number): Seeded {
  const m = kind === "both" ? "toLocaleString" : kind === "date" ? "toLocaleDateString" : "toLocaleTimeString";
  return {
    name: "date/locale" + (kind === "both" ? "" : "-" + kind),
    seed,
    count: 2100,
    dep: "icu",
    make: (r, i) => {
      const [d, y] = localeSeedDate(r, i);
      const spell = r.int(4);
      return () => {
        const args: any[] = spell === 0 ? [] : spell === 1 ? ["en-US"] : spell === 2 ? [undefined] : ["en-US", undefined];
        const out = (d as any)[m](...args);
        return d.getUTCFullYear() === y ? out : "generator: requested year " + y + " became " + d.getUTCFullYear();
      };
    },
  };
}
export const seededDateLocale: Seeded[] = [
  localeSeededMethod("both", 0x10ca1e),
  localeSeededMethod("date", 0x20ca1e),
  localeSeededMethod("time", 0x30ca1e),
];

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
  ...dateLocaleFixed(),
  ...dateLocaleControls(),
  // The owner-decision loud rows. Each is REFUSED with a RangeError whose message starts `cleat: Date.prototype.<method>: ` and
  // names the shape's sweep rows. Written literally (not generated) because the Go tables require a line-anchored
  // `{ name: "<label>"` for every throw case.
  { name: "date/toLocaleString(non-default locale 'de-DE') at d1", run: () => d1().toLocaleString("de-DE"), dep: "icu" },
  { name: "date/toLocaleString(non-default locale 'en-GB') at d1", run: () => d1().toLocaleString("en-GB"), dep: "icu" },
  { name: "date/toLocaleString(non-default locale 'tr') at d1", run: () => d1().toLocaleString("tr"), dep: "icu" },
  { name: "date/toLocaleString(non-default locale 'en-us') at d1", run: () => d1().toLocaleString("en-us"), dep: "icu" },
  { name: "date/toLocaleString(locale array ['en-US']) at d1", run: () => d1().toLocaleString(["en-US"] as any), dep: "icu" },
  { name: "date/toLocaleString(empty locale array) at d1", run: () => d1().toLocaleString([] as any), dep: "icu" },
  { name: "date/toLocaleString(options object or locale array) at d1", run: () => d1().toLocaleString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleString(options {hour12:false}) at d1", run: () => d1().toLocaleString("en-US", { hour12: false }), dep: "icu" },
  { name: "date/toLocaleString(non-default locale 'de-DE') on Invalid Date", run: () => new Date(NaN).toLocaleString("de-DE"), dep: "icu" },
  { name: "date/toLocaleString(options object or locale array) on Invalid Date", run: () => new Date(NaN).toLocaleString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleString(non-null object in locale position) at d1", run: () => d1().toLocaleString({} as any), dep: "icu" },
  { name: "date/toLocaleString() at year 0000", run: () => localeAt(0, 0, 2, 3, 4, 5).toLocaleString(), dep: "icu" },
  { name: "date/toLocaleString() at year -0001", run: () => localeAt(-1, 0, 2, 3, 4, 5).toLocaleString(), dep: "icu" },
  { name: "date/toLocaleString() at year -1200", run: () => localeAt(-1200, 0, 2, 3, 4, 5).toLocaleString(), dep: "icu" },
  { name: "date/toLocaleDateString(non-default locale 'de-DE') at d1", run: () => d1().toLocaleDateString("de-DE"), dep: "icu" },
  { name: "date/toLocaleDateString(non-default locale 'en-GB') at d1", run: () => d1().toLocaleDateString("en-GB"), dep: "icu" },
  { name: "date/toLocaleDateString(non-default locale 'tr') at d1", run: () => d1().toLocaleDateString("tr"), dep: "icu" },
  { name: "date/toLocaleDateString(non-default locale 'en-us') at d1", run: () => d1().toLocaleDateString("en-us"), dep: "icu" },
  { name: "date/toLocaleDateString(locale array ['en-US']) at d1", run: () => d1().toLocaleDateString(["en-US"] as any), dep: "icu" },
  { name: "date/toLocaleDateString(empty locale array) at d1", run: () => d1().toLocaleDateString([] as any), dep: "icu" },
  { name: "date/toLocaleDateString(options object or locale array) at d1", run: () => d1().toLocaleDateString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleDateString(options {hour12:false}) at d1", run: () => d1().toLocaleDateString("en-US", { hour12: false }), dep: "icu" },
  { name: "date/toLocaleDateString(options {timeZone:'UTC'}) at d1", run: () => d1().toLocaleDateString("en-US", { timeZone: "UTC" }), dep: "icu" },
  { name: "date/toLocaleDateString(options {timeZone:'America/New_York'}) at d1", run: () => d1().toLocaleDateString("en-US", { timeZone: "America/New_York" }), dep: "icu" },
  { name: "date/toLocaleDateString(non-default locale 'de-DE') on Invalid Date", run: () => new Date(NaN).toLocaleDateString("de-DE"), dep: "icu" },
  { name: "date/toLocaleDateString(options object or locale array) on Invalid Date", run: () => new Date(NaN).toLocaleDateString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleDateString(non-null object in locale position) at d1", run: () => d1().toLocaleDateString({} as any), dep: "icu" },
  { name: "date/toLocaleDateString() at year 0000", run: () => localeAt(0, 0, 2, 3, 4, 5).toLocaleDateString(), dep: "icu" },
  { name: "date/toLocaleDateString() at year -0001", run: () => localeAt(-1, 0, 2, 3, 4, 5).toLocaleDateString(), dep: "icu" },
  { name: "date/toLocaleDateString() at year -1200", run: () => localeAt(-1200, 0, 2, 3, 4, 5).toLocaleDateString(), dep: "icu" },
  { name: "date/toLocaleTimeString(non-default locale 'de-DE') at d1", run: () => d1().toLocaleTimeString("de-DE"), dep: "icu" },
  { name: "date/toLocaleTimeString(non-default locale 'en-GB') at d1", run: () => d1().toLocaleTimeString("en-GB"), dep: "icu" },
  { name: "date/toLocaleTimeString(non-default locale 'tr') at d1", run: () => d1().toLocaleTimeString("tr"), dep: "icu" },
  { name: "date/toLocaleTimeString(non-default locale 'en-us') at d1", run: () => d1().toLocaleTimeString("en-us"), dep: "icu" },
  { name: "date/toLocaleTimeString(locale array ['en-US']) at d1", run: () => d1().toLocaleTimeString(["en-US"] as any), dep: "icu" },
  { name: "date/toLocaleTimeString(empty locale array) at d1", run: () => d1().toLocaleTimeString([] as any), dep: "icu" },
  { name: "date/toLocaleTimeString(options object or locale array) at d1", run: () => d1().toLocaleTimeString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleTimeString(options {hour12:false}) at d1", run: () => d1().toLocaleTimeString("en-US", { hour12: false }), dep: "icu" },
  { name: "date/toLocaleTimeString(options {timeZone:'UTC'}) at d1", run: () => d1().toLocaleTimeString("en-US", { timeZone: "UTC" }), dep: "icu" },
  { name: "date/toLocaleTimeString(options {timeZone:'America/New_York'}) at d1", run: () => d1().toLocaleTimeString("en-US", { timeZone: "America/New_York" }), dep: "icu" },
  { name: "date/toLocaleTimeString(non-default locale 'de-DE') on Invalid Date", run: () => new Date(NaN).toLocaleTimeString("de-DE"), dep: "icu" },
  { name: "date/toLocaleTimeString(options object or locale array) on Invalid Date", run: () => new Date(NaN).toLocaleTimeString("en-US", {}), dep: "icu" },
  { name: "date/toLocaleTimeString(non-null object in locale position) at d1", run: () => d1().toLocaleTimeString({} as any), dep: "icu" },
  // </region fix-date-locale>
  // <region fix-compare>
  // fix-compare (cleat#4184), Kind post+throw. The existing compare/* and tr rows above become THROWS: the block refuses a
  // non-ASCII operand and a non-default locale spelling, so their labels are unchanged on purpose and the Go side pins each one.
  // The rows below are the owner-decision shapes this file did not have a row for, then the CONTROLS (agreeing inputs inside the
  // broad class that the guard must not match: every explicit-default spelling in EACH case method, non-finite receivers, a
  // String-object receiver, an object argument the original converts). Written literally because the Go tables require a
  // line-anchored `{ name: "<label>"` for every throw case.
  { name: "compare/non-ASCII argument 'e-acute' on 'a'", run: () => "a".localeCompare("é"), dep: "icu" },
  { name: "compare/non-default locale 'de-DE' on ASCII", run: () => "a".localeCompare("b", "de-DE"), dep: "icu" },
  { name: "compare/non-default locale 'en-us' on ASCII", run: () => "a".localeCompare("b", "en-us"), dep: "icu" },
  { name: "compare/locale array ['en-US'] on ASCII", run: () => "a".localeCompare("b", ["en-US"] as any), dep: "icu" },
  { name: "compare/options object {numeric:true} on ASCII", run: () => "a".localeCompare("b", "en-US", { numeric: true }), dep: "icu" },
  { name: "compare/number locale 5 on ASCII", run: () => "a".localeCompare("b", 5 as any), dep: "icu" },
  { name: "compare/boolean locale true on ASCII", run: () => "a".localeCompare("b", true as any), dep: "icu" },
  { name: "compare/null locale on ASCII", run: () => "a".localeCompare("b", null as any), dep: "icu" },
  { name: "compare/defined options 'x' on ASCII", run: () => "a".localeCompare("b", "en-US", "x" as any), dep: "icu" },
  { name: "string/toLocaleUpperCase(non-default locale 'de-DE') on i", run: () => "i".toLocaleUpperCase("de-DE"), dep: "icu" },
  { name: "string/toLocaleLowerCase(non-default locale 'de-DE') on I", run: () => "I".toLocaleLowerCase("de-DE"), dep: "icu" },
  { name: "string/toLocaleUpperCase(number locale 5) on i", run: () => "i".toLocaleUpperCase(5 as any), dep: "icu" },
  { name: "string/toLocaleUpperCase(locale array []) on i", run: () => "i".toLocaleUpperCase([] as any), dep: "icu" },
  { name: "string/toLocaleUpperCase(options object {}) on i", run: () => "i".toLocaleUpperCase({} as any), dep: "icu" },
  { name: "string/toLocaleUpperCase(null locale) on i", run: () => "i".toLocaleUpperCase(null as any), dep: "icu" },
  // The ASCII controls. A control is never one of the owner-decision shapes, because those throw.
  { name: "compare/'Z' vs 'a'", run: () => "Z".localeCompare("a"), dep: "icu" },
  { name: "compare/'_' vs '0'", run: () => "_".localeCompare("0"), dep: "icu" },
  { name: "compare/no argument", run: () => "a".localeCompare(), dep: "icu" },
  { name: "compare/undefined locale", run: () => "a".localeCompare("b", undefined), dep: "icu" },
  { name: "compare/'en-US' locale", run: () => "a".localeCompare("b", "en-US"), dep: "icu" },
  { name: "compare/undefined options", run: () => "a".localeCompare("b", "en-US", undefined), dep: "icu" },
  { name: "compare/object argument with a toString", run: () => "a".localeCompare({ toString: () => "a" } as any), dep: "icu" },
  { name: "compare/on a String object receiver", run: () => new String("a").localeCompare("b"), dep: "icu" },
  { name: "compare/on a number receiver (NaN)", run: () => (String.prototype.localeCompare as any).call(NaN, "NaN"), dep: "icu" },
  { name: "string/toLocaleUpperCase() on i", run: () => "i".toLocaleUpperCase(), dep: "icu" },
  { name: "string/toLocaleUpperCase('en-US') on i", run: () => "i".toLocaleUpperCase("en-US"), dep: "icu" },
  { name: "string/toLocaleUpperCase(undefined) on i", run: () => "i".toLocaleUpperCase(undefined), dep: "icu" },
  { name: "string/toLocaleLowerCase() on I", run: () => "I".toLocaleLowerCase(), dep: "icu" },
  { name: "string/toLocaleLowerCase('en-US') on I", run: () => "I".toLocaleLowerCase("en-US"), dep: "icu" },
  { name: "string/toLocaleLowerCase(undefined) on I", run: () => "I".toLocaleLowerCase(undefined), dep: "icu" },
  { name: "string/toLocaleUpperCase on a number receiver (NaN)", run: () => (String.prototype.toLocaleUpperCase as any).call(NaN), dep: "icu" },
  { name: "string/toLocaleLowerCase on a number receiver (NaN)", run: () => (String.prototype.toLocaleLowerCase as any).call(NaN), dep: "icu" },
  { name: "string/toLocaleUpperCase on a String object receiver", run: () => new String("i").toLocaleUpperCase(), dep: "icu" },
  { name: "string/toLocaleLowerCase on a String object receiver", run: () => new String("I").toLocaleLowerCase(), dep: "icu" },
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
// The seeded family of fix-compare (plan rule P4): pairs of generated ASCII strings compared with localeCompare. Every code unit is
// below 128, so the family covers exactly the class the block's predicate accepts: uniform code units, an ignorable-heavy mode (the
// weightless code units the model must skip), the 95 printables, and the boundary shapes (empty and one unit). The unit and the
// length are drawn from the shared LCG, so the member is identical in the guest and in Node.
const cmpFromCharCode = String.fromCharCode;
const cmpIgnorables = [0, 1, 2, 3, 4, 5, 6, 7, 8, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 127];
const cmpPrintables = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ";
function cmpUnit(r: Rng, mode: number): string {
  switch (mode) {
    case 1: return cmpFromCharCode(cmpIgnorables[r.int(cmpIgnorables.length)]);
    case 2: return cmpPrintables[r.int(cmpPrintables.length)];
    case 3: return cmpFromCharCode(r.int(2) ? r.int(128) : cmpIgnorables[r.int(cmpIgnorables.length)]);
    default: return cmpFromCharCode(r.int(128));
  }
}
function cmpString(r: Rng, mode: number): string {
  const n = mode === 3 ? r.int(2) : r.int(7);
  let s = "";
  for (let i = 0; i < n; i++) s += cmpUnit(r, mode === 1 ? 1 : r.int(4));
  return s;
}
function cmpSeeded(seed: number): Seeded {
  return {
    name: "compare/ascii",
    seed,
    count: 2400,
    dep: "icu",
    make: (r, i) => {
      const mode = i % 4;
      const a = cmpString(r, mode);
      const b = cmpString(r, mode);
      return () => a.localeCompare(b);
    },
  };
}

export const seeded: Seeded[] = [
  // <seeded fix-number-locale>
  { name: "number/seeded", seed: 20261218, count: 2400, dep: "icu", make: (r, i) => { const v = nlGen(r, i); return () => v.toLocaleString(); } },
  // </seeded fix-number-locale>
  // <seeded fix-date-locale>
  ...seededDateLocale,
  // </seeded fix-date-locale>
  // <seeded fix-compare>
  cmpSeeded(0x40c04e),
  // </seeded fix-compare>
];
