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
// cleat#4184. Rows: the intl/date default-shape rows of the TypeScript sweep for Date#toLocaleString, Date#toLocaleDateString and
// Date#toLocaleTimeString, and the owner-decision (2026-12-17) loud rows on the same three methods. Kind post+throw: one Proxy per
// method, a default-shape fix and the loud refusals, never two blocks on one method.
//
// What differed. QuickJS printed the en-US default shape zero-padded — `01/02/2024, 03:04:05 AM` where Node prints
// `1/2/2024, 3:04:05 AM` — because QuickJS formats the fields with `%02d` and the year with `%0*d` (width 4). Measured in the guest
// 2026-12-18: the AM/PM separator is an ASCII space (0x20), hour 0 prints `12`, and the three shapes are `MM/DD/<year>`,
// `hh:mm:ss AM|PM` and the first followed by `", "` and the second. Node 24.24.0 and 26.4.0 print the same bytes (measured); a year
// of 1..9999 is unpadded, an Invalid Date prints `Invalid Date`, and a year of 10000 or more is printed in full, all of which the
// rewrite below reproduces from the guest's padded field.
//
// Predicate (P2). On the ORIGINAL's result `r`, once: `typeof r === "string" && r !== "Invalid Date"`, the per-kind shape check in
// the rewrite (separators, digit positions, the two AM/PM letters), and a year field of decimal digits whose value is at least 1.
// The year test is what excludes the two fields the guest prints in a form Node never does: a negative year (`-0001`) and year
// zero (`0000`), which Node folds by era. Those become a loud RangeError rather than a silent difference. An Invalid Date, a
// non-Date receiver (whose TypeError propagates from P1) and a non-string result are returned untouched.
//
// Equivalence (P3). For every instant, QuickJS and V8 agree on the field VALUES (the same UTC fields, the same 12-hour clock and
// AM/PM) and differ only in leading zeros, so removing the leading zero of the month, day, hour and year turns the guest's string
// into Node's. Measured for years 1, 24, 99, 100, 999, 1000, 2024, 9999, 10000 and 275760 in both runtimes, and by the three
// seeded families (one per method, 2,100 instants each over years 1..9999 and the boundary kinds), which agree in full.
//
// The owner decision also makes the non-default shapes LOUD. Measured 2026-12-18: the guest ignored every argument and printed its
// default, while Node honours them, so each refusal changes a call the guest answered by silently ignoring the caller's intent.
// The guard reads only `args[0]` and `args[1]` (Node ignores further arguments, measured) and only when they are present (G8), and
// classifies by `typeof`: a non-null object or a function (an options object, a locale array) or a string other than `en-US` is
// refused with a RangeError whose message starts `cleat: <method>: ` and names the sweep rows for that shape. A primitive
// argument (`undefined`, a number, a boolean) falls through to the rewrite: Node ignores those too and the rows agree.
// `null` is the one shape left uncased: Node throws TypeError and the guest ignores it, and no row pins it (stated in the PR body).
//
// Broad class: Date#toLocaleString, Date#toLocaleDateString and Date#toLocaleTimeString on any receiver, with any arguments.
// tamper set: String.prototype.charCodeAt, String.prototype.slice
if (on("fix-date-locale")) {
  const RangeErrorCtor = RangeError;
  const strCharCodeAt = String.prototype.charCodeAt;
  const strSlice = String.prototype.slice;

  // code(s, i): the char code at i, through the captured method. digits(s, from, to): every code in [from, to) is a decimal digit.
  const code = (s: string, i: number): number => apply(strCharCodeAt, s, [i]) as number;
  const digits = (s: string, from: number, to: number): boolean => {
    for (let i = from; i < to; i++) {
      const c = code(s, i);
      if (c < 48 || c > 57) return false;
    }
    return true;
  };

  // stripPad(s, from): the two digits at [from, from+2) without a leading zero ("01" -> "1", "12" -> "12"). The caller has already
  // checked that both are digits.
  const stripPad = (s: string, from: number): string =>
    code(s, from) === 48 ? (apply(strSlice, s, [from + 1, from + 2]) as string) : (apply(strSlice, s, [from, from + 2]) as string);

  // The owner-decision throw shapes, classified by `typeof` only (G4). A non-default locale spelling is refused only in the
  // locale position (args[0]): a string in the options position is a primitive Node coerces to an empty options object and answers
  // with the default format. An empty string is not "en-US": Node throws RangeError for it too (measured on 24 and 26, only the
  // message differs), so refusing it restores Node's behaviour rather than departing from it. In the locale position a non-null
  // object or function is refused too (message "options object or locale array"): Node coerces a plain `{}` or a function there to
  // an empty locale list and answers with the default, so this class is the owner-decision extension recorded as item 6 in the PR
  // body; the breadth is forced by G4 (`{0:"de-DE",length:1}` cannot be told from `{}` without property reads). In the options
  // position the same typeof test refuses an options object (or array).
  const unsupported = (v: unknown, localePos: boolean): string => {
    if (localePos && typeof v === "string") return v === "en-US" ? "" : "non-default locale '" + v + "'";
    if (v !== null && (typeof v === "object" || typeof v === "function")) return "options object or locale array";
    return "";
  };

  // One impl per method. Everything it reads at call time is captured here, at load (G8): `method` and `row` are constants of this
  // closure, so no property is looked up on a string while the block runs.
  const localeImpl = (short: string, kind: string): Impl => {
    const method = "Date.prototype." + short;
    const row = "intl/date/" + short;

    // The guest produced a string this block does not model. Never silent: a rewritten string that did not match the shape would be
    // a wrong answer, so it is refused like the out-of-range years.
    const unexpected = (): never => {
      throw new RangeErrorCtor(
        "cleat: " + method + ": the guest produced a date string this block cannot rewrite; report it with the value it produced " +
        "(sweep rows: " + row + " default-shape rows)");
    };
    const outOfRangeYear = (year: string): never => {
      throw new RangeErrorCtor(
        "cleat: " + method + ": the year " + year + " is outside the range 1..275760 this guest can print the way Node does; " +
        "Node folds a year of zero or less by era (sweep rows: " + row + "() at year " + year + ")");
    };

    // fixYear(s, from, to): the year field [from, to) without leading zeros. A negative year and year zero are refused (see above).
    const fixYear = (s: string, from: number, to: number): string => {
      if (code(s, from) === 45 || !digits(s, from, to)) outOfRangeYear(apply(strSlice, s, [from, to]) as string);
      let k = from;
      while (k < to - 1 && code(s, k) === 48) k++;
      if (code(s, k) === 48) outOfRangeYear(apply(strSlice, s, [from, to]) as string);
      return apply(strSlice, s, [k, to]) as string;
    };

    // fixDatePart(s): "MM/DD/<year>" -> "M/D/<year>". The month and day are always two digits, so the separators are at 2 and 5 and
    // the year starts at 6 whatever its width.
    const fixDatePart = (s: string): string => {
      if (s.length < 7 || code(s, 2) !== 47 || code(s, 5) !== 47 || !digits(s, 0, 2) || !digits(s, 3, 5)) return unexpected();
      return stripPad(s, 0) + "/" + stripPad(s, 3) + "/" + fixYear(s, 6, s.length);
    };

    // fixTimePart(s): "hh:mm:ss AM|PM" -> "h:mm:ss AM|PM". Minutes and seconds are never padded differently, so they are copied.
    const fixTimePart = (s: string): string => {
      if (s.length !== 11 || code(s, 2) !== 58 || code(s, 5) !== 58 || code(s, 8) !== 32 ||
          !digits(s, 0, 2) || !digits(s, 3, 5) || !digits(s, 6, 8)) return unexpected();
      const a = code(s, 9);
      if (code(s, 10) !== 77 || (a !== 65 && a !== 80)) return unexpected(); // "AM" or "PM"
      return stripPad(s, 0) + ":" + (apply(strSlice, s, [3, 5]) as string) + ":" +
        (apply(strSlice, s, [6, 8]) as string) + " " + (apply(strSlice, s, [9, 11]) as string);
    };

    // fixBoth(s): "<date>, <time>". The year is the only variable-width field, so the date part ends at the first "," (a year field
    // holds no comma) and the rest is " <time>".
    const fixBoth = (s: string): string => {
      let comma = 6;
      while (comma < s.length && code(s, comma) !== 44) comma++;
      const rest = apply(strSlice, s, [comma + 1]) as string;
      if (rest.length !== 12 || code(rest, 0) !== 32) return unexpected();
      return fixDatePart(apply(strSlice, s, [0, comma]) as string) + ", " + fixTimePart(apply(strSlice, rest, [1]) as string);
    };

    const refuse = (shape: string): never => {
      throw new RangeErrorCtor(
        "cleat: " + method + ": " + shape + " is not supported; only the default locale (no argument, undefined or 'en-US') and no " +
        "options are (sweep rows: " + row + "(" + shape + "))");
    };

    return (orig, self, args) => {
      const r = apply(orig, self, args); // P1, once; a TypeError from a non-Date receiver propagates unchanged
      if (args.length > 0) {
        const bad = unsupported(args[0], true);
        if (bad !== "") refuse(bad);
      }
      if (args.length > 1) {
        const bad = unsupported(args[1], false);
        if (bad !== "") refuse(bad);
      }
      if (typeof r !== "string" || r === "Invalid Date") return r;
      return kind === "date" ? fixDatePart(r) : kind === "time" ? fixTimePart(r) : fixBoth(r);
    };
  };
  install(Date.prototype, "toLocaleString", localeImpl("toLocaleString", "both"));
  install(Date.prototype, "toLocaleDateString", localeImpl("toLocaleDateString", "date"));
  install(Date.prototype, "toLocaleTimeString", localeImpl("toLocaleTimeString", "time"));
}

// ==== fix-compare ====
// cleat#4184. Rows: the intl/compare/* and intl/string/toLocale* rows of the differential sweep, and the owner-decision (2026-12-17)
// loud rows for the shapes QuickJS cannot honour. Kind post+throw: localeCompare's default shape is computed for ASCII operands, and
// the owner-decision shapes on all three methods are RangeErrors thrown by the same Proxy (one per method, never two blocks on one).
//
// What differed. QuickJS's String.prototype.localeCompare is a code-unit comparison, so it orders 'a' after 'B' (0x61 > 0x42) where
// Node's ICU root collation orders it before, and it ignores the locale and options arguments entirely. toLocaleUpperCase and
// toLocaleLowerCase ignore the locale too, so 'i' under 'tr' upper-cases to 'I' where Node gives 'İ'.
//
// The post fix is localeCompare ONLY. Measured 2026-12-18 on Node 26.4.0 and 24.24.0 (identical): the default order of the code
// units below 128 is: U+0000-U+0008, U+000E-U+001F and U+007F are WEIGHTLESS (skipped), U+0009-U+000D rank below space, then space
// and the 94 other printables in the ICU-root order of ORDER below, then the digits, then each letter in its lower/upper pair. A
// comparison is the primary sequence (case-insensitive, ignorables skipped), then the tertiary case sequence (lower before upper),
// and a prefix sorts first. A model of exactly that agrees with localeCompare on 400,000 uniform pairs over code units 0..127 and
// on 100,000 ignorable-heavy pairs, 0 mismatches on both versions, returning only -1/0/1 — and the shipped family
// intl/compare/ascii (2,400 generated pairs, uniform and ignorable-heavy, lengths 0..6) is the proof that travels with the block.
// Modelling the order rather than tabulating answers is what makes the class "every code unit below 128".
//
// Predicate (P2). After the original has run once (P1): typeof self === "string", args[0] a primitive string, neither string has a
// code unit >= 128, and no argument shape the guard throws on. The accepted argument lengths are exactly: 0; 1; 2 when args[1] is
// undefined or 'en-US'; 3 when args[2] is undefined. Anything else returns the original's result unchanged (G3). The guard reads
// only typeof, === and args[i] for i < args.length (G4): no argument object is entered, so a locale array, an options object, a
// primitive locale and a null all classify by their type alone.
//
// The owner decision makes the non-default shapes LOUD on all three methods. Measured 2026-12-18: Node honours a non-default locale
// and an options object and ignores a primitive locale, while the guest silently ignores every one, so each refusal turns a call the
// guest answered by discarding the caller's intent into a RangeError that names the shape and the sweep row. A non-ASCII operand is
// refused on the receiver and on the argument alike, because the model above is an ASCII model and the guest's answer would be a
// silent difference (the coerced-argument residual — an object whose toString returns a non-ASCII string — is in the PR body's Not
// done). The case methods have NO post fix: their default shapes agree today (their only differing rows in the sweep are the two
// 'tr' ones, which are now throws), and only their locale slot is guarded.
// tamper set: String.prototype.charCodeAt, String.prototype.indexOf, String.fromCharCode, RangeError
if (on("fix-compare")) {
  const RangeErrorCtor = RangeError;
  const strCharCodeAt = String.prototype.charCodeAt;
  const strIndexOf = String.prototype.indexOf;
  const fromCharCode = String.fromCharCode;
  // The measured ICU-root order of space and the 94 other printables, then the digits, then aA..zZ (primary is case-insensitive, so
  // the letters rank by their lower-case form and the case is the tertiary level).
  const ORDER = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789" +
    "aAbBcCdDeEfFgGhHiIjJkKlLmMnNoOpPqQrRsStTuUvVwWxXyYzZ";
  const LOW = "\t\n\u000B\f\r"; // U+0009..U+000D: below space, in this order

  const refuse = (method: string, shape: string, rows: string): never => {
    throw new RangeErrorCtor("cleat: " + method + ": " + shape + " is not supported; only the default locale (none, undefined or " +
      "'en-US') and no options are supported (sweep row: " + rows + ")");
  };
  const codeUnit = (s: string, i: number): number => apply(strCharCodeAt, s, [i]) as number;
  const charOf = (k: number): string => apply(fromCharCode, undefined, [k]) as string;
  const nonAscii = (s: string): boolean => {
    for (let i = 0; i < s.length; i++) if (codeUnit(s, i) >= 128) return true;
    return false;
  };
  // primaryRank: -1 for a weightless unit, else its rank.
  const primaryRank = (s: string, i: number): number => {
    const k = codeUnit(s, i);
    if (k <= 8 || (k >= 14 && k <= 31) || k === 127) return -1;
    const low = apply(strIndexOf, LOW, [charOf(k)]) as number;
    if (low >= 0) return low;
    const lc = k >= 65 && k <= 90 ? k + 32 : k;
    return 5 + (apply(strIndexOf, ORDER, [charOf(lc)]) as number);
  };
  // tertiaryRank: 0 for a lower-case letter, 1 for an upper-case one, -1 for a unit that is not cased.
  const tertiaryRank = (s: string, i: number): number => {
    const k = codeUnit(s, i);
    return k >= 97 && k <= 122 ? 0 : k >= 65 && k <= 90 ? 1 : -1;
  };
  // asciiCompare(a, b): the model above. Both strings are primitive and have no code unit >= 128 (the caller checked).
  const asciiCompare = (a: string, b: string): number => {
    let i = 0;
    let j = 0;
    for (;;) {
      while (i < a.length && primaryRank(a, i) < 0) i++;
      while (j < b.length && primaryRank(b, j) < 0) j++;
      if (i >= a.length || j >= b.length) break;
      const ra = primaryRank(a, i);
      const rb = primaryRank(b, j);
      if (ra !== rb) return ra < rb ? -1 : 1;
      i++;
      j++;
    }
    if (i < a.length) return 1; // b's primary sequence is a prefix of a's
    if (j < b.length) return -1;
    let p = 0;
    let q = 0;
    for (;;) {
      while (p < a.length && tertiaryRank(a, p) < 0) p++;
      while (q < b.length && tertiaryRank(b, q) < 0) q++;
      if (p >= a.length || q >= b.length) break;
      const ca = tertiaryRank(a, p);
      const cb = tertiaryRank(b, q);
      if (ca !== cb) return ca < cb ? -1 : 1;
      p++;
      q++;
    }
    return p < a.length ? 1 : q < b.length ? -1 : 0;
  };

  install(String.prototype, "localeCompare", (orig, self, args) => {
    const r = apply(orig, self, args); // P1, once; a TypeError from a non-string receiver propagates unchanged
    if (args.length > 1) {
      const loc = args[1];
      if (loc !== undefined && loc !== "en-US") {
        const t = typeof loc;
        if (loc === null) refuse("String.prototype.localeCompare", "a null locale", "intl/compare/null locale on ASCII");
        else if (t === "string") {
          refuse("String.prototype.localeCompare", "the non-default locale '" + (loc as string) + "'",
            "intl/compare/non-default locale '" + (loc as string) + "' on ASCII");
        } else if (t === "number") {
          refuse("String.prototype.localeCompare", "a number locale", "intl/compare/number locale 5 on ASCII");
        } else if (t === "boolean") {
          refuse("String.prototype.localeCompare", "a boolean locale", "intl/compare/boolean locale true on ASCII");
        } else {
          refuse("String.prototype.localeCompare", "a locale array or an options object in the locale position",
            "intl/compare/locale array ['en-US'] on ASCII and intl/compare/options object {numeric:true} on ASCII");
        }
      }
    }
    if (args.length > 2 && args[2] !== undefined) {
      const opts = args[2];
      if (typeof opts === "string") {
        refuse("String.prototype.localeCompare", "the defined options '" + (opts as string) + "'",
          "intl/compare/defined options '" + (opts as string) + "' on ASCII");
      }
      refuse("String.prototype.localeCompare", "a defined options argument", "intl/compare/options object {numeric:true} on ASCII");
    }
    if (typeof self === "string" && nonAscii(self)) {
      refuse("String.prototype.localeCompare", "a non-ASCII receiver",
        "intl/compare/e-acute vs f, intl/compare/e-acute vs e-circ, intl/compare/sharp-s vs ss");
    }
    const other = args.length > 0 ? args[0] : undefined;
    if (typeof other === "string" && nonAscii(other)) {
      refuse("String.prototype.localeCompare", "a non-ASCII argument", "intl/compare/non-ASCII argument 'e-acute' on 'a'");
    }
    if (typeof self !== "string" || typeof other !== "string") return r;
    return asciiCompare(self, other);
  });

  // The case methods: no post fix, only the locale slot's loud refusal. Every shape is classified by `typeof` alone (G4). The sweep
  // rows for the non-string locale shapes exist for toLocaleUpperCase only, so a method without one names its non-default locale
  // row (the shape family's own row) rather than a label that does not exist.
  const caseImpl = (short: string, sample: string, perShapeRows: boolean): Impl => {
    const method = "String.prototype." + short;
    const row = "intl/string/" + short;
    const generic = row + "(non-default locale 'de-DE') on " + sample;
    return (orig, self, args) => {
      const r = apply(orig, self, args); // P1, once
      if (args.length > 0) {
        const loc = args[0];
        if (loc !== undefined && loc !== "en-US") {
          const t = typeof loc;
          if (loc === null) refuse(method, "a null locale", perShapeRows ? row + "(null locale) on " + sample : generic);
          else if (t === "string") refuse(method, "the non-default locale '" + (loc as string) + "'",
            row + "(non-default locale '" + (loc as string) + "') on " + sample);
          else if (t === "number") refuse(method, "a number locale", perShapeRows ? row + "(number locale 5) on " + sample : generic);
          else if (perShapeRows && t === "object") {
            // typeof alone (G4): an object in the locale position is a locale array or an options object, and both rows exist
            // for toLocaleUpperCase; name both rather than sending the reader to the one that did not fire.
            refuse(method, "an options object or a locale array",
              row + "(options object {}) on " + sample + " or " + row + "(locale array []) on " + sample);
          }
          else refuse(method, t === "object" ? "an options object or a locale array" : "a " + t + " locale", generic);
        }
      }
      return r;
    };
  };
  install(String.prototype, "toLocaleUpperCase", caseImpl("toLocaleUpperCase", "i", true));
  install(String.prototype, "toLocaleLowerCase", caseImpl("toLocaleLowerCase", "I", false));
}

// ==== loud-regex ====
// cleat#4184. Rows: the regex/v-flag rows of the differential sweep whose class uses a SET OPERATION (&& intersection, -- subtraction).
// Kind: a pure `loud-` wrapper (no default-shape fix), so its sweepWrappers entry carries Controls and Divergent instead of Fixed.
//
// What differed. QuickJS's regexp parser has no set-operation implementation: `libregexp.c` sets `unicode_sets` from the `v` flag but
// leaves `is_unicode` false, and `&` and `-` are ordinary class atoms, so `[\w&&\d]` is the UNION \w ∪ {&} ∪ \d where Node computes
// an intersection, and `[\w--\d]` is \w ∪ {-} ∪ \d where Node subtracts the digits. The guest matches "ab12" with `[\w&&\d]+` where
// Node matches only "12"; the languages differ in every case that can tell them apart, and where a particular subject coincides
// (`[a&&a]` on "a") the guest's class still contains the literal '&'. The whole difference is silent, which is why the owner decision
// makes it loud.
//
// G2, the argument that the guard and the difference are the same shape. The guard is SYNTACTIC — it cannot be semantic without
// implementing set operations — so it throws on a v-flag pattern with an unescaped `&&` or `--` inside a character class, whether or
// not a particular subject would have exposed the difference. The witness that the languages always differ is a subject containing
// the operator's own character ('&' for &&, '-' for --), which the guest matches and Node does not; a coincidentally-agreeing CALL
// therefore throws too, which is the owner's decision and is recorded in the PR body like the sibling blocks' extensions. A shape
// that agrees on a subject moves to Controls, and the controls are exactly the near misses: a v flag with no set operation, an
// operator outside a class (depth 0) with and without the v flag, an operator in a class WITHOUT the v flag, an escaped `\&` (the
// scan's `\`-skip, on both the v and the no-flag paths), and the two shapes both engines reject (a `u`-flag `--` class, an empty
// class operand).
//
// Predicate (P2). After callOrig has run the original once (P1) — so a pattern the guest's own parser rejects propagates its native
// SyntaxError untouched — the pattern and the flags are primitive strings (typeof only, G4), the flags contain 'v', and the pattern
// has an unescaped doubled '&' or '-' at class depth >= 1. The scan is an index walk over the primitive pattern: `\` skips the next
// unit, `[` opens and `]` closes a class, and a doubled token at depth 0 is not an operator. A non-primitive pattern or flags
// forwards untouched, a stated residual in the PR body's Not done.
// tamper set: Reflect.construct, String.prototype.charCodeAt, String.prototype.indexOf, RangeError
if (on("loud-regex")) {
  const RangeErrorCtor = RangeError;
  const strCharCodeAt = String.prototype.charCodeAt;
  const strIndexOf = String.prototype.indexOf;
  const hasSetOperation = (p: string): boolean => {
    let depth = 0;
    for (let i = 0; i < p.length; i++) {
      const c = apply(strCharCodeAt, p, [i]) as number;
      if (c === 92) { i++; continue; } // '\': the next unit is an escape, never an operator
      if (c === 91) { depth++; continue; } // '['
      if (c === 93) { if (depth > 0) depth--; continue; } // ']'
      if (depth > 0 && i + 1 < p.length) {
        const n = apply(strCharCodeAt, p, [i + 1]) as number;
        if ((c === 38 || c === 45) && n === c) return true; // "&&" or "--"
      }
    }
    return false;
  };
  const impl: ConstructImpl = (orig, args, newTarget) => {
    const r = callOrig(orig, args, newTarget); // P1, once; a native SyntaxError propagates unchanged
    if (args.length > 0 && typeof args[0] === "string") {
      const pattern = args[0] as string;
      const flags = args.length > 1 ? args[1] : undefined;
      if (typeof flags === "string" && (apply(strIndexOf, flags, ["v"]) as number) >= 0 && hasSetOperation(pattern)) {
        throw new RangeErrorCtor("cleat: RegExp: a v-flag pattern with a set operation (&& or --) inside a character class is not " +
          "supported: this guest has no set-operation parser and reads the class as a union, so the result would be silently wrong " +
          "(sweep rows: regex/v-flag intersection, regex/v-flag subtraction)");
      }
    }
    return r;
  };
  installConstruct("RegExp", impl);
}
