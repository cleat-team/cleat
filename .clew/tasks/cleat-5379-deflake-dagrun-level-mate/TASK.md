cleat#5379: deflake TestADagRunReportsEveryTaskOnARealWorker/B — the level-mate timing check is false after a worker restart

Read cleat#5379, `cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go` (`assertDecomposition` :349-396 — the level-mate check at :389-392; subtests A :420-427 and B :429-444), `testdata/dagrunreal/workflow.go` (:50-67 — the decomposition scenario: slow 10000 ms, fast 1000 ms, after_fast and fails parented on fast), and the durable-sleep resume path (the code that makes a resumed `DurableSleepMs` whose deadline has passed complete at once — find it, quote the lines). The failure: merge-group run 52537550825 job 162546610541 (PR #5358, 2026-12-29 14:36–15:00Z) `Test Go (commands rest 1 of 2) on 1.26`:

```
a_dag_run_reports_every_task_on_a_real_worker_test.go:442: after_fast was created after slow completed: it waited for its level-mate
a_dag_run_reports_every_task_on_a_real_worker_test.go:442: fails was created after slow completed: it waited for its level-mate
--- FAIL: TestADagRunReportsEveryTaskOnARealWorker/B:_the_same,_with_the_worker_killed_partway_and_a_fresh_one_started
```

PR #5376's check hit the same shard the same day; the same subtest flaked 12-22 on PR #5221; the shard passed on #5357, #5359 and #5358's PR checks earlier today. One PR; test-only.

**1. Establish the mechanism (READ).** The check `kids[b2].created.Before(kids["slow"].completed.Time)` at :390 is, per its own comment at :389, "a 9 s margin, not causality". In subtest B the first worker is killed ~4 s in and a fresh worker resumes/reclaims ~57 s later. Confirm from the code that slow's durable sleep is past its deadline then, so slow completes immediately on resume while `after_fast`/`fails` start when `fast` completes in the same reclaim — a race, a legal state the assertion fails on. Cite the lines; if the code shows a different mechanism, fix what the code shows and say so.

**2. Make the check restart-aware.** Apply the level-mate ordering check only where no restart happened — subtest A keeps it; subtest B drops it (e.g. a parameter on `assertDecomposition`, or a separate assertion block). Keep every other assertion in B: statuses, start order, one row per task, batch-2 after every batch-1 row, batch-2 after `fast` completes, `join` after its parents. State in a comment why B does not assert it (the expired deadline), one or two lines.

**3. Do not weaken.** Leave A's check as it is (it has not flaked: the observed failures are all B). Do not change the guest's durations (`testdata/dagrunreal/workflow.go`) unless the evidence shows A also fails — the guest is a testdata Go fixture and the repo guards watch them; say what you found.

**4. Mutant.** The assertion must still be able to fail when the executor really holds a level-mate: hold batch-2 children in the executor until all level-mates end (a scratch change, reverted) → subtest A's level-mate check must go red; if that mutant is infeasible here, say why and name the substitute you used (a unit-level check). Restore after.

Verify: `go test ./cmd/cleat-worker/ -run 'TestADagRunReportsEveryTaskOnARealWorker' -count=1` if the environment can run it (say what ran and its result line; if it needs a container or a built worker this host cannot run, say so and name the CI shard — `Test Go (commands rest 1 of 2) on 1.26`); `gofmt -l` on the file; `go vet ./cmd/cleat-worker/`; the repo's tree guards on tests (no new `t.Skip`, no new fixtures, skip-ledger if a skip is added). Out of scope: production code, other tests, the shard's other timing tests.

PR: READY; `Closes #5379` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done (say what could not be run here); every file:line true at the pushed head; branch `feature/cleat-5379-deflake-dagrun-level-mate`; merge by the agent; never merge on red. Test-only: light merge gate (D58).
