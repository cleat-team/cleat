# Contract: cleat#4193 S1b-1 — the call table and its guard checks (no runner, no guest)

The base is current `develop` (includes S0, PR #5121 merged 20:32Z, and S1a, PR #5123 merged 20:25Z). The PR targets `develop`. Read cleat#4193 and `docs/design/cross-sdk-conformance.md` in full (§3.2, §3.3, §3.4, §3.8, §6.1–6.5, the §6.2 rows whose Written-in is S1b-1, and the §8 S1b-1 row), plus the existing `tests/hostcalls/` package, before planning.

## Scope

- `tests/hostcalls/calls.json` written whole: one row per WIT function and per core-only export, with `class`, `identities`, `ops`, `step`, `d_slot` (including `when` for the two custom conditions) and `returns_word` (`true`/`false` on every `u64`/`s64` row, absent elsewhere), all read from the tree with §3.2's commands; K1–K4 `pending: written in slice S1b-2/S3/S4 #4193`; K5 `permanent:`; `unclaimed_specs` `{}`.
- The guard's call-table checks and the case-file checks that read the table (§6.1): identities once/in U, ops once, `step` and spec claim, `d_slot` by its `by`, required iff a case file exists, case applicability, per-ABI floor, handles, `when`.
- The §6.2 fixtures whose Written-in column is S1b-1, each its named violation by text and its clean twin none, including the helper-loses-its-target control's guard half.
- Go's `expected_unsupported` in `tests/hostcalls/inventory.json` for the six §3.4 identities (`core:cleat_uuid`, `core:cleat_json_parse`, `core:cleat_json_stringify`, `core:cleat_interrupt_requested`, `core:cleat_fetch`, `core:cleat_defer_phase`), each quoting `notDeclaredForGo` (`wasm/hostfunctions_completeness_test.go:18`) and carrying cleat#5125, and the same issue on those six identities' `listed pending` inventory entries.
- Done-when from the §8 S1b-1 row, including the export-added-to-`engine/imports.go` copy control failing by name.
- **Not:** runner, Go guest, `cases/` files, `ExpectedSet`, the real-tree `returns_word` agreement check (S1b-2), the `CheckTree`/`CheckResults` split, any later slice (S1b-2, S2, S3, S4, S5, S6, S7a, S8), any engine change.

## Files

`tests/hostcalls/calls.json`, `tests/hostcalls/guard/`, `tests/hostcalls/inventory.json`, `changelog.d/4193-s1b-1-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Every S1b-1 §6.2 fixture produces its named violation by text and its clean twin none; the export-added control fails the call-table check by name. Run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency, migration guards) before the first push. These tests read the tree and are database-independent: if any test skips, read the skips and add skip-ledger fragments for them. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: the call table against §3.8 field by field and §3.2's reading commands; every `returns_word` value against the layout rule; the six Go entries quoting `notDeclaredForGo` with cleat#5125 and matching their inventory `pending:` entries; that no later-slice code slipped in.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
