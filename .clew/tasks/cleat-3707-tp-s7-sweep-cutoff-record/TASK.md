cleat#3707 S7: a retention sweep leaves a per-(tenant, arm) cutoff record (written before the arm deletes, a running maximum, not tamper-evident)

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new migration in each of `migrations/postgres/`, `migrations/mysql/`, `migrations/mssql/` (the record's table; on PostgreSQL the same migration redefines `admin.drop_tenant`), `internal/tenantdrop/tables.go` (`PostgresTables`), a new store file with the record's method on each of the PostgreSQL, MySQL and SQL Server stores (and an optional interface beside the others in `engine/`), `cmd/cleat-worker/setup.go` (only the calls the S6 helper path makes inside `runRetentionSweepAt`, `retentionOfOtherTenants` and `runRetentionSweepWindow`, about 8376–8700 — MEASURED on develop 2026-12-06 at `45c4083a5c23`: `runRetentionSweepWindow` 8376, `runRetentionSweepAt` 8520, `retentionOfOtherTenants` 8659; line numbers drift, READ the functions by name), `cmd/cleat-worker/other_tenant_sweep.go` only if the tenant is not passed through, `docs/operations/workflow-retention.md`, `docs/reference/audit-log.md` (its sentence on what is not recorded) and the changelog fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after slice S6 (per-tenant windows in the sweep) has merged: if that is not on your base, stop and say so: the task was started too early.** It must not run beside another task or pull request that edits the retention functions of `setup.go`, #4515's slices S1 to S5 included: if one is open when you start, stop and say so.

## Why this task exists

cleat#3707's comment of 2026-11-12 asked whether a sweep should leave a per-tenant record of what it deleted. Today it does not: **a tenant cannot learn that a sweep ran, and an operator cannot say what a tenant's history was cut to** (READ `docs/reference/audit-log.md`, "What is not recorded"). The owner accepted option 3b of the design: a small record, written once per (tenant, arm) before the arm deletes, that says "rows older than this may have been deleted". It is **an operator's record, not a guarantee and not tamper-evident**, and the documents must say so.

## What the maintainers decided (binding; the design is a proposal, these answers are not)

The design's question table (section 1) was answered by the owner on 2026-12-03:
- **Rows 12 to 17 are accepted as written:** the read-logging level is `all` or `writes_only`; **the default with no setting is `all`**; the operator's floor is a database-wide row **seeded at `writes_only`** (the lowest level) with no live flag fallback; an operator's request is **always** recorded; only a tenant-authenticated `GET` or `HEAD` that answered 2xx or 3xx may be skipped, decided **after** the handler.
- **Retention is PER TENANT only in 0.7.0.** Rows 21 and 22 (per definition) are **deferred**: no code, no column and no test in this task is keyed on a definition name.
- **Rows 20, 23 and 24 (the retention model) are accepted as written:** floor and ceiling for each of three windows (events and compaction state; completed runs; dead-lettered runs); a non-zero retention flag is the default ceiling for its arm; the flags become defaults; "shortest wins" across workers stays for the ceiling.
- **Row 28 is accepted:** a per-(tenant, arm) cutoff record written before the arm deletes, held as a running maximum; it is **not tamper-evident**, and a document must say so plainly. No written compliance requirement for a tamper-evident record was found (row 27).
- **Row 9:** the domain stream's retention is its own value, `domain_retention_days`, default 90.
- **Row 8 is SHARED with cleat#4514 and #4550 and is not answered here: build no `actor` column and no `actor` meaning.**

**Serial notes (read before you start).** This text names shared files. The change feed's sweeper and retention setter are MERGED (cleat#4739, #4748): `cmd/cleat-worker/setup.go` already calls `SweepChangeFeed` inside `runRetentionSweepAt` (about 8245-8261) and `retentionOfOtherTenants` (about 8324-8331), gated by `feedOn` / `sweepFeed`; **those two arms are not yours and must keep working exactly as they do (a test shows it)**. #4515's slices S1 to S5 are serial on `cmd/cleat-worker/setup.go` and `config.go` too: if another open pull request changes the lines you edit, stop and say so.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #3707` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #3707". A maintainer closes it.)

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**READ before you write (say in the PR what differs from this text):** `docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736) section 7 (all of it: the three options, why 3b, **"The counts are written after the arm, and a crash loses them"**, and the three things easy to miss) and its test list; the merged S6 pull request (the per-tenant helper and where it computes each arm's cutoff: **you write the record from the value the helper returned, never from the flag**); `cmd/cleat-worker/setup.go` at the regions above (and `SweepChangeFeed` at about 8613 and 8697 (MEASURED on develop at `45c4083a5c23`; READ by name): **not yours, must keep working**); `internal/tenantdrop/tables.go` (its header says to keep `PostgresTables` in sync with `admin.drop_tenant`) and the newest `admin.drop_tenant` definition (`migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql` at about line 229, unless a later migration redefines it: READ `git grep -n 'FUNCTION admin.drop_tenant' migrations/`); `migrations/mssql/003_procedures.sql` (SQL Server's `admin.drop_tenant` walks every table with a `tenant_id` column); `engine/store_change_feed.go` (`ChangeFeedSweeper`) and `engine/tenant_settings.go` (the comment on why `TenantSettingsReader` is not part of `WorkflowStore`: **`WorkflowStore` has 99 methods and ten implementations, all but four of them mocks**); `docs/security-model.md` (MySQL is single-tenant: say what that means for the tenant column and for drop on MySQL); `cmd/cleatctl/droptenant.go`.

**Every store.** PostgreSQL, MySQL and SQL Server each get the migration, the store code and a test; a test over `registeredBackends` or over one dialect is **run once per dialect with ONLY that dialect's DSN set first**, you read the skip names, and you add the 4-line `scripts/skip-ledger.d/` fragment (READ its README for the format: one file named after the test) **in the same commit**. **Locally you run ONE PostgreSQL container** (the machine allows two database containers in all); **MySQL and SQL Server are covered by the pull request's CI jobs: say so, and say which of their tests you did not run: UNMEASURED.** A migration is forward-only and applied databases record each file's checksum: take the **postgres `024`, mysql `020`, mssql `029`** — MEASURED on develop 2026-12-06 at `6d5d1beb6b7c` (post-#4806; #4805/S6 adds no migration): postgres has 014–019/021/022 and **020 and 023 must NOT be used** (retired/cited, `scripts/check-postgres-migration-citations.py` refuses them; gaps are allowed), mysql has 012–019, mssql has 021/022/024–028. Run all three guards (`check_migration_numbers.py`, `check-migration-versions.sh`, `check-postgres-migration-citations.py`) and say what they printed, run the repository's migration-number and migration-version guards, and **never edit an applied migration file**. The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created (READ the note in the change-feed texts: `engine/the_migration_set_applies_without_a_superuser_test.go` passes vacuously on a shared cluster; run it on a cluster you started and proved role-less).

**What to build, in this order (commit and PUSH after each item):**
1. **The plan first:** the record's columns (proposed: `tenant_id`, `arm` (`events` for events and compaction state, `completed`, `dead_lettered`: **the change feed's own arm is NOT one of these**), `cutoff` (a timestamp: the newest cutoff any sweep applied to that arm, **a running maximum**), `swept_at`, and the two count columns the design says are written AFTER the arm and lost by a crash), the key `(tenant_id, arm)`, row-level security as the run tables have it (a **cross-tenant known-positive**), and whether the record reaches the worker as **a new method of `engine.WorkflowStore` (the design's wording) or an optional interface like `ChangeFeedSweeper`** (**recommended: the optional interface, because of the 99 methods; if you take the design's wording, say how many mocks you edited and why**; record the choice under "Deviations" if it differs from the design).
2. **The table and its writer on three dialects.** One migration each (next free numbers at your head; the migration guards). The write is **an upsert that takes the maximum**: `GREATEST` on PostgreSQL and MySQL, and the equivalent a SQL Server statement needs (READ how other upserts on that dialect are written in `engine/mssql_*.go`; **a `MERGE` is not the house style unless you find it**); a later, shorter cutoff **never lowers** the record. The two counts are updated by a separate statement after the arm and are best effort. **The record is written BEFORE the arm's first batch commits, in its own committed transaction, and an arm that finds the write failing does NOT run (log, count the tenant failed, move on: a deletion with no record is the one outcome this feature exists to prevent): a test injects the write failure.** (State this rule in the PR: it is DERIVED from "written before", not a row.)
3. **The sweep calls it.** In the S6 helper path, for the worker's own tenant and every other tenant (through its own store), once per (tenant, arm) with the arm's cutoff **as the helper computed it**; arms the helper says are off write **no** record. The admin route's manual sweep (`runRetentionSweepWindow`) writes **the same record through the same call**, from the override's cutoff; **a dry run (`previewRetentionSweepWindow`) writes none.**
4. **Tenant drop.** (a) PostgreSQL: the same migration redefines `admin.drop_tenant`, extending **the newest definition**'s `FOREACH v_core_table IN ARRAY` list by the new table (a copy of an older definition would silently drop later tables from the list: **a test drops a tenant that has a change-feed row, a sweep record and an ordinary run and finds none of the three survive**); (b) `internal/tenantdrop/tables.go` `PostgresTables` gains the entry; **the repository's own test that compares the list with the migrations must pass** (READ its name; it is the guard the design says pins them); (c) SQL Server: nothing to edit if the table carries `tenant_id` (READ and show the drop test passes on it: CI runs it; say so); (d) MySQL: say what the drop does there (READ). **Mutant: add the table to `tables.go` only, not to the function: red.**
5. **Tests, each written, then falsified by its mutant (run alone with a short timeout; red for the stated reason):**
   - **after a sweep each (tenant, arm) record's cutoff equals that arm's cutoff, for the worker's own tenant and another.** Mutant: write the record only in `retentionOfOtherTenants`, so the own tenant has none: red.
   - **an arm made to fail after its first batch commits leaves a record at least as late as the rows it deleted.** Mutant: write the record after the arm: red.
   - **a later, shorter cutoff never lowers it.** Mutant: overwrite instead of taking the maximum: red.
   - **the write failure stops the arm** (item 2). Mutant: ignore the error and delete anyway: red.
   - **an off arm writes nothing; a dry run writes nothing; the manual sweep writes the same record.** Mutants: write for an off arm; write in the preview: red.
   - **row-level security + cross-tenant known-positive:** tenant B cannot read or write tenant A's record; the same call as A works (so the refusal is not a broken fixture).
   - **the tenant drop test of item 4.**
   - **the change feed's arms still run and still do not set `ownFailed`** (the S6 test, unchanged).
   - **crash loses the counts, not the cutoff:** kill between the arm and the count write (a hook): the cutoff row is present, the counts are not: this is the design's stated behaviour; show it, do not hide it.
6. **Docs and one changelog fragment:** `docs/operations/workflow-retention.md` gains "What a sweep records": the table, what a row means (**"rows older than this MAY have been deleted"**: an over-statement is possible, an under-statement is not), the two counts and that a crash loses them, **that it is NOT tamper-evident** (and that a requirement for a tamper-evident record is the design's option 2, a separate decision), **and that a tenant cannot read it** (row 29). `docs/reference/audit-log.md`'s "What is not recorded" sentence about sweeps is corrected to point at it. **Operators read it with SQL: name the exact statement for each dialect, and say a `cleatctl` reader is not part of this task** (list it under "Not done").

**Not for this task:** a tenant-facing read of the record (row 29); a `cleatctl` command or admin route to read it; a chain event (option 2: a separate decision that needs a requirement); the change feed's sweeper and its marks; per-batch floors (option 3a); `actor`; per-definition retention; `CHANGELOG.md`.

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
