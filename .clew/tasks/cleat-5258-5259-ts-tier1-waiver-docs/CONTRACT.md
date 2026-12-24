Owner waivers and claim corrections from the 0.8.0 hostile review (cleat#5258, cleat#5259, S3): record the owner's acceptance of TypeScript's pending conformance rows as tier 1, document the library-install capability-bypass waiver (follow-up cleat#5260), correct six 0.8.0 changelog fragments that contradict later merges, and fix the stale README CLI paragraph. Base: current `develop` (includes #5252). Owner disposition 2026-12-24: "do more waivers"; fix before RC1. Docs/changelog only.

## Scope

S3: record the TypeScript tier-1 waiver in `tiers.yaml` D-TS and `LANGUAGE_SUPPORT.md` (exact pending-identity and expected-gap lists with their open issues; S8 bar advisory; bindings-vs-conformance wording; clarify `known_failures_allowed: false` against Python's six §7.5 entries). S5: add library install to `docs/how-to/deploy-workflows.md`'s bypass list with bounds and the owner waiver, citing #5260. S7: correct the six fragments named in #5259. S10: rewrite `README.md:244-248` per #5259. Done when the documents state what 0.8.0 ships, the doc/changelog guards pass, and the PR is green.

**Not:** any code change, `docs/design/cross-sdk-conformance.md` (the S4 task owns it), other hostile-review findings.

## Files

`tiers.yaml`, `LANGUAGE_SUPPORT.md`, `README.md`, `docs/how-to/deploy-workflows.md`, `changelog.d/4193-s4d-k4-lifecycle-cases.md`, `changelog.d/4193-s3c-k1-cron-plugin-cases.md`, `changelog.d/4193-s4c-k2-wait-cases.md`, `changelog.d/4183-typescript-host-drain-continues.md`, `changelog.d/5211-typescript-host-text-defer-id-bigint-timeout.md`, `changelog.d/5212-typescript-continue-as-new-returns.md`. No other file without a recorded deviation.

## Parallel wave (coordinator, 2026-12-24)

Runs with four sibling hostile-review fix tasks (#5253, #5254, #5255/#5256, #5257). Files are disjoint; coordinator resolves any union conflict. Do not edit another task's files or reformat shared files.

## Tests and safety

Run `scripts/check-doc-consistency.sh`, `scripts/check-changelog-fragments.py`, `scripts/check-workflow-guards.py`, `scripts/check-required-contexts.py --self-test` (and its default run, reporting the expected live half), `scripts/check-typescript-tier.py`, and any Go test that reads these documents, before the first push; report unrun checks UNMEASURED with reason. Never delete files this task did not create; check the low-disk marker before heavy work. Reviewers read: the pending/expected lists against the inventory and aggregate output; each fragment's claim against the later PRs; the README against cli.md/deploy_dsn.go; the bypass bounds against engine/store_library.go and the claim-time backstop.

## PR

READY; `Closes #5258`, `Closes #5259`, `Refs #4185`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
