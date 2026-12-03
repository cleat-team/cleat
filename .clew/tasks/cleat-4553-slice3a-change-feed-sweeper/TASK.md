cleat#4553: the change feed's sweeper: retention in cursor order, a per-tenant low-water mark, and the 410 below it (slice 3a, PostgreSQL only)

The change feed (design `docs/design/change-feed.md`) writes rows and serves them, but nothing deletes them, and a consumer whose cursor falls behind has no way to be told. This task is the design's slice 3: the sweeper, the low-water mark, the `410` below it, the retention setter and the epoch reset, on PostgreSQL.

## For this task

**Serial hold, first line: this task changes the worker's retention loop in `cmd/cleat-worker/setup.go` (`retentionLoop`, `runRetentionSweepAt`, `retentionOfOtherTenants`, `sweepOtherTenants`) and the change feed's store and route (`engine/store_change_feed.go`, `cmd/cleat-worker/changes_route.go`). It must not run beside another task that changes those functions or files (a per-tenant retention setting, cleat#3707; the feed's `wait` slice, which edits the same route). If you find another open pull request that changes one of them when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4553`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4553" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is slice 3a of the change feed's design, PostgreSQL only: the feed's rows are deleted by a sweeper in cursor order with a per-tenant low-water mark, and a cursor below the mark answers `410`.** The retention runs on the 7-day default of migration 014. **The retention setter, `reset-epoch` and the restore test are slice 3b, a separate task that follows this one, and this PR says so under "Not done".** No other dialect, no `wait`, no SSE.

## Background (READ at `develop`; confirm each place at your head and say in the PR what differs)

The design is `docs/design/change-feed.md` (read sections 4, 5, 6, 10 and 11 first). **The maintainers accepted every recommended answer in its section 11**, including: the epoch keeps the PostgreSQL timeline and `reset-epoch` is documented (8); the retention default is 7 days (9), **which is a proposal that is not derived from any measurement: say so in the documentation and in the PR body, and do not present it as tuned**; SQL Server's `OUTPUT` rewrite (3, a separate slice 0) and MySQL (7) are NOT in this task.

**What is merged (READ):** the tables (migration `014_the_change_feed_tables_exist_and_are_off.sql`: `change_feed_meta` with `enabled`, `epoch`, `retention` default 7 days and a check that it is positive; `workflow_changes` with `xid` and `seq` as the position; `workflow_change_heads` with `last_xact`; `workflow_change_marks(tenant_id, low_water_xid, low_water_seq)`), the switch (`admin.change_feed_enable` and `admin.change_feed_disable`, each of which TRUNCATEs the three tables and sets a new epoch), the triggers that write the feed (PR #4703, off by default), and the read route `GET /api/workflows/changes` (PR #4716, no `wait`), which answers `410 change_feed_cursor_expired` today only for a cursor of another epoch or above the database's high-water mark (`engine/store_change_feed.go`, `ErrChangeFeedCursorExpired`). **Nothing deletes a feed row, nothing writes `workflow_change_marks`, nothing reads it, `change_feed_meta.retention` has no setter, and `reset-epoch` does not exist** (`docs/operations/change-feed.md` says the last comes with a later slice; the setter and `reset-epoch` are slice 3b, not this task). The tables are PostgreSQL-only today; the feed's tests carry skip-ledger fragments (READ `scripts/skip-ledger.d/test-the-change-feed-*`).

## For this task

**What to do, in this order (READ each place at your head first; commit and PUSH after each item, so a stopped phase loses at most one):**
1. **The sweeper, per tenant.** One method on the PostgreSQL store, exposed through a small OPTIONAL interface beside `ChangeFeedReader` in `engine/store_change_feed.go` (READ it: `ChangeFeedReader` is implemented by `*PostgresStore` only, and the sharded, MySQL and SQL Server stores do not implement it), which the worker reaches by a type assertion, so no other store changes. Per tenant, in ONE transaction, as the design says in section 6: **P = the highest position among the tenant's `workflow_changes` rows with `changed_at < cutoff` AND position below the visibility bound** (`xid < pg_snapshot_xmin(pg_current_snapshot())`, the bound the read query already uses: reuse it, do not re-derive it); **delete every row of the tenant with position <= P, including rows that are newer by time but below P**; **in the same transaction set the tenant's `low_water` to P** (an upsert that never lowers it); and delete the tenant's `workflow_change_heads` rows whose `deleted` tombstone is older than the cutoff. **Never use "the minimum retained position" as the mark:** on PostgreSQL time order and xid order can disagree (a row with a later time and a lower xid, a row with an earlier time and a higher xid), and a cursor between a deleted row and a kept row would then skip silently. The cutoff is `now() - change_feed_meta.retention`, read on each sweep.
2. **The read side: a cursor below the tenant's mark answers `410`.** In `ReadChanges`, a cursor with position below the tenant's `low_water` answers `ErrChangeFeedCursorExpired` and the route's `410 change_feed_cursor_expired` body with the resync path (READ what the body says at `changes_route.go` and extend it only as far as the design's section 6 "Resync" needs). **The mark and the rows must be read in the same snapshot** as the existing query reads its bound. **The idle-database test must still pass:** `after=latest` then an immediate second poll returns `200` with an empty page, never `410` (design section 4).
3. **Wiring.** Call the sweeper from the worker's retention loop for the worker's own tenant and for the other tenants it serves (`sweepOtherTenants`), **only when the feed is enabled, and independent of the three run-retention flags** (READ `retentionLoop`'s gating: if it does not run when those flags are 0, say what you changed and why). The cutoff is `now() - change_feed_meta.retention`, read on each sweep, **on the 7-day default of migration 014: that default is a proposal and is not derived from any measurement.** No setter, no new migration and no `cleatctl` command in this task (slice 3b).
4. **Documentation and the changelog.** `docs/operations/change-feed.md` (retention and its 7-day default as an unmeasured proposal; the sweeper's rule and why the mark is a position and not a time; the resync procedure of design section 6, step by step: take `after=latest` first, list with state, build a fresh projection or mark-and-sweep, seed `change_seq`, consume), `docs/reference/change-feed.md` (every case that answers `410`), and one changelog fragment (READ `changelog.d/README.md`; never edit `CHANGELOG.md`). **Say in the documentation that the retention setter and `reset-epoch` come with the next slice.**

**The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only).** PostgreSQL tests; the repository's rule for a single-dialect test applies (a skip-ledger fragment in the same commit: run the test once with only the PostgreSQL DSN set, read the skip names, add the 4-line fragment):
- **The interleaving known-positive (design section 6):** seed a row with a LATER time and a LOWER position, a row with an EARLIER time and a HIGHER position, and a cursor between them; sweep with a cutoff between the two times; **the cursor answers `410`; no row a consumer's cursor still needs is deleted without that answer.** **Mutant: the mark is the minimum retained position: red (a silent skip).**
- **Only below the bound:** a row written by a transaction that is still open when the sweeper runs is never deleted and the mark never passes it; after that transaction commits (its row lands at a position the mark has not passed) a consumer still receives it. **Mutant: the sweeper ignores the bound: red.**
- **Delete and mark together:** an error injected between the delete and the mark's write leaves neither done (the transaction rolls back). **Mutant: the mark written in a second transaction: red.**
- **Tenants are isolated:** a sweep for tenant A deletes nothing of tenant B's rows, marks or heads (the tables FORCE row-level security: the sweeper runs under the tenant). **Mutant: the sweeper runs without a tenant filter: red.**
- **Tombstone heads:** a head whose `deleted` tombstone is older than the cutoff is deleted; a younger one is kept. **Mutant: heads never swept: red.**
- **The `410` below the mark** (through the route, with a real cursor); the idle-database test (item 2) still green.
- **No new `testdata` Go fixture unless unavoidable. Run `scripts/check-skips.sh` and the whole-package guards of the packages you touch BEFORE the first push** (`engine`, `cmd/cleat-worker`, `cmd/cleatctl`: a new table or command can trip the census tests such as `coretables.go` and the reseal census), and say what they printed.

**The run order and the time.** The implementation phase has a hard limit of 180 minutes, and a PostgreSQL container is needed. **After reading the code, estimate the total in the plan and CUT to fit 150 minutes** in this order: items 1 and 2 with their tests (the interleaving, the bound, delete-and-mark together, the `410`), then item 3 with the isolation and tombstone tests, then item 4; say what you cut and mark it UNMEASURED in the PR.

**What the PR body must say:** what each item changed; every test with its mutant and the output that went red; the guards' output; **that the 7-day retention default is a proposal that is not derived from any measurement**; every claim READ, MEASURED or UNMEASURED; the container and its removal; and **what is not done: slice 3b (the retention setter and `admin.change_feed_set_retention`, `cleatctl change-feed set-retention`, `reset-epoch`, and the restore test, which the design left UNMEASURED), SQL Server's slice 0 and any non-PostgreSQL producer, MySQL, `wait` and the waiter cap (slice 4), SSE (slice 5), the sharded-worker refusal (slice 6), a per-tenant retention setting (cleat#3707).**

**Not in this task (each named in the PR body as not done):** **the retention setter, `reset-epoch` and the restore test (slice 3b, a separate task that follows this one);** the feed's other dialects and slices (above); any change to the run-retention flags or to how runs are deleted; the triggers and the producer (PRs #4697 and #4703); a per-tenant or per-definition retention (the feed's retention is one value per database, as the design says; cleat#3707 is its own design); the `wait` parameter.

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

