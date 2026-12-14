cleat-4883 scenarios 5-7 (re-dispatch): continue feature/cleat-4883-scenarios-hard, review it, open the PR

**Scope, first line: finish the half-done work on an existing branch — no re-implementation.**

## Why this task exists

The original task `cleat-4883-scenarios-hard` implemented scenarios 5-7 of #4883 and pushed them to `feature/cleat-4883-scenarios-hard` at `b571515a9406eaad23cac009a63d1f67adedef00`. Its run was then abandoned: every review phase in it was pinned to the OpenCode Go reviewer pair, whose balance emptied at 20:51 ET on 12-13 (HTTP 402 on every attempt), and a run cannot pick up a reviewer change. The work itself is intact on the branch.

## For this task

1. Start from that branch, not from develop: fetch `feature/cleat-4883-scenarios-hard`, review what is there against the original scope below, and fix what the review finds.
2. Run the package's tests on all three dialects locally (the harness is `tests/contractsuite/`, merged by `cleat-4883-harness`). The kill/reclaim scenario is slow by design (~47s wall) — keep it.
3. Open the PR to develop with the original acceptance in its body plus a short "re-dispatch" note naming the abandoned run and the branch it continued.
4. This task also finalises `tests/contractsuite/README.md` and carries `Closes #4883` — only if the sibling scenario tasks (`-2` re-dispatches of lifecycle and protocol) have merged or are in the queue; otherwise say so and leave the README's table to a later small PR.

## Original task text (unchanged scope)

Scenarios 5-7 of #4883, the three needing harness extensions: a worker killed mid-run completing exactly once on a second worker serving the same database (parked reclaim path, exactly-once counted by the recorder; runtime pinned to the ~47s derived reclaim window), a redeploy of a version-2 binary built with cleat build --version 2 while a version-1 run is in flight under one definition name, and two-tenant isolation through two key-constructed clients and the worker's offline --create-org/--create-tenant commands (PostgreSQL and SQL Server; MySQL ledgered as single-tenant by decision in a hyphenated fragment file that coexists with the harness's zero-skip fragment). Also finalises README.md with the scenario table, dialect table and not-covered list, and carries Closes #4883.

## Acceptance

- The three scenarios exist and pass on postgres, mysql and mssql locally; skips only through `skipDialect`.
- The package compiles with every sibling's identifiers (the prefix rule in the contract below is unchanged).
- `Refs #4883` (or `Closes #4883` only under step 4). `no-changelog: tests only`.
- The body names the branch, the commit it continued from, the abandoned run, Deviations (or "none") and Not done.

CONTRACT.md is binding and wins where this file and it disagree.
