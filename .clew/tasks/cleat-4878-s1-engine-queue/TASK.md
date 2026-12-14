cleat#4878 S1: carry task_queue on the engine workflow definition and the three store upserts

## Why this task exists

Slice S1 of `docs/design/deploy-targets.md` §10 (the design merged in #5006; it is the first step of the deploy-target chain S1 -> S2 -> S4/S5 -> S6/S7). The design's §3/§4 field gap starts with the queue: `engine.WorkflowDef` does not carry it and a deploy cannot preserve or set a definition's task queue.

## For this task (design §10 S1)

1. Add the task-queue field to `engine.WorkflowDef` (name and JSON tag consistent with the existing fields and the design's field table).
2. In each of the three store upserts (PostgreSQL, MySQL, SQL Server; read the tree for the exact INSERT ... ON CONFLICT / ON DUPLICATE / MERGE arms): on INSERT an empty queue writes `default`, matching the schema (design cites the three 001_schema.sql lines); on conflict an empty input **keeps the stored queue**, and a non-empty input updates it.
3. Tests on all three dialects: a new definition with an explicit custom queue; an empty queue inserted as `default`; an older caller redeploying a custom-queue definition with an empty queue (existing queue kept); a non-empty redeploy updating it. Run the dialect tests with only that dialect's DSN, read the skips, and add a skip-ledger fragment if a new dialect-gated test needs one.
4. No wire change (`createDefRequest` stays as it is — that is S2), no CLI change (S3+), no migration (the columns exist).

## Acceptance

- `Refs #4878`, `Refs #4930`. Targeted tests and tree-scanning guards green; each new assertion has its red-before.
- The body carries: the exact SQL changed in each arm; the test matrix and red-before; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
