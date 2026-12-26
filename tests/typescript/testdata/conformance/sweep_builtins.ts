// The built-ins corpus of the differential sweep (cleat#4184). One exported function per area; typescript_sweep_test.go runs each
// in the guest and in Node and compares the lines. Areas are plain `core` case arrays in ./sweep/<area>.ts.
import { runCases, runSeeded, emit } from "./sweep/lib";
import * as intl from "./sweep/intl";
import * as number from "./sweep/number";
import * as date from "./sweep/date";
import * as regex from "./sweep/regex";
import * as string from "./sweep/string";
import * as json from "./sweep/json";
import * as binary from "./sweep/binary";
import * as web from "./sweep/web";
import * as prelude from "./sweep/prelude";
import * as errors from "./sweep/errors";

export function sweepIntl(): void { emit([...runCases("intl", intl.core), ...runSeeded("intl", intl.seeded)]); }
export function sweepNumber(): void { emit(runCases("number", number.core)); }
export function sweepDate(): void { emit([...runCases("date", date.core), ...runSeeded("date", date.seeded)]); }
export function sweepRegex(): void { emit(runCases("regex", regex.core)); }
export function sweepString(): void { emit(runCases("string", string.core)); }
export function sweepJson(): void { emit(runCases("json", json.core)); }
export function sweepBinary(): void { emit(runCases("binary", binary.core)); }
export function sweepWeb(): void { emit(runCases("web", web.core)); }
export function sweepPrelude(): void { emit(runCases("prelude", prelude.core)); }
export function sweepErrors(): void { emit(runCases("errors", errors.core)); }

// sweepPresence is what typescript_sweep_test.go compares with sweepGuestPresence (TestTypeScriptSweepGuestFeaturePresence). It
// runs in the guest only, and prints one line per PATCHED METHOD: {"method","native","traps"}, where native is the method's toString
// text as the guest sees it and traps is the log of one call made with a logging Proxy as its options argument. A block child
// appends its reporters to the table below in the same PR as the block, and registers the matching sweepGuestPresence entry. The
// reporter must also report under CLEAT_TS_BUILTINS_OFF=<block>, where it logs what the original does: that log is the pin.
// Each reporter makes ONE call with a logging Proxy where the method reads an argument or a receiver's properties, and logs the
// traps that fire. For a method that reads nothing from its arguments the log is empty, and that is the pin. The Proxy is the only
// observer: the original is called once, so a block that called it twice would show as a second log entry wherever the original
// reads anything (Date.prototype[Symbol.toPrimitive] reads `toString` from its receiver).
type PresenceReport = { method: string; native: string; traps: string[] };
const stringify = JSON.stringify;
const fnToText = Function.prototype.toString;
const callWith = Reflect.apply;
const reflectGet = Reflect.get;
const logPush = Array.prototype.push;
function logging(log: string[], target: object): object {
  const note = (name: string, k: PropertyKey | undefined) => callWith(logPush, log, [name + (k === undefined ? "" : ":" + String(k))]);
  return new Proxy(target, {
    get: (t, k, r) => { note("get", k); return reflectGet(t, k, r); },
    has: (t, k) => { note("has", k); return k in t; },
    ownKeys: (t) => { note("ownKeys", undefined); return Reflect.ownKeys(t); },
    getOwnPropertyDescriptor: (t, k) => { note("getOwnPropertyDescriptor", k); return Reflect.getOwnPropertyDescriptor(t, k); },
    getPrototypeOf: (t) => { note("getPrototypeOf", undefined); return Reflect.getPrototypeOf(t); },
  });
}
function report(method: string, f: Function, call: (log: string[]) => unknown): PresenceReport {
  const log: string[] = [];
  call(log);
  return { method, native: callWith(fnToText, f, []), traps: log };
}
const presenceReporters: Array<() => PresenceReport> = [
  // fix-date-suffix. Both read nothing from their arguments, so the log is empty.
  () => report("Date.prototype.toString", Date.prototype.toString, (log) => Date.prototype.toString.call(new Date(0), logging(log, {}))),
  () => report("Date.prototype.toTimeString", Date.prototype.toTimeString, (log) => (Date.prototype.toTimeString as any).call(new Date(0), logging(log, {}))),
  // The receiver is a logging Proxy over an object with its own toString, so the original's one read of `toString` is the log.
  () => report("Date.prototype[Symbol.toPrimitive]", (Date.prototype as any)[Symbol.toPrimitive],
    (log) => (Date.prototype as any)[Symbol.toPrimitive].call(logging(log, { toString: () => "x" }), "default")),
  // fix-date-locale. The logging Proxy is an options object/locale array shape, which the block REFUSES with a RangeError once the
  // original has run; the original ignores every argument, so the log is empty with the block on and off. The call is wrapped so
  // the refusal (the point of the block) does not abort sweepPresence().
  () => report("Date.prototype.toLocaleString", Date.prototype.toLocaleString,
    (log) => { try { Date.prototype.toLocaleString.call(new Date(0), logging(log, {})); } catch { /* the block's loud refusal */ } }),
  () => report("Date.prototype.toLocaleDateString", Date.prototype.toLocaleDateString,
    (log) => { try { Date.prototype.toLocaleDateString.call(new Date(0), logging(log, {})); } catch { /* the block's loud refusal */ } }),
  () => report("Date.prototype.toLocaleTimeString", Date.prototype.toLocaleTimeString,
    (log) => { try { Date.prototype.toLocaleTimeString.call(new Date(0), logging(log, {})); } catch { /* the block's loud refusal */ } }),
  // fix-number-locale. The original reads no argument (quickjs.c:45626), so the log is [] with the block on AND off; the logging
  // Proxy sits in position 1, which is a shape the block throws on, and the try/catch keeps that RangeError from aborting
  // sweepPresence() (the call's return value is not compared).
  () => report("Number.prototype.toLocaleString", Number.prototype.toLocaleString,
    (log) => { try { return (Number.prototype.toLocaleString as any).call(1234.5, logging(log, {})); } catch { return undefined; } }),
  // fix-compare. The locale slot holds the logging Proxy, which the block REFUSES with a RangeError once the original has run; the
  // original ignores the argument, so the log is [] with the block on and off, and the try/catch keeps the refusal from aborting
  // sweepPresence(). The two case methods likewise ignore their argument, so their logs are [].
  () => report("String.prototype.localeCompare", String.prototype.localeCompare,
    (log) => { try { return (String.prototype.localeCompare as any).call("a", "b", logging(log, {})); } catch { return undefined; } }),
  () => report("String.prototype.toLocaleUpperCase", String.prototype.toLocaleUpperCase,
    (log) => { try { return (String.prototype.toLocaleUpperCase as any).call("i", logging(log, {})); } catch { return undefined; } }),
  () => report("String.prototype.toLocaleLowerCase", String.prototype.toLocaleLowerCase,
    (log) => { try { return (String.prototype.toLocaleLowerCase as any).call("I", logging(log, {})); } catch { return undefined; } }),
  // loud-regex. The pattern is the logging Proxy, so it is not a primitive string and the wrapper forwards it untouched; the log is
  // whatever the ORIGINAL's ToString reads from it (the @@toPrimitive and toString gets), with the block on and off.
  () => report("RegExp", RegExp, (log) => { try { return new RegExp(logging(log, {}) as any); } catch { return undefined; } }),
];
export function sweepPresence(): void {
  const lines: string[] = [];
  for (let i = 0; i < presenceReporters.length; i++) lines[i] = stringify(presenceReporters[i]());
  emit(lines);
}
