cleat#4193 S1b-2: the conformance runner, Go script guest and the K3 case files

## Why this task exists

Slice **S1b-2** of `docs/design/cross-sdk-conformance.md` (parent cleat#4193) is the largest slice: the runner, the Go script guest, `ExpectedSet`, the `d0` template, the guard split, and K3's rows moved to `required` with their case files (17 case files: 14 WIT, 3 core-only; roughly 30 cases). S0 merged as #5121, S1a as #5123, and S1b-1 as #5129. Its base is current `develop` (includes all three). The design warns: if the first PR passes about 1,500 lines it is split again there — say so and split rather than opening a giant PR.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full — especially §3.3 (the case schema, seeds, applicability), §3.4 (`expected_unsupported` rules), §3.5 (the `log` boundary), §3.6 (the `d0` template, `TestD0KnownPositive`, the defer templates), §5.2–5.4 (the script guest and token labels), §6.1–6.5 (the guard, its fixtures, the milestones, `CheckTree`/`CheckResults`), §6.6 (op table and the `scripts/sdk-host-call-coverage.py` surface check), §7.4–7.5 (`ExpectedSet`, the result file, the ledger matcher), and the **S1b-2 row of §8** — plus the merged S0/S1a/S1b-1 code under `tests/hostcalls/` and `engine/` before planning.

Then implement S1b-2 per the design:
- Runner: fakes moved from `tests/csharp` with write logs, except the promise and child stores, rewritten keyed, all answering an unknown id as Postgres does; host seeds, the pinned start `S0` and the child seed's completion instant and their read-back through every read the engine makes; token labels from each step's declared op; token building from the S1a trace, the comparison and the credit rule (both layers, with the result file's `layer` field); the bracket probe and its known-positive; `ExpectedSet` with derived applicability and the per-outcome check, the expected-set check and result file; the ledger matcher and its four fixtures; replay modes `recorded`, `reenter`, `diverge`; the `d0` template/harness and `TestD0KnownPositive` on `durable-call`; the guard split into `guard.CheckTree` and `guard.CheckResults`.
- **Go script guest** (core module) with brackets, `$from` resolution and the `defer` op with a step-list body, handle `h`, arms calling the adapter field names, and **no arm** for the six identities Go does not reach (§3.4); the op table with each op's `method`, `composite-only` for `side_effect_recorded`, and the surface check against `scripts/sdk-host-call-coverage.py` by import; the `expected_unsupported` rules in `TestMain`; the `log` boundary's `slog.Handler`.
- K3's rows moved to `required` in `calls.json` with their case files, each whole; `durable-poll-child`'s `d0` case uses a `completed` child seed, checked by `answer@1`.
- Every §6.2 fixture whose Written-in column names S1b-2 produces its named violation by text, clean twin none.
- Done-when from the §8 S1b-2 row in full, including: the real-tree agreement of S1a's reusable stop-source classifier / layout derivation against S1b-1's `returns_word` rows (every `u64`/`s64` row agrees or each disagreement is listed with its resolution; flipping one stop-bit row fails the agreement naming the identity and both answers); both real paths exercised (`durable-run-detached` stop through `setResultU64` records `stop: true`; a `durable-sleep` word with duration 2^31 ms records no `stop` and suspends through its status byte); `durable-log`'s K3 credits earned only by non-bracket `durable-log` dispatches; the falsification observations the row states.
- **Not:** S2 (Python), S3, S4, S5, S6, S7a, S8; any engine change (`durable-poll-update` stop handoff to a component guest is the separate engine change in §9 if the `d0` prediction fails — files and does not merge, per S2's row; do not fold it in); the design document.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (per-dialect DSN runs where DB-backed, skips read, skip-ledger fragments, red-before/mutant evidence, falsification observations), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
