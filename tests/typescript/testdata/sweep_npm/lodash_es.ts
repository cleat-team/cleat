import { runCases, emit, type Case } from "../conformance/sweep/lib";
import { cloneDeep, isEqual, sortBy, camelCase, deburr, toNumber, get, merge, uniqBy, groupBy, chunk, snakeCase, kebabCase, pick, omit, orderBy, padStart, truncate } from "lodash-es";
const cases: Case[] = [
  { name: "cloneDeep Date/Map/typed array", run: () => { const c: any = cloneDeep({ d: new Date(5), m: new Map([[1, { a: 1 }]]), t: Uint8Array.of(1, 2) }); return [c.d instanceof Date, c.d.getTime(), c.m.get(1), c.t]; } },
  { name: "isEqual NaN and -0", run: () => [isEqual(NaN, NaN), isEqual(-0, 0), isEqual([1, { a: 2 }], [1, { a: 2 }])] },
  { name: "sortBy stability", run: () => sortBy([{ a: 2, i: 0 }, { a: 1, i: 1 }, { a: 2, i: 2 }, { a: 1, i: 3 }], "a").map(x => x.i) },
  { name: "camelCase deburr non-ASCII", run: () => [camelCase("Foo Bar–baz_ünï"), deburr("déjà vu ñ ß æ"), snakeCase("fooBar Ünï"), kebabCase("Foo Bar")], dep: "ucd" },
  { name: "toNumber with spaces and hex", run: () => [toNumber(" 0x1A "), toNumber("0b11"), toNumber(" 12 "), toNumber("1_0"), toNumber(Symbol.iterator as any)] },
  { name: "get with path string", run: () => get({ a: [{ b: { c: 3 } }] }, "a[0].b.c") },
  { name: "merge and pick/omit", run: () => [merge({ a: { b: 1 } }, { a: { c: 2 } }), pick({ a: 1, b: 2 }, ["a"]), omit({ a: 1, b: 2 }, ["a"])] },
  { name: "uniqBy/groupBy/chunk", run: () => [uniqBy([1.1, 1.9, 2.1], Math.floor), groupBy([6.1, 4.2, 6.3], Math.floor), chunk([1, 2, 3, 4, 5], 2)] },
  { name: "orderBy desc", run: () => orderBy([{ a: "b" }, { a: "a" }, { a: "c" }], ["a"], ["desc"]) },
  { name: "padStart/truncate", run: () => [padStart("5", 3, "0"), truncate("hello world", { length: 8 })] },
];
export function sweepNpm(): void { emit(runCases("lodash_es", cases)); }
