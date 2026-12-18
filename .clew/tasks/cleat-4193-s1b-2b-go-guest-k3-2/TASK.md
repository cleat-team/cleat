cleat#4193 S1b-2b: the Go script guest, op table and the 17 K3 conformance case files

## Why this task exists

S1b-2 was split at the design's ~1,500-line PR boundary (contract revision, coordinator, 2026-12-17): **S1b-2a** (runner foundations, fakes, seeds, ExpectedSet, ledger/result checking, replay modes, D0 template pieces, guard split, S1a classifier agreement) is merged (PR #5135); this task is **S1b-2b** — the Go script guest, the op table, and K3's rows moved to `required` with their case files. This is a **redraft** of `cleat-4193-s1b-2b-go-guest-k3` after its round-3 plan-review impasse (1 BLOCKER + 5 SHOULD_FIX); the coordinator's decisions on those findings are in CONTRACT.md under "Plan-review decisions (redraft, 2026-12-18)" — adopt them in the plan. The round-3 findings are at `task_state/cleat-4193-s1b-2b-go-guest-k3/artifacts/review-plan-round3-*.md`; the prior exploration and plan-draft are at `task_state/cleat-4193-s1b-2-runner-go-guest/artifacts/` (`exploration.md`, `plan-draft.md` package 3).

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full — §3.3, §3.4, §3.5, §3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5 and the **§8 S1b-2 row** (the half S1b-2a did not own) — plus the merged S1b-2a code under `tests/hostcalls/` and the prior exploration before planning.

Then implement S1b-2b per the design:
- **Go script guest** (core module) with brackets, `$from` resolution and the `defer` op with a step-list body, handle `h`, arms calling the adapter field names, and **no arm** for the six identities Go does not reach (§3.4); the op table with each op's `method`, `composite-only` for `side_effect_recorded`, and the surface check against `scripts/sdk-host-call-coverage.py` by import (§6.6); the `expected_unsupported` rules in `TestMain` (§3.4); the `log` boundary's `slog.Handler` (§3.5).
- `TestD0KnownPositive` on `durable-call` (a Go test, not a case file, §3.6); `durable-poll-child`'s `d0` case uses a `completed` child seed checked by `answer@1`.
- K3's rows moved to `required` in `tests/hostcalls/calls.json` with their 17 whole case files (14 WIT, 3 core-only; roughly 30 cases), published together.
- Every §6.2 fixture whose Written-in column names S1b-2 that S1b-2a did not own; the §8 S1b-2 falsification observations (D0 refusal mutation, omitted replay, missing log case file, helper target loss, UUID arm, missing child completion instant with and without the read-back check, filtered tuples, missing replay brackets) and red-before evidence.
- **Done when** (the remainder of the §8 S1b-2 row): `TestHostCallConformance/go/...` runs K3 green, with `core:cleat_uuid`, `core:cleat_json_parse`, `core:cleat_json_stringify` and `core:cleat_interrupt_requested` reporting `unsupported`, declared, earning no credit; `TestD0KnownPositive` passes; `durable-log`'s own K3 credits are earned only by non-bracket `durable-log` dispatches; the full selected Go leg runs on a fresh invocation; the §6.2 fixtures owned here produce their named violations by text and clean twins none.
- **Not:** S2 (Python), S3, S4, S5, S6, S7a, S8; any engine change (the §9 stop-handoff engine change only if the `d0` prediction fails, filed and not merged, per S2's row); the S1b-2a runner foundations/classifier; the design document.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (Go leg results on a fresh invocation, per-dialect DSN runs where DB-backed, skips read, skip-ledger fragments, red-before/mutation/falsification evidence), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
