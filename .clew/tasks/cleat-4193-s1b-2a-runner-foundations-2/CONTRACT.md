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

## Contract revision (coordinator, 2026-12-17, after plan_review impasse on run 53509f37)

The round-3 plan review: reviewer 2 (glm) PASS; reviewer 1 (deepseek) 2 BLOCKER + 5 SHOULD_FIX. The plan is adopted, subject to these corrections the next plan must make:

- **Real-tree classifier agreement population (BLOCKER, P1).** The plan's sentence "20 rows today, 18 agree before, 3 identities disagree" cannot describe one set. Reconcile it: there are 20 numeric (`u64`/`s64`) `returns_word` rows; 18 agree before; **two** numeric rows disagree (`wit:durable-release-lock` s64, `wit:durable-register-update-handler` u64); `wit:durable-delete-cron` is **void** (outside the 20). The P1b void fix must have its own regression — exercise the real `delete-cron` callback path or a fixture that fails closed without the fix — because a loop over numeric rows never reaches it. Also derive the numeric-row count independently of the classifier's own WIT matcher.
- **P1b fail-closed rule (BLOCKER).** Do not discard the word flag on any `layout == ""`. State why discarding is safe for the void callback (no result slot: `setResultU64` returns before writing/tracing) and make the rule fail-closed when a second void host call appears (keyed on the identity/known no-result-slot property, with a control for a future void call that should read as a stop, mirroring P1a's fail-closed discipline).
- **SHOULD_FIX items to take:** decide the `guard.ExpectedSet` bridge to `caseTargets`/`caseModes` (capture vs refactor; never copy format strings); give `Tuple` its canonical order and duplicate key; give the runner package `//go:build cgo` (or keep one package per design §7.1); §6.2 fixtures 42 (`covered with a known failure`) and 45 (`no passing credit`) get expected text and clean twin (or move to Not done with reason); point the stale 158-byte `exploration.md` at the prior task's exploration of record; state the `wit:<name>` key construction from `calls.json`; name the existing receiver branch for `execSession.step`; allow deletion-style mutations with expected text where a zero value cannot express them (restore-today's-classifier; remove the void discard).

The engine files `engine/hostcalltrace_sources.go` and `engine/hostcalltrace_test.go` remain the authorized S1a classifier correction; `serial-after: cleat-4202-per-type-memory-limit` remains the preflight allowance for the parked 4202 parent's broad `engine/*` pattern only.
