cleat#4880 + #4881: classify the hand-written SQL in operator docs, then guard the coupling against growth

**Scope, first line: the operator docs' SQL statements and two guard tests. Classify first, then write the guards the classification defines; no engine behaviour changes.**

## Why this task exists

Several operator documents contain hand-written statements against engine-owned tables (`UPDATE workflow_instances`, `DELETE FROM event_history`, …), and `docs/reference/workflow-lifecycle.md` tells readers to learn valid states by grepping for `UPDATE workflow_instances`. A hand-run write bypasses the engine's checksums, tenant scoping and claim protocol; the docs do not say which statements are illustration and which are procedures. #4881 wants two guards so the pattern cannot grow. They are one task because the guards' label and allowlist come from the classification.

## For this task

1. **Classify (#4880).** Every statement against an engine-owned table in documents outside `docs/contributor/`: illustration, read-only diagnostic, or write procedure. For each write procedure: name the supported API route or CLI command that does the same, or label the block with an explicit "direct database change" warning that says what it bypasses. The issue lists the known sites; find the rest by grep and say how (`engine-owned tables`: `workflow_instances`, `event_history`, `workflow_defs`, `workflow_signals`, `workflow_schedules`, and anything else the tree shows).
2. **Fix the recipe.** `docs/reference/workflow-lifecycle.md`: replace the grep recipe with the states and transitions as `specs/` describes them, or link to them.
3. **Guard 1 (#4881, docs).** Fail when a document outside `docs/contributor/` contains `INSERT`/`UPDATE`/`DELETE` against an engine-owned table unless the block carries the label step 1 defines. Report the doc and line.
4. **Guard 2 (#4881, API).** Fail when a new exported type or function in `plugin/` or `pluginapi/` exposes a raw `*sql.DB` or `*sql.Tx`, other than an explicit allowlist seeded with what exists today (`CallContext.DB`, the migration helpers). The allowlist is shrink-only, in the repo's baseline idiom.
5. Each guard gets its red-before (the current tree must fail it until the classifications/labels are in place — sequence the commits so each guard's red-before is shown against the tree before that commit).

## Acceptance

- Every known site classified; write procedures either routed to a supported interface or labelled; the lifecycle doc no longer teaches grep.
- Both guards green on the final tree, each with its red-before shown; the guards run in the normal test path (say which suites).
- `Closes #4880`, `Closes #4881` (one `Closes` line each, or one line naming both — the repo's reference guard decides; check it); `Refs #4879`, `Refs #4930`.
- `no-changelog: documentation and tests` with the policy line, or the fragment the policy requires.

CONTRACT.md is binding and wins where this file and it disagree.
