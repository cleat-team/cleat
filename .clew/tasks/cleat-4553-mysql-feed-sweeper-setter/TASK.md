cleat#4553 (MySQL, sweeper and setter): cursor-order retention with a per-tenant low-water mark, the retention setter and reset-epoch on MySQL; the last text before switch-on

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new `migrations/mysql/0NN_*.sql` (the next free number at your head: migration-adding tasks are serial, ONE in flight), `engine/store_change_feed.go` (only the `ChangeFeedSweep` type lines the generalisation needs), a new `engine/mysql_change_feed_sweep.go`, `cmd/cleatctl/changefeed.go` (and `main.go` / `ported.go` entries only if a subcommand needs one), `cmd/cleat-worker/setup.go` (ONLY if the type-assertion wiring needs a change: expected none), new tests under `engine/` and `cmd/cleatctl/`, `docs/operations/change-feed.md`, `docs/reference/change-feed.md`, `docs/design/change-feed.md` (the section 6 Heads paragraph: its 'the only one built' clause only), `scripts/skip-ledger.d/` fragments, one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after the MySQL read task (cleat-4553-mysql-feed-read) has merged AND the coordinator says go has merged: if that is not on your base, stop and say so: the task was started too early.** It must not run beside another migration-adding task or another MySQL feed text.

## Background (READ at `develop`; the design is `docs/design/change-feed.md`: confirm each place at your head and say in the PR what differs)

**What is merged (the template, READ at `develop` `9f2e37af` (2026-12-07)):** for PostgreSQL, slice 2 (cleat#4716: `engine/store_change_feed.go`, `cmd/cleat-worker/changes_route.go`, `engine/the_change_feed_read_*_test.go`, `cmd/cleat-worker/the_change_feed_route_test.go`, `docs/reference/change-feed.md`), slice 3a (cleat#4739: `engine/store_change_feed_sweep.go`, the retention wiring in `cmd/cleat-worker/setup.go` at about 8245-8261, 8326-8331 and 8357, `engine/the_change_feed_sweep_*_test.go`) and slice 3b (cleat#4748: `migrations/postgres/017_...`, `cmd/cleatctl/changefeed.go`, `engine/the_change_feed_{retention_setter,reset_epoch,admin_functions_are_operator_actions}_test.go`). The interfaces are `engine.ChangeFeedReader` and `engine.ChangeFeedSweeper`, documented as "implemented by `*PostgresStore` only"; the worker reaches them by a type assertion; the route answers `501` (`changeFeedUnavailableMessage`) for a store that has no reader. `ChangeFeedPosition` (`XID`, `Seq`), `ChangeFeedCursor`, `ChangeFeedRead` and `ChangeFeedSweep` (`Bound uint64`, `P`, `LowWater`) are shaped for PostgreSQL: **how far they generalise (a dialect-neutral position, or a per-dialect type behind the interface) is the plan's first decision; say it, and keep the PostgreSQL behaviour and its tests unchanged** (UNREAD here how far the change reaches).

**What this task adds:** the three things PostgreSQL got in slices 3a and 3b, on MySQL: **(1) the sweeper** (`SweepChangeFeed`: per tenant, delete a prefix in cursor order chosen by time, and set the tenant's `low_water` in `workflow_change_marks` in the same transaction; heads whose run is gone and whose `changed_at` is past the cutoff are swept too: READ cleat#4742's correction, the head of a live run is never deleted); **(2) the retention setter** (a database setting in `change_feed_meta`, set through `cleatctl`, an operator action: READ `migrations/postgres/017` and `the_change_feed_admin_functions_are_operator_actions_test.go` for how the PostgreSQL functions are reachable only as the operator); **(3) `reset-epoch`** (a new epoch UUID, the three tables emptied, the switch unchanged: READ `the_change_feed_reset_epoch_test.go` and the PostgreSQL operations page's "Restoring" section). The worker's retention loop reaches the sweeper by a type assertion (`setup.go` about 7673, 8245-8261, 8326-8331, 8357): **READ what `retentionLoop` does when all run-retention flags are 0 and the store is a `ChangeFeedSweeper` (line ~7673): implementing the interface for MySQL changes that decision for MySQL workers, and the PR must say so with a test.**

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.) **The feed stays OFF on MySQL until ALL of its texts have merged (producers, read, sweeper and setter): the switch is off, and the documents must not say the feed works on MySQL before the last one lands.** The documentation this task writes says plainly which of the three are merged and that the switch must not be turned on yet where the sweeper is missing (a feed that is on and never swept grows without bound). **After this merges the MySQL feed is complete; the documents may then say it works on MySQL, and only then, with what is measured and what is not.** `tiers.yaml` is not this task's (the PostgreSQL slices did not set a tier either: READ and say what you found).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Build, in this order (commit and PUSH after each):**
1. **The migration (next free number at your head; run `scripts/check_migration_numbers.py` and `scripts/check-migration-versions.sh` before pushing; never edit an applied migration):** the retention setter and reset-epoch as MySQL procedures or statements the operator role can reach and the tenant role cannot, with the same refusals PostgreSQL 017 has (a retention of zero or below, a missing meta row): READ 017 and mirror it. MySQL has no `TRUNCATE`-under-policy issue; `reset-epoch` must still be atomic with respect to emitting writers: READ the switch lock order the producers text built (shared on the switch row, then the counter) and take the exclusive form.
2. **`MySQLStore.SweepChangeFeed`** (`engine/mysql_change_feed_sweep.go`, PostgreSQL's `sweepChangeFeed` as the template, including its test hooks for "between the delete and the mark"): P = the highest `pos` among the tenant's rows with `changed_at < cutoff`; **no bound is needed** (a counter position is assigned at commit order: say how you confirmed that no row can land at or below P, as PostgreSQL's argument does: INFERRED unless a test shows it). Delete every row of the tenant with position at or below P, **in the same transaction** upsert the tenant's `low_water` with a guard that never lowers it, delete the heads, read the stored mark back. The sweep is per tenant, tenant-scoped through the same context every other MySQL write uses.
3. **`cleatctl change-feed` on MySQL:** READ `cmd/cleatctl/changefeed.go` (PostgreSQL-only: `set_config('search_path', ...)`, one connection) and `speaks_three_dialects_test.go`; add the MySQL path with the same subcommands (`set-retention`, `reset-epoch` with its confirmation) and the same exit codes. Say how the schema/database argument maps on MySQL.
4. **Wiring:** implement `engine.ChangeFeedSweeper` for `MySQLStore` and read what the worker then does (item above); change `setup.go` only if it must, and then minimally.
5. **Docs:** `docs/operations/change-feed.md` (MySQL section: the setter, `reset-epoch`, the restore runbook line, retention default), `docs/reference/change-feed.md` (the `410` cases, the sentence about MySQL).
6. **The design document's "only one built" clause (cleat#4760).** cleat#4760 added a **Heads.** paragraph to `docs/design/change-feed.md` section 6 that says, READ at `307cec13`, that this is PostgreSQL's sweeper, "the only one built", and that `migrations/mysql` and `migrations/mssql` have no change-feed table. After this task merges, **"the only one built" is false for MySQL.** Edit **that clause only** (the producers text updates the "no change-feed table" half): replace it with a statement that names only MySQL and PostgreSQL, for example "PostgreSQL's and MySQL's sweepers are built (READ at `<your head sha>`, not run)", so the sentence stays true whichever dialect's task merges first (name only what you built and PostgreSQL's, never the other dialect). **The PR body shows `grep -n 'the only one built' docs/design/change-feed.md` before and after.** **If cleat#4760 has not merged when you start (the grep prints nothing), say so under Deviations and do NOT add a paragraph.**

**Tests (each FALSIFIED by a named mutant; the red test names in the PR body), reusing the PostgreSQL shapes (`the_change_feed_sweep_*_test.go`, `_retention_setter_`, `_reset_epoch_`, `_admin_functions_`) on MySQL:**
1. **The prefix delete in cursor order:** the interleaving known-positive (a row with a later time and a lower position, and a row with an earlier time and a higher position, and a cursor between them): after the sweep the cursor is `410`. Mutant: delete by time only.
2. **A sweep never lowers the mark;** **a sweep never passes a row of an open transaction** (say what holds the line on MySQL); **a sweep that fails between the delete and the mark leaves neither done** (hook); **a sweep that finds no position still reports the stored mark;** **a sweep for one tenant touches no other tenant's rows, marks or heads** (cross-tenant known-positive, none (MySQL is single-tenant: READ `docs/explanation/security-model.md`; UNREAD whether the feed tables still carry a `tenant_id` column the producers text added: read its migration)); **a head of a live run is never swept, a head of a deleted run past the cutoff is.**
3. **The setter:** a value takes effect on the next sweep; zero and negative are refused; the tenant role cannot call it (operator-only), the operator role can. **`reset-epoch`:** every old cursor is `410`, the three tables are empty, the switch is unchanged, a confirmation mismatch cancels (cleatctl test).
4. **The retention loop wiring:** a worker on MySQL with a feed on sweeps; with the feed off it does not and logs nothing noisy; the all-flags-0 early return is decided as stated. Mutant: skip the type assertion.
5. **The restore test is UNMEASURED here:** the PostgreSQL restore test (cleat-4553-s3c-restore-test) does not cover MySQL; say so in the docs and the PR ("not measured: a restore on MySQL"); do not write a restore test in this task.

**Skip ledger and dialect rule.** Every new test over `registeredBackends` or one dialect is run once with ONLY the MySQL DSN set, its skip names read, and the 4-line `scripts/skip-ledger.d/` fragment in the same commit; run `scripts/check-skips.sh`, the migration guards and the whole-package guards before the first push.

**Time:** the implementation phase has a hard limit of 180 minutes: **estimate in the plan and CUT in this order:** items 1, 2, tests 1, 2; then 3 and test 3; then 4 and test 4; then docs (mark each cut UNMEASURED). If the cleatctl path (item 3) is not started by minute 120, open the PR without it and name it under "Not done": the setter and `reset-epoch` are then reachable only as SQL, and the docs say so.

**Not for this task:** the read method (the read task's), the producers, the triggers, a restore test, `wait`, SSE, `tiers.yaml`, the PostgreSQL behaviour, MySQL/SQL Server code of the other dialect, any other line of `docs/design/change-feed.md`.

**Acceptance, in addition to the list below:** the PR body shows `grep -n 'the only one built' docs/design/change-feed.md` before and after your edit (or says under Deviations that cleat#4760 had not merged and no paragraph was added), and the clause you wrote names only MySQL and PostgreSQL.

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
