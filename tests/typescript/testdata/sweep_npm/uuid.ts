import { runCases, emit, type Case } from "../conformance/sweep/lib";
import { v5, v3, v4, v7, parse, stringify, validate, version } from "uuid";
const NS = "6ba7b810-9dad-11d1-80b4-00c04fd430c8";
const rnd = Uint8Array.from({ length: 16 }, (_, i) => i * 7 + 1);
const cases: Case[] = [
  { name: "v5 fixed namespace", run: () => v5("hello", NS) },
  { name: "v3 fixed namespace", run: () => v3("hello", NS) },
  { name: "v5 non-ASCII name", run: () => v5("héllo😀", NS) },
  { name: "v4 with random", run: () => v4({ random: rnd }) },
  { name: "v7 with random and msecs", run: () => v7({ random: rnd, msecs: 1700000000000, seq: 5 }) },
  { name: "parse/stringify round trip", run: () => stringify(parse(NS)) },
  { name: "validate and version", run: () => [validate(NS), validate("nope"), version(NS), version("123e4567-e89b-42d3-a456-426614174000")] },
  { name: "parse invalid throws", run: () => parse("zz") },
  { name: "v5 bytes namespace", run: () => v5(Uint8Array.of(1, 2, 3), NS) },
];
export function sweepNpm(): void { emit(runCases("uuid", cases)); }
