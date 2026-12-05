cleat#4741: test the change feed sweeper racing admin.change_feed_enable/disable, and two sweeps of one tenant at once (PostgreSQL tests, each with a mutant; no sweeper change)

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits new test files under `engine/` (named below), `scripts/skip-ledger.d/` fragments, and a comment-only correction of `engine/store_change_feed_sweep.go`'s header IF a measured result disproves a claim in it. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4739 and cleat#4748 (both are on `develop` at `a3a70265`) has merged: if that is not on your base, stop and say so: the task was started too early.**

## Background (READ at `develop` `a3a70265`; confirm each place at your head and say in the PR what differs)

**cleat#4741.** The sweeper (`engine/store_change_feed_sweep.go`) runs ONE transaction per tenant: it reads the switch and the bound, finds P, deletes every row of the tenant at or below P, upserts the tenant's low-water mark, deletes the dead runs' heads, and commits. Its tests (`engine/the_change_feed_sweep_test.go`: `TestASweepDeletesAPrefixInCursorOrder...`, `...NeverPassesARowOfAnOpenTransaction`, `...ThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone`, `TestASweepNeverLowersTheLowWaterMark`, `...ThatFindsNoPositionStillReportsTheStoredMark`) run **one sweep at a time**. The merged PR lists, under "Not done", **a test of a sweep racing `enable`/`disable`** and states two things as INFERRED from PostgreSQL lock semantics, UNMEASURED:
- the sweep's transaction holds an xid while its delete runs, a switch during a sweep waits for it, and
- two workers sweeping one tenant may deadlock and retry on the next pass (24 hours later by default: READ `retentionLoop`, `cmd/cleat-worker/setup.go`).

**The mechanisms to test (READ):**
- **The switch** (`admin.change_feed_enable` / `_disable`, migration 014): `pg_advisory_xact_lock(1668047718, hashtext(schema))` (the EXCLUSIVE form; writers take the shared form), THEN `TRUNCATE` of `workflow_changes`, `workflow_change_heads`, `workflow_change_marks` (`CONTINUE IDENTITY`), THEN an update of `change_feed_meta` (`enabled`, a new `epoch`). **The sweeper takes no advisory lock**: it meets the switch only through TRUNCATE's `ACCESS EXCLUSIVE` table lock against the sweep's row locks and `ROW EXCLUSIVE` table lock (INFERRED: that is what the first test shows).
- **The hook** `changeFeedSweepHooks.beforeMark` (lines 26-29, 96-100) runs after the DELETE and before the mark's upsert, inside the sweep's transaction; an error aborts the sweep. `TestASweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone` uses it. **A hook that BLOCKS (waits on a channel) is how a test holds a sweep open at that point.** Use `store.sweepChangeFeed(ctx, changeFeedSweepHooks{beforeMark: ...})`.
- **The mark's guard** (lines 101-106): `ON CONFLICT (tenant_id) DO UPDATE ... WHERE (EXCLUDED.low_water_xid, EXCLUDED.low_water_seq) > (k.low_water_xid, k.low_water_seq)`. `TestASweepNeverLowersTheLowWaterMark` pins it for a mark seeded BEFORE the sweep; no test pins it for two sweeps IN FLIGHT.
- **The retention setter** `admin.change_feed_set_retention(schema, interval)` (migration 017) lets a test give two sweeps different cutoffs without sleeping.
- **The reader** `ReadChanges` answers `ErrChangeFeedCursorExpired` for a cursor of another epoch, above the high-water mark, or below the tenant's mark.

## For this task

**TEST-ONLY. You change no line of the sweeper's code.** If a test shows a defect (a mark above a surviving row, a deadlock the loop does not survive, a stale mark outliving the epoch), **do not fix it here: write what the test showed in the PR body, keep the test as a documented known-limit test named `TestKnownLimit...` that passes on the CURRENT behaviour and says what it should be, and say the maintainer files the fix.** (File no issue yourself.)

**Deliverable: ONE PR to `develop`, created READY, `Refs #4741` on a line of its own and "Closes nothing"** (never "does not close #4741"). **One PostgreSQL container, named in the CONTRACT.**

**What to do, in this order (write each test, FALSIFY it with its mutant, then commit and push):**

**Helper first.** A test helper (new file) that holds a sweep open: it starts `sweepChangeFeed` in a goroutine with a `beforeMark` hook that signals "reached" on one channel and blocks on another, and returns both channels and the result channel. Every blocking assertion below is by **evidence**, as `the_change_feed_switch_waits_for_writers_test.go` does it (lines 187-206): a row in `pg_locks` with `granted = false` for the waiting backend's `pg_backend_pid()`, polled with a bounded timeout, and **never by a sleep**. A connection the test opens is closed on every exit path and the test says what it was waiting for when its timeout expires.

1. **A sweep held open, then `admin.change_feed_disable` (and again with `_enable`).** Seed eligible rows (`seedFeedRow`, ages beyond the retention), hold a sweep at `beforeMark`, call the switch function on a second connection in a goroutine. **Assert by evidence that the switch waits** (an ungranted lock of the second backend on `workflow_changes`, mode `AccessExclusiveLock`), and **that it holds the advisory lock while it waits**: open a THIRD connection that does a real emitting write (the pattern of `the_change_feed_switch_waits_for_a_real_writer_test.go`) and show by evidence that it waits too: this is the file header's claim "every write that emits a feed row waits behind that TRUNCATE": MEASURED here or UNMEASURED. Release the sweep. Assert: the sweep returned without error or with a named error (say which); the three feed tables are empty; `change_feed_meta` carries a NEW epoch; the stored mark is absent; a cursor taken BEFORE the switch is refused with `ErrChangeFeedCursorExpired`; a cursor taken AFTER (`after=latest`) is read without error; and **the invariant: in no order does a surviving row of the tenant sit at or below the stored mark**. **Mutants (each applied to the working tree or to the test database's function, never committed):** (M1) replace `admin.change_feed_disable` in the TEST database with a version that does not TRUNCATE the marks table (`CREATE OR REPLACE FUNCTION`, test database only): the stale-mark assertion goes red; (M2) a sweep that commits its delete and its mark in two transactions: the held-open case behaves differently, and the test goes red. **If neither goes red, say so: the test then proves nothing about that guard (UNMEASURED).**
2. **The switch first, then a sweep.** Hold the SWITCH open: in a transaction that you do not commit, call `admin.change_feed_disable` (so it has truncated and holds `ACCESS EXCLUSIVE`), then start a sweep on another connection. **Assert by evidence that the sweep waits** (it reads `change_feed_meta` first, which is a plain read, then blocks on `workflow_changes`). Commit the switch. Assert what the sweep returned (`Swept` false and no mark written is the expected, INFERRED shape: **report what it returns; if `Enabled` is still true in its result after the switch disabled the feed, say so**), the tables empty, no stale mark. Mutant: M1's.
3. **The switch waiting for a writer, then a sweep.** Hold a writer's shared advisory lock (the pattern of `TestEnablingTheChangeFeedWaitsForAnInFlightWriter`), start the switch (it waits for the lock BEFORE it truncates), run a whole sweep to completion while the switch waits (it should finish: the sweeper takes no advisory lock: **MEASURED, or the sweep waits and the test says so**), release the writer, assert the end state as in item 1.
4. **Two sweeps of one tenant, a second one with a LARGER P, committing in either order.** Hold sweep A open at `beforeMark` (cutoff from retention R1). Set the retention smaller with `admin.change_feed_set_retention` so sweep B's P is larger; start sweep B in a goroutine. **Assert by evidence that B waits** on A's row locks (an ungranted `transactionid` lock) or say what it did instead. Release A: assert both finish (or name the error), **the final mark equals the LARGER P**, no surviving row at or below it, and the mark was never below the larger P at any commit (read it after A commits and before B finishes if you can, else say so). Then the **mirror**: hold the sweep with the LARGER P and let the smaller commit last. **Mutant (M3):** remove the `WHERE (EXCLUDED...) > (k...)` guard from the upsert in the working tree: the mirror case goes red (the mark is lowered). Name the red test.
5. **Two sweeps of one tenant started together, many rounds (the deadlock claim).** Run **100 rounds** (state the count and say why 100); each round re-seeds a small feed (about 200 rows over a few definitions, ages spanning the cutoff), starts two sweeps on two `PostgresStore`s over the same scratch database at once, and asserts: **no round leaves a surviving row at or below the mark; the mark never moves down between two reads; any error is classified**: a deadlock is SQLSTATE `40P01`, a serialization failure `40001`: count each. **Report the counts as MEASURED** ("k deadlocks in 100 rounds on this machine, PostgreSQL <version>"): **zero in 100 does not prove absence: say so.** If a deadlock occurs, say what the retention loop does with a sweep error (READ `cmd/cleat-worker/setup.go` around `ChangeFeedSweeper`) and that the tenant is not swept again until the next pass. The test **fails** only on a violated invariant, never on the deadlock count itself (a deadlock the loop survives is a finding to report, not a red test); if you judge a deadlock must fail the test, say why. **Bound the whole test at 2 minutes (`-timeout 3m`) and say how long it took.**
6. **Comment correction (only if measured):** if item 1 or 5 DISPROVES a sentence in the sweeper's file header (lines 12-16) or in `docs/operations/change-feed.md`, correct that COMMENT or sentence (no code) and say which. If they are confirmed, leave both and change "INFERRED" to "MEASURED by `<test>`" in a comment only where the header says INFERRED about exactly this.

**Skip ledger.** The tests run over `newFeedStore` (a PostgreSQL scratch database): they skip where no PostgreSQL DSN is set. Run EACH test once with ONLY the MySQL DSN set and once with ONLY the SQL Server DSN set, read the skip names, and add the 4-line fragment per test (or one fragment per file, as the repository's `scripts/skip-ledger.d/README.md` allows: READ it) to `scripts/skip-ledger.d/` in the SAME commit, shaped like `test-a-sweep-never-lowers-the-low-water-mark.tsv`. Run `scripts/check-skips.sh` and the whole `engine` package's guards that scan test files BEFORE the first push, and say so.

**Status of every claim:** MEASURED (the test's name, the command and its output line in the PR body) or UNMEASURED. The file header's INFERRED claims are the claims under test: the PR body has a table: claim, the test, MEASURED/UNMEASURED, what the test showed.

**Not for this task:** any sweeper, switch, trigger or reader change; the retention default; MySQL or SQL Server; an index (cleat#4740 is another task and touches `engine/`'s feed files read-only too: if it is open when you start, say so); a worker-level (HTTP) test.

**Time:** the implementation phase has a hard limit of 180 minutes; **CUT in this order:** item 5's round count (down to 30, say so), then item 3, then the third connection of item 1, then item 6. Mark what you cut UNMEASURED.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
