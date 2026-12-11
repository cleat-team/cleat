cleat CI: a 4-hour full-matrix workflow, with the per-PR heavy jobs path-gated by one classifier — the jobs still report green with their steps skipped

**Only the part under "For this task" is yours.**

**Scope, first line: `.github/workflows/` (`full-matrix.yml` new; `ci.yml` and the other PR workflows' heavy jobs) plus ONE classifier script under `scripts/` with `--self-test`. No other workflow, no ruleset, no tests, no engine. This is a workflow-file change: the diff gets a human read before enqueue, and every required check must keep reporting on every PR and merge_group — if a design would rename or remove one, or make one stop reporting, STOP and say so (the ruleset edit is the owner's). If `feature/cleat-ci-cache-and-cluster-shard` has merged by the time you edit `ci.yml`, take develop's state as-is; if it merges while you work, merge develop into your branch before opening the PR — do not re-derive its changes. This is not a serial-hold task. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

The PR workflows run breadth on every PR, including jobs a docs-only or narrow change cannot affect, while rare regressions need a periodic sweep. The design: keep the per-PR checks that must gate every change, path-gate the heavy ones through one classifier (the job still runs and reports success with its verdict and skipped steps, so every required context still reports), and move the breadth to a 4-hourly full matrix against `develop`. The never-miss side is the schedule; the per-PR side is fast and honest.

**READ at your head, and quote what you find:** `ci.yml`'s jobs and their measured durations (the comments carry the 2026-10-27 figures; re-measure rather than re-quote, and use the measured Cluster Integration Tests figure — ~4 min on 2026-12-11 — not the file's old 13m45s); the `edit-gate` skip pattern and the "required context must report on every PR and merge_group" rule (cleat#3958); `scripts/check-tla-ci-paths.py` (a generator/drift-check of a paths list — the pattern to follow); how the repo derives module lists (`scripts/check-go-mod-tidy.sh`, govulncheck steps) so you do NOT create a fourth copy.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs` the CI work on a line of its own, whose body says "Closes nothing."**

1. **`.github/workflows/full-matrix.yml`**: `schedule: "0 */4 * * *"` + `workflow_dispatch`, against `develop`'s head; **not a required check**. It runs the breadth: Release Dry Run; `test-go-crash` and the MySQL/MSSQL crash scenarios; fuzz; the heavier scenarios (integration-hub ×3, tenant sandbox, DBOS pairs ×2, B2B ×2, AI agent); the full SDK tier 2 (TS ×3, C# ×2); the full multi-db shards; documented-examples; `setup-wasmtime` e2e. Reuse `workflow_call` if the repo already uses that shape; otherwise replicate with a header naming the `ci.yml` job each mirrors **and a guard that fails if the two diverge** (job names + file sets), so copies cannot rot silently.
2. **Per-PR path-gating**: gate those jobs' **steps** through the classifier; the job still runs and REPORTS SUCCESS with a verdict line and its steps skipped. Keep per PR always: `lint`, `lint-go`, `vulncheck`, `build`, the core Go legs, Tier 1, order-lifecycle ×3, python/java/web/rust, and any job the diff's paths touch. Multi-db shards run per PR when `engine/`, `migrations/` or `cmd/` are touched; SDK tier 2 when its language paths are; crash when `engine/`, `cmd/cleat-worker/` or `tests/crash*` are.
3. **The classifier** (`scripts/…`, one file, `--self-test`): one table mapping path → job-group in one place; fail open (run the job) when the changed-file list is unreadable or ambiguous; exit statuses that distinguish "nothing affected" from "could not tell" (CLAUDE.md's rule: 0 and "could not look" must not collide). Quote its self-test, including an unknown path and an unreadable input.
4. **Evidence** (all four):
   - (a) a docs-only PR opened **from your branch** (clearly labelled, closed afterwards, not merged) showing every heavy job reported green with steps skipped and its verdict message;
   - (b) one `workflow_dispatch` run of `full-matrix.yml` green on the branch;
   - (c) per-job durations from `gh run view <id> --json jobs` before/after for the same head;
   - (d) the classifier's `--self-test` output.
5. **Guards**: every workflow guard the repo has (`check-workflow-guards.py`, `check-workflow-concurrency.sh`, `check-workflow-pr-triggers.sh`, actionlint if the repo uses it), plus a local YAML parse.

**Not for this task:** the 4-hour sweep's red-halts-enqueues rule (a coordinator rule); changing required check names; other workflows outside this design; tests.

## Acceptance

- Both changes; the divergence guard; the four evidence items; the guard outputs; the branch pushed and the PR READY (or the stopped owner-lane push report with branch, full sha and exact refused command); every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
