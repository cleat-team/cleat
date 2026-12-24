B1 and S2 of the 0.8.0 hostile review (cleat#5254): the path classifier is fetched from the PR head (a PR can edit it to skip required suites while jobs report success), and Tier 1 Gate's edit-gate lacks `--require` so the three new TypeScript jobs could be skipped on an old green head. Base: current `develop` (includes #5252). Owner disposition 2026-12-24: fix before RC1.

## Scope

Move the classifier and the gate scripts' trust root from `$GITHUB_SHA` to the base branch / trusted ref everywhere they gate a job; regenerate the workflows; fix `hostcalls.yml`'s edit-gate trust the same way without breaking its new-leg handling; add `--require` to `tier1-gate.yml`'s edit-gate with a guard that every job in `tier1.needs` is covered; tests and self-tests. Done when an edit to the classifier or gate scripts in a PR cannot skip gated jobs, the tier1 edit-gate requires the TS jobs, and the PR is green.

**Not:** other hostile-review findings (#5253, #5255/#5256, #5257, #5258/#5259), product code.

## Files

`scripts/ci-path-groups.py`, `.github/workflows/ci.yml`, `.github/workflows/multi-db-ci.yml`, `.github/workflows/typescript-tier2.yml`, `.github/workflows/tier1-gate.yml`, `.github/workflows/hostcalls.yml`, `scripts/pr-edit-already-green.py`, `scripts/tier1-verdict.py`, their self-tests/tests, `scripts/check-workflow-guards.py` or other workflow-scanning guards and their tests only if a rule/test must change (name each in the PR body), `changelog.d/` only if the repo's rules ask.

## Parallel wave (coordinator, 2026-12-24)

Runs with four sibling hostile-review fix tasks (#5253 crates/engine/tests, #5255/#5256 tests/hostcalls+ABI/design, #5257 wasm, #5258/#5259 docs). Files are disjoint; shared hub files append-only; coordinator resolves union conflicts. Do not edit another task's files or reformat shared files.

## Tests and safety

Run the generator's `--check`/`--self-test`, `pr-edit-already-green.py` self-tests, `tier1-verdict.py --self-test`, `check-workflow-guards.py`, the other tree-scanning guards the change touches, and any Go tests with workflow fixtures before the first push; report unrun checks UNMEASURED with reason. Mutations per changed rule, red for its own reason and restored by content. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the trusted-ref derivation for both event types; fail-safe behaviour when the fetch fails; the `--require` list against `tier1.needs`; the hostcalls edit-gate change.

## PR

READY; `Closes #5254`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
