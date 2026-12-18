// The built-ins corpus of the differential sweep (cleat#4184). One exported function per area; typescript_sweep_test.go runs each
// in the guest and in Node and compares the lines. Areas are plain `core` case arrays in ./sweep/<area>.ts.
import { runCases, emit } from "./sweep/lib";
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

export function sweepIntl(): void { emit(runCases("intl", intl.core)); }
export function sweepNumber(): void { emit(runCases("number", number.core)); }
export function sweepDate(): void { emit(runCases("date", date.core)); }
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
// No block exists yet, so the table is empty and so is sweepGuestPresence.
type PresenceReport = { method: string; native: string; traps: string[] };
const presenceReporters: Array<() => PresenceReport> = [];
const stringify = JSON.stringify;
export function sweepPresence(): void {
  const lines: string[] = [];
  for (let i = 0; i < presenceReporters.length; i++) lines[i] = stringify(presenceReporters[i]());
  emit(lines);
}
