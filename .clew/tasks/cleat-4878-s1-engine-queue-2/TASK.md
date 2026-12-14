cleat#4878 S1: carry task_queue on the engine workflow definition and the three store upserts

## Why this task exists

Slice S1 of `docs/design/deploy-targets.md` §10 (the design merged in #5006; it is the first step of the deploy-target chain S1 -> S2 -> S4/S5 -> S6/S7). The design's §3/§4 field gap starts with the queue: `engine.WorkflowDef` does not carry it and a deploy cannot preserve or set a definition's task queue.

## What changed from the previous run (plan-review round 3 findings)

The previous run (`cleat-4878-s1-engine-queue`; plan.md and review-plan-round1..3-*.md on disk under `task_state/cleat-4878-s1-engine-queue/artifacts/` and at `refs/clew/tasks/cleat-4878-s1-engine-queue`) reached a plan_review impasse at round 3: one reviewer PASS with three NITs, one reviewer BLOCKER plus SHOULD_FIX. Its plan is the starting point. The plan this run writes must fix these findings, not repeat them:

1. **Roleless DSN (BLOCKER).** The whole-package `./engine/` run (§3.6) set the three task-owned DSNs but left any inherited `CLEAT_TEST_POSTGRES_ROLELESS` in scope. `engine/the_baseline_applies_where_cleat_dispatcher_was_never_created_test.go` opens that DSN as admin and can reach `engine/the_migration_set_applies_without_a_superuser_test.go`, which issues DROP/CREATE ROLE and DATABASE against a cluster this task did not start. Explicitly unset `CLEAT_TEST_POSTGRES_ROLELESS` for the full suite and every baseline rerun (and every other test run); record the expected roleless-test skip with its name.
2. **Control ordering (SHOULD_FIX).** The plan required C4 to pass before the measurements that generate its output. Gate the start on C1–C3 only; accept each measurement only if its own output passes C4 (the in-process `/postgres` skip message contains `default DSN, none configured` and `operation not permitted`). Keep C3's `operation not permitted` string match strict.
3. **No unsandboxed port-5432 probes (SHOULD_FIX).** Remove the unsandboxed comparisons to `127.0.0.1:5432` and `::1:5432` from C1: the contract forbids touching anything this task did not start, and a plain connect could reach another session's postgres. C1 keeps only the two sandboxed probes that must print EPERM; C2 supplies the unrestricted positive control with task-owned ephemeral listeners and the profile's port substituted (CONNECTED without the profile, EPERM with it, both families).
4. **Nits to take:** if the CI fallback is taken, switch the skip-ledger fragment's own reason text to the UNMEASURED-locally wording, not only the PR body; in the PR body say in one clause that R-E's red shows the arm ignores its parameter (the CASE folds to the current column value).

## For this task (design §10 S1)

1. Add the task-queue field to `engine.WorkflowDef` (name and JSON tag consistent with the existing fields and the design's field table).
2. In each of the three store upserts (PostgreSQL, MySQL, SQL Server; read the tree for the exact INSERT ... ON CONFLICT / ON DUPLICATE / MERGE arms): on INSERT an empty queue writes `default`, matching the schema (design cites the three 001_schema.sql lines); on conflict an empty input **keeps the stored queue**, and a non-empty input updates it.
3. Tests on all three dialects: a new definition with an explicit custom queue; an empty queue inserted as `default`; an older caller redeploying a custom-queue definition with an empty queue (existing queue kept); a non-empty redeploy updating it. Run the dialect tests with only that dialect's DSN, read the skips, and add a skip-ledger fragment if a new dialect-gated test needs one.
4. No wire change (`createDefRequest` stays as it is — that is S2), no CLI change (S3+), no migration (the columns exist).

## Acceptance

- `Refs #4878`, `Refs #4930`. Targeted tests and tree-scanning guards green; each new assertion has its red-before.
- The body carries: the exact SQL changed in each arm; the test matrix and red-before; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
