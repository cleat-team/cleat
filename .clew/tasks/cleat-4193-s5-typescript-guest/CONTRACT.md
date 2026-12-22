# Contract: cleat#4193 S5 — TypeScript conformance guest

serial-after: cleat-4193-s4-k2-k4-go-python

The base is current `develop` **after S4 has merged**. The PR targets `develop`. Read cleat#4193,
`docs/design/cross-sdk-conformance.md` (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6, §7.1–7.5, §8 S5 row), the
merged `tests/hostcalls/` tree and the TypeScript SDK's bindings before planning.

## Scope

- The TypeScript script guest (~350 lines) under `tests/hostcalls/testdata/guests/typescript/` with its build
  glue; the thin guest per §5.2 for every op the call table has on its ABI.
- Its `failure_surface` (setup as `typescript-tier2.yml`; `failure_surface: text` with `failure_gaps` and the issue it files), `ambient.outside` set and in-step patterns, op-table `method`s,
  `expected_unsupported` read from its bindings, and `known-failures.json` rows with exact departures
  (§7.5).
- `.github/workflows/hostcalls.yml`: the `hostcalls (typescript)` leg added (as the go/python legs are;
  trigger, concurrency, edit-gate and aggregate shape unchanged), with its skip-ledger decision;
  `tests/hostcalls/inventory.json`: the SDK's `leg` → `required`, other SDKs' rows unchanged;
  `scripts/sdk-host-call-coverage.py` baseline updated.
- Done when: the `hostcalls (typescript)` leg runs the whole table in the aggregate and its bracket probe
  passes; every tuple passes, is `unsupported` for an identity in its `expected_unsupported`, or is
  listed with exact departures; all legs and the aggregate pass on this PR.
- **Not:** other SDKs, Go/Python row changes, engine changes, design doc, #4184.

## Files

- `tests/hostcalls/testdata/guests/typescript/` (new)
- `.github/workflows/hostcalls.yml` (add the `hostcalls (typescript)` leg only)
- `tests/hostcalls/inventory.json` (this SDK's section)
- `tests/hostcalls/runner/optable.go` (this SDK's own key in `OpTable` only — the op-table `method` rows; `calls.json` carries no per-SDK rows), `tests/hostcalls/known-failures.json` (this SDK's rows only)
- `tests/hostcalls/runner/` or `tests/hostcalls/guard/` only if a fixture for this SDK needs it (name
  any edit in the PR body)
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json`
- `scripts/skip-ledger.d/` only if the skip-ledger decision needs a fragment for the new leg
- `changelog.d/` fragment per repo policy


## Parallel wave (coordinator, 2026-12-21)

This task is dispatched together with the other two S5 guests (`cleat-4193-s5-rust-guest`,
`cleat-4193-s5-java-guest`, `cleat-4193-s5-typescript-guest` — whichever are not this task),
`cleat-4193-s6-csharp-migrate` and `cleat-5164-5165-5166-expressibility` — the owner's instruction
to run the post-S4 work in parallel.
Every task branches from `develop` after S4 and edits only its own files. They share a few hub files
and will meet as merge conflicts when a sibling merges first; the coordinator resolves those by union
at merge time. Keep this task's changes to the shared files append-only and in its own section so the
union is mechanical:

- `.github/workflows/hostcalls.yml` — add this SDK's leg only; do not reorder or edit another leg.
- `tests/hostcalls/inventory.json` — this SDK's object only; do not touch another SDK's.
- `tests/hostcalls/runner/optable.go` — add this SDK's `OpTable` key only.
- `tests/hostcalls/known-failures.json` — this SDK's rows only.
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json` — this SDK's
  entry only.
- `scripts/skip-baseline.txt`, `scripts/skip-ledger.d/` — only a new fragment/line for a new skip.
- `tests/hostcalls/runner/` or `tests/hostcalls/guard/` — only if a fixture for this SDK truly needs
  it; the expressibility task is editing those two directories at the same time, so name any edit in
  the PR body and keep it minimal.

Do not edit another task's files or reformat shared files. If the merge phase reports a conflict
with the base, leave it to the coordinator — do not force-push or rebase over another PR's files.

## Tests and safety

- Run the new leg, the go/python legs and the aggregate command locally as the workflow does, the
  guard/runner tests, every script the S7a row's done-when (1) names, and the repo's tree-scanning
  guards before the first push (skip-baseline/skip-ledger for tag-gated tests or `t.Skip`, testdata
  fixtures, docs consistency); run `go vet`. Report unrun checks UNMEASURED with reason. Never merge
  on red.
- Per-dialect DSN rules only if DB-backed tests are added; none expected — if a test is dialect-gated,
  run per dialect with only that DSN, read skips, add the skip-ledger fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did
  not create; ephemeral loopback containers on unused ports removed on exit; never print/copy
  credentials; check the low-disk marker before heavy work.
- Reviewers read: the guest against §5.2 and the TypeScript SDK's own bindings; the leg against the
  go/python legs and §7.2; `expected_unsupported` and `known-failures.json` against the bindings and
  §7.5; no other SDK's rows changed.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification,
  Deviations (or none), Not done, changelog per repo policy; commits end with trailers contiguous and
  last; merge is by the agent.
