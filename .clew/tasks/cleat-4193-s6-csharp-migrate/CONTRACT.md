# Contract: cleat#4193 S6 — migrate C# to the conformance table

serial-after: cleat-4193-s4-k2-k4-go-python

The base is current `develop` **after S4 has merged** (and after S7a's workflow). The PR targets
`develop`. Read cleat#4193, `docs/design/cross-sdk-conformance.md` (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6,
§7.1–7.5, §8 S6 row), the merged `tests/hostcalls/` tree, `packages/cleat-csharp/conformance/`,
`tests/csharp/group_*_test.go` and the C# SDK's bindings before planning.

## Scope

- `conformance_script` under `packages/cleat-csharp/conformance/` with build glue: the thin guest per
  §5.2 for every op the call table has on its ABI; `expected_unsupported` from the C# bindings;
  op-table `method`s; `ambient.outside` set and in-step patterns; `known-failures.json` rows with exact
  departures (§7.5).
- Move each `group_*_test.go` behaviour into `tests/hostcalls/cases/`; retire a `Group*.cs` entry only
  when the table has an equal or stronger row; every deleted C# test traced to a case id in the PR body.
- Add the `hostcalls (csharp)` leg to `.github/workflows/hostcalls.yml` (`csharp-tier2.yml` setup,
  `CLEAT_REQUIRE_TOOLCHAINS=csharp`); set the C# `leg` → `required` in `tests/hostcalls/inventory.json`;
  update `scripts/sdk-host-call-coverage.py` baseline and any workflow guard entry; C#
  `wait-for-event` stays `listed pending`.
- Done when: every C# test deleted is traced to a case id in the PR body; C# `wait-for-event` stays
  `listed pending`; the C# leg is `required`, runs the whole table in the aggregate, bracket probe
  passes, and every tuple passes / is declared `unsupported` / is listed with exact departures; all
  legs and the aggregate pass on this PR.
- **Not:** other SDKs, changing Go/Python rows, engine changes, the design document, #4184.

## Files

- `packages/cleat-csharp/conformance/` (new guest)
- `tests/csharp/` (`group_*_test.go` behaviours moved; `Group*.cs` retired only when an equal or
  stronger row exists)
- `tests/hostcalls/cases/` (the migrated case files), `tests/hostcalls/runner/optable.go` (the C#
  key in `OpTable` only), `tests/hostcalls/inventory.json` (C# section),
  `tests/hostcalls/known-failures.json` (C# rows only)
- `tests/hostcalls/runner/` or `tests/hostcalls/guard/` only if a C# fixture needs it (name any edit
  in the PR body)
- `.github/workflows/hostcalls.yml` (add the `hostcalls (csharp)` leg only)
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json`,
  `scripts/skip-ledger.d/` only if the skip-ledger decision needs a fragment
- `changelog.d/` fragment per repo policy


## Parallel wave (coordinator, 2026-12-21)

This task is dispatched together with `cleat-4193-s5-rust-guest`, `cleat-4193-s5-java-guest`,
`cleat-4193-s5-typescript-guest` and `cleat-5164-5165-5166-expressibility` — the owner's instruction
to run the post-S4 work in parallel. Every task branches from `develop` after S4 and edits only its
own files. They share a few hub files and will meet as merge conflicts when a sibling merges first;
the coordinator resolves those by union at merge time. Keep this task's changes to the shared files
append-only and in its own section so the union is mechanical:

- `.github/workflows/hostcalls.yml` — add the `hostcalls (csharp)` leg only; do not edit another leg.
- `tests/hostcalls/inventory.json` — the C# object only; do not touch another SDK's.
- `tests/hostcalls/runner/optable.go` — add the C# `OpTable` key only.
- `tests/hostcalls/known-failures.json` — C# rows only.
- `tests/hostcalls/cases/` — the expressibility task is editing the K1 and K2/K4 case files' `na`
  entries at the same time: add or edit only the files/rows this migration needs and do not touch
  unrelated `na` entries.
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json` — C# only.
- `scripts/skip-baseline.txt`, `scripts/skip-ledger.d/` — only a new fragment/line for a new skip.
- `tests/hostcalls/runner/` or `tests/hostcalls/guard/` — only if a C# fixture truly needs it; the
  expressibility task is editing those two directories at the same time, so name any edit in the PR
  body and keep it minimal.

Do not edit another task's files or reformat shared files. If the merge phase reports a conflict
with the base, leave it to the coordinator — do not force-push or rebase over another PR's files.

## Tests and safety

- Run the new leg, the existing legs and the aggregate command locally as the workflow does, the C#
  tests touched by the migration, the guard/runner tests, every script the S7a row's done-when (1)
  names, and the repo's tree-scanning guards before the first push (skip-baseline/skip-ledger for
  tag-gated tests or `t.Skip`, testdata fixtures, docs consistency); run `go vet`. Report unrun checks
  UNMEASURED with reason. Never merge on red.
- Per-dialect DSN rules only if DB-backed tests are added; none expected — if a test is dialect-gated,
  run per dialect with only that DSN, read skips, add the skip-ledger fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did
  not create; ephemeral loopback containers on unused ports removed on exit; never print/copy
  credentials; check the low-disk marker before heavy work.
- Reviewers read: the guest against §5.2 and the C# bindings; the deleted-test trace against the case
  files; the leg against the existing legs; no other SDK's rows changed.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done, changelog per repo policy; commits end with trailers contiguous and last; merge
  is by the agent.
