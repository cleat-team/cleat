// The built-ins prelude (cleat#4184): corrections and loud refusals for the places where QuickJS answers a built-in differently from
// Node. build.sh imports this file FIRST in every guest build, so it runs before the SDK and before any workflow code, and it
// has no imports and no exports.
//
// RULES THAT HOLD FOR EVERY BLOCK (the plan's G1-G9 and P1-P5; the harness is tests/typescript/typescript_sweep_test.go):
//  * G8, no lookup after initialisation. Everything a block calls per call is captured below, at load. Call-time code uses
//    operators, `typeof`, `===`, `!==`, a primitive string's own `length`, and the captured functions. `args[i]` is read only for
//    `i < args.length`, because an absent index walks to Array.prototype, where a workflow can plant a getter.
//  * P1, the original first. A block calls the original ONCE, with the original receiver and arguments; a throw propagates
//    unchanged; the block then decides from the result and the arguments.
//  * A block is `if (on("fix-<name>")) { ... }` (a fix, possibly with the owner-decision loud throws on the same methods) or
//    `if (on("loud-<name>")) { ... }` (a pure throw wrapper). Each has a `// tamper set:` line, a sweepFixes or sweepWrappers entry,
//    a sweepGuestPresence entry per patched method, and a `prelude/tamper/<block>` case in sweep/prelude.ts.
//  * One block patches one method, once. A second block on a method already listed is a design change, not an edit.
//
// CLEAT_TS_BUILTINS_OFF=<block>[,<block>...] (a build.sh switch, empty in a shipped build) compiles the named blocks out, so a
// control build is the same module without them.

declare const CLEAT_TS_BUILTINS_OFF: string | undefined;

// ---- captured intrinsics (G8): read once, here, before any workflow code has run ----------------------------------------------
const apply = Reflect.apply;
const construct = Reflect.construct;
const getOwnPropertyDescriptor = Object.getOwnPropertyDescriptor; // load time only
const defineProperty = Object.defineProperty; // load time only
const ProxyCtor = Proxy; // load time only

const on = (n: string) => typeof CLEAT_TS_BUILTINS_OFF === "undefined" || !CLEAT_TS_BUILTINS_OFF.split(",").includes(n);

type Impl = (orig: Function, self: unknown, args: unknown[]) => unknown;

// install replaces obj[key] with a Proxy of the original whose `apply` trap runs impl. A Proxy, not a wrapper function, so `name`,
// `length`, the descriptor flags and `[native code]` stay what they were. The handler has a null prototype, so the engine's lookup
// of its trap can only find the own property (an unused trap such as `get` is absent and forwards to the target), and the
// descriptor is built field by field with a null prototype. It runs once at load over built-in prototypes, never over a user object.
function install(obj: object, key: PropertyKey, impl: Impl): void {
  const d = getOwnPropertyDescriptor(obj, key)!;
  const orig = d.value as Function;
  const handler = { __proto__: null, apply: (target: Function, self: unknown, args: unknown[]) => impl(target, self, args) };
  defineProperty(obj, key, { __proto__: null, value: new ProxyCtor(orig, handler), writable: d.writable, enumerable: d.enumerable, configurable: d.configurable });
}

// ConstructImpl gets the ORIGINAL constructor, the argument list, and the new.target of a `new` call (undefined for a plain call).
type ConstructImpl = (orig: Function, args: unknown[], newTarget: Function | undefined) => unknown;

// callOrig is what a ConstructImpl returns to run the original unchanged: [[Construct]] with the same new.target for `new`, [[Call]]
// otherwise. The original runs once (P1).
function callOrig(orig: Function, args: unknown[], newTarget: Function | undefined): unknown {
  return newTarget === undefined ? apply(orig, undefined, args) : construct(orig, args, newTarget);
}

// installConstruct replaces the global binding `globalName` with a Proxy that has BOTH an `apply` and a `construct` trap: an
// apply-only Proxy forwards [[Construct]] to its target, so `new X(...)` would never reach the block. The prototype's `constructor`
// is reset to the replacement, so `X.prototype.constructor === X` and `(instance).constructor === X` hold; `prototype`, `name`,
// `length`, `Symbol.species` and `instanceof` are forwarded to the original and answer as Node does.
//
// WHAT IT CANNOT REACH (measured in the guest, 2026-12-17, with a logging impl): a plain regular expression LITERAL (`/x/`,
// `/x/g`) is built by the engine's own bytecode with no call to the global binding, so a block installed here never sees one; that
// is the plan's V exception. A `v`-flag literal IS seen, because esbuild's es2020 target lowers it to `new RegExp("...", "v")` in
// the bundle (`echo '/[\p{L}--[a-z]]/v' | esbuild --target=es2020`), and so is a construction through `Symbol.species` (split).
function installConstruct(globalName: string, impl: ConstructImpl): void {
  const g = globalThis as any;
  const d = getOwnPropertyDescriptor(g, globalName)!;
  const orig = d.value as Function;
  const handler = {
    __proto__: null,
    apply: (target: Function, _self: unknown, args: unknown[]) => impl(target, args, undefined),
    construct: (target: Function, args: unknown[], newTarget: Function) => impl(target, args, newTarget) as object,
  };
  const replacement = new ProxyCtor(orig, handler);
  defineProperty(g, globalName, { __proto__: null, value: replacement, writable: d.writable, enumerable: d.enumerable, configurable: d.configurable });
  const p = getOwnPropertyDescriptor(orig, "prototype")!.value as object;
  const c = getOwnPropertyDescriptor(p, "constructor")!;
  defineProperty(p, "constructor", { __proto__: null, value: replacement, writable: c.writable, enumerable: c.enumerable, configurable: c.configurable });
}

// ==== fix-date-suffix ====
// cleat#4184. Rows: date/toString, date/toTimeString, date/Date(valueOf) of Symbol.toPrimitive default, date/Date + 1, and the
// template interpolation of a Date. Disposition: F-post (the owner decision of 2026-12-17: ship the default-shape fixes).
//
// What differed. QuickJS prints `Tue Jan 02 2024 03:04:05 GMT+0000`; Node prints the same text followed by ` (Coordinated Universal
// Time)`. The guest's zone is UTC, so the long zone name Node adds is always that string.
//
// Predicate (P2). On the ORIGINAL's result `r`: `typeof r === "string" && r !== "Invalid Date"`. Arguments and receiver are not
// read (both methods ignore their arguments), so the predicate has no argument shape to match. An Invalid Date, which Node also
// prints as `Invalid Date` with no suffix, and a throw (a receiver that is not a Date) are returned/propagated untouched.
//
// Equivalence (P3). QuickJS's get_date_string builds `<weekday> <month> <day> <year> <HH:MM:SS> GMT+0000` for toString and the
// time part alone for toTimeString, from the same fields V8 uses, in a zone with a fixed +0000 offset; V8 appends ` (` + the zone's
// long name + `)` and under TZ=UTC that name is `Coordinated Universal Time` for every instant (no daylight rule, no historical
// offset). So Node's output is `r` + the suffix for every valid Date: measured for years -271821, -1199, -1, 0, 1970, 10000 and
// 275760 and by the date/suffix seeded family (2,000+ members over the whole range of time values, every method below).
//
// Date + 1, template interpolation, String(date) and Symbol.toPrimitive("default") need no code of their own: QuickJS's
// Date.prototype[Symbol.toPrimitive] resolves the `string` and `default` hints through the `toString` PROPERTY, which is the patched
// one. The toPrimitive patch below is a pass-through that exists so the method is installed and reported like the others (a second
// suffix there would double it). Broad class: Date#toString and Date#toTimeString on any receiver, valid or invalid.
// tamper set: String.prototype.concat, String.prototype.slice, Object.is
if (on("fix-date-suffix")) {
  const SUFFIX = " (Coordinated Universal Time)";
  const suffixed: Impl = (orig, self, args) => {
    const r = apply(orig, self, args);
    return typeof r === "string" && r !== "Invalid Date" ? r + SUFFIX : r;
  };
  install(Date.prototype, "toString", suffixed);
  install(Date.prototype, "toTimeString", suffixed);
  install(Date.prototype, Symbol.toPrimitive, (orig, self, args) => apply(orig, self, args));
}

// ==== fix-number-locale ====
// cleat#4184. Rows: the intl/number/... cases of the differential sweep (Number#toLocaleString's default shapes, and the
// owner-decision loud rows for the shapes QuickJS cannot honour). Disposition: F-post — the owner decision of 2026-12-17 ships
// the default-shape fixes — with the owner-decision throws on the same method, so Kind is post+throw and one Proxy serves both.
//
// What differed. QuickJS's Number.prototype.toLocaleString is js_number_toString with magic 1 (quickjs.c:45626), so it reads no
// argument and prints ToString(value): 1234.5 is "1234.5" where Node (en-US) prints "1,234.5", Infinity is "Infinity" where Node
// prints "∞", and every other locale and every option object is silently ignored.
//
// Predicate (P2). On the ORIGINAL's result r: typeof self === "number" && typeof r === "string", and no argument shape the guard
// throws on. The argument half needs no second test here: the guard throws on exactly the shapes that would falsify it, so
// reaching the post means both hold. Anything else returns r unchanged (G3).
//
// Equivalence (P3). Intl.NumberFormat("en-US")'s default rounds the SHORTEST round-trip digits of the double — which is what r
// already holds — not the exact binary value: measured 1.0005 -> "1.001" and 1.0015 -> "1.002", whose binary values both sit
// below the tie. So: expand any exponent form, half-expand at 3 fraction digits, strip trailing fraction zeros, group the integer
// part in threes, map the specials to "∞"/"-∞"/"NaN", and keep a sign that rounding to zero would otherwise lose (-0.0004 ->
// "-0"). The evidence is the seeded family intl/number/seeded: 2,400 members — raw bit patterns (NaN, ±Infinity, subnormals
// included), int/10^k, half ties at every fraction position, the boundary magnitudes, 17-digit integers, 1e20..1e300 — every
// member equal to Node. The family is the shipped proof (re-derive its count with `grep -c` over the emitted
// `intl/number/seeded#` lines); before writing this block the same model was checked in Node against the same kinds plus
// random bit patterns, and disagreed on none.
//
// Broad class: Number#toLocaleString on any receiver and any arguments. The owner-decision throws (option objects, locale arrays,
// any string locale other than 'en-US') are RangeErrors that name the shape and the receiver's own text, thrown after the
// original has run once (P1). G4 holds on every path: no argument is read beyond typeof and ===, and no object is entered.
//
// Until this block the guest's Number#toLocaleString ignored its locale and options entirely and printed ToString(value).
// tamper set: String.prototype.slice, String.prototype.indexOf, String.prototype.charCodeAt, String.prototype.concat, String.fromCharCode, RangeError
if (on("fix-number-locale")) {
  const RangeErrorCtor = RangeError;
  const strSlice = String.prototype.slice;
  const strIndexOf = String.prototype.indexOf;
  const strCharCodeAt = String.prototype.charCodeAt;
  const strConcat = String.prototype.concat;
  const fromCharCode = String.fromCharCode;
  const zeros = (n: number): string => { let z = ""; for (let i = 0; i < n; i++) z = z + "0"; return z; };
  const fmt = (r: string, self: number): string => {
    if (r === "NaN") return "NaN";
    if (r === "Infinity") return "∞";
    if (r === "-Infinity") return "-∞";
    let s = r;
    let neg = false;
    if (s[0] === "-") { neg = true; s = apply(strSlice, s, [1]) as string; }
    else if (r === "0" && 1 / self === -Infinity) neg = true;
    let digits: string;
    let pos: number;
    const ei = apply(strIndexOf, s, ["e"]) as number;
    if (ei >= 0) {
      const mant = apply(strSlice, s, [0, ei]) as string;
      const exp = +(apply(strSlice, s, [ei + 1]) as string);
      const dot = apply(strIndexOf, mant, ["."]) as number;
      const fracLen = dot < 0 ? 0 : mant.length - dot - 1;
      digits = dot < 0 ? mant : (apply(strSlice, mant, [0, dot]) as string) + (apply(strSlice, mant, [dot + 1]) as string);
      pos = digits.length + exp - fracLen;
    } else {
      const dot = apply(strIndexOf, s, ["."]) as number;
      digits = dot < 0 ? s : (apply(strSlice, s, [0, dot]) as string) + (apply(strSlice, s, [dot + 1]) as string);
      pos = dot < 0 ? digits.length : dot;
    }
    let ip: string;
    let fp: string;
    if (pos <= 0) { ip = "0"; fp = zeros(-pos) + digits; }
    else if (pos >= digits.length) { ip = digits + zeros(pos - digits.length); fp = ""; }
    else { ip = apply(strSlice, digits, [0, pos]) as string; fp = apply(strSlice, digits, [pos]) as string; }
    if (fp.length > 3) {
      if ((apply(strCharCodeAt, fp, [3]) as number) >= 53) { // '5': half-expand
        const combined = ip + (apply(strSlice, fp, [0, 3]) as string);
        let carried = "";
        let carry = 1;
        for (let i = combined.length - 1; i >= 0; i--) {
          const d = (apply(strCharCodeAt, combined, [i]) as number) - 48 + carry;
          carry = d >= 10 ? 1 : 0;
          carried = (apply(fromCharCode, undefined, [48 + (d % 10)]) as string) + carried;
        }
        if (carry === 1) carried = "1" + carried;
        const cut = carried.length - 3;
        ip = apply(strSlice, carried, [0, cut]) as string;
        fp = apply(strSlice, carried, [cut]) as string;
      } else {
        fp = apply(strSlice, fp, [0, 3]) as string;
      }
    }
    while (fp.length > 0 && (apply(strCharCodeAt, fp, [fp.length - 1]) as number) === 48) {
      fp = apply(strSlice, fp, [0, fp.length - 1]) as string;
    }
    let grouped = "";
    const lead = ip.length % 3 === 0 ? 3 : ip.length % 3;
    for (let i = 0; i < ip.length; i++) {
      if (i > 0 && (i - lead) % 3 === 0) grouped = apply(strConcat, grouped, [","]) as string;
      grouped = apply(strConcat, grouped, [apply(strSlice, ip, [i, i + 1])]) as string;
    }
    return (neg ? "-" : "") + grouped + (fp.length > 0 ? "." + fp : "");
  };
  const impl: Impl = (orig, self, args) => {
    const r = apply(orig, self, args);
    let shape = "";
    if (args.length > 0) {
      const a0 = args[0];
      const t0 = typeof a0;
      if (t0 === "string") { if (a0 !== "en-US") shape = "locale " + (a0 as string); }
      else if (a0 === null) shape = "null locale";
      else if (t0 === "object" || t0 === "function") shape = "locale argument";
    }
    if (shape === "" && args.length > 1) {
      const a1 = args[1];
      shape = a1 === null ? "null options" : typeof a1 === "object" || typeof a1 === "function" ? "options argument" : "";
    }
    if (shape !== "") {
      throw new RangeErrorCtor("cleat: Number.prototype.toLocaleString: " + shape + " on " + r +
        " is not supported; only the default locale (none, undefined or 'en-US') and no options are supported");
    }
    if (typeof self !== "number" || typeof r !== "string") return r;
    return fmt(r as string, self);
  };
  install(Number.prototype, "toLocaleString", impl);
}

// ==== fix-date-locale ====
// (reserved: cleat-4184-ts-disp-date-locale)

// ==== fix-compare ====
// (reserved: cleat-4184-ts-disp-compare-regex)

// ==== loud-regex ====
// (reserved: cleat-4184-ts-disp-compare-regex)
