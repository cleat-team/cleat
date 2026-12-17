# Contract: cleat#4193 S1b-2a — conformance runner foundations and S1a classifier agreement

The base is current `develop` (S0 #5121, S1a #5123, S1b-1 #5129). The PR targets `develop`. Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.3–3.6, §5.2–5.4, §6.1–6.5, §7.4–7.5, §8 S1b-2 row), `task_state/cleat-4193-s1b-2-runner-go-guest/artifacts/exploration.md` and `plan-draft.md`, and the merged `tests/hostcalls/` package before planning.

## Scope

- Runner foundations: shared guard derivation (targets/applicability/modes) with `ExpectedSet`; deterministic expected/terminal result types and artifact freshness; status and ledger checking; `CheckResults` library + evidence fixtures; reusable Wasmtime execution; keyed promise/child fakes with write logs (Postgres-equivalent reads on unknown ids); boundary access logs; host seeds, pinned `S0`, child completion instant (`GetChildCompletedAtMs`) and read-back; token labels and both-layer token building from the S1a trace (result file `layer`); bracket probe + known-positive; replay modes `recorded`/`reenter`/`diverge`; guard split `guard.CheckTree`/`guard.CheckResults`; D0 template pieces and pure/model controls without the Go guest; the §6.2 S1b-2 fixtures these facilities own.
- S1a classifier correction in `engine/hostcalltrace_sources.go` for the three measured discrepancies (`wit:durable-release-lock`, `wit:durable-register-update-handler`, `wit:durable-delete-cron` per `exploration.md`): never-refuse specs with ordinary after-suspend answers, and the void DeleteCron no-result-slot path. Both false rows stay; no runner-side replacement classifier; no other engine file.
- Done-when (2a): inventory-milestone guard passes with all K3 rows still pending (no case files); `CheckResults`/fixtures pass; both real numeric paths exercised; real-tree `returns_word` agreement on every row and the flipped `durable-run-detached` control failing naming the identity and both derivations; owned §6.2 fixtures produce named violations and clean twins pass.
- **Not:** Go script guest, op table/surface check, `TestMain` expected_unsupported wiring, K3 rows → `required` or case files, `TestD0KnownPositive` with the Go guest (S1b-2b); S2–S8; any other engine file; design docs.

## Files

`tests/hostcalls/`, `engine/hostcalltrace_sources.go`, `engine/hostcalltrace_test.go`, `changelog.d/4193-s1b-2a-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Run the classifier red-before (the three discrepancies) and the flipped-detached control; the owned §6.2 fixtures; per-dialect DSN rules for any DB-backed test (run per dialect with only that DSN, read skips, add `scripts/skip-ledger.d/` fragments); red-before/mutation evidence; run the repo's tree-scanning guards before the first push. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: the runner/CheckResults against the design; the classifier correction (no row flipped, no behaviour change outside test-only trace classification); no K3 case files or later-slice code.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
serial-after: cleat-4202-per-type-memory-limit

The line above is the preflight allowance only for the parked 4202 parent task's broad `engine/*` pattern; the two engine files this task edits (`engine/hostcalltrace_sources.go`, `engine/hostcalltrace_test.go`) are not edited by 4202's remaining work (its deploy child and merged runtime/storage/core-metric). Do not hold on other 4202 files.
