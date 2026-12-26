cleat#5019: SQL Server change-feed high-water test flakes when @@DBTS moves between its two reads

Read cleat#5019 and the code at your base: `engine/the_change_feed_read_position_on_sql_server_test.go` (`TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired`, the `ALTER DATABASE CURRENT SET READ_ONLY WITH ROLLBACK IMMEDIATE` and the 30-attempt `latest` loop, the `probe2.hi != hi` UNMEASURED fatal at the bottom), `engine/mssql_change_feed_harness_test.go`, `engine/mssql_change_feed_producer_harness_test.go`, `engine/mssql_change_feed_read.go`, and the failure records in the issue (PRs #5011 and #5016, 12-13/14, same message: "@@DBTS moved from 2009 to 2010 between the reads"). One PR:

**1. Establish what moves `@@DBTS` in the scratch database while the test runs.** The test already makes the database READ_ONLY with ROLLBACK IMMEDIATE, so find what still writes to it (another test or the harness sharing the database, the RCSI-mode toggle, a background/agent job, the read-only switch itself). Say what you found with the evidence.

**2. Fix it honestly, one of the two ways the issue names:** isolate the scratch database per test so nothing else writes to it, or retry the two-read sequence a bounded number of times when `@@DBTS` moves between the reads. Keep the precondition honest: after the bounded attempts, the test still fails UNMEASURED with a clear message rather than asserting on a moved high-water mark. Do not weaken what the test proves — a cursor at `hi` is accepted (no rows, no error) and `hi+1` is refused as `ErrChangeFeedCursorExpired`; a mutant that flips the feed's strict `>` to `>=` (or the reverse) must still make this test red. Keep the existing 30-attempt `latest` loop's meaning unless your fix supersedes it (say so).

**3. Verify.** Run the test on SQL Server with only that dialect's DSN (container or the repo's rig as the test header documents), read the skips (no new skip is expected; if one is needed, name the exact skip-ledger fragment file in the PR body). Run the mutants above red-before, then restored. Report the exact commands and result lines.

Not in scope: any change to the change-feed read semantics or other dialects' tests; other flaky tests.

PR: READY; `Closes #5019` on its own line; body Summary, Verification (commands and result lines), Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
