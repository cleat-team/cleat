cleat#4543/#3707 slice S5 (part A): store a tenant's read-logging level, its retention windows and the operator's bounds on three dialects and the sharded store; nothing reads them yet

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new `engine/tenant_policy.go` (the types and interfaces), new files beside `engine/store_tenant_settings.go`, `engine/mysql_tenant_settings.go` and `engine/mssql_tenant_settings.go` for each store's policy reader and writer, `engine/sharded_store.go` (the settings region, about lines 2515-2640, and nothing else), one new migration in each of `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/`, `internal/tenantdrop/` only if its pinning test needs the bounds table classified, new tests, `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** It may run beside the audit slices S1, S2 and S3 (it touches no audit file) but **not beside cleat#4514's first slice** (`cleat-4514-s0-s1-record-the-caller`: both edit `engine/sharded_store.go` and take the next free migration number in each dialect: if that task is open when you start, stop and say so).

## Why this task exists

`docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736; **read it IN FULL first: its section 1 question table, sections 4 to 9, and its own list of what is UNMEASURED in section 10**) is the design; its slices S4 (the read-logging policy) and S6 (the sweep uses per-tenant cutoffs) both need a place to read a tenant's values and the operator's bounds from, and **only `PostgresStore` can write a tenant setting today** (`engine/store_tenant_settings_write.go`; READ the design's section 2.2: `GetTenantSettings` exists on `PostgresStore`, `MySQLStore`, `MSSQLStore` and `ShardedStore`, the writers on PostgreSQL alone; a PostgreSQL-only tier would leave SQL Server tenants, which the sweep serves, unable to set a value). This is the design's slice **S5, part A: storage only.** Part B (the tenant-key route, the operator's `cleatctl` writer, the documents) is a separate task that starts after this merges. **Nothing reads these values after this PR: S4 reads the read-logging level, S6 the retention windows.**

**The maintainer's answers to the design's questions (2026-12-03; binding; where this task and the design disagree on a row the answer below wins, and the PR says where):** rows 1 to 8 as the design recommends (one table with a `stream` column; per-filter default stream; `/audit/verify` walks both chains; `/audit/export` one chain per call; the cursor carries its stream; old `workflow:record_event` rows stay in the access chain; `run_id` column filled from `cc.RunID`); rows 12 to 17 as written (read-logging level is `all` or `writes_only`, **the default is `all`**, the operator floor is seeded `writes_only`, an operator's request is always recorded); rows 20, 23 and 24 as written (retention model: floor and ceiling for three windows, a non-zero retention flag is the default ceiling); **retention is PER TENANT ONLY in 0.7.0: rows 21 and 22 (per definition) are deferred, so build nothing per definition**; row 28: a per-(tenant, arm) cutoff record, **not tamper-evident, and the documents say so plainly**; row 9: the domain stream's own retention is the plugin-wide `domain_retention_days`, **default 90 days**.

**Row 8 is SHARED with the attested-actor design and is NOT built here:** there is no `actor` column on any audit table until the attested-actor slice S2 (cleat#4514) has merged, `user_id` keeps `cc.WorkflowID`, and #4550's plaintext `details` is not copied, moved or re-hashed by this task (the stream is not part of what is encrypted, and `metadata` is hashed exactly as today). If a step seems to need an `actor`, stop and say so under "Not done".

## Background (READ at `develop`; confirm each place and say in the PR what differs)

- `engine/tenant_settings.go`: `TenantSettings` has four duration fields where zero means "no override" (a tenant may only tighten; `ClampToCeiling` says retention needs the opposite comparison); `TenantSettingsReader` (about line 103); `ensureLimits` reads it **per execution, on the hot path**, with retries. **Do not widen that read**: the new values get their own reader (below), so the four existing limits' query, struct and cost do not change.
- `engine/store_tenant_settings.go` (`GetTenantSettings`, about line 22), `store_tenant_settings_write.go` (`ReadTenantSettingsForUpdate` 36 and `WriteTenantSettings` 69-155: it **replaces the whole row**, guarded by `updated_at` as a revision, answering `ErrTenantSettingsConflict` on zero rows; `tenantSettingsToMillis` writes a zero duration as NULL), `mysql_tenant_settings.go` (`GetTenantSettings` about line 20: MySQL is single-tenant, `tenant_id = ?` is the only scoping, `tiers.yaml` D1), `mssql_tenant_settings.go` (about line 28), and `ShardedStore.GetTenantSettings` (`sharded_store.go` about 2568-2640: it reads every shard, uses the first that has a row and **logs a disagreement**; its comment says merging field by field was rejected).
- The table: `migrations/postgres/001_schema.sql` about 412-427 (`tenant_settings`: `tenant_id`, the four `*_ms` columns each with a positive CHECK, `updated_at`, `disabled_at`, `created_at`; `FORCE ROW LEVEL SECURITY`), MySQL `001_schema.sql` about 258-271, SQL Server `001_schema.sql` about 270-278 with its tenant policy in `003_procedures.sql` (about 418).
- **A database-wide singleton table already exists as a precedent: the change feed's `change_feed_meta`** (cleat#4553; `migrations/postgres/014*` to `017*` and the tenant-drop pinning in `internal/tenantdrop/`): read how it is created, which role may write it, how `admin.drop_tenant` leaves it alone, and how the pinning test classifies it. The design recommends the same shape for the operator's bounds (its rows 14 and 23).

**The dialect rule.** The audit tables exist on PostgreSQL, MySQL and SQL Server (READ `plugins/auditlog/migrations.go`: each version has `Up`, `UpMySQL` and `UpMSSQL`), so every change is made and tested on all three. **Locally you run PostgreSQL only (one container); the MySQL and SQL Server tests are run by the pull request's CI jobs: the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green and you have read its result.** **Before pushing any test over `registeredBackends` or a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (CLAUDE.md rule 1; this has recurred six times). Run `scripts/check-skips.sh` and the pinned lint before the first push.

**Migration rules.** A plugin migration is a new `Version` in `plugins/auditlog/migrations.go` (the highest today is 3: take the next, never edit version 1, 2 or 3: a recorded migration never runs again and its checksum is recorded); a core migration is a new number in each of `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/` — **use these, measured on develop 2026-12-05: postgres `022`, mysql `019`, mssql `028`** (postgres 019 and 021 exist and **020 must NOT be used**: it is a retired number four live comments still cite and `scripts/check-postgres-migration-citations.py` refuses a new file under it — the #4787 renumber hit exactly this; mysql 018 is claimed by the OPEN pull request #4793, the MySQL change-feed producer, so taking 018 would collide at the merge queue exactly as #4787 did; mssql 026/027 exist. Re-read at start and again before the push, and run all three guards: `check_migration_numbers.py`, `check-migration-versions.sh`, `check-postgres-migration-citations.py`; say what each printed). **The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created**: run `engine/the_migration_set_applies_without_a_superuser_test.go` on a cluster YOU started and proved role-less (`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'` prints 0), and say what it printed.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` and `Refs #3707` on lines of their own, whose body says "Closes nothing."** (Never write "does not close #4543" or "#3707".) **Container: ONE PostgreSQL; MySQL and SQL Server are CI's.** If the SQL Server migration or writer is not green in CI after two rounds, say so under "Not done" and do not guess.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Write each test, then falsify it: apply the stated mutant to your working tree, run only that test with a short `-timeout`, watch it go red, read WHY (a red for an unrelated reason proves nothing), and restore.** The PR body has the mutant table with the red test names.

**What to build, in this order (commit and PUSH after each item):**
1. **The values** (proposed names; say the names you chose): on `tenant_settings`, on all three dialects, **nullable columns, NULL meaning "no value written"** (the design's row 13: no setting is `all` and no retention override, so nothing changes on upgrade): `audit_read_logging` text with a CHECK in (`all`, `writes_only`); `retention_events_days`, `retention_completed_days`, `retention_dead_letter_days` integers with a positive CHECK; and a **"keep forever" representation, which the design leaves to this slice (its section 6.1)**: propose a boolean `retention_<arm>_forever` per arm, default false, with a CHECK that it is not set together with a days value. Say in the plan why you chose it and what a read returns for each combination. **No tenant value is added to `TenantSettings`** (the hot-path struct): add `TenantPolicy` in `engine/tenant_policy.go`, a `TenantPolicyReader` and a `TenantPolicyWriter` interface (a revision like `TenantSettingsRevision`, `ErrTenantSettingsConflict` on a stale write), and implement them on `PostgresStore`, `MySQLStore`, `MSSQLStore` and `ShardedStore`.
2. **The bounds** (the design's rows 14, 23, 24): one **database-wide, single-row table** (proposed `tenant_policy_bounds`; a `CHECK` that the key is the one row), not tenant-scoped, no `tenant_id`, no row-level policy: `audit_read_floor` text **seeded `writes_only`** (the lowest level: seeding `all` would make every tenant resolve to `all` and the tenant's setting inert, the design's section 5.2), and **six retention bounds (floor and ceiling for each of the three arms), seeded NULL: no floor and no ceiling written on any arm**. A reader for it (`TenantPolicyBoundsReader`, no tenant argument) on the three stores; a writer for the operator's `cleatctl` (part B) that **the application role cannot use**: READ how `change_feed_meta` grants it and copy the shape, and show it with a privilege test. **No live flag fallback** (two workers must not disagree).
3. **`ShardedStore`'s writer:** the design says write methods are added to it. A write has to land on every shard that holds the tenant, or the read (which takes the first shard with a row) disagrees. **Decide in the plan, from the comment at `sharded_store.go` about 2515-2560 and the writers' revision guard, what a partial failure does** (recommended: write each shard under its own revision, in shard order, and on a failure return an error naming the shards that were written and the one that failed, because there is no cross-shard transaction); say it is UNMEASURED unless you test it with a failing shard.
4. **Tests** (PostgreSQL locally; the same suites per dialect in CI; **every per-dialect test gets its skip-ledger fragment**):
   - (a) *round trip of each value on each store, `ShardedStore` included.* **Known-positive: the current tree fails it (only `PostgresStore` writes).**
   - (b) *a policy write leaves the four limits untouched and a limits write leaves the policy untouched.* **Mutant: add the policy columns to `WriteTenantSettings`' UPDATE: red.**
   - (c) *a stale revision is refused with `ErrTenantSettingsConflict`, and a first write when a row appeared meanwhile is refused too* (the same two cases `WriteTenantSettings` has). **Mutant: drop the revision predicate: red.**
   - (d) *the CHECKs refuse a non-positive value, an unknown level, and "forever" together with days;* **mutant: remove one CHECK: red** (on PostgreSQL locally).
   - (e) *a tenant with nothing written reads the zero policy, and the migration changes no existing row's read.* **Mutant: default `audit_read_logging` to `writes_only`: red.**
   - (f) *cross-tenant known-positive on PostgreSQL and SQL Server:* tenant B's write does not change tenant A's row and B reads none of A's (MySQL is single-tenant: say so).
   - (g) *the bounds row is seeded `writes_only` with six NULL bounds, exists exactly once, and the application role cannot write it* (`has_table_privilege` or an attempted UPDATE). **Mutant: seed `all`: red. Mutant: grant UPDATE to the application role: red.**
   - (h) *dropping a tenant removes its policy values and leaves the bounds row* (the tenant-drop pinning test must pass; **mutant: add the bounds table to the drop list: red**). READ `internal/tenantdrop/` before you decide whether it needs a change.
   - (i) *the sharded writer's partial failure* (item 3), if you chose the recommended behaviour.
5. **One changelog fragment** (READ one for the shape): says the new columns and the bounds table exist, that they have no effect yet, and that **an older worker ignores them** (it reads only the four limits: READ that `GetTenantSettings`'s SELECT names its columns).

**Not for this task:** the tenant-key route, the `cleatctl` writer for the bounds, any document (part B); the audit plugin's reader (S4); the sweep's use of the windows (S6); a floor or ceiling per definition (deferred, rows 21 and 22); a change to `TenantSettings`, `GetTenantSettings` or `WriteTenantSettings` beyond what (b) proves unnecessary.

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
