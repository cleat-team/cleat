SQL Server change-feed high-water test flake when @@DBTS moves between its two reads (cleat#5019)

## Scope

- Find what writes to the scratch database while `TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired` runs (the test sets it READ_ONLY with ROLLBACK IMMEDIATE, yet @@DBTS moved 2009 -> 2010).
- Fix it honestly: isolate the scratch database per test, or retry the two-read sequence a bounded number of times when @@DBTS moves between the reads; after the bounded attempts the test still fails UNMEASURED with a clear message.
- Keep the proof intact: a cursor at `hi` is accepted and `hi+1` refused as `ErrChangeFeedCursorExpired`; a mutant flipping strict `>` to `>=` (or the reverse) still makes the test red.

**Not:** change-feed read semantics, other dialects' tests, other flaky tests.

## Files

`engine/the_change_feed_read_position_on_sql_server_test.go`, `engine/mssql_change_feed_harness_test.go`, `engine/mssql_change_feed_producer_harness_test.go`, `engine/mssql_change_feed_read.go` only if the isolation fix needs a harness hook (state it), one `changelog.d/` fragment only if the repo's policy asks for one on a test-only change. No skip-ledger line is expected; if a new skip needs one, name the exact fragment file in the PR body. Anything else it needs, name it in the PR body.

## Tests and safety

Run with SQL Server only (that dialect's DSN as the test header documents; ephemeral container named with the worktree and removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work). Read the skips. The shared machine rules apply: never run `go clean -cache`/`-modcache` or prune; kill only a PID you started; never print or copy credentials; never delete files the task did not create.

## PR

READY; `Closes #5019` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5019-sqlserver-change-feed-flake`; merge by the agent; never merge on red.
