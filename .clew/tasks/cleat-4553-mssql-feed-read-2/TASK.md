cleat#4553 (SQL Server, read): the change feed's read method and route support on SQL Server, with the position rule per dialect and the 410 cases; the feed stays off until the sweeper text lands

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/store_change_feed.go` (only the types and interface lines the generalisation needs), a new `engine/mssql_change_feed_read.go`, new tests under `engine/` and `cmd/cleat-worker/`, `cmd/cleat-worker/changes_route.go` (the cursor encoding and the `501` message only), `docs/reference/change-feed.md`, `docs/operations/change-feed.md`, `scripts/skip-ledger.d/` fragments, one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **The SQL Server producers' triggers merged as PR #4846 (migration 031): confirm the tables, switch, epoch and the trigger on your base, and start only when the coordinator says go — if they are not on your base, stop and say so. This re-dispatch follows the aborted cleat-4553-mssql-feed-read (run ab3c86f9, `failed`); the feed is still OFF, and this task does not change that.** It must not run beside the other SQL Server feed texts, or the PostgreSQL slice 4 to 6 tasks (`changes_route.go`, `docs/reference/change-feed.md`). **It adds no migration** (the tables, switch, epoch UUID and triggers are the producers task's; if you find one missing there, stop and say so).

## Background (READ at `develop`; the design is `docs/design/change-feed.md`, written at `12b949a5`: confirm each place at your head and say in the PR what differs)

**What is merged (the template, READ at `develop` `9f2e37af` (2026-12-07)):** for PostgreSQL, slice 2 (cleat#4716: `engine/store_change_feed.go`, `cmd/cleat-worker/changes_route.go`, `engine/the_change_feed_read_*_test.go`, `cmd/cleat-worker/the_change_feed_route_test.go`, `docs/reference/change-feed.md`), slice 3a (cleat#4739: `engine/store_change_feed_sweep.go`, the retention wiring in `cmd/cleat-worker/setup.go` at about 8245-8261, 8326-8331 and 8357, `engine/the_change_feed_sweep_*_test.go`) and slice 3b (cleat#4748: `migrations/postgres/017_...`, `cmd/cleatctl/changefeed.go`, `engine/the_change_feed_{retention_setter,reset_epoch,admin_functions_are_operator_actions}_test.go`). The interfaces are `engine.ChangeFeedReader` and `engine.ChangeFeedSweeper`, documented as "implemented by `*PostgresStore` only"; the worker reaches them by a type assertion; the route answers `501` (`changeFeedUnavailableMessage`) for a store that has no reader. `ChangeFeedPosition` (`XID`, `Seq`), `ChangeFeedCursor`, `ChangeFeedRead` and `ChangeFeedSweep` (`Bound uint64`, `P`, `LowWater`) are shaped for PostgreSQL: **how far they generalise (a dialect-neutral position, or a per-dialect type behind the interface) is the plan's first decision; say it, and keep the PostgreSQL behaviour and its tests unchanged** (UNREAD here how far the change reaches).

**The owner's decision (design questions 3 and 7):** SQL Server gets the feed by the slice-0 rewrite. Read the design's sections 4, 7, 8 and 10 in full first. The SQL Server rule for a position is `pos rowversion` (read as a `bigint`); the bound is `MIN_ACTIVE_ROWVERSION()`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.) **The feed stays OFF on SQL Server until ALL of its texts have merged (producers, read, sweeper and setter): the switch is off, and the documents must not say the feed works on SQL Server before the last one lands.** The documentation this task writes says plainly which of the three are merged and that the switch must not be turned on yet where the sweeper is missing (a feed that is on and never swept grows without bound).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Build, in this order (commit and PUSH after each):**
1. **The plan's first decision:** how `ChangeFeedPosition`, `ChangeFeedCursor` and `ChangeFeedRead` carry a `pos rowversion` (read as a `bigint`) on SQL Server while PostgreSQL keeps `(XID, Seq)`; the smallest change that keeps every PostgreSQL test green and unchanged. Say it in the plan.
2. **`MSSQLStore.ReadChanges`** (`engine/mssql_change_feed_read.go`, the PostgreSQL `ReadChanges` as the template): per-tenant read through the same transaction and tenant context every other SQL Server read uses (READ it); `limit`, the state budget and the opened-row count as PostgreSQL does.
3. **The statement order (design section 4, "SQL Server under RCSI"): read the bound ALONE, `SELECT MIN_ACTIVE_ROWVERSION()`, in its own statement and outside any `SNAPSHOT`-isolation transaction, THEN read the page with `pos > @cursor AND pos < @bound` using that value as a parameter.** One statement for both is the race the design names (INFERRED, SQL Server documentation; not measured). `after=latest` yields `B - 1` as a `bigint`, and a page that is not full sets `next` to that same value, never past the bound. **Run every position test twice: with `READ_COMMITTED_SNAPSHOT` ON and OFF** (`ALTER DATABASE ... SET READ_COMMITTED_SNAPSHOT`, in the test's own database; the test containers run with it OFF, production with it ON: READ `docs/reference/database-backends.md` section 8.5), and say which test ran in which mode. The width of the RCSI race window is UNMEASURED: a test that cannot hit it says so.
4. **The epoch (section 4):** the cursor's epoch is a hash of the feed-owned UUID in `change_feed_meta` and `recovery_fork_guid` from `sys.database_recovery_status`, read when the feed answers. READ how the PostgreSQL probe handles a refused privilege (`probeChangeFeedIdentity`, `effectiveEpoch`, and the log line it writes once per pool) and mirror it: **if the probe is refused, the epoch is the feed's own UUID alone, a restore is not detected, and the restore runbook must run `reset-epoch`.** Whether the application role may read the source (`recovery_fork_guid` from `sys.database_recovery_status`) is UNREAD: measure it with the per-tenant role, or say UNMEASURED.
5. **The route:** `cmd/cleat-worker/changes_route.go` type-asserts `engine.ChangeFeedReader`; with `MSSQLStore` implementing it the `501` is no longer reached for SQL Server: READ what it answers while the switch is off, and that the cursor encodes the new position. Say how the cursor's JSON form carries the position on each dialect and show a PostgreSQL cursor still decodes.
6. **Docs:** `docs/reference/change-feed.md` currently says "PostgreSQL only ... SQL Server answers `501`": rewrite that sentence per dialect so it states what is merged for SQL Server and what is not (the sweeper and setter), without saying it works; `docs/operations/change-feed.md` gets a SQL Server read section.

**Tests (write each, then FALSIFY it: apply the stated mutant, run only that test with `-run` and a short `-timeout`, watch it red, read why, restore; the red test names go in the PR body).** Reuse the PostgreSQL test shapes (`the_change_feed_read_harness_test.go`, `_position_`, `_content_`, `_epoch_probe_`; the route tests), run on SQL Server:
1. **The gap and boundary tests (section 4, tests 2 and 3):** a row with the lower position commits last and the consumer still gets it; `after=latest` taken while a transaction that has emitted is open, then that transaction commits: the next read from that cursor returns its row. Mutant: advance `next` past the bound.
2. **The stall test (test 1):** an open transaction that has emitted holds the page back: its row is not returned while it is open and is returned once it ends. With RCSI on and off. Mutant: drop the bound.
3. **The per-run order (test 4):** on SQL Server assert change n then n+1 (not the PostgreSQL inversion). Mutant: order by something else.
4. **The idle-database test and the strict high-water test:** a cursor the feed itself just issued is never `410` on an idle database; one above `@@DBTS` is `410`. Mutant: `>=` instead of `>`: red.
5. **The epoch:** a cursor from another epoch is `410`; `reset-epoch` is the sweeper-setter text's, so here the test changes the epoch by writing a new UUID into `change_feed_meta` directly (say so). A refused probe falls back to the UUID alone.
6. **Content, as PostgreSQL's:** the state budget cut (`422`), a row that will not open is delivered marked and the next row is reachable, redaction at egress, `limit` rules, an internal definition is `404`, an unknown `def_name` is an empty page, audit metadata on the route, the cursor is refused for another tenant or definition (the hash). Nothing is sealed on SQL Server (READ `engine/mssql_store.go`), so there is no digest and no sealed round-trip: say so.
7. **A cross-tenant known-positive** on the read (the `TenantFilter_` security policies): a principal of tenant B reads nothing of A's feed, and the same test as A shows the data (so the refusal is not a broken fixture).
8. **The `410` below the low-water mark:** the sweeper text writes the mark; this text reads it. Seed a mark row by SQL, a cursor strictly below it is `410`, at it is not. Mutant: `<=`.
9. **A disabled feed refuses every read** (`ErrChangeFeedDisabled`: read how the route answers it). The sharded store still answers `501`.

**Skip ledger and dialect rule.** Every new test over `registeredBackends` or one dialect is run once with ONLY the SQL Server DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit (CLAUDE.md rule 1); run `scripts/check-skips.sh` and the whole-package guards of `engine/` and `cmd/cleat-worker/` before the first push.

**Time:** the implementation phase has a hard limit of 180 minutes: **estimate in the plan and CUT in this order:** items 1-3 and tests 1, 2, 4, 9; then 5-7; then 8; then the RCSI second mode and docs item 6's operations section (mark each cut UNMEASURED).

**Not for this task:** the sweeper, marks written by a sweep, the retention setter, `reset-epoch`, `cmd/cleatctl/`, `setup.go`, any migration, `tiers.yaml`, the producers, the PostgreSQL behaviour, `wait` and SSE.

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
