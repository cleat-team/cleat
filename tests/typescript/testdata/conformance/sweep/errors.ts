import type { Case } from "./lib";

// The errors area of the differential sweep (cleat#4184): the SHAPE of every method a prelude block may patch, compared with Node. A
// block replaces a method with a Proxy or a wrapper, and a workflow can see that through `name`, `length`, the descriptor flags,
// and (for the global `RegExp`) `prototype`, `instanceof` and `Symbol.species`. This is a fixed superset of the patched methods, so
// a method no block patches trivially agrees, and the area is `core` (not `more`) so it can never be cut.
//
// `RegExp.prototype.constructor === RegExp` is deliberately NOT compared: it turns false the moment `loud-regex` replaces the global
// with a Proxy, and Node would say true. That one difference is a consequence of the loud-regex design, recorded where the block
// ships, and is not something a shape case should pin.

const gopd = Object.getOwnPropertyDescriptor;

function shape(owner: any, key: PropertyKey): unknown {
  const d = gopd(owner, key);
  if (!d) return "absent";
  const f = d.value;
  return [d.writable, d.enumerable, d.configurable, typeof f, f.name, f.length];
}

export const core: Case[] = [
  { name: "Number.prototype.toLocaleString shape", run: () => shape(Number.prototype, "toLocaleString") },
  { name: "Date.prototype.toString shape", run: () => shape(Date.prototype, "toString") },
  { name: "Date.prototype.toTimeString shape", run: () => shape(Date.prototype, "toTimeString") },
  { name: "Date.prototype.toLocaleString shape", run: () => shape(Date.prototype, "toLocaleString") },
  { name: "Date.prototype.toLocaleDateString shape", run: () => shape(Date.prototype, "toLocaleDateString") },
  { name: "Date.prototype.toLocaleTimeString shape", run: () => shape(Date.prototype, "toLocaleTimeString") },
  { name: "Date.prototype[Symbol.toPrimitive] shape", run: () => shape(Date.prototype, Symbol.toPrimitive) },
  { name: "String.prototype.localeCompare shape", run: () => shape(String.prototype, "localeCompare") },
  { name: "String.prototype.toLocaleUpperCase shape", run: () => shape(String.prototype, "toLocaleUpperCase") },
  { name: "String.prototype.toLocaleLowerCase shape", run: () => shape(String.prototype, "toLocaleLowerCase") },
  { name: "RegExp name and length", run: () => [RegExp.name, RegExp.length, typeof RegExp] },
  { name: "RegExp.prototype descriptor", run: () => { const d = gopd(RegExp, "prototype")!; return [d.writable, d.enumerable, d.configurable, typeof d.value]; } },
  { name: "regex literal instanceof RegExp", run: () => [/x/ instanceof RegExp, new RegExp("x") instanceof RegExp, /x/.constructor === RegExp] },
  { name: "RegExp[Symbol.species]", run: () => [(RegExp as any)[Symbol.species] === RegExp, typeof gopd(RegExp, Symbol.species)!.get] },
];
