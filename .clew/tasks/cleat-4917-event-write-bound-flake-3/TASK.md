cleat#4917 follow-up (rework): the event-write-bound test stops betting on 300 ms — finished by gating the transient refusal branch

**Only the part under "For this task" is yours.**

**This is a rework. PR #4950 (`feature/cleat-4917-event-write-bound-flake-2`, head `caf486d0`) holds a change the gate accepted in substance and rejected on one finding; it is closed and its run cancelled. Read #4950's commit as prior art (read it; do not push to its branch and do not edit it) and carry its change onto your own branch with the finding fixed. clew-agent fixes your branch from the task path, so you push to `feature/cleat-4917-event-write-bound-flake-3` and open a FRESH PR.**

**Scope, first line: the test and its harness only — `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go` and, if the harness needs it, `testdata/eventwritebound/workflow.go`. No engine, worker or production code; if the only deterministic fix needs a production hook that does not exist, STOP and name the hook and why. Stop only if an open PR is editing a file this task must edit. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

Tier 1's develop push failed on `TestARunWhoseEventWritesKeepFailingIsBounded/mysql/interleaved` (run 48453688443, commit `04737cc9`): the test asserted exactly k+1 side effects per cycle, which bets a segment reaches its next sleep within 300 ms. #4945 removed that bet; #4947 and #4950 fixed its gate findings (the exact post-`done` total, the unmutated guard, the body evidence) and added a heartbeat refresh. The gate on #4950 found one remaining defect of the same class the test exists to remove: a **load-induced false red in `transient()`, mislabelled as a refusal**.

**READ at your head, and quote what you find:** `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go` (`runCycles` and its `refusedByTest` assignment, `transient()`, `wantSideEffects`, `wantRunTotal`, `sideEffectTimes`); `testdata/eventwritebound/workflow.go`; and #4950's commit `caf486d0` as prior art.

## The gate's finding — binding

**F1 — `transient()`'s `case r.k <= 3:` does not test `r.refusedByTest`.** `runCycles` sets `r.refusedByTest = k > 0 && last.sideEffects < n && refused(k)`. If a stalled cycle 0 records 19 of n=20, cycle 1 is refused and its refusal writes the 20th side effect; at cycle 2 `last.sideEffects == n`, so cycle 2 is legally **clean and `done`**, and `case r.k <= 3:` fires `cycle 2 (refused): counter 0, want 2` — a false red labelled a refusal, where the design intends the `end.k < 4` UNMEASURED. This is the class #4917 exists to remove, in the test written to remove it.

Fix, exactly:
- change the arm to `case r.k <= 3 && r.refusedByTest:` (keeps the counter and backoff assertions for a genuine refusal);
- add a following `case r.k <= 3:` that `t.Fatalf`s `UNMEASURED: cycle %d was not refused (side effects already at %d), so the refused-counter protocol cannot be checked`, in the style of the existing `end.k < 4` UNMEASURED. Do **not** let it fall to `default:`: that would pass the `status == "ready"` guard for a done cycle, and the post-loop `end.k < 4` would catch it, but an explicit UNMEASURED says why.

**Carry these NITs as non-blocking notes in the body (do not spend the diff on them unless free):**
- the step-order fatal in `sideEffectTimes` (`:302-304`) cannot fire against a store whose `LoadEventHistory` `ORDER BY step` with a PK on `(tenant_id, workflow_id, step)`; its mutant proves the message prints, not that it can detect anything. Either drop it or state it as an unmutatable guard in the body.
- the heartbeat refresh's red evidence is load-dependent (81 on 10/10 mysql, 2/10 postgres loaded runs), not a re-runnable mutation: list it as unmutated in the body.

**Do not act on this refuted claim:** #4950's reviewer 1 said SQL Server does not delete a finished run's `event_history`, citing the Go completion path. It does, in the stored procedure — `migrations/mssql/022_query_state_carries_a_version.sql:127` (mysql 014:102, postgres 016:258). The comment in the test is true. #4950's reviewer 2 asked only that the comment cite the lines rather than say "likewise"; that NIT is worth taking if it is free.

## For this task

**Deliverable: ONE fresh PR to `develop`, created READY, `Closes #4917` on a line of its own.**

1. **Carry #4950's change onto your branch**, with F1 fixed. Keep the invariant, F1's exact total `2+n` (MEASURED on postgres and mysql: 22/82; mssql UNMEASURED locally), F2's mutant G, the mutant table, the red-before, the heartbeat refresh, and the 10× loaded run. Do not weaken an assertion to make a finding go away.
2. **The new branch is exercised under load:** at least 10 consecutive runs (`-count=10`) on `mysql` and `postgres` with artificial load, and the new UNMEASURED arm exercised deliberately at least once (force cycle 0 to record 19 of 20, or reason precisely why it cannot be forced and say so as UNMEASURED).
3. **Every new guard mutated.** The new `case r.k <= 3 && r.refusedByTest:` arm needs a mutant that reds it (drop the `&& r.refusedByTest` and show the false red the finding describes, or mutate the UNMEASURED arm and show it fire).
4. **`no-changelog: test-only change`** in the body.

**Not for this task:** any production code; other scenarios' semantics beyond the shared assertion path; other tests; #4950's branch.

## Acceptance

- The one-line fix and the UNMEASURED arm, with the mutation that exercises each; 10× green under load on mysql and postgres; the branch pushed and the PR READY.
- Pre-push: `go test ./cmd/cleat-worker -run 'TestARunWhoseEventWritesKeepFailingIsBounded' -count=1`; `go vet ./cmd/cleat-worker`; `gofmt -l`; the repo's guards — **including the tree-scanning ones** (`go test ./cmd/cleat -run 'TestWorkflow'` and the repo-wide guards), which a targeted run does not cover.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
