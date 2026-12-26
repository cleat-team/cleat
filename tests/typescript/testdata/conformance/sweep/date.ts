import type { Case, Rng, Seeded } from "./lib";
const P = (s: string) => () => Date.parse(s);
export const core: Case[] = [
  { name: "parse 2024-01-02", run: P("2024-01-02") },
  { name: "parse 2024-01-02T03:04", run: P("2024-01-02T03:04") },
  { name: "parse 2024-01-02T03:04+05:30", run: P("2024-01-02T03:04+05:30") },
  { name: "parse +275760-09-13T00:00:00Z", run: P("+275760-09-13T00:00:00Z") },
  { name: "parse +275760-09-13T00:00:00.001Z", run: P("+275760-09-13T00:00:00.001Z") },
  { name: "parse 2024-01-02T24:00", run: P("2024-01-02T24:00") },
  { name: "parse 2024-01-02T24:00:01", run: P("2024-01-02T24:00:01") },
  { name: "parse 2024/01/02", run: P("2024/01/02") },
  { name: "parse Jan 2 2024", run: P("Jan 2 2024") },
  { name: "parse 2024-1-2", run: P("2024-1-2") },
  { name: "parse 2024-02-30", run: P("2024-02-30") },
  { name: "parse -000000-01-01T00:00:00Z", run: P("-000000-01-01T00:00:00Z") },
  { name: "parse 2024-01-02T03:04:05.123456Z", run: P("2024-01-02T03:04:05.123456Z") },
  { name: "parse Tue, 02 Jan 2024 03:04:05 GMT", run: P("Tue, 02 Jan 2024 03:04:05 GMT") },
  { name: "parse 2 January 2024 10:00 UTC", run: P("2 January 2024 10:00 UTC") },
  { name: "parse 2024-01-02 03:04:05", run: P("2024-01-02 03:04:05") },
  { name: "parse 12/31/1999", run: P("12/31/1999") },
  { name: "parse ''", run: P("") },
  { name: "toISOString at +275760 edge", run: () => new Date(8.64e15).toISOString() },
  { name: "toISOString at -271821 edge", run: () => new Date(-8.64e15).toISOString() },
  { name: "toISOString of Invalid Date throws", run: () => new Date(NaN).toISOString() },
  { name: "toString", run: () => new Date(Date.UTC(2024, 0, 2, 3, 4, 5)).toString() },
  { name: "toUTCString", run: () => new Date(Date.UTC(2024, 0, 2, 3, 4, 5)).toUTCString() },
  { name: "toString of Invalid Date", run: () => new Date(NaN).toString() },
  { name: "toJSON of Invalid Date", run: () => new Date(NaN).toJSON() },
  { name: "toJSON", run: () => new Date(0).toJSON() },
  { name: "toDateString", run: () => new Date(Date.UTC(2024, 0, 2)).toDateString() },
  { name: "toTimeString", run: () => new Date(Date.UTC(2024, 0, 2, 3, 4, 5)).toTimeString() },
  { name: "Date.UTC(99)", run: () => Date.UTC(99) },
  { name: "Date.UTC(2024)", run: () => Date.UTC(2024) },
  { name: "Date.UTC()", run: () => Date.UTC() },
  { name: "Date.UTC(2024,0,1,0,0,0,0.9)", run: () => Date.UTC(2024, 0, 1, 0, 0, 0, 0.9) },
  { name: "new Date(2024, 0, 31).getMonth after setMonth(1)", run: () => { const d = new Date(2024, 0, 31); d.setMonth(1); return d.getTime(); } },
  { name: "new Date(99, 0).getFullYear", run: () => new Date(99, 0).getFullYear() },
  { name: "new Date(8.64e15+1)", run: () => new Date(8.64e15 + 1).getTime() },
  { name: "new Date('2024-01-02').getDay", run: () => new Date("2024-01-02").getDay() },
  { name: "getTimezoneOffset", run: () => new Date(0).getTimezoneOffset() },
  { name: "setHours(NaN) invalidates", run: () => { const d = new Date(0); d.setHours(NaN); return d.getTime(); } },
  { name: "setUTCFullYear(NaN) invalidates", run: () => { const d = new Date(0); d.setUTCFullYear(NaN); return d.getTime(); } },
  { name: "setMonth(Infinity) invalidates", run: () => { const d = new Date(0); d.setMonth(Infinity); return d.getTime(); } },
  { name: "Date(valueOf) of Symbol.toPrimitive default", run: () => (new Date(0) as any)[Symbol.toPrimitive]("default") },
  { name: "Date + 1", run: () => (new Date(0) as any) + 1 },
  { name: "Date - 1", run: () => (new Date(5) as any) - 1 },
  { name: "new Date(2024,0,1,0,0,0,0) ms", run: () => new Date(2024, 0, 1).getTime() },
  { name: "getYear", run: () => (new Date(Date.UTC(2024, 0, 1)) as any).getYear() },
  // fix-date-suffix (the ` (Coordinated Universal Time)` suffix). The first two added here — Date template interpolation and
  // String(Date) — and the later rows on a valid Date (toString of a time value of -0, toString of an input written at +05:00,
  // toString/toTimeString that ignore their arguments, toString of a Date subclass) are rows the block fixes: a valid Date is
  // never a control, because the block changes its string form. The rest are controls inside its broad class (Date#toString,
  // Date#toTimeString and the conversions that go through them, on any receiver) that the block must not change: an Invalid Date
  // by every route, a receiver that is not a Date, the other hints, and the neighbouring conversions (toISOString, toUTCString,
  // toJSON, Date - Date).
  { name: "Date template interpolation", run: () => `${new Date(Date.UTC(2024, 0, 2, 3, 4, 5))}` },
  { name: "String(Date)", run: () => String(new Date(Date.UTC(2024, 0, 2, 3, 4, 5))) },
  { name: "toTimeString of Invalid Date", run: () => new Date(NaN).toTimeString() },
  { name: "Date + 1 of Invalid Date", run: () => (new Date(NaN) as any) + 1 },
  { name: "Date template interpolation of Invalid Date", run: () => `${new Date(NaN)}` },
  { name: "Symbol.toPrimitive default of Invalid Date", run: () => (new Date(NaN) as any)[Symbol.toPrimitive]("default") },
  { name: "toString of a time value of -0", run: () => new Date(-0).toString() },
  { name: "toString of an input written at +05:00", run: () => new Date("2020-01-01T00:00:00+05:00").toString() },
  { name: "toString ignores its arguments", run: () => (new Date(0) as any).toString(1, "x", {}) },
  { name: "toTimeString ignores its arguments", run: () => (new Date(0) as any).toTimeString(1, "x", {}) },
  { name: "toString of a Date subclass", run: () => { class D extends Date {} return new D(0).toString(); } },
  { name: "toString called on a non-Date throws", run: () => Date.prototype.toString.call({}) },
  { name: "toTimeString called on a non-Date throws", run: () => Date.prototype.toTimeString.call({}) },
  { name: "Symbol.toPrimitive number", run: () => (new Date(7) as any)[Symbol.toPrimitive]("number") },
  { name: "Symbol.toPrimitive string", run: () => (new Date(0) as any)[Symbol.toPrimitive]("string") },
  { name: "Symbol.toPrimitive bad hint throws", run: () => (new Date(0) as any)[Symbol.toPrimitive]("x") },
  { name: "Symbol.toPrimitive on a plain object", run: () => (Date.prototype as any)[Symbol.toPrimitive].call({ toString() { return "o"; } }, "default") },
  { name: "Date - Date", run: () => (new Date(9) as any) - (new Date(4) as any) },
  { name: "toISOString of the epoch", run: () => new Date(0).toISOString() },
];
export const more: Case[] = [];

// The seeded family of fix-date-suffix (plan rule P4): 2,400 generated time values over the whole range a Date can hold, each
// pushed through one of the six routes to the string form. Every member must equal Node, so the family is the evidence for the
// block's equivalence argument (its P3), not an addition to it.
const dateRoutes: Array<(d: Date) => unknown> = [
  (d) => d.toString(),
  (d) => d.toTimeString(),
  (d) => (d as any) + 1,
  (d) => (d as any)[Symbol.toPrimitive]("default"),
  (d) => `${d}`,
  (d) => String(d),
];
const MAX_T = 8.64e15;
// One time value per member, by kind (i mod 8), so every kind is well represented whatever the route.
const mathTrunc = Math.trunc;
function genTime(r: Rng, i: number): number {
  switch (i % 8) {
    case 0: return mathTrunc((r.u32() / 4294967296 * 2 - 1) * MAX_T); // anywhere in the valid range
    case 1: return mathTrunc((r.u32() / 4294967296 * 2 - 1) * 3.2e12); // within about a century of 1970
    case 2: return 1704164645000 + r.int(172800000) - 86400000; // 2024-01-02, +/- a day, whole milliseconds
    case 3: { const e = r.int(60) - 20; return r.int(2) ? MAX_T - e : -MAX_T + e; } // the edges, and (e < 0) just past them: Invalid Date
    case 4: return Date.UTC(r.int(551581) - 271821, r.int(12), 1 + r.int(31), r.int(24), r.int(60), r.int(60), r.int(1000)); // any year, month overflow included
    case 5: return r.f64bits(); // any double: NaN, infinities, huge values (Invalid Date), fractions (truncated)
    case 6: return Date.UTC(r.int(1100) - 100, r.int(12), 1 + r.int(28), r.int(24), r.int(60), r.int(60), r.int(1000)); // years -100..999 (the padding)
    default: { const v = r.int(8); return v < 2 ? NaN : v < 4 ? 0 : v < 6 ? -1 : 86399999; } // Invalid Date, the epoch, one ms before it, the last ms of a day
  }
}
export const seeded: Seeded[] = [
  { name: "suffix", seed: 0x5eed0d1, count: 2400, make: (r, i) => { const t = genTime(r, i); const route = dateRoutes[r.int(dateRoutes.length)]; return () => route(new Date(t)); } },
];
