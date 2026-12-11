cleat CI: path-scope Release Dry Run and Cluster Integration Tests — docs-only PRs skip the work but the check still reports

**Only the part under "For this task" is yours.**

**Scope, first line: `.github/workflows/ci.yml` plus ONE classifier script under `scripts/` with a `--self-test` — no other workflow, no ruleset, no tests. This is a workflow-file change: the diff gets a human read before enqueue. Every required check must still report on every PR; if your design would rename one or make one not report, STOP — the ruleset edit is the owner's. This is not a serial-hold task; stop only if an open PR is editing ci.yml or your classifier's path. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

`Release Dry Run` (70-minute cap; max 26.4 m measured; **not** a required check) and `Cluster Integration Tests` (40-minute cap; 13m45s; **required**) run on every PR, including a docs-only change that cannot affect either. A docs-only PR should not spend those minutes, but the required check must still report (a required context must report success on every PR and merge_group; a `skipped` context beside no `success` twin leaves the PR un-mergeable — the file records this at cleat#3958).

**READ at your head, and quote what you find:** both job definitions (their `if:` expressions, `edit-gate` fast paths, steps); how `edit-gate` and the existing classifiers/helpers decide "skip"; the repo's `--self-test` pattern (`scripts/tier-gate.sh`, `scripts/check-*.py`) and any existing path lists (`tiers.yaml`, the changelog fragment guard's list) so you do NOT create a fourth copy of a module list.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs` the CI work on a line of its own, whose body says "Closes nothing."**

1. **The classifier** (`scripts/…`, one file, `--self-test`): given the PR's changed files, answer conservatively whether the PR can affect Release Dry Run or Cluster Integration Tests. The **only skip case**: every changed file is documentation/comment-only AND none lies under `engine/ cmd/ wasm/ plugin/ plugins/ migrations/ packaging/ charts/ k8s/ deploy/ crates/ python-sdk/ packages/ schemas/ .github/ Dockerfile .goreleaser.yml go.mod go.sum scripts/` (read and reuse the existing helpers' lists rather than inventing another). Anything unreadable, ambiguous or new → RUN (fail open). Quote the self-test's cases, including an unknown-path case and an unreadable-input case.
2. **Wire it in**: when not affected, each job still runs and REPORTS SUCCESS with its expensive steps skipped and a message naming the classifier's verdict and the reason. Keep every step's existing `edit-gate` behaviour intact. `Cluster Integration Tests`'s check name stays exactly that.
3. **Prove it end to end**: open a throwaway docs-only PR (one trivial docs change, clearly labelled, closed afterwards — not merged) and paste, from `gh run view --json jobs`, both jobs present and successful with their skipped steps and the verdict message. If a throwaway PR is not possible, say so and name what would measure it.
4. **Measure the normal path too**: this PR touches `.github/`, so both jobs must RUN here — show the shard/job conclusions on this PR as the affected-path evidence.

**Not for this task:** the cache change; sharding; other workflows; the ruleset; touching tests.

## Acceptance

- The classifier and self-test output; the docs-only PR evidence (or UNMEASURED with the reason); this PR's own run showing both jobs run when affected; the check names unchanged; the guard runs; every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
