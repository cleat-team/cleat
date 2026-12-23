Four TypeScript surface departures recorded by the conformance leg — decoded await/poll/list input values (cleat#5211), continueAsNew never settling (cleat#5212), defer resolving void (cleat#5213), the wait timeout clamped to 2^53-1 ms (cleat#5214): cleared before #4185 (TypeScript tier 1, owner decision 2026-12-23: resolve the 10 TypeScript issues first). Base: current `develop` (includes #5207/#5244 and #5192/#5238). Each is recorded as `known-failures.json` entries citing the issue; a fix makes the entries stale and they are deleted.

## Scope

Resolve cleat#5211, #5212, #5213, #5214 by ONE route per issue — fix the TypeScript SDK (expose the host text; return control at continueAsNew; resolve defer with the id; accept a bigint timeout) or record the TypeScript surface as intended with a per-SDK conformance expectation (adding the per-SDK form if the suite lacks it, else choose the fix) and a `permanent:` inventory reason. Delete each fixed or recorded tuple's TypeScript `known-failures.json` entries (39 total) against a measurement and update the TypeScript inventory rows. Done when: the four issues' behaviours match the decision, the entries are gone, the TypeScript hostcalls leg + aggregate pass, and the PR is green.

**Not:** the other TypeScript issues (#5196/#5215/#5216/#5218/#5240/#5241), #4185, other SDKs' rows/sections, `CHANGELOG.md`.

## Files

`packages/cleat-ts/index.ts`, `packages/cleat-ts/waits.ts`, `packages/cleat-ts/groups/*.ts` (signals, children, schedules, continuation, locks — only those the route needs; name each in the PR body), `packages/cleat-ts/host-calls.json`/`host-calls.d/` only if the surface changes, TypeScript SDK tests, `tests/hostcalls/known-failures.json` (TypeScript rows for #5211/#5212/#5213/#5214 only), `tests/hostcalls/inventory.json` (TypeScript rows only), `tests/hostcalls/cases/*.json` and `tests/hostcalls/runner/`/`guard/` only if the record route needs a per-SDK expectation form (name each), `docs/design/cross-sdk-conformance.md` only if a rule or record changes, `packages/cleat-ts/DIVERGENCES.md`, `docs/reference/sdk-api.md` only if the TypeScript reference states these members, `changelog.d/`, new test files (name each in the PR body).

## Tests and safety

Run the TypeScript hostcalls leg and the aggregate as the workflow runs them, the TypeScript SDK tests, `go vet ./...`, and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Every changed rule gets a mutation, shown red for its own reason, restored and verified by content. A known-failure entry is deleted only against a measurement (the tuple must pass; a stale entry fails the guard). No dialect-gated test is expected; if one is added or changed, run per-dialect with only that DSN, read the skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: each of the four issues against the chosen route and the tree; the changed surface or the recorded rule; the removed entries and the measured leg result; the inventory rows.

## PR

READY; `Closes #5211`, `Closes #5212`, `Closes #5213`, `Closes #5214`, `Refs #4193`, `Refs #4185` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
