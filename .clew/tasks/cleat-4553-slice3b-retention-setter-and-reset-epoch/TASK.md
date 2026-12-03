cleat#4553: the change feed's retention setter and reset-epoch (slice 3b, PostgreSQL only)

The change feed deletes its old rows (slice 3a, merged), but its retention can only be changed by editing the database, and an operator who restores a database has no way to tell consumers to start over. This task adds both: a retention setter and `reset-epoch`, each as an `admin.*` function and a `cleatctl` command, on PostgreSQL.

## For this task

**Serial hold, first line: this task adds a new file in `migrations/postgres/`, a new command group in `cmd/cleatctl/` (it edits `cmd/cleatctl/main.go` and `cmd/cleatctl/ported.go`) and edits `docs/operations/change-feed.md`. It must not run beside another task that adds a PostgreSQL migration, edits those `cmd/cleatctl` files, or edits that document (a per-tenant retention setting, cleat#3707; the audit log's stream split). If you find another open pull request that does when you start, stop and say so in your result. It does NOT edit `cmd/cleat-worker/`, `engine/store_change_feed*.go` or `docs/design/change-feed.md`.**

**Deliverable: one PR to `develop`** (`Refs #4553`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4553" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is slice 3b of the change feed's design, PostgreSQL only: an operator can set the feed's retention and can reset its epoch, with two `cleatctl` commands over two new `admin.*` functions.** The sweeper (slice 3a, cleat#4739) is merged and reads the retention on every sweep, so a new value takes effect at the next sweep with no worker change.

## Background (READ at `develop`; confirm each place at your head and say in the PR what differs)

The design is `docs/design/change-feed.md` (read section 4 "Epoch: restore and failover", section 6 "Retention", section 11). The maintainers accepted every recommended answer in section 11, including: the epoch keeps the PostgreSQL timeline and `reset-epoch` is documented (8); the retention default is 7 days (9), **a proposal that is not derived from any measurement: the documentation and the PR body keep saying so**.

**What exists (READ):** migration 014 (`change_feed_meta`: ONE row per database with `enabled`, `epoch`, `retention interval NOT NULL DEFAULT '7 days'` and a check that it is positive; `admin.change_feed_enable(p_schema text)` and `admin.change_feed_disable(p_schema text)`: `SECURITY DEFINER`, `SET search_path = pg_catalog`, they take the exclusive advisory lock `(1668047718, hashtext(p_schema))`, empty the three feed tables with `TRUNCATE ... CONTINUE IDENTITY`, set a new epoch and return it; `REVOKE ... FROM PUBLIC`, `GRANT EXECUTE ... TO cleat_app`; migration 015 re-created them to refuse a missing meta row, and 016 added the triggers; the latest migration at the time of this text is 016: use the next free number at your head). **There is no setter for `retention`, no `reset-epoch`, and no `cleatctl change-feed` command: the switch is called as SQL (`SELECT admin.change_feed_enable('public')`, `docs/operations/change-feed.md` "Switching the feed").** The application role `cleat_app` cannot `UPDATE change_feed_meta` directly (`TestTheChangeFeedSwitchIsAnOperatorAction` asserts `42501`): the setter must be a function for that reason.

**Why `reset-epoch` exists (design section 4):** the epoch a consumer's cursor carries is a hash of a feed-owned UUID and, where the role may read `pg_control_*`, the server's identity. After a restore or a failover that loses commits the positions rewind; the identity probe detects some cases. **If the probe is refused to the application role, the restore runbook must run `reset-epoch`, which regenerates the UUID**; and **any epoch change must, in one transaction, clear `workflow_change_marks`, truncate `workflow_changes` and clear the heads' `last_xact`**, because a restored dump carries the OLD cluster's xid space: a stale mark would answer `410` to every poll and every resync, and a head's `last_xact` could equal a new transaction's xid and make the coalescing branch lose a change. Unlike `enable`/`disable`, `reset-epoch` does **not** change `enabled`.

## For this task

**What to do, in this order (READ each place at your head first; commit and PUSH after each item, so a stopped phase loses at most one):**
1. **The migration** (one new file in `migrations/postgres/`, the next free number at your head, idempotent as 014 and 015 are, `CREATE OR REPLACE`), defining two functions in the style of 014/015 exactly (`SECURITY DEFINER`, `SET search_path = pg_catalog`, the `p_schema` checks and the missing-meta-row refusal of 015, `REVOKE ... FROM PUBLIC`, `GRANT EXECUTE ... TO cleat_app`):
   - **`admin.change_feed_set_retention(p_schema text, p_retention interval) RETURNS interval`**: refuses NULL and a non-positive value with a clear message (the table's check also refuses it: say which fires first and keep one message), sets `retention` and returns the value now stored. It takes **no** exclusive switch lock (a retention change affects no writer; say so in a comment), and it does not change the epoch or `enabled`.
   - **`admin.change_feed_reset_epoch(p_schema text) RETURNS uuid`**: takes the same exclusive lock as `enable`, then in ONE transaction clears `workflow_change_marks`, truncates `workflow_changes`, sets the heads' `last_xact` to NULL (**do what design section 4 says; if you find that truncating the heads, as `enable` does, is better, say why in the PR and in a comment: a head carries `change_seq`, which a consumer re-seeds on resync**), sets a new epoch, leaves `enabled` as it is, and returns the new epoch.
2. **`cleatctl change-feed set-retention <duration>` and `cleatctl change-feed reset-epoch`**: one new file in `cmd/cleatctl/`, registered in `main.go` as a command group `change-feed` with exactly these two subcommands, `ported.go` entry `{"postgres"}` only (the command refuses with the usual message on MySQL and SQL Server: READ how another PostgreSQL-only command such as `reseal-payloads` does it), the schema from the same flag/env the other `cleatctl` commands use, **`<duration>` accepts Go durations and a plain `Nd` days form (`168h` and `7d`), refuses zero and negative, and prints the stored value back**. READ `cmd/cleatctl/settenantsetting.go` and `cmd/cleatctl/main.go` first and follow their style, flag parsing (`args.go`) and output rules (`printed_output_is_redacted.go`). `reset-epoch` asks for confirmation the way the repository's other destructive `cleatctl` commands do (READ `droptenant.go` for the pattern; a `--yes`-style flag if that is the pattern) and **prints what it does NOT touch: the switch stays as it was.**
3. **Documentation and the changelog.** `docs/operations/change-feed.md`: replace "There is no setter yet" and the "comes with the next slice" sentences with the setter and the commands; a **"Restoring"** section that gives the runbook steps for what this task makes possible (after a restore or a failover that lost commits: run `cleatctl change-feed reset-epoch`; why; what every consumer then does: the resync of the design's section 6) **and says in one sentence that the restore test the design left UNMEASURED is still unmeasured** (slice 3c); the 7-day default stays labelled a proposal, not measured. One changelog fragment (READ `changelog.d/README.md`; never edit `CHANGELOG.md`). If `docs/reference/` or another document lists the `cleatctl` commands, add the new group there (READ `grep -rn "set-tenant-setting" docs`; edit only what lists commands).

**The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only).** PostgreSQL tests with ONE container (CONTRACT.md's rule); the repository's rule for a single-dialect test applies (a skip-ledger fragment in the same commit: run the test once with only the PostgreSQL DSN set, read the skip names). Follow the style of `engine/the_change_feed_switch_waits_for_writers_test.go` and its scratch-database helpers:
- **The setter:** a value is stored and returned; zero, negative and NULL are refused with the one message; a missing meta row is refused (as 015 does); `enabled` and the epoch are unchanged; **the next sweep uses the new value** (a sweep with a retention of 1 hour deletes a row that a sweep with 7 days would keep: use the merged sweeper's test harness: READ `engine/the_change_feed_sweep_harness_test.go`). **Mutant: the function also changes the epoch: red. Mutant: the stored value ignored (the sweep still reads 7 days): red.**
- **Who may call it** (mirror `TestTheChangeFeedSwitchIsAnOperatorAction` for BOTH new functions): a superuser and `cleat_app` may; `PUBLIC` and a tenant role may not (`42501`); `cleat_app` still cannot `UPDATE change_feed_meta` directly. **Mutant: `GRANT EXECUTE ... TO PUBLIC`: red.**
- **`reset-epoch`, all or none and the state it leaves:** with rows, marks and heads seeded and the feed ENABLED: afterwards `enabled` is unchanged and the epoch differs from the old one; `workflow_change_marks` and `workflow_changes` are empty; every head's `last_xact` is NULL (and the heads' `change_seq` as the plan decided); **an injected failure after the first statement leaves the OLD state entirely** (use the hook style of the sweeper's `beforeMark` or a deferred trigger that raises). **Mutant: `last_xact` not cleared: red, and show the consequence: a new transaction whose xid equals a restored head's `last_xact` updates the old outbox row instead of inserting (the coalescing branch of design section 5): the lost change is the reason for the rule.** **Mutant: marks not cleared: red, and show the consequence: a fresh `after=latest` cursor sits below the stale mark and the read answers `410` forever.**
- **`reset-epoch` waits for a writer** the way `enable` does (mirror `TestEnablingTheChangeFeedWaitsForAnInFlightWriter`). **Mutant: the exclusive lock removed: red.**
- **The commands:** `set-retention 7d` and `168h` store the same interval; `0`, `-1h` and `abc` are refused before any SQL runs; the printed value is the stored one; `reset-epoch` without confirmation does nothing; both refuse on MySQL and SQL Server DSNs (the repository's `ported.go` test); `cleatctl --help` lists the group. Follow `cmd/cleatctl/*_test.go` for how a command is tested against a database and without one.
- **No new `testdata` Go fixture. Run `scripts/check-skips.sh`, the migration guards (READ the tests that enumerate `migrations/postgres/`), the `cmd/cleatctl` census tests (`ported.go`, the help text, `coretables.go`) and `engine` whole-package guards BEFORE the first push**, and say what they printed.

**The restore test is NOT in this task, and the reason is the work's, not the time's:** the design's test (backup, write, restore, write, check an old cursor gets `410`) needs the restored database to have a **different `system_identifier` or timeline**, which a restore into a second database of the same PostgreSQL cluster does not give (it keeps both), and the machine allows one PostgreSQL container for this task. It needs a second cluster (or a point-in-time restore) and is proposed as slice 3c. The PR says so under "Not done" and marks the restore test UNMEASURED.

**The run order and the time.** The implementation phase has a hard limit of 180 minutes, and a PostgreSQL container is needed. **After reading the code, estimate the total in the plan and CUT to fit 150 minutes** in this order: item 1 with the setter's and reset-epoch's SQL tests and the grants test, item 2 with the command tests, item 3 (docs and changelog), then the writer-wait test; say what you cut and mark it UNMEASURED in the PR.

**What the PR body must say:** what each item changed; every test with its mutant and the output that went red; the guards' output; **that the 7-day default is a proposal that is not derived from any measurement**; every claim READ, MEASURED or UNMEASURED; the container and its removal; and **what is not done: the restore test (slice 3c: it needs a second cluster or a point-in-time restore), SQL Server's slice 0 and any non-PostgreSQL producer, MySQL, `wait` and the waiter cap (slice 4), SSE (slice 5), the sharded-worker refusal (slice 6), a per-tenant retention (cleat#3707), an index for the sweep's scan (cleat#4740), a test of a sweep racing the switch (cleat#4741), and the design document's tombstone wording (cleat#4742).**

**Not in this task (each named in the PR body as not done):** the restore test; any change to `cmd/cleat-worker/`, `engine/store_change_feed*.go`, the triggers or the producer (migrations 014 and 016); any per-tenant or per-definition retention (the feed's retention is one value per database); a `cleatctl` command to enable or disable the feed (it stays the two SQL calls); `docs/design/change-feed.md`.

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

