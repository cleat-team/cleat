cleat-4883 scenarios 2-4 (re-dispatch): continue feature/cleat-4883-scenarios-lifecycle, review it, open the PR

**Scope, first line: finish the half-done work on an existing branch — no re-implementation.**

## Why this task exists

The original task `cleat-4883-scenarios-lifecycle` implemented scenarios 2, 3 and 4 of #4883 and pushed them to `feature/cleat-4883-scenarios-lifecycle` at `69d6ea3ea27768959b36839524d2673e2493f9fc`. Its run was then abandoned: every review phase in it was pinned to the OpenCode Go reviewer pair, whose balance emptied at 20:51 ET on 12-13 (HTTP 402 on every attempt), and a run cannot pick up a reviewer change. The work itself is intact on the branch.

## For this task

1. Start from that branch, not from develop: fetch `feature/cleat-4883-scenarios-lifecycle`, review what is there against the original scope below, and fix what the review finds.
2. Run the package's tests on all three dialects locally (the branch's own README/contract tells you how the harness is invoked; the parent `cleat-4883-harness` merged as `tests/contractsuite/`).
3. Open the PR to develop with the original acceptance in its body plus a short "re-dispatch" note naming the abandoned run and the branch it continued.
4. If the branch turns out to be empty or contradicts the harness on develop, say so and re-implement from the harness rather than forcing the branch.

## Original task text (unchanged scope)

Scenarios 2-4 of #4883 on the harness as delivered: a signal waking a suspended workflow (phase query-state synchronisation, then POST /signal), a durable timer asserted through two virtual-time readings in the result (no test-side wall clock), and a parent/child pair completing, with fixtures contractsignal, contracttimer, contractparent and contractchild.

## Acceptance

- The three scenarios exist, pass on postgres, mysql and mssql locally, and skip only through `skipDialect`.
- The package still compiles with every sibling's identifiers (the `lifecycle` prefix rule in the contract below is unchanged).
- `Refs #4883`. `no-changelog: tests only`.
- The body names the branch, the commit it continued from, the abandoned run, Deviations (or "none") and Not done.

CONTRACT.md is binding and wins where this file and it disagree.
