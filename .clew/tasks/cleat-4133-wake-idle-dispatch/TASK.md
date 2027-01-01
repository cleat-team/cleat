cleat#4133: wake the idle dispatch loop after scheduleLoop creates a run — the one-line fix, with the test's bounds switched on

Read cleat#4133 and the diagnosis in PR #5428 (merged before this task: "a real-binary test that times a catch_up schedule's delivery after a restart, per dialect"; it did NOT fix the issue), `cmd/cleat-worker/setup.go` (`scheduleLoop`: after the claim that creates a run, it never calls `wakeIdleDispatch`, so on SQL Server the idle dispatch loop sleeps up to `--idle-pass-period` 30 s — only PostgreSQL has `notifyCh`, MySQL caps the idle sleep at 3 s; measured D−F ≈ 22–24 s on mssql against the port's 40 s), cleat#4507 (the wake pattern to mirror), and `cmd/cleat-worker/a_catch_up_schedule_delivers_after_a_restart_on_every_dialect_test.go` (PR #5428's test; its header, stage table, the two bounds it leaves unasserted, and the two review limits noted in the PR: the skip-schedule `next_run_at` read can race the claim commit — poll until it changes; and the comment that says MySQL exceeds the bound is false, MySQL measured 1.57 s).

**For this task.** ONE PR to `develop`, READY, `Closes #4133`, branch `feature/cleat-4133-wake-idle-dispatch`:

1. **The fix.** Add `w.wakeIdleDispatch()` after the claim in `scheduleLoop` (`cmd/cleat-worker/setup.go`), mirroring cleat#4507. One line (plus its comment if the repo's style needs one); no other behaviour change.
2. **Turn the bounds on.** In the test, assert what the fix makes true: D−F at most 5 s and the first delivery within 40 s (the bounds the PR #5428 body names), alongside the existing assertions. Fix the two known limits (poll `next_run_at` until it changes; correct the comment).
3. **Prove it.** Revert mutant: remove the wake call → the mssql subtest goes red on the D−F or 40 s bound, then restore. Run the test per dialect with only that dialect's DSN set (postgres, mssql, mysql — the repo's DSNs/testcontainers), quote the three result lines and the stage table; the mssql D−F should collapse from ~22 s to under ~1–2 s.
4. **Verify** (each command with its result line): the test per dialect; `go vet ./cmd/cleat-worker/` or `make lint` (the parts triggered); `make guards` / `scripts/pre-push-guards.sh` for the changed paths (the skip-ledger fragment and `scripts/skip-baseline.txt` line PR #5428 added stay valid; update only if a guard says so); the changelog guard (`python3 scripts/check-changelog-fragments.py`; a user-visible worker fix likely needs `changelog.d/4133-*.md` — say).
5. **Not in scope:** cleat-ports (read-only), other dialects' loop code, the UNMEASURED variants the PR listed (V2–V5), other schedules.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4133` on its own line; body: the fix, the bounds turned on, the revert mutant, each dialect's result line and the stage table, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
