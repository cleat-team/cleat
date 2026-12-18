# Contract: cleat#4193 S1b-2b — Go script guest, op table and K3 cases

The base is current `develop` **after S1b-2a has merged**. The PR targets `develop`. Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.3–3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S1b-2 row), the merged `tests/hostcalls/` package, and `task_state/cleat-4193-s1b-2-runner-go-guest/artifacts/{exploration,plan-draft}.md` before planning.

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
serial-after: cleat-4193-s1b-2a-runner-foundations-2

The line above is the preflight allowance for the S1b-2a task whose PR #5135 merged at 04:57:42Z while its task row is still in `merge`; S1b-2b's base is develop after S1b-2a, which is exactly what that merge produced. No other overlap.
