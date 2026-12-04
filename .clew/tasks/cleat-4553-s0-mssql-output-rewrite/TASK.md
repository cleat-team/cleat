cleat#4553, slice 0 (SQL Server): give the four `OUTPUT INSERTED` statements on workflow_instances an `INTO`, so a trigger can be installed; behaviour-preserving, with a guard and a claim measurement

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/mssql_lifecycle.go`, `engine/mssql_defer_phase.go`, one new test file and one new measurement file under `engine/`, `scripts/skip-ledger.d/` fragments, and at most one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **Change-feed slices for SQL Server (the producers) start only after this one has merged; this task adds no feed code.**

## Background (READ at `develop` `a3a70265`, 2026-12-03; confirm each place at your head and say in the PR what differs)

**The problem (cleat#4553, `docs/design/change-feed.md` section 5 "SQL Server and Msg 334", section 10 slice 0).** The change feed's SQL Server producers are `AFTER INSERT`, `AFTER UPDATE` and `AFTER DELETE` triggers on `workflow_instances`. SQL Server refuses, per DML type, a statement of that type that has an `OUTPUT` clause **without `INTO`** against a table that has a trigger of that type (Msg 334). That was measured on 2026-09-16 and is recorded in `engine/testutil/mssql_row_disappearance.go` (the comment on `mssqlAuditedTables`, about lines 60-95): an `AFTER UPDATE` trigger refuses `UPDATE ... OUTPUT INSERTED.id`. Installing the trigger as-is would stop SQL Server workers claiming work. The owner chose **option (i)** for the design's question 3: rewrite the statements, add a guard.

**The four statements (READ; re-derive with `git grep -n -i -E 'output[[:space:]]+(inserted|deleted)' -- '*.go' '*.sql' | grep -v _test`, repo-wide on purpose: it is a command, not a count):**
1. `engine/mssql_lifecycle.go` about 345-377, `claimWorkflowsOnce`, step 4: `UPDATE workflow_instances WITH (READPAST) SET status = 'running' ... OUTPUT INSERTED.id, ... LOWER(CONVERT(NVARCHAR(36), INSERTED.tenant_id)) AS tenant_id, ... COALESCE(INSERTED.priority, 0) AS priority ... WHERE id IN (SELECT value FROM STRING_SPLIT(@p2, ',')) AND tenant_id = @p3 AND %s` (`%s` is `mssqlClaimStep4Recheck`). Read through `tx.QueryContext` into `rows2`, with a **deferred `resetLockTimeoutMSSQL`** and a comment (about 365-376) explaining that the reset cannot run inline because the driver serialises requests per connection and `rows2`'s response is still unread. A lock timeout is recognised right after `QueryContext` returns (`isMSSQLLockTimeout`) and means "no claim this round".
2. `engine/mssql_lifecycle.go` about 719-775, `claimStickyWorkflowsOnce`: the same shape, `WHERE id IN (SELECT id FROM workflow_instances WITH (READPAST, UPDLOCK, ROWLOCK) ... ORDER BY priority ASC, created_at OFFSET 0 ROWS FETCH NEXT @p3 ROWS ONLY)`; read through `tx.QueryContext`.
3. `engine/mssql_defer_phase.go` about 36-48, the defer-phase finalize: `UPDATE workflow_instances SET status = pending_terminal_status, ... OUTPUT INSERTED.status WHERE id = @p1 AND assigned_to = @p2 AND generation = @p3 AND pending_terminal_status IS NOT NULL AND tenant_id = @p4`, read through `tx.QueryRowContext(...).Scan(&appliedStatus)`; `sql.ErrNoRows` is **returned unwrapped** as `ErrFenceLost` (the comment says `withRollbackGuaranteedRetry` must see it plainly).
4. `engine/mssql_defer_phase.go` about 90-110, `expireDeferPhasesOnce`: `UPDATE workflow_instances SET status = pending_terminal_status, ..., generation = generation + 1 OUTPUT INSERTED.id, INSERTED.status WHERE pending_terminal_status IS NOT NULL AND defer_phase_deadline < SYSUTCDATETIME() AND tenant_id = @p1`, read through `tx.QueryContext` and `scanExpiredDeferPhases`.
No other `OUTPUT` without `INTO` touches `workflow_instances` at your base (READ: the other hits are on other tables: `engine/mssql_schedules.go:699` is `event_history`; `auth/`, `plugins/` hit their own tables). **A table that has no trigger needs no change: do not touch the other statements.**

**What the rewrite is (the design's wording).** `OUTPUT ... INTO @t` followed by `SELECT ... FROM @t`, in one batch. **Risks that are NOT established (all UNMEASURED until your tests show them; the first three are why this is not a mechanical edit):**
- *Errors in a multi-statement batch.* Today a lock timeout from the `UPDATE` comes back from `QueryContext` itself. With `DECLARE @t ...; UPDATE ... OUTPUT ... INTO @t; SELECT ... FROM @t` the driver may return the error later (at `rows.Err()` or `Next()`), which would change what `isMSSQLLockTimeout` sees. `engine/mssql_claim_lock_timeout_test.go` pins today's behaviour: **read it first, and make it pass unchanged.**
- *Result sets.* A batch can send a row-count message or an extra result set before the `SELECT`: `SET NOCOUNT ON` at the top of the batch is the usual remedy; whether this driver needs it is UNMEASURED. The callers read **one** result set.
- *The deferred reset and the unread-response comment* (item 1 above): the rewrite must not move the `LOCK_TIMEOUT` reset or reorder requests on the connection.
- *`OUTPUT ... INTO` columns.* The table variable's column types must be the table's real types (copy them from `migrations/mssql/001_schema.sql` and later migrations: do not guess; `input` is not a short string). The computed expressions (`LOWER(CONVERT(NVARCHAR(36), INSERTED.tenant_id))`, `COALESCE(INSERTED.priority, 0)`, `COALESCE(INSERTED.pending_terminal_status, '')`) must keep their names and their results: scalar expressions are allowed in an `OUTPUT ... INTO` list (UNMEASURED here; your test shows it). Keep the existing long comment on the `CONVERT` workaround, in the new statement.
- *Row order.* An `OUTPUT` has no defined order and neither has the `SELECT` from `@t`; **read both callers for any dependence on order** and say what you found. Add no `ORDER BY` unless the callers need it.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.)

**What to do, in this order (READ each place at your head first; commit and PUSH after each item):**
1. **The known-positive FIRST, before any rewrite.** Write a test that, on SQL Server, installs a trivial `AFTER UPDATE` trigger on `workflow_instances` **in a database of the test's own** (not `master`, not a database another test uses; the trigger body must be `INSERT INTO <a scratch table> SELECT id FROM inserted` only: no result set, as the design says trigger bodies must not return one) and drives the four statements **through the real store paths**: `ClaimWorkflows` (and the step-4 branch it reaches), `ClaimStickyWorkflows`, the defer-phase finalize (`FinalizeDeferPhase`, the exported method that holds the item-3 statement: READ its name at your head) and `ExpireDeferPhases`. **Run it on the unchanged code and show it red with Msg 334 for each of the four** (the PR body quotes the four error lines). If one of the four does not fail, say so: the design's claim is wrong for it, and that is a finding.
2. **Rewrite the four statements** as described, one commit per statement, each with its own test run. After each: the existing claim, defer-phase and lock-timeout tests pass unchanged on SQL Server (list the commands and result lines). **Mutants (falsify each, `-run` naming only that test, short timeout, revert before the commit):** (a) revert one rewrite at a time, so the known-positive of item 1 goes red for that statement with Msg 334 (four mutants, four red names); (b) drop one column from a table variable, so the claim test goes red for that reason.
3. **The guard.** A test that finds, in **every** SQL-shaped Go string literal and every `migrations/mssql/*.sql` file in the repository, any `OUTPUT INSERTED|DELETED` (case-insensitive, across line breaks, with SQL comments between the words) without `INTO` in a statement whose DML target is `workflow_instances` (`UPDATE`, `DELETE`, `INSERT`, `MERGE`; with or without `dbo.`, `TOP (n)`, a table hint). **Reuse `engine/mssql_tenant_predicate_test.go`'s string-literal extraction (`goStringLiterals`, `tenantStatementsFor`, `enclosingFunc`): READ why it exists (a regex pairing backticks was tried and rejected) and do not write a second extractor.** READ how that test enumerates files and extend it to the repo-wide set the design names (`engine`, `auth`, `plugins`, `cmd`, `cleatctl`, `internal`); say which directories you scan and why any is left out. **A known-positive inside the test:** a table of literals, each of which the matcher must flag (upper and lower case, a comment between `OUTPUT` and `INSERTED`, a `DELETE TOP (1) FROM workflow_instances OUTPUT DELETED.id`) and each of which it must pass (`... OUTPUT INSERTED.id INTO @t`, an `OUTPUT` on `event_history`). **Mutants:** (a) revert one rewrite: the guard goes red naming the file and function; (b) make the matcher ignore lower case: the known-positive table goes red.
4. **The measurement the design asks for (section 9, "claim throughput ... on SQL Server before and after slice 0's rewrite alone").** **There is no SQL Server claim benchmark: `benchmarks/db_bench_test.go` is PostgreSQL only (READ, its header and `lib/pq`).** Write a **measurement-only** test (gated so no CI job runs it: **no `*_measure_test.go` is on `develop` at `a3a70265`** (the open PR #4757 adds `cmd/cleat-worker/held_runs_*_measure_test.go`): if #4757 has merged at your head, READ how those are gated and copy that, naming it; otherwise gate it on an environment variable such as `CLEAT_MEASURE_MSSQL_CLAIMS=1` with `t.Skip` when unset, and then it **needs the skip-ledger fragment of item 5 because it skips in every CI job**) that seeds N ready runs and times `ClaimWorkflows` at 1, 16 and 64 concurrent workers, reporting claims per second and p50/p99 claim latency. **Run it on the base commit and on your head, in the SAME container, alternating A/B at least three times, and report the median and the spread, never one run.** Say what machine and container platform it ran on (an amd64 SQL Server image under emulation on an arm64 Mac is **not comparable** with CI: say which), the SQL Server version and `MSSQL_MEMORY_LIMIT_MB`, and that it is one machine. **MEASURED only for that setup; if you cannot make a stable comparison, report UNMEASURED and what stopped you: do not report a number you do not trust.** The result goes in the PR body and in `docs/benchmarks/` only if that directory is where the repository puts measurements (READ how #4749/#4738's documents are laid out; if unsure, the PR body alone).
5. **Skip ledger.** Every new test that can skip on a dialect is run once with ONLY the SQL Server DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit (CLAUDE.md rule 1). Run `scripts/check-skips.sh` and the repository's other whole-package guards BEFORE the first push.

**Rollout (say so in the PR body):** behaviour-preserving, reversible by a revert. It changes the hottest SQL Server statement (UNMEASURED cost of a table variable until item 4), which is why the measurement is part of the task.

**Not for this task:** `docs/design/change-feed.md` is NOT edited by this task: the sentence about no SQL Server change-feed table stays true (it adds no table); any trigger on `workflow_instances` outside the test's own database, any migration, any feed table or file (slices 1+ for SQL Server wait for this), PostgreSQL or MySQL, `OUTPUT` statements on other tables, `CHANGELOG.md`, a change to the `LOCK_TIMEOUT` handling beyond what the rewrite forces (say what it forced).

**Acceptance, in addition:** `git diff --stat` shows `docs/design/change-feed.md` untouched.

**Time:** the implementation phase has a hard limit of 180 minutes. **Estimate in the plan and CUT to fit about 150**, in this order: items 1, 2 and 3 (they are the task); then item 5; then item 4 (mark it UNMEASURED if cut, say why: the design wants it, so the PR then names it under "Not done" and a maintainer decides whether slice 1 may start without it).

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
