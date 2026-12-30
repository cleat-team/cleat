engine-race: the scheduled ./engine/... -race run fails on PostgreSQL connection slots (53300) — bound the tests' connections so a restricted login always finds a slot

Read cleat#5307 and the latest scheduled Engine Race Detector failure: run 52830245656 (2026-12-30 20:07Z, commit `63f36136`), job `Engine Race Detector` 163537845810. Its log ends `job=test-go/engine skipped=1752 budget=1752 (passed=10702 failed=2)`; the failed test is `TestUnknownAncestryOrLostHistoryStaysInactive/postgresql` in `engine/schedule_coverage_lifecycle_test.go`, failing at that file's line 642 with

`verify restricted connection for cleat_app: pq: remaining connection slots are reserved for roles with the SUPERUSER attribute (53300)`

That message is produced by `engine/the_schedule_coverage_evidence_keeps_runtime_read_only_test.go` (`coverageEvidenceFixture.login`, the identity query). There is no `WARNING: DATA RACE` in the run: these are ordinary test failures, not a race.

Read `.github/workflows/engine-race.yml`: one `postgres:16.14` service, `CLEAT_TEST_DB=postgres://postgres:postgres@127.0.0.1:5432/cleat?sslmode=disable`, and `go test -race -count=1 -timeout 45m -p 1 -skip ... -json ./engine/...`. PostgreSQL keeps `superuser_reserved_connections` (default 3) of `max_connections` (default 100) for superusers only, so once the suite's ordinary connections reach `max_connections - superuser_reserved_connections`, a new non-superuser login is refused with 53300. This has failed every scheduled run since 12-27 (the same failure on 12-30 at 00:18, 04:09, 08:10, 12:10, 16:07 and 20:07).

**For this task.** ONE PR to `develop`, READY, `Closes #5307`, branch `feature/cleat-5307-engine-race-connection-exhaustion`.

1. **Measure before changing anything.** Reproduce locally against PostgreSQL 16 (your own ephemeral container, one at a time, removed on every exit path, env as the workflow sets it): run the failing test and its neighbours under `-race` (`go test -race -count=1 -timeout 45m -p 1 -run '<names>' ./engine/`), and record `show max_connections`, `show superuser_reserved_connections`, and the `select count(*) from pg_stat_activity` peak at the failure (or the highest you can catch). Report the numbers and the state (open, idle, idle in transaction) that holds the slots.
2. **Fix the test harness's connection use** so a fresh non-superuser login always finds a slot. Read `coverageEvidenceFixture.login` (engine/the_schedule_coverage_evidence_keeps_runtime_read_only_test.go) and `newEnrollDB` (engine/schedule_coverage_enrollment_test.go): each fixture opens several pools as restricted roles and closes them in `t.Cleanup`. Two directions are legitimate if the measurement supports them, and you may do both: (a) bound what the fixture opens (e.g. `db.SetMaxOpenConns(1)` where one connection is all it needs; close pools the measurement names as the holders), or (b) retry the restricted login's first query on SQLSTATE 53300 for a bounded time, printing what it waited for when it gives up — the `dropMSSQLLogin` retry in the same file is the local precedent. Do **not** raise `max_connections` in the workflow unless the measurement shows the suite legitimately needs more than the default (then state the measured peak and the headroom); a harness that only fits by luck is the defect.
3. **A regression test that fails before the fix.** Either a test that pins the bound the fixture now enforces, or a test of the 53300 retry path (a fake that fails once with 53300 then succeeds; and one that always fails → the bounded give-up with the reason). Name the mutant that turns it red (drop the fix → the test fails).
4. **Verify** (each command with its result line): the targeted tests on PostgreSQL with only that DSN; `gofmt -l`; `go vet ./...`; `bash scripts/lint.sh`; the whole `./engine/... -race` run once at the end (report its wall time and result; the workflow allows 45m, and the last green runs took 21-29m). Test-only change: no changelog fragment needed — say so on its own line in the PR body (`changelog.d/README.md`).
5. **Not in scope:** #4044, #4574, #4364 (other flaky preconditions — do not edit those tests), any production code under `engine/` outside `engine/testutil/`, raising `-timeout` or the workflow's skip list.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5307` on its own line; body: the measured failure and peak, the fix and why, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED; no credential value in the PR body.

CONTRACT.md is binding and wins where this file and it disagree.
