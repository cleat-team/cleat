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

export function sweepIntl(): void { emit(runCases("intl", intl.core)); }
export function sweepNumber(): void { emit(runCases("number", number.core)); }
export function sweepDate(): void { emit(runCases("date", date.core)); }
export function sweepRegex(): void { emit(runCases("regex", regex.core)); }
export function sweepString(): void { emit(runCases("string", string.core)); }
export function sweepJson(): void { emit(runCases("json", json.core)); }
export function sweepBinary(): void { emit(runCases("binary", binary.core)); }
export function sweepWeb(): void { emit(runCases("web", web.core)); }
