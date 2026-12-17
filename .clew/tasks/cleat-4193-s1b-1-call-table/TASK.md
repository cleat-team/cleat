cleat#4193 S1b-1: the call table and its guard checks, with no runner and no guest

## Why this task exists

Slice **S1b-1** of the cross-SDK conformance design (`docs/design/cross-sdk-conformance.md`, merged in #5054; parent cleat#4193) writes `tests/hostcalls/calls.json` whole and the guard checks that read it. S0 (PR #5121, merged 20:32Z) wrote the case schema, mode table, outcome vocabulary, identity universe, `inventory.json` and the surface guard under `tests/hostcalls/`; S1a (PR #5123, merged 20:25Z) added the engine's test-only host-call trace option. This slice has no runner and no guest.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full — especially §3.2 (classes and the reading commands), §3.3 (the case schema), §3.4 (outcome vocabulary, and Go's six `expected_unsupported` identities), §3.8 (the call table, field by field, and its state table), §6.1–6.5 (what the guard checks, its own controls, the two milestones, its entry points), the §6.2 fixture rows whose Written-in column names S1b-1, and the **S1b-1 row of §8** — and the existing `tests/hostcalls/guard/` package and `tests/hostcalls/inventory.json` before planning.

Then implement slice S1b-1 as the design specifies:
- Write `tests/hostcalls/calls.json` **whole**: one row per WIT function and per core-only export, each with `class`, `identities`, `ops`, `step`, `d_slot` (with `when` for the two custom conditions) and `returns_word` (`true`/`false` on every `u64`/`s64` row, absent on every other row) **read from the tree** with the commands of §3.2 (the four already read in the design: `durable-sleep` `no-refusal`/`D0.suspends`, `durable-await-signals` `spec-default`, `durable-poll-signal` and `durable-poll-child` `no-refusal`/`D3.answers`). K1–K4 rows are `pending: written in slice S1b-2/S3/S4 #4193`; K5 rows are `permanent: <why>`; `unclaimed_specs` is `{}` (every spec is a call's at `199f0636`, §6.4).
- Write the guard's call-table checks and the case-file checks that read the table (§6.1): every identity in exactly one row and in U; every op in exactly one row; `step` and the spec-claim check; `d_slot` checked against its `by` path; `cases` `required` iff a case file exists; case applicability; the per-ABI floor; handles; `when`.
- Write the §6.2 fixtures whose Written-in column names S1b-1, each producing its named violation by text and its clean twin none — including the helper-loses-its-target control's guard half.
- Declare Go's `expected_unsupported` in `tests/hostcalls/inventory.json` for the six identities of §3.4 (`core:cleat_uuid`, `core:cleat_json_parse`, `core:cleat_json_stringify`, `core:cleat_interrupt_requested`, `core:cleat_fetch`, `core:cleat_defer_phase`), each quoting the reason `notDeclaredForGo` (`wasm/hostfunctions_completeness_test.go:18`) gives and carrying **cleat#5125** (already filed), and set the same issue on those six identities' `listed pending` inventory entries.
- Meet the §8 S1b-1 done-when: at the inventory milestone, in the state §6.4's table gives for S1b-1, the guard passes on the tree; adding an export to a copy of `engine/imports.go` fails the call-table check by name; every S1b-1 §6.2 fixture produces its named violation by text; `returns_word` is written for every `u64`/`s64` row from the layout rule.
- **Not:** the runner, the Go guest, any `cases/` file, `ExpectedSet`, the real-tree `returns_word` agreement check against S1a's classifier (S1b-2), the guard split into `CheckTree`/`CheckResults`, or any later slice (S1b-2, S2, S3, S4, S5, S6, S7a, S8); no engine change (S1a already merged).

Files: `tests/hostcalls/calls.json` (new), `tests/hostcalls/guard/` (the call-table and case-file checks and their fixtures/tests), `tests/hostcalls/inventory.json` (Go `expected_unsupported` + the six `pending:` issue refs), `changelog.d/4193-s1b-1-*.md`. Nothing else without a recorded deviation.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the §6.2 fixtures' red-before and clean-twin text evidence, the export-added control, and the tree-scanning guards run before the first push), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
