cleat#4193 S5: the TypeScript conformance guest and its required hostcalls leg

## Why this task exists

Slice S5 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S5
row): the **TypeScript** script guest under `tests/hostcalls/testdata/guests/typescript/`, and its leg added to
`hostcalls.yml` (S7a) as `hostcalls (typescript)` with `leg: required` in `inventory.json`. The leg runs the
whole shared table in the aggregate and its bracket probe passes.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6,
§7.1–7.5, §8 S5 row), the merged `tests/hostcalls/` tree and the Go and Python guests, and the TypeScript
SDK's bindings (`cleat-sdk-typescript` package or `packages/cleat-typescript`) before planning.

- Write the TypeScript script guest (~350 lines): the thin guest per §5.2, its dispatch arms for every op
  the shared call table has on its ABI, brackets, `$from`, `defer` as the design states; build glue
  per the repo's existing TypeScript toolchain path.
- Write its `failure_surface` (setup as `typescript-tier2.yml`; `failure_surface: text` with `failure_gaps` and the issue it files), its `ambient.outside` set and in-step patterns, its op-table
  `method`s, its `expected_unsupported` read from that SDK's own bindings, and its
  `known-failures.json` rows (exact departures per §7.5 — a tier-2 SDK's failing tuples may be listed,
  so a **new** failure blocks and a known one does not).
- Add the `hostcalls (typescript)` leg to `.github/workflows/hostcalls.yml` (same shape as the go/python
  legs; setup as its tier-2 workflow has it; `CLEAT_HOSTCALLS_SDK=typescript`, `CLEAT_REQUIRE_TOOLCHAINS`
  declared), the SDK's `leg` → `required` in `tests/hostcalls/inventory.json`, and the
  `--require` list in the gate step picks it up because it reads `leg`; update any workflow guard
  entry, skip-ledger decision for the new leg, and the coverage baseline.
- Done when: the `hostcalls (typescript)` leg runs the whole table in the aggregate and its bracket probe
  passes; every tuple passes, is `unsupported` for an identity in that SDK's `expected_unsupported`,
  or is listed with its exact departures; the workflow's legs and aggregate pass on this PR.
- **Not:** other SDKs (the other S5 legs, S6); changing Go/Python rows; the design document; #4184.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the
  aggregate matrix for `typescript`; any defect found, filed, with its issue number; the script outputs and
  tree-scanning guards; red-before/mutation evidence), Deviations (or none), Not done, changelog per
  repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
