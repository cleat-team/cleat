The TypeScript failed-call surface: three conformance-gap issues cleared before #4185 (TypeScript tier 1, owner decision 2026-12-23: resolve the 10 TypeScript issues first). Base: current `develop` (includes #5207/#5244 and #5192/#5238). The issues were found by the S5-TS conformance guest and recorded as `known-failures.json` entries citing them; a fix makes the entry stale and the entry is deleted.

## Scope

Resolve cleat#5196 (failed host call reaches the workflow as message text only — no code, no retryable), cleat#5215 (plugin `call_retry` handles the host's refusals itself: code 6 falls back to its own loop, a stop is answered as an error), cleat#5216 (`callHeartbeat` and `callRetry` refuse invalid arguments locally before the host). For each: SDK/plugin fix, or a design record that names the TypeScript surface as intended with a per-SDK conformance expectation; either way delete the TypeScript `known-failures.json` entries for that issue and update the TypeScript inventory rows from measurement. Done when: the three issues' behaviours match the decision, the three sets of known-failure entries are gone, the TypeScript hostcalls leg + aggregate pass, and the PR is green.

**Not:** the other TypeScript issues (#5211/#5212/#5213/#5214/#5218/#5240/#5241), #4185, other SDKs' rows/sections, the design beyond what a record route needs, `CHANGELOG.md`.

## Files

`packages/cleat-ts/index.ts`, `packages/cleat-ts/groups/calls.ts`, `packages/cleat-ts/groups/helpers.ts`, other `packages/cleat-ts/` source only as the chosen route needs (name each in the PR body), `packages/cleat-ts/host-calls.json`/`host-calls.d/` only if the surface changes, `crates/cleat-js-plugin/src/lib.rs`, `crates/cleat-js-plugin/src/groups/calls.rs`, `crates/cleat-js-plugin/src/groups/mod.rs` and the plugin's tests (name any other file), `tests/hostcalls/known-failures.json` (TypeScript rows for these three issues only), `tests/hostcalls/inventory.json` (TypeScript rows only), `tests/hostcalls/cases/*.json` and `tests/hostcalls/runner/`/`guard/` only if the record route needs a per-SDK expectation form (name each in the PR body), `docs/design/cross-sdk-conformance.md` only if a rule or record changes, `ABI.md` only if a host contract sentence is wrong, `packages/cleat-ts/DIVERGENCES.md`, `docs/reference/sdk-api.md` only if the TypeScript reference states the error surface, `changelog.d/`, new test files (name each in the PR body).

## Tests and safety

Run the TypeScript hostcalls leg and the aggregate as the workflow runs them, Go plugin tests, the TypeScript SDK tests, `go vet ./...`, and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Every changed rule gets a mutation, shown red for its own reason, restored and verified by content. A known-failure entry is deleted only against a measurement (the tuple must pass; a stale entry fails the guard). No dialect-gated test is expected; if one is added or changed, run per-dialect with only that DSN, read the skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: each of the three issues against the chosen route and the tree; the envelope/refusal/validation code; the removed entries and the measured leg result; the inventory rows.

## PR

READY; `Closes #5196`, `Closes #5215`, `Closes #5216`, `Refs #4193`, `Refs #4185` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
