cleat CI: cache the six heavy Go jobs and shard Cluster Integration Tests under its existing required check

**Only the part under "For this task" is yours.**

**Scope, first line: `.github/workflows/ci.yml` only — no scripts/, no other workflow, no ruleset. This is a workflow-file change: the diff gets a human read before enqueue, and a required check's NAME must not change (if your design needs that, STOP and say so — the ruleset edit is the owner's). This is not a serial-hold task; stop only if an open PR is editing ci.yml. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

Two measured problems in `ci.yml`: six of the twelve `actions/setup-go@v7` steps set `cache: true` and six do not — including every `test-go` leg, `test-go-commands`, `test-go-crash`, `Release Dry Run`, `Cluster Integration Tests` and `setup-wasmtime-e2e`; and the file's own comment names cluster as the longest job ("`Cluster Integration Tests` at 13m45s … which is the next thing to shard"). The lint-era objection to caches applies only where a check's PASS depends on a hit (the file records setup-go v7 vs v5 keys and the branch-only seeding rule). Here a miss costs wall time, never correctness.

**READ at your head, and quote what you find:** the six cached and six uncached setup-go blocks; the lint-era cache story (around the `lint-go` timeout comment) and the sharding comment at the `test-go` job; the `Cluster Integration Tests` job (its steps, its 40-minute cap, its `edit-gate` fast path); tiers.yaml's `required_contexts` entry for it; `scripts/check-workflow-guards.py` and `scripts/check-workflow-concurrency.sh`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs` the CI work on a line of its own, whose body says "Closes nothing."**

1. **Add `cache: true` to the six uncached setup-go steps** (the jobs named above). In each, a cache miss must only cost time: no step's pass may depend on a hit, and no `--timeout` may be the only thing standing between a cold run and a red. State this in the change where a reader will see it.
2. **Say what the first runs look like:** the new keys are cold until `develop` seeds them (GitHub writes caches only from the default branch), so the first develop run is cold and that is expected. Do not claim a speedup from a PR run.
3. **Shard `Cluster Integration Tests`** beneath the existing name: add shard jobs and a summary job that keeps the check named **Cluster Integration Tests** reporting on every PR (including the edit-gate fast path — a required context must still report success on a body edit; read cleat#3958's rule in the file). Each shard must run its own database services and clean up. If the suites cannot be partitioned safely, say why and stop.
4. **Measure**: per-job durations from `gh run view <id> --json jobs` (startedAt/completedAt) for (a) a recent `develop` push run with the old workflow, and (b) this PR's run with the new one; the cluster shards' wall time against the 13m45s baseline. Quote both.

**Not for this task:** other workflows; the ruleset; changing any required check's name; touching tests.

## Acceptance

- The two changes; the cold-cache statement; the durations before/after and the cluster shard time; the workflow guards' output; the branch pushed and the PR READY; every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
