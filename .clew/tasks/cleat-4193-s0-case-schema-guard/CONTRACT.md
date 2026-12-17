# Contract: cleat#4193 S0 — the conformance case schema, inventory and guard's tree rows

The base is current `develop`. The PR targets `develop`. Read issue cleat#4193 and `docs/design/cross-sdk-conformance.md` in full, especially §3 (case model), §4 (coverage table), §5.4 (brackets/credits), §6 (the guard) with §6.2 (fixture table: rows whose Written-in is S0) and §6.4 (milestones), and the §8 S0 slice row before planning. The S0 row and the S0 fixtures are the specification.

## Scope

- New Go package under `tests/hostcalls/` per the design: case schema (credits with step paths, no targets; `codes` with per-code tokens; per-mode traces with `omitted`; no `modes`; no step spec or D slot), mode table, outcome vocabulary, identity universe, `inventory.json` (all identities `listed pending`, every `leg` pending, `expected_unsupported` empty for every SDK), milestone derivation (§6.4), the guard's tree rows reading only surface/inventory/case files/milestone, and their self-test.
- Every §6.2 fixture whose Written-in column is S0, at both milestones: named violation by text and clean twin none, including the gated-milestone rows (covered with no O; a tier-1 leg pending; an `expected_unsupported` entry disagreeing with the inventory).
- §4 surface differences (C# `wait.txt`; Rust 77, Python 69, Go 49) become inventory rows with reasons.
- Done when: at the inventory milestone the guard passes on the tree; fails on an export added to a copy of `engine/imports.go`; every S0 fixture fires as named; no guest and no case file on the tree.
- **Not:** S1a, S1b-1, any guest, any case file, any runner, the engine, other SDKs, the design document.

## Files

New Go package under `tests/hostcalls/` (guard, `inventory.json`, fixtures, tests), and any other file the S0 row names; `changelog.d/4193-s0-*.md` or a `no-changelog:` line if the guard classifies it differently. Nothing else without a recorded deviation.

## Tests and safety

- Record every fixture's red-before (the guard on the fixture must fail by its named text; clean twin passes). Run the tree-scanning guards the repo names (testdata fixtures, t.Skip and doc-claim guards that targeted tests miss) before the first push. If any test skips, read the skips per dialect and add its `scripts/skip-ledger.d/` fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: schema completeness against §3, inventory universe against §4, fixture table S0 rows and both milestones, and that no guest/case file is on the tree.

## Other

- `Refs #4193` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
