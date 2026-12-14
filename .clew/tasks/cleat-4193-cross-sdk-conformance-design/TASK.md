cleat#4193: design the one cross-SDK host-call conformance suite

## Why this task exists

#4193: today only the C# SDK has a per-host-call conformance suite, and writing it found engine/ABI defects five other SDKs had worked around (#4102, #4105, #4113, #4130, #4132, #4107). One suite defined once per host call that every SDK passes (Go, Python, Rust, TypeScript, Java, C#) is the tier-promotion bar (#4185) and the place to fix semantics once. This is the first step of a long chain; #4183 (defer suspension) and #4144/#4189 (<=0 timeout) feed it.

## For this task

1. Read `tests/csharp` groups A-I (the reference suite), the existing per-host-call tests of the other SDKs, and the host-call surface in the WIT and core ABI (`python-sdk/wit/cleat.wit`, engine hostfuncs).
2. Write `docs/design/cross-sdk-conformance.md` (design only, no code):
   - the case model per host call: success; each failure and its code; the stop sentinel in a defer segment; replay returning the recorded outcome; size and range limits (negative, zero, overflow, over the payload limit); suspension;
   - the single source of truth for expectations and how each SDK supplies a thin guest entry per case (a script guest like #4169's harness);
   - the coverage guard: every host call in the WIT and core ABI is either covered for every SDK or listed with a reason (in the style of `TestEveryHostCallIsBoundOrListed`);
   - how it runs in CI against every tier-1 and tier-2 SDK, and how failures are reported by name;
   - a slice table with dependencies, rough sizes and the known defects the method is expected to surface;
   - what is explicitly not in the first implementation (load/perf, etc.).
3. Do not implement.

## Acceptance

- `Refs #4193`, `Refs #4185`. `no-changelog: docs only`. The coverage table is read from the tree with `file:line`; no slice is "and then finish"; label UNMEASURED where appropriate.

CONTRACT.md is binding and wins where this file and it disagree.
