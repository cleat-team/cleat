cleat#4543 S4a: store and resolve the read-logging level (a database-wide floor, the tenant's level, a host reader for the audit plugin, one cached effective-level function); no recorded row changes

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new migration in each of `migrations/postgres/`, `migrations/mysql/`, `migrations/mssql/` (the floor row), `plugin/plugin.go` (ONE new field of `Environment`), `plugins/auditlog/plugin.go` and a new `plugins/auditlog/read_level.go`, `cmd/cleat-worker/main.go` (the `pluginEnv` literal, about 1712-1770, one field), `engine/app.go` (the other `Environment` literal, about 105), a new `cmd/cleatctl/` file beside `settenantsetting.go`, the tenant-settings write route that the S5 slice added (named below), `docs/reference/audit-log.md`, and the changelog fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after BOTH parts of slice S5 (`cleat-3707-tp-s5a-tenant-policy-storage` and `cleat-3707-tp-s5b-tenant-policy-route-and-cleatctl` — the tenant-settings write ROUTE this task edits is s5b's deliverable) AND slice S3 (`cleat-3707-tp-s3-domain-producer`, which also edits `plugins/auditlog/plugin.go`) have merged: if that is not on your base, stop and say so: the task was started too early.** It does NOT edit `plugins/auditlog/middleware.go` (that is S4b), `cmd/cleat-worker/setup.go` or `config.go`.

## Why this task exists

The owner accepted the design's read-logging policy: a tenant may choose `all` (every request recorded, today's behaviour, the default) or `writes_only` (its successful `GET`/`HEAD` are skipped), bounded below by an operator's floor. The access log is mostly a tenant's own polling (cleat#4543's body: 89 of 92 rows after five runs). This task builds the **storage and the resolution only**, so that the behaviour change in S4b is one small, separately reviewed edit of the middleware. **After this PR nothing is skipped: the middleware is untouched and every request is still recorded.**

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

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4543": the Closing Reference Check reads it as closing the issue. The second PR, S4b, is a separate task.)

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**READ before you write, and say in the PR what differs from this text:** `docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736) sections 5.1 to 5.6 and 9 in full; `plugins/auditlog/middleware.go`, `plugins/auditlog/plugin.go` (`Init`, `Config`), `plugin/plugin.go` (`Environment`), `cmd/cleat-worker/main.go` (the `pluginEnv` literal and the existing `MintOAuthAPIKey`, `SetTenantSuspended`, `EventsLost` fields: **your precedent for a host-provided function the plugin calls**), `engine/tenant_settings.go`, `cmd/cleatctl/settenantsetting.go`, `docs/reference/audit-log.md`, the merged pull request of slice S5 (**what it added: the tenant value's column, its writers on each store, the tenant route and the bounds row; the design leaves "the columns" ambiguous between S4 and S5, so the first thing you do is read what S5 left undone for the read level and say it in the plan**), and migration 014 `the_change_feed_tables_exist_and_are_off.sql` (the precedent for a one-row database-wide value that no tenant can write and no worker can disagree about).

**Every store.** PostgreSQL, MySQL and SQL Server each get the migration, the store code and a test; a test over `registeredBackends` or over one dialect is **run once per dialect with ONLY that dialect's DSN set first**, you read the skip names, and you add the 4-line `scripts/skip-ledger.d/` fragment (READ its README for the format: one file named after the test) **in the same commit**. **Locally you run ONE PostgreSQL container** (the machine allows two database containers in all); **MySQL and SQL Server are covered by the pull request's CI jobs: say so, and say which of their tests you did not run: UNMEASURED.** A migration is forward-only and applied databases record each file's checksum: take the **postgres `024`, mysql `020`, mssql `029`** — MEASURED on develop 2026-12-06: postgres has 019/021/022 and **020 must NOT be used** (retired number still cited by four live comments; `scripts/check-postgres-migration-citations.py` refuses it) while **023 is itself cited** in `scripts/migration-citation-baseline.txt`; mysql has 017/018/019; mssql has 026/027/028. Run all three guards (`check_migration_numbers.py`, `check-migration-versions.sh`, `check-postgres-migration-citations.py`) and say what they printed, run the repository's migration-number and migration-version guards, and **never edit an applied migration file**. The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created (READ the note in the change-feed texts: `engine/the_migration_set_applies_without_a_superuser_test.go` passes vacuously on a shared cluster; run it on a cluster you started and proved role-less).

**What to build, in this order (commit and PUSH after each item):**
1. **The plan comes first** (a comment on the PR once it is open as a draft, or in the first commit message): which of the design's two storage options for the plugin's reader you take (5.5: **(a)** a host-provided reader on `plugin.Environment`, **recommended**, or **(b)** a plugin-owned table written by the same `cleatctl` command), why, and the files each touches. **The audit plugin imports no `engine` package outside its tests (READ): the reader is a function value, not an import**, as `MintOAuthAPIKey` is. If (a) needs a change that a repository guard refuses (`scripts/check-dead-exports.sh`, the plugin-interface docs, `cleattest`, `tests/plugin-harness`), say which guard and take (b), recording the deviation.
2. **The floor row.** One database-wide row, **seeded at `writes_only`**, in a table of its own or a row in one, **not tenant-scoped, readable by the worker's role, writable only by the database owner's tool** (as `change_feed_meta` is), on all three dialects. A CHECK constraint allows only `all` and `writes_only` (so a row cannot hold a level that no code knows). **No live flag fallback**: two workers must read the same value. Tests: the seed is `writes_only` after a fresh migrate (**mutant: seed `all`: red**, see the design's "the floor is not inert" test); the constraint refuses a third value on each dialect.
3. **The floor's writer.** A `cleatctl` subcommand beside `set-tenant-setting` (READ how it reaches the database and what it refuses), operator-only because it needs the database DSN. It sets the floor to `all` or `writes_only` and prints the old and new value. A test per behaviour; **a value other than the two is refused before any statement runs.**
4. **The tenant's level and the refusal below the floor.** The tenant's level is a `tenant_settings` column set through the route and writers S5 built (design row 19). **A tenant write of a level below the floor is REFUSED with a 4xx that names the floor, never clamped** (row 15). Where S5's route does not yet carry the read level, add it (field, validation, the writers on PostgreSQL, MySQL, SQL Server and `ShardedStore`: READ whether `ShardedStore` can satisfy the writer; if it cannot, say so under "Not done"). **Mutants:** clamp silently instead of refusing (red); compare against the floor of another tenant or against a cached floor on the write path (red: the write path reads the floor fresh).
5. **The host reader and the plugin's resolution.** `plugin.Environment` gains one function field (name it in the plan; it takes the request context and a tenant id and returns the tenant's level and the floor, or an error; **nil means "no reader": the plugin then records every request**, like `EventsLost` nil means nobody is counting). The worker sets it in `main.go`; `engine/app.go` and the plugin harness leave it nil unless a guard demands more (say which). In the plugin, `read_level.go` holds the **per-process cache keyed on the tenant plus ONE process-wide cached floor, both on the same short TTL (30 seconds is the design's proposal, chosen not measured: say UNMEASURED)**; the effective level is **computed at lookup, as the more logging of the two** (`all` above `writes_only`); **a read error, an unknown value or a nil reader yields `all`** (fail toward logging, row 14). It exposes one function the S4b middleware will call, e.g. `effectiveReadLevel(ctx, tenantID) level`, and nothing else uses it yet: **to satisfy `scripts/check-dead-exports.sh`, a test calls it and the PR body says S4b is its caller**; if the guard refuses an unused function, say so and keep it behind the test in a `_test.go`-free way the guard accepts (READ the guard).
6. **The tests (each written, then falsified by its mutant, run alone with a short timeout):**
   - effective level is the more logging of floor and tenant, all four combinations. **Mutant: use the tenant's value alone: red.**
   - a floor change reaches a cached tenant within one TTL (a fake clock). **Mutant: cache the effective level instead of the floor: red.**
   - **known-positive for fail-open:** inject a read error on the floor row, then on the tenant's value; the effective level is `all` both times. **Mutant: treat an error as `writes_only`: red.**
   - **no live flag:** two plugin instances with different Config values and the same floor row resolve identically. **Mutant: read a Config field as the floor: red.**
   - two tenants on one plugin resolve independently. **Mutant: one cache slot for all tenants: red.**
   - the reader is nil: every tenant resolves to `all`.
   - **nothing is skipped after this PR:** the existing middleware tests still pass and a new test shows a `GET` of a `writes_only` tenant is STILL recorded (S4b changes that). **This is the guard that this PR changed no row.**
7. **Docs and one changelog fragment** (`changelog.d/`, in the shape of the existing ones: READ one): the floor, how an operator sets it, the tenant's level, the refusal, and in plain words that **no request is skipped yet**; `docs/reference/audit-log.md` gets the section. A claim that the cache TTL, the lookup cost or the effect on `buffer_full` is small is UNMEASURED unless you ran the design's benchmark (a benchmark of the middleware with and without the cache is S4b's).

**Not for this task:** the middleware (S4b); `actor` or `user_id` (design row 8, shared with #4514 and #4550); any retention value or sweep (S5, S6, S7); the audit split's columns (S1 to S3); route classes, sampling or a `none` level (the design refuses them); `config.go` or `setup.go`; `CHANGELOG.md`; any live-flag fallback for the floor.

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
