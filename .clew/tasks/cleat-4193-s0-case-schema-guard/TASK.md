cleat#4193 S0: cross-SDK conformance case schema, inventory and guard (no guest)

## Why this task exists

Slice S0 of `docs/design/cross-sdk-conformance.md` §8 (the slice table) — the first slice of the one conformance suite per host call, run against every SDK (issue cleat#4193). The design is merged (docs/design/cross-sdk-conformance.md, PR #5054, commit 1f85b189). S0 builds the ground the later slices read: the case schema, mode table, outcome vocabulary, identity universe, the pending inventory, the milestone derivation, and the guard's tree rows that read only those, plus their self-test. No guest and no case file are on the tree after this slice.

## For this task (read the design first: §3 case model, §4 coverage table, §6 guard and §6.2 fixtures, §6.4 milestones, §8 S0 row)

Implement the S0 slice row of §8 exactly; the row, §6.2's rows whose Written-in column names S0, and §6.4's milestone table are the specification:
- A Go package under `tests/hostcalls/` (new; the design's guard package and inventory — read the design for the package paths and names it uses) with: the case schema (credits with step paths, no targets; `codes` with the per-code tokens; per-mode traces with `omitted`; no `modes`; no step spec or D slot, those are call-table fields from S1b-1); the mode table; the outcome vocabulary; the identity universe; `inventory.json` with every identity `listed pending`, every `leg` pending, `expected_unsupported` empty for every SDK; the milestone derivation (§6.4); the guard's tree rows that read only the surface, the inventory, case files and the milestone; and their self-test.
- The §6.2 fixtures whose Written-in column is S0, at both milestones, each producing its named violation by text and its clean twin none; the gated-milestone fixture rows (e.g. `covered` with no O, a tier-1 leg pending, an `expected_unsupported` entry that disagrees with the inventory).
- The §4 surface differences (C# `wait.txt`; surfaces Rust 77, Python 69, Go 49) become inventory rows with their reasons.
- Done when (S0 row): at the inventory milestone the guard passes on the tree; it fails on an export added to a copy of `engine/imports.go`; every S0 fixture produces its named violation and its clean twin none. No guest, no case file, no runner.

Files: new Go package under `tests/hostcalls/` (guard, inventory.json, fixtures, tests), `changelog.d/4193-s0-*.md` (or a `no-changelog:` line if the guard classifies it so), plus any file the design's S0 row names. Not: S1a, S1b-1, any guest, any case file, the engine, other SDKs, the design document.

## Acceptance
- `Refs #4193` on its own line; READY PR; body with summary, verification (red-before per fixture/guard assertion, mutant evidence), Deviations (or none), Not done; per-dialect tests with only that DSN and skips read; skip-ledger fragments for any skipping test; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
