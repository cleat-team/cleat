Coordinator-dispatched leaf task (owner approved option A, 2026-12-19): the in-tree half of cleat#5156 only.

## Scope

Declare `hostcalls aggregate` a required status context on develop in the two hand-maintained copies of the list (`tiers.yaml` `required_contexts` and `.github/required-checks.txt`), refresh the now-stale pending-protection comments (the three TypeScript Tier 2 contexts went live on develop's branch protection 2026-12-19; live count is 38), and update the stale comment above the `hostcalls-aggregate` job in `.github/workflows/hostcalls.yml`. No workflow behavior, job, trigger or step changes. No GitHub API calls; no branch-protection changes.

## Files

`tiers.yaml`, `.github/required-checks.txt`, `.github/workflows/hostcalls.yml` (comment above the hostcalls-aggregate job only), plus any other single file that literally enumerates the required contexts or pins their count and must change for its own guard to pass (name it in the PR body; no other files).

## Tests and safety

Run `python3 scripts/check-required-contexts.py`, `python3 scripts/check-workflow-guards.py`, `python3 scripts/check-required-contexts.py --report`, and the self-tests those scripts document; report any unrun check UNMEASURED with reason. Do not use an admin token: the live half of the checker is expected to report it cannot read protection (on CI GITHUB_TOKEN cannot read it either). No dialect-gated tests and no Go test run are needed for a config/comment-only change; run `git diff --check`. Never weaken a guard to make it pass; if a guard legitimately must learn the new context or the changed counts, say so and name the edit in the PR body.

## PR

READY PR; `Refs #5156` on its own line; `Closes nothing.`; body carries Summary, Verification (script outputs), Deviations (or none), Not done (the GitHub branch-protection half — coordinator follow-up after merge, held until after the 0.8.0 RC1 freeze), and the `no-changelog:` line only if the changelog guard asks (no shipped path changes). Trailers contiguous and last. Merge by the agent; never merge on red.
