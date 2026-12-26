// The case runner for the differential sweep (cleat#4184). The SAME source runs in the guest (built by
// packages/cleat-ts/build.sh) and in Node (bundled by esbuild); typescript_sweep_test.go compares the lines each prints.
// Every intrinsic this file calls is captured at load, so a case that tampers with a global cannot change the harness.
declare function __cleat_result(json: string): void;

export type Case = {
  name: string;
  run: () => unknown;
  needs?: string; // a global path, e.g. "Set.prototype.union": Node prints n/a when it lacks it; the guest always runs the case
  dep?: "icu" | "ucd"; // the outcome depends on ICU locale data or Unicode tables
};

const jsonStringify = JSON.stringify;
const getOwnPropertyDescriptor = Object.getOwnPropertyDescriptor;
const ownKeys = Reflect.ownKeys;
const objectIs = Object.is;
const getPrototypeOf = Object.getPrototypeOf;
const isArray = Array.isArray;
const toStr = String;
const numberToString = Number.prototype.toString;
const bigintToString = BigInt.prototype.toString;
const dateGetTime = Date.prototype.getTime;
const regexpSourceGet = getOwnPropertyDescriptor(RegExp.prototype, "source")!.get!;
const regexpFlagsGet = getOwnPropertyDescriptor(RegExp.prototype, "flags")!.get!;
const apply = Reflect.apply;
const u8 = Uint8Array;
// %TypedArray%.prototype[Symbol.toStringTag] is an ACCESSOR on the shared prototype, not an own data property of each concrete
// prototype: reading it as data gives every typed array the same label. The getter returns undefined for a non-typed-array.
const typedArrayTagGet = getOwnPropertyDescriptor(getPrototypeOf(Uint8Array.prototype), Symbol.toStringTag)?.get;
const DV = DataView;
const hexDigits = "0123456789abcdef";

function dataProp(o: object, k: PropertyKey): unknown {
  const d = getOwnPropertyDescriptor(o, k);
  return d && "value" in d ? d.value : undefined;
}

// kind(e): "<ctor>/<name>", read as data properties through descriptors; no user code runs.
function kind(e: unknown): string {
  if (e === null || (typeof e !== "object" && typeof e !== "function")) return "primitive/" + typeof e;
  let p: any = e;
  let name = "";
  let ctor = "";
  for (let i = 0; p && i < 8; i++) {
    if (!name) { const n = dataProp(p, "name"); if (typeof n === "string") name = n; }
    if (!ctor) { const c = dataProp(p, "constructor"); if (typeof c === "function") { const cn = dataProp(c, "name"); if (typeof cn === "string") ctor = cn; } }
    p = getPrototypeOf(p);
  }
  return (ctor || "?") + "/" + (name || "?");
}

function hex(bytes: Uint8Array): string {
  let s = "";
  for (let i = 0; i < bytes.length; i++) s += hexDigits[bytes[i] >> 4] + hexDigits[bytes[i] & 15];
  return s;
}

export function show(v: unknown, seen: unknown[] = []): string {
  switch (typeof v) {
    case "undefined": return "undefined";
    case "boolean": return v ? "true" : "false";
    case "number": return objectIs(v, -0) ? "-0" : v !== v ? "NaN" : v === Infinity ? "Infinity" : v === -Infinity ? "-Infinity" : apply(numberToString, v, []);
    case "bigint": return apply(bigintToString, v, []) + "n";
    case "string": return jsonStringify(v);
    case "symbol": return "symbol";
    case "function": return "fn:" + toStr(dataProp(v, "name")) + "/" + toStr(dataProp(v, "length"));
  }
  if (v === null) return "null";
  const o = v as any;
  for (let i = 0; i < seen.length; i++) if (seen[i] === o) return "<cycle>";
  const next = seen.concat([o]);
  if (isArray(o)) {
    let s = "[";
    const len = dataProp(o, "length") as number;
    for (let i = 0; i < len; i++) {
      const d = getOwnPropertyDescriptor(o, i);
      if (i) s += ",";
      s += d ? ("value" in d ? show(d.value, next) : "<get>") : "<hole>";
    }
    return s + "]";
  }
  if (o instanceof Date) return "Date(" + show(apply(dateGetTime, o, [])) + ")";
  if (o instanceof RegExp) return "/" + apply(regexpSourceGet, o, []) + "/" + apply(regexpFlagsGet, o, []) + "@" + show(dataProp(o, "lastIndex"));
  if (o instanceof Error) return "Error:" + kind(o);
  if (o instanceof ArrayBuffer) return "ArrayBuffer:" + hex(new u8(o));
  if (ArrayBuffer.isView(o)) {
    // The tag names the view type, so equal bytes under different types (Int8Array vs Uint8Array vs DataView) do not agree.
    const tag = o instanceof DV ? "DataView" : typedArrayTagGet ? apply(typedArrayTagGet, o, []) : kind(o);
    return toStr(tag) + ":" + hex(new u8(o.buffer, o.byteOffset, o.byteLength));
  }
  if (o instanceof Map) { let s = "Map{"; let f = true; o.forEach((val: unknown, key: unknown) => { s += (f ? "" : ",") + show(key, next) + "=>" + show(val, next); f = false; }); return s + "}"; }
  if (o instanceof Set) { let s = "Set{"; let f = true; o.forEach((val: unknown) => { s += (f ? "" : ",") + show(val, next); f = false; }); return s + "}"; }
  const keys = ownKeys(o);
  let s = "{";
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    const d = getOwnPropertyDescriptor(o, k)!;
    const kn = typeof k === "symbol" ? "@@sym" : jsonStringify(k);
    if (i) s += ",";
    s += kn + ":" + ("value" in d ? show(d.value, next) : d.get && d.set ? "<get/set>" : d.get ? "<get>" : "<set>");
  }
  return s + "}";
}

function resolvePath(path: string): boolean {
  let cur: any = globalThis;
  const parts = path.split(".");
  for (let i = 0; i < parts.length; i++) {
    if (cur === null || cur === undefined) return false;
    try { cur = cur[parts[i]]; } catch { return false; }
    if (cur === undefined) return false;
  }
  return true;
}

export function runCases(area: string, cases: Case[]): string[] {
  const oracle = (globalThis as any).__cleat_sweep_oracle === true;
  const out: string[] = [];
  for (const c of cases) {
    // The Go side splits "<label> => <outcome>" at the first " => ", so a label may not contain one.
    if (c.name.indexOf(" => ") >= 0) throw new Error("case name contains ' => ': " + c.name);
    const label = area + "/" + c.name + (c.needs ? " [needs " + c.needs + "]" : "") + (c.dep ? " {" + c.dep + "}" : "");
    let outcome: string;
    if (oracle && c.needs && !resolvePath(c.needs)) {
      outcome = "n/a";
    } else {
      let r: unknown;
      let threw = false;
      try { r = c.run(); } catch (e) { threw = true; try { outcome = "throws:" + kind(e); } catch { outcome = "throws:?"; } }
      if (!threw) {
        try { outcome = "v:" + show(r); } catch { outcome = "render-error:" + c.name; }
      }
    }
    out.push(label + " => " + outcome!);
  }
  return out;
}

// ---- seeded families (plan rule P4) -----------------------------------------------------------------------------------------
//
// A block that computes a replacement value (an F-post block) rests on a generated family: at least 2,000 inputs drawn over the
// whole class its predicate accepts, each its own line `<area>/<name>#<nnnn>`, all of which must agree with Node. The inputs come
// from a linear congruential generator in integer `Math.imul` arithmetic and doubles assembled through a DataView from generated
// bits, never from parsing a decimal string, so they are bit-identical in the guest and in Node. The generator is seeded per family
// and the inputs are made eagerly, in index order, before any member runs: a member that throws cannot move the next one.
const imul = Math.imul;
const mathFloor = Math.floor;

export type Rng = {
  u32(): number; // a uniform unsigned 32-bit integer
  int(n: number): number; // a uniform integer in [0, n), for 0 < n <= 2**31
  pick<T>(xs: readonly T[]): T;
  f64bits(): number; // a double assembled from two u32 halves: any bit pattern, including NaN, infinities and subnormals
};

export function rng(seed: number): Rng {
  let s = seed >>> 0;
  // Numerical Recipes' LCG; the HIGH bits are used, since the low bits of a power-of-two-modulus LCG have short periods.
  const u32 = (): number => { s = (imul(s, 1664525) + 1013904223) >>> 0; return s; };
  const dv = new DV(new ArrayBuffer(8));
  return {
    u32,
    int: (n: number) => mathFloor((u32() / 4294967296) * n),
    pick: <T>(xs: readonly T[]): T => xs[mathFloor((u32() / 4294967296) * xs.length)],
    f64bits: () => { dv.setUint32(0, u32()); dv.setUint32(4, u32()); return dv.getFloat64(0); },
  };
}

// A family: `count` members named `<name>#<nnnn>`, member i built by make(rng, i) into the function that runs it.
export type Seeded = { name: string; seed: number; count: number; make: (r: Rng, i: number) => () => unknown; dep?: Case["dep"] };

function pad4(i: number): string {
  return (i < 10 ? "000" : i < 100 ? "00" : i < 1000 ? "0" : "") + toStr(i);
}

export function runSeeded(area: string, families: Seeded[]): string[] {
  const out: string[] = [];
  for (const f of families) {
    if (f.count < 1 || f.count > 10000) throw new Error("seeded family " + f.name + ": count must be 1..10000 (the label has four digits)");
    const r = rng(f.seed);
    const cases: Case[] = [];
    for (let i = 0; i < f.count; i++) cases.push({ name: f.name + "#" + pad4(i), run: f.make(r, i), dep: f.dep });
    const lines = runCases(area, cases);
    for (let i = 0; i < lines.length; i++) out.push(lines[i]);
  }
  return out;
}

export function emit(lines: string[]): void {
  __cleat_result(jsonStringify(lines));
}
