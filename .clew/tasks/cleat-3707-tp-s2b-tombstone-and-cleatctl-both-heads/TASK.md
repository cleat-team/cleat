cleat#4543 slice S2 (part B): a dropped tenant's tombstone records both audit heads, and `cleatctl audit` verifies and exports both streams

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `auth/tenant_drop.go`, `auth/tenant_tombstone_delete.go`, one new migration in each of `migrations/postgres/` and `migrations/mssql/` (the tombstone table exists on those two only), `cmd/cleat-worker/api_admin_drop.go` and `api_admin_tombstone.go` (the two response bodies and one log line), `cmd/cleatctl/audit.go` and `audit_export.go`, their tests, `docs/operations/admin-api.md`, `docs/reference/audit-log.md` (the cleatctl and tombstone paragraphs only), `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat-3707-tp-s2a-audit-readers-both-streams (S2 part A) has merged: if that is not on your base, stop and say so: the task was started too early.**

## Why this task exists

`docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736; **read it IN FULL first: its section 1 question table, sections 4 to 9, and its own list of what is UNMEASURED in section 10**) is the design; this is the second half of its slice **S2** (the plugin's half is part A). After S3 a tenant has two audit heads, and two readers outside `plugins/auditlog/` reach the audit tables without naming them (the design's sections 2.1 and 4.6): the **tenant-drop tombstone** (`auth/tenant_drop.go` `readChainHead`, which today reads `WHERE tenant_id = $1` and would record an arbitrary one of two heads) and the **`cleatctl audit` commands** (which call `auditlog.VerifyChain`, `ChainedTenants`, `ExportTenant`, `TenantsWithAuditRows`). Both must be stream-aware **before S3** writes a domain row. **After this PR nothing writes a domain row yet**, so a drop still records the access head, and the new fields are NULL.

**The maintainer's answers to the design's questions (2026-12-03; binding; where this task and the design disagree on a row the answer below wins, and the PR says where):** rows 1 to 8 as the design recommends (one table with a `stream` column; per-filter default stream; `/audit/verify` walks both chains; `/audit/export` one chain per call; the cursor carries its stream; old `workflow:record_event` rows stay in the access chain; `run_id` column filled from `cc.RunID`); rows 12 to 17 as written (read-logging level is `all` or `writes_only`, **the default is `all`**, the operator floor is seeded `writes_only`, an operator's request is always recorded); rows 20, 23 and 24 as written (retention model: floor and ceiling for three windows, a non-zero retention flag is the default ceiling); **retention is PER TENANT ONLY in 0.7.0: rows 21 and 22 (per definition) are deferred, so build nothing per definition**; row 28: a per-(tenant, arm) cutoff record, **not tamper-evident, and the documents say so plainly**; row 9: the domain stream's own retention is the plugin-wide `domain_retention_days`, **default 90 days**.

**Row 8 is SHARED with the attested-actor design and is NOT built here:** there is no `actor` column on any audit table until the attested-actor slice S2 (cleat#4514) has merged, `user_id` keeps `cc.WorkflowID`, and #4550's plaintext `details` is not copied, moved or re-hashed by this task (the stream is not part of what is encrypted, and `metadata` is hashed exactly as today). If a step seems to need an `actor`, stop and say so under "Not done".

## Background (READ at `develop`; part A must be merged on your base; confirm each place and say in the PR what differs)

- `auth/tenant_drop.go`: `Tombstone` (about lines 94-97: `AuditChainSeq *int64`, `AuditChainHash *string`), `dropStatements` (about 113-135: PostgreSQL and SQL Server only; `readTombstone`, `insertTombstone` with `audit_chain_seq, audit_chain_hash`), `DropTenant` step 3 (about 202: `readChainHead`) and the insert (about 223-226), `readChainHead` (328-395: on PostgreSQL it finds the plugin's schema through `admin.plugin_tables`, then `SELECT seq, hash FROM <schema>.audit_chain_heads WHERE tenant_id = $1`; on SQL Server the table is unqualified), `scanTombstone` (about 396-420). **After S1 that read has no stream predicate: it must name `access` explicitly in this PR, and a second read names `domain`.**
- `auth/tenant_tombstone_delete.go`: `deleteTombstoneStatement` (about 20-35: `RETURNING ... audit_chain_seq, audit_chain_hash`, and `OUTPUT DELETED.audit_chain_seq, DELETED.audit_chain_hash` on SQL Server; its comment says the statement is valid only because the table has no trigger).
- `cmd/cleat-worker/api_admin_drop.go` (about 114-115) and `api_admin_tombstone.go` (about 92-93 the log line, 118-119 `tombstoneJSON`): the response key `audit_chain: {seq, hash}`.
- `migrations/postgres/007_a_dropped_tenant_leaves_a_tombstone.sql` (the table; **no UPDATE is granted**, `011_a_tombstone_cannot_be_rewritten.sql` revokes it: a new column is written by the INSERT only, which both grants allow) and `migrations/mssql/007_...`, `014_...` for the same on SQL Server. **MySQL has no tombstone table** (`dropStatements` and `deleteTombstoneStatement` refuse it): nothing for MySQL here.
- `cmd/cleatctl/audit.go`: `auditUsage` (48), `auditVerifyChain = auditlog.VerifyChain` (84, a variable so a test can replace it), `runAuditVerify` (98: `--retention-days` at 105; `VerifyOptions{RetentionDays: *retentionDays}` at 144; the NOTE at 179), `printChainReport` (196). `cmd/cleatctl/audit_export.go`: the header comment (about 18-34) states the completeness rule: **a tenant whose export stopped early is the one with no checkpoint line**; `runAuditExport` (36), the per-tenant loop (about 112-125).
- `docs/operations/admin-api.md`, `docs/reference/audit-log.md`, `docs/reference/entity-lifecycle.md`, `docs/plugin-table-handling.md` name `audit_chain`: `git grep -n audit_chain -- docs/` lists them; change only a sentence this PR makes false.

**The dialect rule.** The audit tables exist on PostgreSQL, MySQL and SQL Server (READ `plugins/auditlog/migrations.go`: each version has `Up`, `UpMySQL` and `UpMSSQL`), so every change is made and tested on all three. **Locally you run PostgreSQL only (one container); the MySQL and SQL Server tests are run by the pull request's CI jobs: the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green and you have read its result.** **Before pushing any test over `registeredBackends` or a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (CLAUDE.md rule 1; this has recurred six times). Run `scripts/check-skips.sh` and the pinned lint before the first push.

**Migration rules.** A plugin migration is a new `Version` in `plugins/auditlog/migrations.go` (the highest today is 3: take the next, never edit version 1, 2 or 3: a recorded migration never runs again and its checksum is recorded); a core migration is the next free number in each of `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/` at YOUR head (the highest at `a3a70265` are postgres 017, mysql 015, mssql 022: another open task may take the same number, so re-read at start and again before the push, and run the repository's migration-number and migration-version guards). **The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created**: run `engine/the_migration_set_applies_without_a_superuser_test.go` on a cluster YOU started and proved role-less (`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'` prints 0), and say what it printed.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4543".) **If the tombstone half is not green by minute 100, push it as the PR (cleatctl stays for a follow-up) and say so under "Not done": the tombstone is the part S3 depends on most.**

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Write each test, then falsify it: apply the stated mutant to your working tree, run only that test with a short `-timeout`, watch it go red, read WHY (a red for an unrelated reason proves nothing), and restore.** The PR body has the mutant table with the red test names.

**What to build, in this order (commit and PUSH after each item):**
1. **The tombstone records both heads.** A migration on PostgreSQL and on SQL Server adds two nullable columns to `admin.tenant_tombstones` for the domain head (proposed `audit_domain_chain_seq` bigint and `audit_domain_chain_hash` char(64), beside the existing pair, which keeps meaning "the access head"; say the names you chose). `readChainHead` reads each stream's head by name; `Tombstone` gains the second pair; the INSERT, `readTombstone`, `deleteTombstoneStatement` (both dialects), `scanTombstone` and the two worker routes carry it. The response keeps `audit_chain` and gains `audit_domain_chain: {seq, hash}` (additive; `null` when none); the log line gains the two fields. Tests: (a) *a tenant with both chains drops, and its tombstone holds both heads* (the domain head is made through the real append path with a test-only domain `chainEvent`, since no production path writes one yet) (**mutant: leave the read keyed on the tenant alone, or the INSERT without the second pair: red**); (b) *a tenant with the access chain only drops as today and the new fields are NULL*; (c) *the delete returns both pairs* (**mutant: the OUTPUT/RETURNING without the new columns: red**); (d) *a drop of a tenant with both chains leaves zero rows in `audit_events` and `audit_chain_heads`* (the plugin's tables are removed by `admin.drop_tenant` through the plugin-table registry: READ `docs/plugin-table-handling.md`; the test is the proof for two heads).
2. **`cleatctl audit verify`** covers both streams by default (one report per stream per tenant, each marked with its stream), takes `--stream` to pick one, and takes `--domain-retention-days N` beside `--retention-days` (the design's section 4.5: each stream is verified against its own retention); the exit status and the NOTE keep their meaning per stream. Tests: (e) *with no flag, a tenant whose domain chain is broken is reported and the exit status is 1* (**mutant: verify `access` only: red**); (f) *`--domain-retention-days` is passed to the domain stream only* (**mutant: pass `--retention-days` to both: red**), using the `auditVerifyChain` variable the way the existing tests do.
3. **`cleatctl audit export`** takes `--stream` and, with none, **exports both streams: two checkpoints per tenant, each carrying its `stream`**; the header comment's completeness rule becomes "a tenant whose export stopped early is the one missing a checkpoint **for either stream**", and the INCOMPLETE message names the stream and the cursor to resume with. Tests: (g) *with no `--stream`, a tenant's domain rows are emitted and there are two checkpoints* (**mutant: default `--stream` to `access`: red**); (h) *an export cut after the first stream is reported incomplete* (**mutant: keep the one-checkpoint rule: red**); (i) `--cursor` resumes ONE stream of ONE tenant and says which.
4. **Documentation** (only the sentences this PR makes false): the tombstone's reply, `cleatctl audit` usage in `auditUsage`, and `docs/reference/audit-log.md`'s cleatctl and tombstone paragraphs; every claim READ, MEASURED or UNMEASURED. The changelog fragment names the new tombstone fields and the changed default of `cleatctl audit export` (two checkpoints per tenant).

**Not for this task:** the plugin's routes, cursor, verify and export code (part A); any `domain` row written by production code (S3); `actor`; the read-logging policy; per-tenant retention; a tombstone for MySQL.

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
