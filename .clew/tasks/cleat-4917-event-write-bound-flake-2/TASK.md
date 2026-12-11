cleat#4917 follow-up (rework): the event-write-bound test stops betting on 300 ms — with the gate's two findings as binding requirements

**Only the part under "For this task" is yours.**

**This is a rework. PR #4945 (`feature/cleat-4917-event-write-bound-flake`, head `2fb16a0b`) holds a change the gate accepted in design and rejected on two findings; it is closed and its run cancelled. clew-agent fixes your branch from the task path, so you push to `feature/cleat-4917-event-write-bound-flake-2` and open a FRESH PR. Read #4945's commit as prior art (read it; do not push to its branch and do not edit it) and carry the change onto your own branch with the two findings fixed.**

**Scope, first line: the test and its harness only — `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go` and, if the harness needs it, `testdata/eventwritebound/workflow.go`. No engine, worker or production code; if the only deterministic fix needs a production hook that does not exist, STOP and name the hook and why. Stop only if an open PR is editing a file this task must edit. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

Tier 1's develop push failed on `TestARunWhoseEventWritesKeepFailingIsBounded/mysql/interleaved` (run 48453688443, commit `04737cc9`). The test asserted exactly k+1 side effects per cycle, which bets that a segment reaches its next sleep within 300 ms. Under CI load a stall longer than that makes the second sleep due too; the segment records two side effects and the assertion fails on a legal schedule.

#4945 removed the bet with an invariant that holds on every legal schedule (refused adds exactly 1; a clean `ready` cycle adds at least 1; the count never falls and never exceeds n; consecutive stamps ≥ 300 ms apart; no stamp after the first later than its cycle's end). The gate re-derived those clauses and found them sound, and the red-before is credible. It failed on two things: a false premise in the PR body that dropped the task's explicit exact-total requirement, and an unmutated new guard.

**READ at your head, and quote what you find:** `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go` (`wantSideEffects`, `runCycles`, the three scenarios); `testdata/eventwritebound/workflow.go`; `migrations/postgres/003_procedures.sql`'s terminal branch (what `done` deletes); `engine/store_event_write.go` (`eventCountAfter`); `engine/store_interface.go` (`GetEventCount`); and #4945's commit `2fb16a0b` as prior art.

## The gate's two findings — binding

**F1 — the "done total cannot be asserted from the store" premise is false, and the false premise is in the body.** `done` deletes `event_history` only (`migrations/postgres/003_procedures.sql:104`); `workflow_instances.event_count` is set on every append to the highest step plus one (`engine/store_event_write.go:78-87`, `eventCountAfter`) and is read by `GetEventCount` (`engine/store_interface.go:771-773`). The test env holds `e.store` (prior-art test line 102), so the exact post-`done` total is available. Assert `e.store.GetEventCount(ctx, id)` after `end.status == "done"` in `transient()` (prior-art ~line 622) and `interleaved()` (~line 656), expecting `1+n`; if the cleanup `DurableCall` can land in the same finalize, pin the `+1` once and say which. **The PR body must not carry the deviation "a finished run's history is not kept … the total of n cannot be asserted from the store"; that sentence is false and must be gone, and `wantSideEffects`' comment (prior-art lines 447-449) must say what is now asserted.**

**F2 — the new clean-cycle guard is never mutated.** `!r.refusedByTest && r.status == "ready" && d < 1` (prior-art line 463) is new and no recorded mutant reds it: the declared i==3 mutant reds the refused branch only (cycle 3 is refused in all three scenarios). CLAUDE.md rule 6 requires every new guard be mutated. Add **mutant G**: skip the side effect at **i==2** (a clean, `ready` cycle in `interleaved`), record `cycle 2 (clean, ready): no new side effect`, restore, and add its red output to the mutants table.

**NITs (fix if cheap, not gate-blocking):** the interleaved "n = 80 leaves 30" comment understates the phase-locked collapse (~25 of 30 spent); label the `end.k < 4` and residual-n preconditions `UNMEASURED:` like their siblings.

## For this task

**Deliverable: ONE fresh PR to `develop`, created READY, `Closes #4917` on a line of its own.**

1. **Carry #4945's change onto your branch**, with F1 and F2 fixed. Keep the invariant, the per-scenario n, and the `UNMEASURED:`-labelled preconditions; do not weaken an assertion to make a finding go away.
2. **The exact total, asserted.** After `done`, read `GetEventCount` and assert `1+n` (or the pinned value); the body says how it was measured.
3. **Every new guard mutated**, F2 included; each mutant shown red, restored, and its output quoted.
4. **Red-before, on the UNFIXED test**, with the mechanism named (a scratch trigger or a scratch-copy sleep; never committed). If you cannot reproduce it, it is UNMEASURED, not a claim.
5. **Green under the same load, repeated:** at least 10 consecutive runs (`-count=10`) on `mysql` and `postgres`, with the artificial load in place. Do not widen 300 ms/350 ms.
6. **One `changelog.d/` fragment is NOT needed**: test-only change; put `no-changelog: test-only change` in the body, as #4945 did.

**Not for this task:** any production code; the other scenarios' semantics beyond the shared assertion path; other tests; #4945's branch.

## Acceptance

- The invariant and its justification; the exact-total assertion and its measured value; every mutant's red (F2's included); the red-before output with its mechanism; 10× green under load on mysql and postgres; the branch pushed and the PR READY.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
