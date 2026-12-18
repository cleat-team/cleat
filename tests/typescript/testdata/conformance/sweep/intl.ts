import type { Case, Seeded } from "./lib";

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
  // </region fix-number-locale>
  // <region fix-date-locale>
  // </region fix-date-locale>
  // <region fix-compare>
  // </region fix-compare>
];
export const more: Case[] = [];

// The seeded families of those blocks (plan rule P4), in the same delimited form.
export const seeded: Seeded[] = [
  // <seeded fix-number-locale>
  // </seeded fix-number-locale>
  // <seeded fix-date-locale>
  // </seeded fix-date-locale>
  // <seeded fix-compare>
  // </seeded fix-compare>
];
