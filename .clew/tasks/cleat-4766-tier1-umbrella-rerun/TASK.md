cleat#4766: the Tier 1 umbrella reads CANCELLED on a rerun attempt although every shard passed — make the gate's verdict independent of per-attempt needs state

**Only the part under "For this task" is yours.**

**Scope, first line: the Tier 1 gate's verdict path — `.github/workflows/tier1-gate.yml`'s `tier1` umbrella job and, if you split the verdict into one, a `scripts/` helper with a self-test. **This pushes a `.github/workflows/` change, which the agent's token cannot push: commit, attempt the push, and if it is refused STOP with the branch, the full sha, the exact refused command and the PR body you would open — the owner lane pushes and opens it. Do not force, amend or squash.** This is not a serial-hold task; stop only if an open PR is editing a file this task must edit.

## Why this task exists

On PR #4765 (head `4ea137bd`) every shard and the aggregate step passed, then the run was marked `cancelled` with no failing step; a `gh run rerun --failed` started the umbrella at 01:20:26 after all shards had finished, it produced only runner-setup output, and was cancelled at 01:25:41 — its 5-minute timeout. A CANCELLED required check is not success, so a fully green head became unmergeable (cleat#4428's shape landing on the gate itself). The timeout was since raised to 10 minutes (commit `37d5cad1`) — that is INSURANCE, NOT THE FIX, and the workflow's own header says so.

**READ at your head, and quote what you find:** the `tier1` job (its `needs`, `if: always()`, the steps that echo `needs.*.result`, the acceptance arithmetic, `timeout-minutes: 10` and its comment); `scripts/tier-gate.sh`; how `needs` results behave on a `rerun-failed-jobs` attempt (GitHub docs: a job not rerun has no conclusion *in that attempt*); run 47231572624 attempt 2's job log. Record which of the issue's candidate fixes you adopt and why the others do not fit.

## For this task

**Deliverable: ONE commit (or two: workflow + script) whose PR closes #4766, `Closes #4766` on a line of its own.**

1. **Remove the dependence on per-attempt `needs` state.** The verdict must answer "did every required shard succeed in this RUN", derived from the run's jobs across attempts — e.g. `gh api repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest` (each job's latest attempt result), or a script that folds the run's jobs by name. `needs` may still order the job on a fresh run; the VERDICT must not rest on `needs.*.result` being populated in the current attempt.
2. **Keep every existing rule**: merge_group's skipped shards read as pass only on merge_group; `skipped` on pull_request is a failure; the edit-gate fast path still reports success; the advisory behaviour is unchanged.
3. **Make the verdict testable.** Put the decision in a script if it is not already, give it `--self-test` with fixtures that reproduce the incident: attempt 1 all shards success; attempt 2 where `needs` is empty/`skipped` but the run's jobs show every shard success → verdict pass; a real failure in any shard → verdict fail; merge_group skipped → pass; pull_request skipped → fail. Quote the self-test output.
4. **Prove the workflow's own required-check shape stays intact**: every job the ruleset requires still reports on pull_request and merge_group (`git grep`/the repo's workflow guard), and the YAML passes the repo's workflow checks (name them and their output).

**Not for this task:** raising timeouts further as the fix; the shard jobs' contents; anything outside this gate.

## Acceptance

- The adopted fix and why; the self-test fixtures and output; the workflow guard runs; the push attempted and its outcome (pushed, or the stopped owner-lane report with the full sha and the exact refused command); every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
