# Contract: cleat#4193 S1b-2 — the conformance runner, Go script guest and K3 cases

The base is current `develop` (includes S0 #5121, S1a #5123, S1b-1 #5129). The PR targets `develop`. Read cleat#4193 and `docs/design/cross-sdk-conformance.md` in full (§3.3, §3.4, §3.5, §3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S1b-2 row) and the merged `tests/hostcalls/` package before planning.

## Scope

- Runner: fakes moved from `tests/csharp` with write logs (except promise/child stores rewritten keyed, answering unknown ids as Postgres does), host seeds / pinned start `S0` / child completion instant and read-backs, token labels and token building from the S1a trace (both layers, result file `layer`), bracket probe + known-positive, `ExpectedSet` with derived applicability and per-outcome check, expected-set check and result file, ledger matcher + four fixtures, replay modes `recorded`/`reenter`/`diverge`, `d0` template/harness + `TestD0KnownPositive`, guard split into `guard.CheckTree`/`guard.CheckResults`.
- Go script guest (core module) with brackets, `$from`, `defer` op with step-list body, handle `h`, adapter field names, no arm for the six §3.4 identities; op table with `method` per op, `composite-only` for `side_effect_recorded`, surface check vs `scripts/sdk-host-call-coverage.py` by import; `expected_unsupported` rules in `TestMain`; `log` boundary's `slog.Handler`.
- K3 rows moved to `required` in `calls.json` with their 17 case files (14 WIT, 3 core-only; ~30 cases), including `durable-poll-child`'s `d0` case with a `completed` child seed checked by `answer@1`; every §6.2 fixture whose Written-in is S1b-2.
- Done-when from the §8 S1b-2 row: guard passes at the inventory milestone in the §6.4 S1b-2 state; `TestHostCallConformance/go/...` runs K3 green with the four declared unsupported identities earning no credit and `TestD0KnownPositive` passes; the real-tree `returns_word` agreement check (or every disagreement listed with resolution; flipping a stop-bit row fails naming the identity and both answers); both real paths exercised; `durable-log` credits only from non-bracket dispatches; the falsification observations.
- **Not:** S2, S3, S4, S5, S6, S7a, S8; any engine change (the §9 stop-handoff engine change only if the `d0` prediction fails, filed and not merged, per S2's row); the design document.

## Files

`tests/hostcalls/` (guard split, runner, Go guest, op table, `cases/`, `calls.json`, `inventory.json`, fixtures and tests) and `changelog.d/4193-s1b-2-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Run the design's fixtures, falsification observations and real-tree checks; per-dialect DSN rules for any DB-backed test (run per dialect with only that DSN, read skips, add `scripts/skip-ledger.d/` fragments); red-before and mutation evidence recorded; run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency, migration guards) before the first push. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: the runner/guest/op table against the design sections; the real-tree agreement; case eligibility/applicability and the per-ABI floor; only K3 moved to `required`; no later-slice code; no engine change.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
