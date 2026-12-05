cleat#4740: measure what the change feed sweeper's scans cost on a realistic feed (EXPLAIN ANALYZE, BUFFERS); add an index only if the cost is not small, else a docs-only PR with the numbers

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits the files named in CONTRACT.md: a new test or script file for the measurement, `docs/benchmarks/` (one new page) or `docs/operations/change-feed.md`, and, ONLY IF the measurement says so, one new PostgreSQL migration and its test. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4739 and cleat#4748 (the sweeper and its setter: both are on `develop` at `a3a70265`) has merged: if that is not on your base, stop and say so: the task was started too early.**

## Background (READ at `develop` `a3a70265`; confirm each place at your head and say in the PR what differs)

**cleat#4740.** The change feed's sweeper (`engine/store_change_feed_sweep.go`, merged as cleat#4739) runs one transaction per tenant, once per retention-loop pass on EVERY worker (so N workers run N sweeps a day per tenant). Its statements, READ:
1. **Step 2, find P** (lines 68-71): `SELECT xid::text, seq FROM workflow_changes WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8 ORDER BY xid DESC, seq DESC LIMIT 1`.
2. **Step 3, delete the prefix** (lines 83-85): `DELETE FROM workflow_changes WHERE tenant_id = $1 AND (xid, seq) <= ($2::text::xid8, $3::bigint)`.
3. **Step 6, the heads** (lines 133-136): `DELETE FROM workflow_change_heads h WHERE h.tenant_id = $1 AND h.changed_at < $2 AND NOT EXISTS (SELECT 1 FROM workflow_payloads p WHERE p.tenant_id = h.tenant_id AND p.id = h.run_id)`.

**The indexes that exist (READ, migration 014):** `workflow_changes` has the primary key `(xid, seq)` and `idx_workflow_changes_poll (tenant_id, def_name, xid, seq)`; `workflow_change_heads` has the primary key `(tenant_id, run_id)`. **No index has `changed_at`**, and the poll index has `def_name` between `tenant_id` and `xid`, so it does not serve an ordering by `xid` for one tenant across definitions (the issue's reading: INFERRED).

**Why the cost matters (READ the file's header, lines 12-16; INFERRED there, UNMEASURED):** the sweep holds a transaction id from its first write to its commit, and while it is open the cluster-wide visibility bound cannot pass that id, so every consumer on the server reads empty pages with an unchanged `next`; and `admin.change_feed_disable/_enable` wait for it. So the sweep's TOTAL transaction time, not only statement 2, is the cost.

**What is NOT known:** the plan the planner picks for statement 2 (a backward walk of the primary key with a filter, or the poll index, or a sort), the buffers it touches, and how any of that grows with the feed. The merged sweeper's PR lists "an index for the sweep's scan" under Not done and states the cost as UNMEASURED. **You are the first to measure it.**

## For this task

**MEASURE FIRST. An index is the LAST thing this task may add, and only if the numbers say so. A PR with no migration is a complete, successful result.**

**Deliverable: ONE PR to `develop`, created READY, `Refs #4740` on a line of its own and "Closes nothing"** (never "does not close #4740": the Closing Reference Check reads that as closing it; a maintainer closes it). It is one of two shapes, decided by the rule below, and the PR body says which and why:
- **Shape A (the cost is small): docs and the measurement script only.** No migration, no engine change.
- **Shape B (the cost is not small): the measurement, ONE new PostgreSQL migration adding the index, the same measurement after it, and the test for the migration.**

**"Not small" is defined here, BEFORE you measure, so the result cannot choose its own bar (these numbers are PROPOSALS, not derived from any measurement: the PR body says so, and the maintainer may change them):** at the **1,000,000-row, one-tenant** size of the steady-state sweep (below), the cost is **not small** if EITHER **(a)** statement 2 alone takes more than **250 ms** (execution time of `EXPLAIN (ANALYZE, BUFFERS)`, the median of 5 runs, warm cache), OR **(b)** the whole sweep transaction (statements 2, 3 and 6 together) takes more than **5 s**, OR **(c)** statement 2 reads more than **50,000 buffers** (shared hit + read), which is about 400 MiB. The reason for these: a sweep holds back every consumer on the server for as long as it runs (above), a pass runs it once per tenant per worker, and 250 ms / 5 s are a fraction of the retention loop's period (24 hours by default: READ `retentionLoop` in `cmd/cleat-worker/setup.go`, `retentionInterval`), so a sweep that fits them costs the consumers a second or less a day. If the numbers are **between** a bar and a plausible reading (within 20 % of one), do NOT add the index: report them and say the bar is ambiguous (Shape A).

**What to do, in this order (commit and PUSH after each item):**
1. **Read first.** `engine/store_change_feed_sweep.go`, migration 014, the three harness files named above; say in the PR what differs from this text. Take the PostgreSQL major version the engine tests use (READ the container image in `scripts/` or the CI workflow) and say it.
2. **Build the feed in two stages, and say plainly which part is real.**
   - **Stage 1 (REAL):** with the feed ON (`enableFeed`), create about 2,000 runs through the real store (the engine tests' own workflow helpers, e.g. `newIntentWorkflow`) and publish state on each, so the triggers write real rows. Read the rows' real shape: bytes of `state`, the number of rows per run, the `def_name` values, how `xid` and `changed_at` relate (they rise together except where two transactions interleave). **Report those numbers.**
   - **Stage 2 (SYNTHETIC, labelled):** scale to the sizes below with `INSERT ... SELECT ... FROM generate_series(...)` into `workflow_changes`, copying Stage 1's row shape (state size, `def_name` spread over about 10 definitions, `kind`/`status` mix) with `xid` and `changed_at` rising together over **30 days** and about **1 % of rows inverted** (a later time with a lower `xid`, as design section 6 describes). **Say the generator and that it is not the triggers.** Also fill `workflow_change_heads` with one head per run and delete the payload rows of about 20 % of the runs so statement 6 has real work.
   - **The visibility bound:** the live bound on a fresh container is far below the seeded `xid`s. Run statements 2 and 3 with the `$3` bound parameter set to a value above every seeded `xid` and say so: the statement text and plan are the same, and the PR body names the value. (Do NOT insert rows with `xid`s below the live bound by burning transaction ids.)
3. **Sizes and tenants:** one tenant at **100,000, 1,000,000 and 5,000,000** rows; and the 1,000,000 case again with **20 tenants** sharing the table (each with 50,000 rows) and with **200 tenants** (5,000 each), because the poll index leads with `tenant_id` and the primary key does not. Retention: the 7-day proposal (design question 9), so the cutoff cuts about 77 % of the 30 days.
4. **Two sweep kinds, each measured:** **(i) the FIRST sweep** of a never-swept feed (deletes the 77 %): the worst case, run once; **(ii) the STEADY-STATE sweep** the day after (deletes about one day of rows): the case that runs every day. Report both; the bars above apply to (ii) at 1,000,000 rows, and (i) is reported and compared against the bar (b) too.
5. **For each statement run `EXPLAIN (ANALYZE, BUFFERS, SETTINGS)`** (the DELETEs inside `BEGIN; ... ROLLBACK;` so the measurement can be repeated), **5 runs, the first discarded (cold cache), the median of the rest**, and paste into the PR body (or the results page): the plan node types, execution time, `Buffers: shared hit/read`, rows removed by filter, and the row count of the table. Run `ANALYZE workflow_changes` before and say so. **Never print a state value**: the state column is jsonb that may be sealed or sensitive on a real deployment: select it as `length(state::text)` in any query that is printed.
6. **The decision, written in the PR body as a table:** each bar (a), (b), (c), the measured value at 1,000,000 rows one tenant, and "met / not met". Then Shape A or B.
7. **Shape A:** put the numbers in a new page `docs/benchmarks/change-feed-sweeper-scan.md` (the method, the generator, the table, the plans, the date, the machine, "one container on one machine, PostgreSQL <version>: UNMEASURED on a production-sized feed"); add ONE sentence to `docs/operations/change-feed.md` under the sweeper's section stating the measured cost and linking the page; correct the file header of `engine/store_change_feed_sweep.go` ONLY IF its COMMENT is now disproved (a comment edit, no code line). The measurement script (a Go test behind a build tag or an env guard, or a `scripts/` file: say which and why it cannot run in the default CI; **a test that needs several minutes and a large table must not run in the default PR job**) is committed so the number can be repeated.
8. **Shape B only:** the candidates are `(tenant_id, xid, seq)` and one including `changed_at` (the issue names both); **measure both before choosing** and pick the smaller that meets the bars, saying why. The migration is a **new PostgreSQL file with number `024`** (MEASURED on develop 2026-12-05: 019 and 021 exist, so 020/022 are the naive "free" picks — but **020 must NOT be used** (retired number, four live comments cite it, and `scripts/check-postgres-migration-citations.py` refuses a new file under it: the #4787 renumber hit exactly this), **022 is pinned by the running cleat-3707-tp-s5a**, and **023 is also a cited number** in `scripts/migration-citation-baseline.txt`. 024 is the first number that is neither applied, pinned, nor cited; run `python3 scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh` and `scripts/check-postgres-migration-citations.py` before the push and say what they printed), **forward-only, `CREATE INDEX IF NOT EXISTS`, never edit migration 014 or any applied file**, and say whether `CREATE INDEX CONCURRENTLY` is needed (a migration runs in a transaction: READ how the runner treats it, and if the index cannot be concurrent, say what a large existing feed pays at upgrade and say it in the PR under the operator-facing risk). The same `EXPLAIN` after, in the same table. A test that the migration's index exists and that statement 2's plan uses it on a seeded feed (a plan-shape test: it asserts the plan node, not a time). **A mutant:** drop the index in the test database after the migration and see the plan test go red. The change-feed migration-is-forward-only test (`engine/the_change_feed_migration_is_forward_only_test.go`) must still pass: say so with its output.
9. **Skip ledger.** A PostgreSQL-only test over the harness skips in the MySQL and SQL Server CI jobs: run it once with only each of those DSNs set (and none for PostgreSQL), read the skip names, and add the 4-line fragment to `scripts/skip-ledger.d/` in the SAME commit, shaped like `test-a-sweep-never-lowers-the-low-water-mark.tsv`.

**Status of every number:** MEASURED (the command and output are in the PR body) or UNMEASURED. **The PR title says "measure"** in Shape A.

**Not for this task:** any change to the sweeper's SQL or code (if the plan shows a better statement, say so under "Not done": do not change it); a change to the retention default or the sweep period; MySQL or SQL Server (the feed is PostgreSQL-only for these tables); the heads table's index unless statement 6's plan is itself the finding (say so); any `engine/` code line.

**Time:** the implementation phase has a hard limit of 180 minutes. **Estimate in the plan and CUT in this order:** the 5,000,000-row size, then the 200-tenant case, then the first-sweep (i), then the heads statement. Say what you cut and mark it UNMEASURED. Building 5,000,000 rows takes minutes: time each build step and say how long it took.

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
