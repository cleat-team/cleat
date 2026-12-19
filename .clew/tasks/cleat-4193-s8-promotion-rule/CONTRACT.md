# Contract: cleat#4193 S8 — tier promotion predicate

serial-after: cleat-4193-s7a-hostcalls-ci-go-python

The base is current `develop` **after S7a (`hostcalls.yml`) has merged**. The PR targets `develop`. Read
cleat#4193, #4185, `docs/design/cross-sdk-conformance.md` (§3.2, §4, §6.1–6.6, §7.4–7.5, §8 S8 row),
the merged `tests/hostcalls/guard` package, the aggregate command and `inventory.json` before planning.

## Scope

- #4185's bar as a pure predicate over the inventory and results in `tests/hostcalls/guard/` new files
  (no environment reads): no `pending:` entry in K1–K4 for the SDK, no known failure in D0–D2, R or L,
  no `failure_gaps`, no `expected_unsupported` entry — exactly the clauses #4185 and the design state.
- A test with fixtures: each clause missed names its SDK and clause; a tier-2 SDK meeting the bar is
  named as promotable; a tier-1 SDK already promoted; the clean all-meet case.
- Evaluate and print the predicate in the aggregate command for every SDK whose `leg` is `required`,
  naming each SDK's verdict and unmet clauses.
- Do not change any SDK's tier or leg.
- **Not:** tier/leg moves (#4185), S3–S7, engine changes, design doc, the legs' own work.

## Files

- `tests/hostcalls/guard/promotion.go` (new), `tests/hostcalls/guard/promotion_test.go` (new)
- `tests/hostcalls/cmd/hostcalls-aggregate/` (print the predicate; do not rewrite the reconciliation)
- `changelog.d/` fragment per repo policy

## Tests and safety

- Run the guard tests, the aggregate command and both legs as the workflow does, the repo's
  tree-scanning guards before the first push (skip-baseline/skip-ledger for tag-gated tests or
  `t.Skip`, testdata fixtures, docs consistency), and `go vet`; report unrun checks UNMEASURED with
  reason. Never merge on red.
- Per-dialect DSN rules only if DB-backed tests are added; none expected.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: the predicate against #4185 and the design; the fixtures; the aggregate print.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done, changelog per repo policy; commits end with trailers contiguous and last; merge
  is by the agent.
