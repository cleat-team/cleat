# Contract: cleat#4193 S1b-2b — Go script guest, op table and K3 cases

The base is current `develop` **after S1b-2a has merged** (PR #5135 merged 2026-12-18T04:57:42Z). The PR targets `develop`. Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.3–3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S1b-2 row), the merged `tests/hostcalls/` package, and `task_state/cleat-4193-s1b-2-runner-go-guest/artifacts/{exploration,plan-draft}.md` before planning.

## Scope

- Go script guest (core module) with brackets, `$from`, `defer` op with step-list body, handle `h`, adapter field names, no arm for the six §3.4 identities; op table (`method` per op, `composite-only` for `side_effect_recorded`) and the `scripts/sdk-host-call-coverage.py` surface check by import; `TestMain` `expected_unsupported` rules; `log` boundary `slog.Handler`.
- `TestD0KnownPositive` on `durable-call`; `durable-poll-child` `d0` case with a `completed` child seed checked by `answer@1`.
- K3 rows → `required` in `tests/hostcalls/calls.json` with 17 whole case files (14 WIT, 3 core-only; ~30 cases), published together.
- Remaining §6.2 S1b-2 fixtures; §8 falsification observations and red-before evidence; full selected Go leg on a fresh invocation.
- Done-when: Go K3 green with the four declared unsupported identities earning no credit; `TestD0KnownPositive` passes; `durable-log` credits only from non-bracket dispatches; fixtures owned here produce named violations and clean twins pass.
- **Not:** S2–S8; any engine change (except §9 stop-handoff if the `d0` prediction fails — filed, not merged); S1b-2a work; design docs.

## Files

`tests/hostcalls/`, `changelog.d/4193-s1b-2b-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Run the full selected Go leg and the §8 falsification/red-before set; per-dialect DSN rules where DB-backed (per dialect with only that DSN, skips read, `scripts/skip-ledger.d/` fragments); mutation evidence; run the repo's tree-scanning guards before the first push. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: guest/op table against the design; K3 rows published with whole files; the four declared unsupported identities earn no credit; no later-slice code; no engine change.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.

## Plan-review decisions (redraft, coordinator, 2026-12-18) — adopt in the plan, do not reopen

The round-3 plan review (artifacts `review-plan-round3-d33d3fba-*.md` and `review-plan-round3-8363efd5-*.md` at `task_state/cleat-4193-s1b-2b-go-guest-k3/artifacts/`) selected 0 BLOCKER/0 SHOULD_FIX but its artifacts carry these findings; the redraft settles them:

1. **`log` boundary recorder (BLOCKER):** follow design §3.5/§3.2 — the `log` boundary is the engine's logger over an `slog.Handler` that appends each record carrying `source=workflow`; on replay `DurableLog` returns before logging, so a handler records zero accesses, which is `durable-log`'s `R.recorded`. Do NOT make `runner.LogAccesses` authoritative for the `log` boundary and do NOT drop the `slog.Handler`; one recorder only (keep `LogAccesses` out of the effects path or delete it). Drop that deviation from the plan. Note: a single-step `[log]` case replays nothing (empty history, so no replay) — a case needs a recording step after the log step for the replay to be a real replay.
2. **`partial`:** do not detect a narrowed run by `flag.Lookup("test.run") != nil` (always non-nil in a test binary). Use the value: `flag.Lookup("test.run") != nil && flag.Lookup("test.run").Value.String() != ""` (after `flag.Parse`), in `TestMain`.
3. **`unsupported` first:** once a tuple's status is established as `unsupported` (the guest's credited-step outcome on fresh/replay, or the import list on `d0`), evaluate NO want-side assertion — not only the token check; `ApplyUnsupported` is the only rule that then decides `unsupported` vs `fail`. `TestUnsupportedBeforeTokens` covers the whole skip, not just the token half.
4. **Credits and `layer`:** the leg evaluates the credit rule for every case's `credits` (outcome, step, `layers`) with `guard.EarnCredit`, records a `guard.CreditResult` per credit including the result file's `layer` field, and a test shows a wrong recorded layer is named. Add this step to the plan's driver list and tests.
5. **Mutation (b) (omitted replay):** replace with a performable mechanism — either a guest input flag like `noBrackets` that makes the arms skip the host call (the replay trace then differs at a named token) or a runner-side omission of the case's replay run (the leg completeness check fails naming the case/replay); state the mechanism, the case and the expected failing line. The guest cannot tell fresh from replay, so "call h.Now again on replay" is not a mutation.
6. **Polls' not-found outcome:** reconcile the plan's `ok` + `empty: true` mapping for `poll_cancellation`/`poll_signal`/`poll_update` with design §3.4's `not_found`/`rejected` kinds (the component/core host answer is one string, `""` = not found); state the reconciliation and record it as a deviation if kind names differ, so shared case files are consistent across SDKs.
7. **Nits to fold in:** state the guest input field `noBrackets` (§1.2, merged `ProbeGuest(nonce, noBrackets)`); replace "`returns`" with the real `guard.CaseFile` field (`want.shape` etc. — decoder is DisallowUnknownFields); number/date the plan header; add the leg-side failure-surface fixture (design §6.2 S1b-2) noting `TestUnsupportedAndFailureSurface` already covers the aggregate half; `poll_child` empty-field rule; `$from` non-ok answered as the merged `ResolveFrom`/`TestFromOfARaisedStepIsUnmeasured` does; `TestLegHelperLosesItsTarget` duplicates merged `TestExpectedSetHelperLosesItsTarget` (mutation (i) names it); the wasmtime archive is not a `t.Skip` precondition (the package does not build without it) — only `python3` and guest-building `go` are; the positive-control command must not set `partial: true` (do not pass `-run` to the control or account for it); `cleat_fetch`/`cleat_defer_phase` have ops `fetch`/`defer_phase` in `calls.json` — say the no-arm decision on that basis.
