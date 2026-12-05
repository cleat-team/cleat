cleat#4553 slice 6: a sharded worker refuses the change feed, with the refusal pinned and the one thing missing added (a feed switched on in a shard's database is swept by nobody, and nothing says so)

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/main.go` (the sharded branch, about lines 1010-1160, ONE call added), a new `cmd/cleat-worker/change_feed_sharded_check.go`, `cmd/cleat-worker/changes_route.go` (the 501 message only, if it must change), `docs/reference/change-feed.md`, `docs/operations/change-feed.md`, `tiers.yaml` (the change-feed entry). It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after slice 4 (task `cleat-4553-s4-wait-2`: it adds the change-feed entry to `tiers.yaml` and edits the two docs pages) has merged: if that is not on your base, stop and say so: the task was started too early.** If slice 4's entry is NOT in `tiers.yaml` at your base, stop and say so.

## Background (READ at `develop` `a3a70265`; confirm each place at your head and say in the PR what differs)

**Slice 6 of the design is mostly already true.** `docs/design/change-feed.md` section 10 says "Sharded worker: refused with a clear error until then (the `tiers.yaml` precedent). A per-tenant feed spans shards and needs a per-shard position (INFERRED)." What `develop` does today:
- **The route.** `handleChangeFeed` (`cmd/cleat-worker/changes_route.go`) answers `501` with `changeFeedUnavailableMessage` for any store that is not an `engine.ChangeFeedReader`; the message already says "a sharded deployment cannot: serving many tenants on a sharded worker is not supported yet, cleat#3606". `*engine.PostgresStore` is the only reader (READ: `engine/store_change_feed.go`); `engine.ShardedStore` is not. **`TestAShardedWorkerIsRefusedWith501` (`cmd/cleat-worker/the_change_feed_route_test.go`) already pins the `501` with a real `engine.NewShardedStore` of two mock shards**: READ it; do not duplicate it.
- **The sweeper.** The retention loop sweeps the feed only for a store that is an `engine.ChangeFeedSweeper` (`cmd/cleat-worker/setup.go` about :8245 and :8326, `changeFeedSweepable` about :8356); `ShardedStore` is not one, so **a sharded worker never sweeps any feed**. `docs/operations/change-feed.md` says so in one sentence and calls the refusal "a later slice".
- **`tiers.yaml`.** Slice 4 adds the feed's entry; the precedent for "not on a sharded worker" is the `cross-tenant-claim` entry ("NOT ... on a sharded worker").

**What is missing (INFERRED, not run).** Every shard's database receives the migrations (READ: `cmd/cleat-worker/main.go` about :1013-1060, `shardMigrationTargets`), so **each shard has the feed's tables and triggers, off**. The switch is a database function (`admin.change_feed_enable`), callable by an operator on any database. If an operator calls it on a shard's database, **the triggers write feed rows there and no sharded worker ever sweeps them, and no log, metric or doc tells the operator**: the table grows without a bound, for a feed the route refuses to read. A per-tenant feed also spans shards (a run lives on the shard its workflow id maps to: READ `ShardedStore.getShard`), so a per-shard feed would be a partial one.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** PostgreSQL only (sharding is a PostgreSQL configuration, READ in `main.go`).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (READ each place at your head first; commit and PUSH after each item):**
1. **Pin what is true** (tests only, no product change): (a) **`engine.ShardedStore` is neither an `engine.ChangeFeedReader` nor an `engine.ChangeFeedSweeper`** (a test that asserts the type assertions are false; **mutant: add a `ReadChanges` method to `ShardedStore` in your working tree that returns an empty page: this test goes red, and so does `TestAShardedWorkerIsRefusedWith501`: say which went red and why**); (b) **the retention loop on a sharded store calls no feed sweeper** and `changeFeedSweepable` is false for it (reuse the probe types in `the_change_feed_retention_wiring_test.go`; **mutant: make `changeFeedSweepable` true: red**). Say in the PR body that (a) overlaps `TestAShardedWorkerIsRefusedWith501` in the route and what each adds.
2. **The check that is missing, decided by reading.** A sharded worker, at startup after the migrations and before it serves, **reads each shard's `change_feed_meta.enabled` and, for every shard where it is true, logs ONE `ERROR` naming the shard(s)** ("the change feed is switched on in the database of shard X; a sharded worker does not read or sweep it; its rows will accumulate; switch it off with `SELECT admin.change_feed_disable('<schema>')`: see docs/operations/change-feed.md"), **and does not refuse to start** (refusing would stop every worker of a deployment for an optional feature an administrator turned on). READ how `shardMigrationTargets` carries the schema and use the same schema qualification; a shard whose read fails logs a `WARN` naming the shard and the error and the worker still starts. **If, after reading, you find a better place or a stronger action (a refusal to start; a metric; sweeping each shard with `ShardStore(name)`), do NOT build it: record it under "Deviations" with the reason, and build the log.** **Say which alternatives you considered in the PR body**; the owner chooses a stronger one.
3. **Tests for item 2**, real PostgreSQL (`testutil.SuiteTestDB`), each falsified by a named mutant (apply, run only that test with `-run` and `-timeout 2m`, watch it red, read why, restore): (a) **feed on in a shard's database: one `ERROR`, naming that shard and not another** (two databases, one on, one off, with a captured `slog` handler); mutant: check only the first shard: red. (b) **feed off in every shard: no line** (the control that makes (a) mean something); mutant: log for every shard: red. (c) **a shard whose read fails (a database that has no `change_feed_meta` yet, or a closed pool): a `WARN`, no panic, the function returns and the others are still checked**; mutant: return on the first error: red. (d) **the schema is honoured** (a shard configured with a non-default schema): mutant: ignore the schema: red. The skip-ledger rule applies to every test over a single dialect (READ one fragment in `scripts/skip-ledger.d/`; run each test once with ONLY the PostgreSQL DSN set and read the skip names).
4. **Docs and `tiers.yaml`.** `docs/operations/change-feed.md`: replace "(the sharded-worker refusal is a later slice)" with what is true now (the route answers 501; the worker neither reads nor sweeps; the startup `ERROR`; why: a per-tenant feed spans shards; the recommended `admin.change_feed_disable` line); `docs/reference/change-feed.md`: one sentence naming the 501 on a sharded worker; the change-feed entry in `tiers.yaml` states **NOT on a sharded worker** with the pinning tests named (READ how `cross-tenant-claim` writes it); run the guard that parses `tiers.yaml` and say what it printed. Every claim READ, MEASURED (test or command) or UNMEASURED; **one changelog fragment** (`changelog.d/4553-*`, shape of the existing ones).

**Not for this task:** sweeping or reading a feed on a sharded worker, a per-shard cursor, a refusal to start, a new flag, a metric, any change to `ShardedStore` beyond the working-tree mutant (not committed), MySQL or SQL Server, the sweeper, the route's behaviour for any other store, and a startup check for a NON-sharded worker.

**Time:** the implementation phase has a hard limit of 180 minutes; **estimate the total in the plan and CUT to fit 60 minutes** in this order: item 2 with test 3(a)(b), item 1(a), item 4, then 3(c)(d), then 1(b); say what you cut and mark it UNMEASURED.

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
