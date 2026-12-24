cleat#5254: fetch the CI path classifier from the base branch, and give Tier 1 Gate's edit-gate --require

Read cleat#5254, findings B1 and S2 in `.coord-notes/clew-dogfood-coordinator/hostile-review-2026-12-21/FINDINGS.md` (hostile review, 2026-12-24), and the code at your base.

B1: every path-gated CI job fetches `scripts/ci-path-groups.py` from `$GITHUB_SHA` (the PR's own merge commit) and runs that copy (`CLASSIFIER_RUN`, `scripts/ci-path-groups.py:469-483`, used in `.github/workflows/ci.yml` at :2346 and 11 more, `multi-db-ci.yml:354,711,1176,1438,1559`, `typescript-tier2.yml:146,425,682`). The `ALL` rule for edits to the classifier lives inside the file replaced; `scripts/ci-path-groups.py`/`.github/workflows/` are not in CODEOWNERS. A PR that edits the classifier can skip gated jobs while they report success. Introduced by cleat#4948. The `hostcalls.yml` edit-gate has the same trust shape (it sparse-checks out `scripts`/`tests` from the PR head and runs the PR's `pr-edit-already-green.py` and reads the PR's `inventory.json`).

S2: `.github/workflows/tier1-gate.yml:396-403` calls `scripts/pr-edit-already-green.py` without `--require`; the default treats a job that never ran as a note (`pr-edit-already-green.py:60-65,110-116`), and `tier1-verdict.py:139-140` reads job-level `skipped` as pass. cleat#5252 added `tier1-typescript-{postgres,mysql,mssql}` to `tier1.needs` (`:1699`); `hostcalls.yml:62-66,105-120` already passes `--require` for exactly this hole.

What to do:
- Take the classifier (and the other trust-root scripts the gates rely on) from a trusted ref — the base branch, never the PR head. Derive the ref for `pull_request` and `merge_group` events from the event payload (e.g. `github.event.pull_request.base.sha` / `github.event.merge_group.base_sha`, or fetch `$GITHUB_BASE_REF`/default branch), state the fail-safe behaviour (a fault runs the jobs, as today), and prove with a self-test/guard that editing the classifier in a PR cannot make a gated job skip. Regenerate the workflows through the generator (`scripts/ci-path-groups.py --write`) and keep `--check`/`--self-test` green.
- Give `tier1-gate.yml`'s edit-gate `--require` for the required jobs (derive from `tier1.needs` the way `tier1-verdict.py` does, or a pinned list kept in step with a guard/self-test that fails if a job in `tier1.needs` has no `--require`). Cover the `edit-gate` skip path on `merge_group` too.
- For `hostcalls.yml`'s edit-gate, fix the same trust shape (its script must come from the trusted ref; the PR's inventory may be read only as data, validated, or the required list taken from the trusted ref) — keep the new-leg behavior working (a PR adding a leg must still run the gate) and say how in the plan.
- Tests: `scripts/ci-path-groups.py --self-test` / `--check`, `pr-edit-already-green.py` self-tests, `tier1-verdict.py --self-test`, workflow guards, and any guard that checks workflow job sets. Mutations per changed rule, red for their own reason and restored by content.
- `changelog.d/` only if the repo's rules ask for one.

Not in scope: the conformance shape/ledger findings, the wasm parse, docs, other findings.
PR: READY; `Closes #5254`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; trailers contiguous and last; merge by the agent; never merge on red.
