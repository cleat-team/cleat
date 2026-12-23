TypeScript members that JSON-encode their argument refuse a payload of exactly the host's limit (cleat#5241) and cannot send malformed text (cleat#5218): two conformance-gap issues cleared before #4185 (TypeScript tier 1, owner decision 2026-12-23: resolve the 10 TypeScript issues first). Base: current `develop` (includes #5207/#5244 and #5192/#5238). Both were recorded as `known-failures.json` entries citing the issues; a fix makes the entry stale and the entry is deleted.

## Scope

Resolve cleat#5241 and cleat#5218 by ONE consistent route: let the affected TypeScript members accept pre-encoded text (as `callRaw` does), or record the TypeScript value-taking surface in the design with the per-SDK conformance expectation (adding the per-SDK form if the suite lacks it, else choose the fix). Apply to all 11 members #5241 lists and the two #5218 names. Delete the affected TypeScript `known-failures.json` entries (22 + 2) against a measurement and update the TypeScript inventory rows. Done when: the route is implemented and tested, the entries are gone, the TypeScript hostcalls leg + aggregate pass, and the PR is green.

**Not:** the other TypeScript issues (#5196/#5215/#5216/#5211/#5212/#5213/#5214/#5240), #4185, other SDKs' rows/sections, `CHANGELOG.md`.

## Files

`packages/cleat-ts/index.ts`, `packages/cleat-ts/groups/*.ts` (calls, children, detached, signals, schedules, plugins, helpers — only those the route needs; name each in the PR body), `packages/cleat-ts/host-calls.json`/`host-calls.d/` only if the surface changes, TypeScript SDK tests, `tests/hostcalls/known-failures.json` (TypeScript rows for #5241 and #5218 only), `tests/hostcalls/inventory.json` (TypeScript rows only), `tests/hostcalls/cases/*.json` and `tests/hostcalls/runner/`/`guard/` only if the record route needs a per-SDK expectation form (name each), `docs/design/cross-sdk-conformance.md` only if a rule or record changes, `packages/cleat-ts/DIVERGENCES.md`, `docs/reference/sdk-api.md` only if the TypeScript reference states these member arguments, `changelog.d/`, new test files (name each in the PR body).

## Tests and safety

Run the TypeScript hostcalls leg and the aggregate as the workflow runs them, the TypeScript SDK tests, `go vet ./...`, and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Every changed rule gets a mutation, shown red for its own reason, restored and verified by content. A known-failure entry is deleted only against a measurement (the tuple must pass; a stale entry fails the guard). No dialect-gated test is expected; if one is added or changed, run per-dialect with only that DSN, read the skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the chosen route against #5241/#5218; the public surface of the changed members; the removed entries and the measured leg result; the inventory rows; nothing from the Not list.

## PR

READY; `Closes #5241`, `Closes #5218`, `Refs #4193`, `Refs #4185` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
