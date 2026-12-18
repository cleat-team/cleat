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
// (reserved: cleat-4184-ts-disp-number)

// ==== fix-date-locale ====
// (reserved: cleat-4184-ts-disp-date-locale)

// ==== fix-compare ====
// (reserved: cleat-4184-ts-disp-compare-regex)

// ==== loud-regex ====
// (reserved: cleat-4184-ts-disp-compare-regex)
