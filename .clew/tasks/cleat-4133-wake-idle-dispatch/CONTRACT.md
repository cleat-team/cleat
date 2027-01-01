# Contract: cleat-4133-wake-idle-dispatch (wakeIdleDispatch after the claim in scheduleLoop; test bounds on; closes #4133)

serial-after: cleat-4133-ports-mssql-catchup (its PR #5428 adds the test this task edits; that PR merges first)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/setup.go` (`scheduleLoop` — the wake call; `wakeIdleDispatch` is read, unchanged)
- `cmd/cleat-worker/a_catch_up_schedule_delivers_after_a_restart_on_every_dialect_test.go` (the two bounds on, the two known limits fixed)
- `scripts/skip-ledger.d/a-catch-up-schedule-delivers-after-a-restart-on-every-dialect.tsv`, `scripts/skip-baseline.txt` only if a guard requires a change (they were added by PR #5428)
- `changelog.d/4133-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: cleat-ports, other loop code, the UNMEASURED variants V2–V5, other schedules.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The fix is the one `w.wakeIdleDispatch()` call after the claim in `scheduleLoop`, mirroring cleat#4507; no other behaviour change.
- The test asserts D−F ≤ 5 s and first delivery ≤ 40 s; the revert mutant (no wake call) makes the mssql subtest red, restored; the per-dialect result lines and stage table are quoted (mssql D−F collapses).
- The two review limits are fixed (poll `next_run_at`; correct comment).
- Evidence: `go vet`/`make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4133` on its own line; body: the fix, the bounds, the revert mutant, each dialect's result line and the stage table, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4133-wake-idle-dispatch` and nothing else. Merge is by the agent; never merge on red.
