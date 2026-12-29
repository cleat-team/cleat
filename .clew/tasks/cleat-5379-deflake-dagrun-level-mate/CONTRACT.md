# Contract: cleat-5379-deflake-dagrun-level-mate (test-only: subtest B level-mate assertion after a restart)

No serial-after: test-only; `cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go` is named by no other task in flight or open PR (the cleat docs PRs #5373–#5378 touch docs only; cleat-5186 touches python-sdk). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go` only. `testdata/dagrunreal/workflow.go` only if the evidence shows the duration itself must change (name it and justify). No production code; no other test file. `changelog.d/` only if the repo's changelog-fragment guard counts this change. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- The mechanism is quoted from the code (a resumed durable sleep past its deadline completes at once; the state during a reclaim), not asserted from the issue.
- Subtest A keeps the level-mate check; subtest B drops only that check and keeps every other assertion (statuses, order, rows, batch-2 after batch-1, after fast completes, join after parents), with a one-line comment saying why.
- No new `t.Skip`; no duration change; the mutant goes red in A and is restored.
- Test-only change; state what ran here and what only CI can run.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5379` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5379-deflake-dagrun-level-mate`; merge is by the agent; never merge on red.
