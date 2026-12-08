# A tenant's policy over audit read logging and workflow retention, and the audit log's split (cleat#4543, cleat#3707)

**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.

Written 2026-12-03, code read on `develop` at `702cd32fbb4e2096b17e23576aaf7888a97b4fdf`.

**The labelling rule of this document.** Every claim carries one of four labels.
- **READ**: read in the code or an issue at that commit, with the file and the function (never a line number), or the issue and its comment.
- **DERIVED**: worked out from READ facts, not run.
- **INFERRED**: reasoned from documentation or from how something is built, not run.
- **UNMEASURED**: not settled, with the command or test that would settle it.

Nothing in this document was run: no container, database, build or benchmark was started to write it. A sentence about running behaviour is therefore DERIVED, INFERRED or UNMEASURED, never measured. Where a number comes from an issue, it is READ from that issue and is the issue author's measurement, not this document's. A proposed test, table, column or command is written as "proposed" and is not an existing name.

**No code task this document feeds starts before it has merged and a maintainer has answered the questions below.** Those tasks are: the audit stream split, the read-logging policy, the per-tenant retention setting, the sweep record, and the change feed's sweeper (cleat#4553, `docs/design/change-feed.md` section 6) where it shares the retention loop. This document changes no behaviour. #3707 and #4543 stay open after it merges.

---

## 1. Questions a maintainer must answer

Each row has a recommended answer in one sentence and the section that argues it. A row marked **SHARED** is also asked by the attested-actor design (cleat#4514), so a maintainer answers it once. "Section N" is a section of this document. "S1" to "S8" are the slices of section 9.

| # | Question | Recommended answer | Argued in |
|---|---|---|---|
| 1 | One table with a `stream` column, or two tables? | One table: `audit_events.stream` (`access`, `domain`), the head keyed `(tenant_id, stream)`, and the unique index widened to `(tenant_id, stream, seq)` keeping its `WHERE seq IS NOT NULL` filter on PostgreSQL and SQL Server (MySQL's stays unfiltered). | Section 4 |
| 2 | What does `/audit/events` read when no `stream` is given? | The default is chosen per filter: `run_id=` or `method=workflow:record_event` implies `domain`, anything else implies `access`, and a contradiction (`run_id=` or `method=workflow:record_event` with `stream=access`) is a 400. The general rule is a documented break: a read that does not select the domain stream stops returning workflow events written after the split. | Section 4 |
| 3 | What does `/audit/verify` with no `stream` verify? | Both chains, each reported separately, so it keeps covering the workflow events it covers today. The response's shape changes (one report becomes one per stream), and the changelog says so. | Section 4 |
| 4 | What does `/audit/export` export with no `stream`? | One chain per call, defaulting to `access`, because a checkpoint carries one head, one floor and one count. The checkpoint gains a `stream` field. A whole tenant is two calls. | Section 4 |
| 5 | Is the `seq` cursor unique after the split? | Only within a stream. The cursor carries its stream, and a cursor issued for one stream is refused on another. A cross-stream union on one `seq` cursor is ruled out. | Section 4 |
| 6 | What happens to the `workflow:record_event` rows already in the access chain? | They stay, because moving a row breaks its hash. Every domain read returns the domain rows, then the matching pre-split rows of the access chain, as one more cursor phase. | Section 4 |
| 7 | A run-id column on domain rows (#4543 proposal 3): what fills it, what does `user_id` keep, what does `run_id=` read? | Add `run_id`, filled from `cc.RunID`. `user_id` keeps `cc.WorkflowID`. `run_id=` reads the new column in the domain phase and today's `user_id` predicate in the legacy phase. | Section 4 |
| 8 | **SHARED:** what do `actor` and `user_id` mean on a `record_event` row, and what of #4550's plaintext `details`? | No `actor` column exists until the attested-actor design's answer (open PR #4733, its row 18) is accepted. The two documents agree on the substance: `user_id` keeps the workflow id, and the column, when added, holds only an engine-set value (#4733's proposed `CallContext.Caller`, taken from a field the plugin function declares), falling back to the workflow id as #4733's row 18 says, never a guest-typed string. The split must not make a second plaintext copy of `details`, and #4550's fix applies to the domain stream unchanged. | Section 3, section 4 |
| 9 | What retention does the domain stream get? | Its own plugin-wide value (a proposed `domain_retention_days` in the plugin's config, `plugins/auditlog/plugin.go`), defaulting to today's `retention_days` (90), so nothing ages differently on upgrade. Verification takes each stream's own retention (section 4.5). A per-tenant floor and ceiling for it waits until per-tenant retention (rows 20 to 26) has shipped. | Section 4 |
| 10 | The migration's rollback, and running older workers against it? | The column add is additive; widening the head key is not (a drop and recreate of the primary key, per dialect). Rollback is possible only while no `domain` row exists. The release notes for S1 say "stop every older worker first". S1 and S3 are not released in one version unless a maintainer accepts that, because a single release leaves no window in which S1 is live and rollback is still possible (rollback ends at S3's first domain row; section 4.6). Section 4.1's constraint is a different one: no patch release rolled out with workers of two versions. | Section 4 |
| 11 | Which readers of the audit tables are outside `plugins/auditlog/`, and what do they do after the split? | Two: the tenant-drop tombstone and the `cleatctl audit` commands. The tombstone records both heads (two new nullable column pairs, so a migration on PostgreSQL and SQL Server); `cleatctl audit verify` and `export` both default to both streams. Both are in slice S2. | Section 4 |
| 12 | What is a read-logging level? | Two values: `all` (every request is recorded, as today) and `writes_only` (a tenant's successful safe-method requests are skipped). No `none`, no sampling; route classes may come later. | Section 5 |
| 13 | What is the default with no setting at all? | `all`, today's behaviour. Any other default silently stops logging reads on upgrade. | Section 5 |
| 14 | How is the operator's floor expressed, who writes it, and what if it is absent or unreadable? | A database-wide row, seeded at `writes_only` (the lowest level), with no live flag fallback, written by a proposed `cleatctl` subcommand. A worker that cannot read it records the request. | Section 5 |
| 15 | How do the floor and the tenant's value combine? | The effective level is the more logging of the two. A tenant write below the floor is refused, not clamped. | Section 5 |
| 16 | Whose level applies to an operator request that acts on a tenant? | None: an operator's request is always recorded. | Section 5 |
| 17 | Which requests can a level skip, and when is that decided? | Only a tenant-authenticated `GET` or `HEAD` that answered 2xx or 3xx, decided after the handler. Every refusal, every unauthenticated request and every operator request is recorded whatever the level. | Section 5 |
| 18 | How is the level resolved without a query per request? | A per-process cache keyed on the tenant plus one process-wide cached floor, on one short TTL; the effective level is computed at lookup. A read error records the request. | Section 5 |
| 19 | Where are the tenant's values stored, and on which stores can they be written? | `tenant_settings` columns, with write methods added on MySQL, SQL Server and the sharded store (today only PostgreSQL writes), and a plugin-visible reader for the audit plugin. | Section 5, section 6 |
| 20 | Retention: floor, ceiling or both, and how many windows? | Both, for each of the three windows (events and compaction state, completed runs, dead-lettered runs). A tenant value of 0 ("keep forever") is refused at write time only against a written ceiling, and capped at sweep time by a non-zero flag (row 23); it is effective only where neither applies. | Section 6 |
| 21 | Retention per tenant or per definition? | Per tenant. No written source for per definition was found (row 22), so per definition is deferred unless a maintainer names one. | Section 6 |
| 22 | Where is "per definition" retention written? | Not found in the 0.7.0 milestone or its issues. If a maintainer names a source, row 21 is re-asked. | Section 6 |
| 23 | Who sets the retention values, and what is the bounds row seeded with? | The operator sets the bounds in a database-wide row, seeded empty (no floor, no ceiling written). **A non-zero retention flag acts as the ceiling for its arm wherever no ceiling is written**, so a tenant's value can shorten what the flag keeps, never lengthen it, and the upgrade changes nothing even after tenants write values. A flag of 0 sets no ceiling. The tenant sets its own value through a new tenant-key route, within the bounds. Alternative a maintainer may prefer: refuse a longer tenant write at write time; not recommended, because flags differ between workers and the write is served by one. | Section 6 |
| 24 | Do the flags become defaults, and what becomes of "shortest wins"? | Yes, and a flag is also the default ceiling (row 23): the tenant's window is its value, capped by the written ceiling or else by a non-zero flag. "Shortest wins" across workers stays, as today, for the ceiling; it no longer applies to a tenant's own shorter value. A flag outside the bounds is clamped into them at sweep time, with a warning. The cutoff is computed per tenant, for the worker's own tenant too. | Section 6 |
| 25 | Does the admin sweep route's `older_than` respect a tenant's bounds? | An `older_than` shorter than the operator floor on any arm is refused with a 400; one shorter than the tenant's own value is allowed as an operator override. A manual sweep writes the same record as row 28. | Section 6 |
| 26 | What does the admin retention preview report? | For the previewed (worker's own) tenant: the effective window for each arm and its source (tenant, database default, flag, or bound). Other tenants are a later decision (section 6.4). | Section 6 |
| 27 | Is there a written compliance requirement for a record of deletion? | None was found. Unless one is named, use row 28's record, and keep a chain event for a requirement that the record be tamper-evident. | Section 7 |
| 28 | Does a sweep leave a record? | Yes, a per-(tenant, arm) cutoff record written before the arm deletes, held as a running maximum; counts are written after and a crash loses them. It is not tamper-evident. | Section 7 |
| 29 | Can a tenant read that record? | Not in S7: the record is operator-readable. A tenant route is a later, separate decision. | Section 7 |
| 30 | What would justify batching access-log appends? | Any non-zero `buffer_full`, or p99 `GET` latency more than 10% worse with the plugin on, over a 10-minute read-heavy run. Neither is measured. | Section 8 |
| 31 | Read-after-write (#4543 item 4)? | Domain events already have it. Access rows are written asynchronously: document that, and add no "wait for" now. | Section 8 |
| 32 | Which slices are serial? | S1, S2, S3 in that order; S5 before S4 and S6; S6 before S7; S8 after S6. See the table. | Section 9 |

---

## 2. What happens today

### 2.1 The audit plugin

- **READ** (`plugins/auditlog/migrations.go`, v1 and v3): `audit_events` and `audit_chain_heads` exist on all three dialects, each version having an `Up`, `UpMySQL` and `UpMSSQL` form. `audit_chain_heads` is keyed on `tenant_id` alone and is `TenantScoped`; `audit_events` is made `TenantScoped` by v2.
- **READ** (`migrations.go`, v3): the unique index on `(tenant_id, seq)` carries `WHERE seq IS NOT NULL` on PostgreSQL and SQL Server, and is unfiltered on MySQL.
- **READ** (`chain_store.go`): `lockHeadSQL` takes the tenant's head row (`WHERE tenant_id = $1`, `FOR UPDATE`, or `UPDLOCK, ROWLOCK` on SQL Server); `moveHeadSQL` and `ensureHeadSQL` are keyed on the tenant too; `ensureHead` caches in `headsSeen` (`plugin.go`) keyed on the tenant. One chain per tenant is therefore built into the key.
- **READ**: there are two write paths.
  - The middleware (`middleware.go`) records every request except `auth.IsInfrastructurePath`, after the handler, with no method filter, and calls `enqueue` (`queue.go`). So access rows are **asynchronous**.
  - `recordEvent` (`host_functions.go`) calls `appendChained` directly, which commits in `appendOnce` before the host call returns. So domain rows are **synchronous**.
- **READ** (`middleware.go`): the tenant, the subject and the status are read after `next.ServeHTTP`. For an operator request the tenant is taken from `auth.AuditTarget` after the handler, and the row lands on the target tenant's chain.
- **READ** (`host_functions.go`, `recordEvent`): the row's method is `workflow:record_event` and `user_id` is `cc.WorkflowID`. **READ** (`plugin/host_helpers.go`): `RunID` is "not yet distinct from WorkflowID", so today the two are equal only because of that.
- **READ** (`routes.go`, `queryEventsPage`): `path=` and `user_id=` add a predicate with no method condition; only `run_id=` adds `method = workflow:record_event`. So a `path=`, `user_id=`, `from` or `to` read returns workflow rows today. #4724 added `run_id`, `user_id` and paging by `seq` (`events_cursor.go`).
- **READ**: `chain_retention.go` (`retainTenant`, `expiredPrefixEndOn`, `retainUnchained`), `verify.go` and `export.go` key every statement on `tenant_id` alone. This is the fact the slice order in section 9 rests on.
- **READ** (`chain_retention.go`, `plugin.go`): the plugin's own retention is `retention_days`, default 90, swept hourly (`background.go`); it deletes a per-tenant `seq` prefix regardless of method, at most `retentionBatch` (5000) rows at a time, and records `floor_seq` and `floor_hash` in the head in the same transaction.
- **READ** (`queue.go`): 1,000 slots (`defaultBufferSize`), 4 workers, `defaultEnqueueWait` of 1 s, and the loss reason `buffer_full` when the queue stays full.
- **READ** (`export.go`, `exportCheckpoint`): one export carries one `HeadSeq`, `FloorSeq`, `FloorHash`, `Events` and `Unchained`.
- **READ** (repo-wide, two commands, because the readers reach the tables two ways): outside the plugin, `auth/tenant_drop.go` (`readChainHead`) reads the head row `WHERE tenant_id = $1` into a dropped tenant's tombstone (found by `git grep -n -E 'audit_events|audit_chain_heads' -- '*.go' ':!*_test.go' ':!plugins/auditlog/*'`; its other hits are comments and usage text), and `cmd/cleatctl/audit.go` and `audit_export.go` call `auditlog.VerifyChain`, `ChainedTenants`, `ExportTenant` and `TenantsWithAuditRows` (found by `git grep -n -E 'auditlog\.(VerifyChain|ChainedTenants|ExportTenant|TenantsWithAuditRows)' -- '*.go' ':!*_test.go' ':!plugins/auditlog/*'`; the first command does not find them, since they never name a table). Re-derive with both; do not trust this list. The tombstone's own columns are `admin.tenant_tombstones.audit_chain_seq` and `audit_chain_hash` (`migrations/postgres/007_a_dropped_tenant_leaves_a_tombstone.sql`, `migrations/mssql/007_…`), read back by `auth/tenant_tombstone_delete.go`.
- **READ** (`docs/operations/upgrading.md`): a worker may start against a newer schema, and "the design relies on migrations staying additive".

### 2.2 Tenant settings

- **READ** (`engine/tenant_settings.go`): `TenantSettings` has duration fields where zero means "no override"; `ClampToCeiling` tightens only, and its comment says retention needs the opposite comparison. The database refuses non-positive values with CHECK constraints.
- **READ** (`engine/store_tenant_settings_write.go`): `ReadTenantSettingsForUpdate` and `WriteTenantSettings` exist only on `PostgresStore` (`git grep -n -E 'func \(s \*[A-Za-z]+\) (WriteTenantSettings|ReadTenantSettingsForUpdate)' -- '*.go' ':!*_test.go'`). `GetTenantSettings` exists on `PostgresStore`, `MySQLStore`, `MSSQLStore` and `ShardedStore`.
- **READ** (`cmd/cleatctl/settenantsetting.go`): the only writer is `cleatctl set-tenant-setting`, which goes straight to the database. No `/api` route writes a tenant setting, so no tenant key can set one today.
- **READ** (`auth/operator_scope.go`): the operator scopes are `admin` and `provision`.
- **READ**: `git grep -n TenantSettings -- plugins/ plugin/ pluginapi/` prints nothing, so the audit plugin has no reader of tenant settings today. Whether a plugin may be handed one is a design question, not a fact (section 5).

### 2.3 Retention in the worker

- **READ** (`cmd/cleat-worker/setup.go`): `retentionLoop` sweeps on a ticker; `runRetentionSweepAt` sweeps the worker's own tenant with four store calls from three flags, then calls `retentionOfOtherTenants`, which makes the same four calls per other tenant with the same cutoffs and one clock reading.
- **READ** (`docs/reference/worker-config.md`): the three flags are `--retention-days`, `--completed-workflow-retention-days` and `--dead-letter-retention-days`; the last two default to 0, meaning keep forever.
- **READ** (PR #3712's description): "the same flags, with the same cutoffs and the sweep's one clock reading, are applied to every other tenant", and counts go into the same counters with no per-tenant label.
- **READ** (`docs/operations/workflow-retention.md`): if workers run different retention flags, the shortest window wins for every tenant.
- **READ** (`engine/db.go`, `(*PostgresStore).DeleteCompletedWorkflows`): it deletes in a loop of `LIMIT 10000` batches, each committing. **UNMEASURED:** whether the other three store methods and the MySQL and SQL Server versions batch the same way (read the four methods on three dialects).
- **READ** (`cmd/cleat-worker/api_admin.go`, `handleRetentionSweep`, and `setup.go`, `runRetentionSweepWindow`): `older_than` becomes a window applied as `sweptAt.Add(-window)` to every arm of the **worker's own tenant** only; the only refused window is a non-positive one. It is a third deletion path. `engine/retention_preview.go` is its dry run.
- **READ** (`docs/reference/audit-log.md`, "What is not recorded"): a sweep writes no audit row; its record is the worker's log and metrics. #3707's comment of 2026-11-12 cites a measurement on #3552 for this.
- **READ** (`docs/design/change-feed.md`, section 6): the change feed's retention is one database value in `change_feed_meta`, "one value per database so workers cannot disagree". This is the precedent for rows 14 and 23.

### 2.4 What the issues measured (READ, the issue author's numbers)

- #4543's body: after about 5 runs `/audit/events` held 92 rows, 89 of them the app's own `GET` polling.
- #4543's comment of 2026-11-27: a 50-item list page costs one list request plus 50 query requests, so about 51 audit rows per page.
- #4543's design comment of 2026-11-28: the agreed direction (separate streams with separate chains; a per-tenant read-logging setting bounded by an operator floor; batching only if measured). This document does not re-open it.

---

## 3. What this document needs from other designs, and does not decide

- **The attested actor (#4514).** At this commit `docs/design/attested-actor.md` is not on `develop`; open pull request #4733 adds it (**READ**: `git ls-tree origin/develop docs/design/` and `gh pr list --state open`, 2026-12-03). It is not a design for the audit log or for retention, so it is not a reason to stop. **READ** (#4733, its section 7 and row 18): it marks the same question SHARED, recommends that `actor` stays the workflow id unless the plugin function declares a field carrying the update key, from which the engine sets a proposed `CallContext.Caller`, never accepting a guest-typed actor, and says `plugins/auditlog/` is untouched until the question is answered. This document agrees on that last point and on #4550 (a verified claim is never copied into `details`). It adds no `actor` column itself and does not pre-empt #4733's mechanism. What it needs from #4514 is one thing: the meaning of an `actor` value on a domain row. Until then the column does not exist.
- **#4550 (`record_event` `details` stored in the clear under payload encryption).** **READ** (#4550): `details` is stored and hashed as `audit_events.metadata`, and the plugin has no encryption path. The split must not copy `details` into a second place (a second plaintext copy would double the exposure), and must not change how `metadata` is hashed. The three fixes on #4550 (encrypt `metadata` and hash the ciphertext; a sealed `sensitive` part; documentation) apply to the domain stream unchanged, because the domain stream uses the same column and the same hash. **INFERRED:** encrypting `metadata` under the key ring does not interact with a stream column, since the stream is not part of what is encrypted. Not decided here.
- **The change feed's sweeper (#4553).** It shares `retentionLoop` in `setup.go` (section 9), and its retention value is one database value (**INFERRED** from #4553's description, not read from code). This document recommends the same shape for the operator's bounds (rows 14 and 23).

---

## 4. Decision 1: the audit split (agreed in direction; this is the how)

### 4.1 Options for storage (row 1)

- **A. One table with a `stream` column.** The head table's key becomes `(tenant_id, stream)` and the unique index `(tenant_id, stream, seq)`. Costs (**DERIVED** from the key and statements in section 2.1): a key change on three dialects; every tenant-keyed statement in the plugin gains a stream predicate; the migration is not additive (row 10).
- **B. Two tables**, a domain table with its own head table. Costs: three dialects' DDL written twice, a second `TenantScoped` registration, and every reader choosing a table. Benefit (**DERIVED**): the migration is purely additive, so older workers keep working against it.

**Recommendation: A**, because every reader needs the same stream-aware code either way, and one table keeps the plugin's single `audit_events` schema. **The cost of A against B that a maintainer should weigh is upgrade safety:**
- **DERIVED** (from `ensureHeadSQL`, `lockHeadSQL`, `moveHeadSQL` and `retainTenant`, which key on `tenant_id`): an older binary running against the widened head key has no unique constraint on `tenant_id` alone, so its `ON CONFLICT (tenant_id)` insert (PostgreSQL) cannot be arbitrated and errors on a new tenant's first append, a synchronous `record_event` included. Once domain rows exist, an older binary's lock picks one of two head rows arbitrarily, and its retention deletes and floors reach both streams. That corrupts the chain and cannot be undone by a revert.
- So with A, **the release notes for S1 (and for S3, if it ships separately) must say "stop every older worker first"**, and S1 should not ship in a patch release that is rolled out with workers of two versions (row 10 gives the separate reason S1 and S3 are not one release). With B there is no such requirement. Neither was run; a proposed test is below.

### 4.2 Routes (rows 2 to 5)

- **The default for `/audit/events` is chosen per filter.** `run_id=` or `method=workflow:record_event` implies `domain`; anything else implies `access`; `run_id=` or `method=workflow:record_event` with `stream=access` is a 400 (each asks for domain rows from the access stream). Alternatives a maintainer may prefer: (i) `run_id=` alone implies domain, and everything else stays on `access`; (ii) always `access` unless `stream=` is given.
- **The break, stated in full (DERIVED from `routes.go`).** Today a `path=`, `user_id=`, `from`/`to`-only or filterless read returns workflow rows too. After S3, none of these returns a workflow event written after the split. Each moves to `stream=domain&<same filter>`. Workflow events written before the split stay in the access chain (row 6), so those reads still show the old ones. S3's changelog fragment names all of it, because S3 is where the break takes effect.
- **`/audit/verify`** walks both chains, each reported separately (row 3). `stream=access` returns today's shape. The change of shape is in S2's changelog fragment.
- **`/audit/export`** exports one chain per call, `access` by default (row 4), because `exportCheckpoint` carries one head, one floor and one count (READ `export.go`) and an offline verifier walks one chain. The checkpoint gains a `stream` field, which is additive. The rejected option is two chains in one file: it needs two checkpoints and a verifier that splits the file.
- **The cursor** carries its stream, and one issued for another stream is refused, as `errEventsCursorOtherTenant` refuses another tenant's (**READ** `events_cursor.go`). `seq` is unique only within a stream, so a union on one `seq` cursor would skip or repeat rows (**DERIVED**).

### 4.3 Existing rows (row 6)

Options: (a) leave them in the access chain; (b) move them into the domain chain; (c) leave them, and read both.
- (b) is refused: a row's hash covers its predecessor, so moving a row breaks both chains (**DERIVED** from `chain.go`'s chaining; read it before building).
- **Recommendation: (c).** A domain read returns the domain rows, then the matching `workflow:record_event` rows of the access chain, as one more cursor phase, in the same way the cursor already has a chained and an unchained phase (**READ** `events_cursor.go`). A run that straddles the upgrade then reads whole. Cost: one more phase in `events_cursor.go`, with its own predicate (`user_id`, not `run_id`).

### 4.4 Columns (rows 7 and 8)

- `run_id` is a new nullable column filled from `cc.RunID`. `user_id` keeps `cc.WorkflowID`, which is what it holds today. `run_id=` reads the new column in the domain phase and today's `user_id` predicate in the legacy phase, so the filter stays right on the day `RunID` and `WorkflowID` diverge (**READ** `plugin/host_helpers.go`: they are equal today). Only `user_id=` loses a meaning: it is the break of section 4.2.
- **SHARED (row 8).** The column does not exist until #4514 defines attestation. Recommended: no `actor` column on the access chain, and one on the domain stream only when the shared question is answered, in its own migration. If #4733's recommendation is accepted, the column holds the engine-set `CallContext.Caller` where the function declares a field and the workflow id otherwise (#4733's row 18), never a guest-supplied string. This is the same answer as #4733's, not a second one; a maintainer answers it once, on #4733.

### 4.5 Retention of the domain stream (row 9)

`chain_retention.go` deletes one `seq` prefix per tenant. After the split it deletes one prefix per (tenant, stream), each with its own floor in its own head row. **READ** (`plugins/auditlog/background.go`): `cleanupRetention`, the only caller of `retainTenant`, computes one cutoff from `p.config.RetentionDays`, lists tenants with `expiredTenants(ctx, cutoff)` (by row age, no stream) and calls `retainTenant(ctx, tid, cutoff)` once per tenant. **Recommendation (S2):** `expiredTenants` and `retainTenant` take a stream; `cleanupRetention` loops over both streams, each with its own cutoff (`retention_days` for `access`, `domain_retention_days` for `domain`). **Verify takes the stream's own retention (DERIVED):** `VerifyChain` reports `BreakFloorUnexpired` when the floor covers rows younger than `RetentionDays` (**READ** `verify.go`); `/audit/verify` passes `p.config.RetentionDays` (`export_routes.go:104`) and `cleatctl audit verify` passes its one `--retention-days` (`cmd/cleatctl/audit.go:144`). Given the access value, a domain chain with a shorter `domain_retention_days` would report a break on an intact log, and a longer one would have a weaker floor-age check. S2 passes each stream its own value, and `cleatctl audit verify` gains `--domain-retention-days`. Without that change S2 either does not build or sweeps `access` only and keeps every domain row forever, the "retention silently stops" failure section 9's ordering rule exists to prevent. **Recommendation:** the domain stream gets its own plugin-wide value defaulting to `retention_days`, so nothing ages differently on upgrade. A per-tenant value for it is deferred (the audit stream's retention is a different question from workflow retention, and section 6 should land first).

### 4.6 Migration, rollback and the other readers (rows 10 and 11)

- Per dialect: PostgreSQL drops the primary-key constraint on `audit_chain_heads` and adds `(tenant_id, stream)`; MySQL does `DROP PRIMARY KEY, ADD PRIMARY KEY`; SQL Server looks up the system-generated key name, then drops and adds. The unique index on `audit_events` is widened the same way and keeps its `WHERE seq IS NOT NULL` on PostgreSQL and SQL Server, because SQL Server treats NULLs in a unique index as equal, so unchained rows would otherwise collide (**INFERRED** from the index's existing filter, not run).
- **Row-level policy.** **UNMEASURED:** whether a `TenantScoped` table's policy names its key columns, and so whether it must be dropped and recreated around the key change on SQL Server. Read how `TenantScoped` tables get their policy (`git grep -n TenantScoped -- plugin/ engine/`; the plugin migration runner is the place) and run the migration on SQL Server.
- **Rollback** is possible only while no `domain` row exists, that is, before S3. After S3 the down step must refuse.
- **Readers outside the plugin (row 11).** `auth/tenant_drop.go`'s `readChainHead` reads one head row; after S3 there are two, and it would record an arbitrary one (**DERIVED**). Recommended: the tombstone records both heads. `admin.tenant_tombstones` holds one `audit_chain_seq` and one `audit_chain_hash` today (**READ**), so two heads need new nullable columns for the domain head, a migration on PostgreSQL and SQL Server, and a change to the tombstone INSERT in `auth/tenant_drop.go` to the `RETURNING` in `auth/tenant_tombstone_delete.go`, to `readTombstone` (`auth/tenant_drop.go:122,130`), and to the two worker routes that show the head, `cmd/cleat-worker/api_admin_drop.go:114-115` and `api_admin_tombstone.go:92-93,118-119` (**READ**, `git grep -n AuditChainSeq`); all are in S2. The alternative is to record the access head only and say so, which loses the domain chain's end from the tombstone. `cmd/cleatctl/audit.go` and `audit_export.go` call the plugin's `VerifyChain`, `ChainedTenants`, `ExportTenant` and `TenantsWithAuditRows`. Recommended: `cleatctl audit verify` covers both streams by default; `cleatctl audit export` takes a `--stream` flag and, with none, exports **both** streams (two checkpoints per tenant, each carrying its `stream`); its completeness rule (**READ** `audit_export.go:22-34`: a tenant with no checkpoint line stopped early) changes to expect one checkpoint per stream, so an export that stops after the first stream is still flagged (S2). It differs from the route's one-chain default on purpose: the route's constraint is one response body, while `cmd/cleatctl/droptenant.go` tells an operator to run `cleatctl audit export` before a drop, and `--all-tenants` is the whole-deployment exporter (**READ**); an `access` default would let the drop delete the domain chain unexported (**DERIVED**). Both are in S2.
- **Hot path.** **DERIVED:** a separate head row per stream means a domain append and an access append for one tenant no longer wait on the same lock. **UNMEASURED:** how much, if at all (section 8).

### 4.7 The tests that would show it right or wrong (proposed)

Each names the mutant that turns it red.
- *Both chains verify independently.* Interleave appends to both streams for one tenant; verify each. Mutant: key `ensureHead` on the tenant alone.
- *Each stream verifies against its own retention.* Set `domain_retention_days` 30 and `retention_days` 90, sweep, verify both: both clean. Mutant: verify the domain stream with `retention_days`.
- *Retention touches one stream.* Insert domain rows directly, run `retainTenant`, then verify: the access chain is pruned and verifies, and no domain row is deleted. Mutant: drop the stream predicate from the `DELETE` in `chain_retention.go`.
- *A straddling run reads whole.* One run with a pre-split and a post-split event returns both in one paged read. Mutant: drop the legacy phase.
- *A cursor from one stream is refused on the other.* Mutant: drop the stream from the cursor.
- *Verify with no parameter reports the domain chain.* Mutant: verify `access` only.
- *`cleatctl audit export` with no `--stream` emits a tenant's domain rows.* Mutant: default `--stream` to `access`.
- *An export cut after the first stream is reported incomplete.* Mutant: keep the one-checkpoint rule.
- *`cleanupRetention` prunes an aged domain row and leaves the access floor unchanged.* Mutant: call `retainTenant` for `access` only.
- *A tombstone records both heads for a tenant with both chains.* Mutant: leave `readChainHead` keyed on the tenant alone.
- *S1 alone is a no-op.* After S1, with every append `access`, existing chain tests pass unchanged. Mutant: leave one statement in `verify.go` without its stream predicate and add a second head row by hand: the report must fail on it.
- *Older worker against the widened key.* UNMEASURED: start a worker built before S1 against a migrated database and append for a new tenant. Known-positive: the same append on an unmigrated database succeeds.

---

## 5. Decision 2: read logging as a per-tenant policy, bounded by an operator floor

### 5.1 The level (rows 12 and 13)

Options: (a) `all` or `none`; (b) `all` or `writes_only`; (c) a list of route classes; (d) a sampling rate.
- **Recommendation: (b).** `all` records every request, as today. `writes_only` skips a tenant's successful `GET` and `HEAD`. `none` is out of scope, because the agreed direction is about reads and dropping writes is not proposed. A sampling is refused: a sampled log cannot be shown complete, which is what the chain is for. Route classes can be added as a third value later.
- **The default with no setting is `all`.** **READ** (`middleware.go`): today only `auth.IsInfrastructurePath` is skipped. Any other default silently stops logging reads for every existing tenant on upgrade.
- **INFERRED:** some `POST` routes only read. They stay recorded under `writes_only`; classifying them is the route-class extension.

### 5.2 The floor and how it combines (rows 14 and 15)

- **Expression.** A database-wide row, **seeded at `writes_only`** (the lowest level), with **no live flag fallback**, so two workers cannot disagree (the precedent is the change feed's single `change_feed_meta` value, section 2.3). It is not tenant-scoped, so it is a plain table or a row in one, not a `TenantScoped` one. Seeding at `all` would make every tenant resolve to `all` under the combine rule and the tenant's setting inert; the default of row 13 already keeps today's behaviour.
- **Writer.** A proposed `cleatctl` subcommand beside `set-tenant-setting`, operator-only because it needs the database DSN, as that command does (**READ** `cmd/cleatctl/settenantsetting.go`).
- **Combine.** The effective level is the more logging of the floor and the tenant's value, with `all` above `writes_only`. A tenant write below the floor is **refused**, not clamped, so the tenant learns its setting did not take. Raising the floor above a tenant's value takes effect at once through the combine, without rewriting the tenant's row.
- **Several tenants on one worker; workers with different floors.** The decision is made per request from the request's tenant, so no tenant's choice reaches another. Because the floor is one database value, workers cannot disagree, and the retention problem of "shortest wins" does not arise. **A flag floor would not be acceptable here:** a worker with a lower flag would log less for every tenant it serves, which fails toward less logging, the unsafe direction for a security log. Retention is different (row 24).
- **Absent or unreadable.** A worker that cannot read the floor row (or a tenant's value) records the request. It fails toward more logging.

### 5.3 Which requests, and when (rows 16 and 17)

- **READ** (`middleware.go`): the tenant, the subject and the status are known only after `next.ServeHTTP`; whether the caller is an operator is known before it.
- **Recommendation:** decide after the handler. Only a **tenant-authenticated `GET` or `HEAD` that answered 2xx or 3xx** may be skipped. Every other response is recorded: a refused read (a 403 on scope, a 404 on another tenant's object) is the probe a security log exists to keep, and an unauthenticated request has no tenant to hold a policy. **An operator's request is always recorded**, whatever the target tenant's level, because the row lands on that tenant's chain (**READ** `middleware.go`) and a tenant must not be able to suppress the record of an operator's reads of it.
- **Alternative named, and refused:** deciding in the queue's worker rather than on the request path. It would spend a queue slot and a worker's turn on a row that is then discarded, so a read-heavy tenant's skipped rows would still push the queue toward `buffer_full` (section 8) and defeat part of the point.

### 5.4 Resolving the level (row 18)

A per-process cache keyed on the tenant holds the tenant's value, and one process-wide cached floor sits beside it. Both expire on the same short TTL, and the effective level is computed at lookup, so a floor change reaches every tenant within one TTL without per-tenant invalidation. A miss reads the database; a read error records the request. The TTL is the staleness window and is **UNMEASURED**: proposed 30 s, chosen, not measured. The per-request cost of a lookup without the cache is also UNMEASURED (section 10).

### 5.5 Storage (row 19)

- The tenant's level is a `tenant_settings` column, like the retention values (section 6), so the operator sets bounds and a tenant sets within them through one mechanism.
- **READ** (section 2.2): only `PostgresStore` writes tenant settings today, and `GetTenantSettings` exists on four stores. A PostgreSQL-only tier would leave SQL Server tenants, which the sweep serves (**READ** `docs/operations/workflow-retention.md`), unable to set a value. **Recommendation:** add write methods on MySQL, SQL Server and `ShardedStore`, each with a per-dialect test and a skip-ledger fragment (S5).
- **The audit plugin has no reader** (READ, section 2.2). Options: (a) a plugin-visible reader of the setting, injected through the plugin's environment, with the files named when S4 is planned (`plugin/plugin.go`, `plugins/auditlog/plugin.go`); (b) a plugin-owned per-tenant table, written by the same `cleatctl` command. **Recommendation: (a)**, so a tenant has one place for its settings. **INFERRED**, not read in full: the plugin's `Init` receives an environment through which a reader could be passed. S4's author reads `plugin/plugin.go` first and may change this to (b) if (a) needs a plugin-interface change.

### 5.6 The tests (proposed)

- *Upgrade:* a tenant that existed before the upgrade, with no setting written, still has its `GET` recorded. Mutant: default `writes_only`.
- *Two tenants, one worker:* each tenant's `GET` rows follow its own level. Mutant: read the level once per worker.
- *Operator:* an operator's `GET` on a `writes_only` tenant is still recorded on that tenant's chain. Mutant: apply the target's level to operator requests.
- *Refusals:* a `writes_only` tenant's `GET` that answers 404 or 403, and an unauthenticated `GET`, are recorded. Mutant: decide before the handler, on the method alone.
- *The floor is not inert:* with the floor seeded and no tenant value, a tenant that writes `writes_only` has its successful `GET`s skipped. Mutant: seed the floor at `all`.
- *A floor change reaches a cached tenant within one TTL.* Mutant: cache the effective level instead of the floor.
- *A tenant write below the floor is refused.* Mutant: clamp silently.
- *Known-positive for fail-open:* inject a read error on the floor row; the `GET` is still recorded. Mutant: treat an error as `writes_only`.
- *No live flag:* two workers with different flag values and the floor row present record identically.

---

## 6. Decision 3: retention per tenant (#3707)

### 6.1 Shape (rows 20 and 21)

- **Floor, ceiling or both.** A floor ("keep at least") protects a tenant's history from an operator's short flag; a ceiling ("keep at most") lets an operator cap storage. **Recommendation: both**, because the issue asks for the first and `ClampToCeiling`'s comment (**READ** `engine/tenant_settings.go`) says retention needs the opposite comparison to the existing limits, which only tighten.
- **How many windows.** Up to three tenant values, each with an operator floor and ceiling (six bounds): events and compaction state, completed runs, dead-lettered runs. The rejected simplification is one window for all three arms. The arms already have separate flags because they delete different things (**READ** `docs/reference/worker-config.md`).
- **Zero.** A tenant value of 0 ("keep forever", as a flag of 0 means today) is refused at write time against a written ceiling, as is any value longer than it; against a non-zero flag alone it is accepted and capped at sweep time (row 23), so "keep forever" is effective only where neither applies. **READ** (`tenant_settings.go`): the database refuses non-positive values, so "no value" must stay "no override", and "keep forever" needs its own representation (a proposed sentinel column or a separate boolean, chosen when S5 is planned).
- **Per tenant or per definition (rows 21 and 22).** The issue says per tenant. The task for this document says the maintainers' planning for 0.7.0 says per definition. **READ** (`gh issue list --milestone 0.7.0 --state all --limit 200`, filtered on `retention|per[- ]definition`, 2026-12-03): the milestone's description is "Polish, tuning and rough edges: residency tuning, per-workflow memory limits, TypeScript to tier 1"; the issues that matched are #3707 (per tenant), #4553 (the change feed, whose retention is a database setting), #4202 (a per-workflow-type memory limit, not retention), and two unrelated ones. **No source for per-definition retention was found.** **Recommendation: per tenant**, and per definition deferred unless a maintainer names the source. **DERIVED** cost of per definition: every arm's store method (`DeleteExpiredEvents`, `ClearExpiredCompactionState`, `DeleteCompletedWorkflows`, `DeleteDeadLetteredWorkflows`) gains a predicate on the run's definition name, on three dialects, and every setting becomes a map rather than a column. UNMEASURED: read the SQL of the twelve methods first.

### 6.2 Where it lives and who sets it (rows 19 and 23)

- Values: `tenant_settings` columns (section 5.5), with writers on every store.
- Bounds: a database-wide row like the read-logging floor (section 5.2), written by the same proposed `cleatctl` subcommand, **seeded empty: no floor and no ceiling written on any arm**. A non-zero flag is the ceiling for its arm wherever none is written (row 23), so the upgrade changes nothing and a tenant's first write cannot lengthen what a flag keeps. (Without that rule the empty row would let any tenant key write "keep forever" over an operator's 30-day flag: **DERIVED** from rows 20 and 24 as first drafted.)
- The tenant sets its own value through a new tenant-key route (none exists, **READ** section 2.2), refused outside the written bounds (a value longer than a flag-only ceiling is accepted and capped at sweep time, row 23).

### 6.3 The sweep (row 24)

- **Today (READ, section 2.3):** one cutoff from the flags is applied to every tenant, so a flag is a rule.
- **Recommendation:** the flags become defaults. The cutoff is computed per tenant by one helper, used by `runRetentionSweepAt` (the worker's own tenant) and `retentionOfOtherTenants` (every other tenant), so **the worker's own tenant is covered as well**; a helper used by only one half would leave the own tenant on the flags.
- **Why a flag may stay a live default here when row 14 refuses one for read logging.** **INFERRED** (from `docs/reference/worker-config.md` documenting them and #3712 applying them): the retention flags exist and are set in deployments today, so removing them is a break; read logging has no flag to keep. A retention flag decides for a tenant with no value and caps one with a value, so a tenant key cannot override it upward. A flag outside the bounds is **clamped into them at sweep time, with a warning log**, because a flag cannot be refused the way a tenant write can.
- **Consequence for a worker serving several tenants** (DERIVED): each tenant is swept by its own windows, so two workers with different flags agree only where the tenant's value is at or below every worker's flag, or a ceiling or floor is written. Otherwise the shortest flag still wins (a tenant value of 60 days with flags of 30 and 90 and no bounds row sweeps at 30 on one worker and 60 on the other, so the shortest wins: 30), which is row 24's rule and today's behaviour for an unconfigured tenant, unchanged.

### 6.4 The admin route and the preview (rows 25 and 26)

- `runRetentionSweepWindow` and `previewRetentionSweepWindow` use the same helper. An `older_than` shorter than the operator floor on any arm is refused with a 400, as a non-positive one is today; one shorter than the tenant's own value is allowed as an operator override. A dry run writes nothing.
- The preview reports the effective window for each arm and its source (tenant, database default, flag, or bound) **for the tenant it already previews, the worker's own**. **READ:** it runs on the worker's own tenant store only today. Reporting other tenants would need the per-tenant store access `retentionOfOtherTenants` uses and an operator-only privilege; that is not part of S6 and is a separate decision (**UNMEASURED** until read). Row 26 is worded to match.

### 6.5 The tests (proposed)

- *Two tenants, one sweep, different windows:* each keeps its own. Mutant: use the flags for the other-tenants half only.
- *The worker's own tenant with a value set is swept by that value.* Mutant: leave the own-tenant half on the flags.
- *A tenant value outside the bounds is refused.* Mutant: clamp silently.
- *With no bounds row and a 30-day completed-run flag, the route accepts a tenant value of 0 or 365 days (no write-time refusal against a flag) and the sweep uses 30 days; with a written 90-day ceiling the route refuses both with a 400.* Mutant: no flag ceiling (the rejected design: the tenant's value wins).
- *Two workers with flags of 30 and 90 and a tenant value of 60 days: the tenant's completed runs older than 30 days are deleted.* Mutant: the tenant's value wins.
- *A flag shorter than the floor sweeps at the floor and logs a warning.* Mutant: use the flag as is.
- *The route with `older_than` below the floor:* 400, nothing deleted. Mutant: keep the positive-only check.
- *Round trip of each value on each store,* `ShardedStore` included (a skip-ledger fragment per dialect). Known-positive: the current tree, where only `PostgresStore` writes, fails it.

---

## 7. Decision 4: does a sweep leave a record? (rows 27 to 29)

The question is #3707's comment of 2026-11-12. The three options on the issue, with the facts read about each:

- **Option 1, nothing.** **READ** (`docs/reference/audit-log.md`, "What is not recorded"): this is today's behaviour, documented. Cheapest. It leaves a tenant unable to learn that a sweep ran against it. (3b, as scoped in S7, does not change that either: see row 29. S7 alone does not meet #3707's motivation of a tenant being able to learn it; a tenant read is the follow-up that does.)
- **Option 2, a summary event on the tenant's chain.** **READ** (`chain_store.go`, `middleware.go`, `host_functions.go`): `appendChained` is called only from `queue.go`'s worker (for the middleware's rows, which reach it through `enqueue`) and from `recordEvent`, both under the request's or the workflow's own tenant. A sweep would need a cross-tenant append path through the plugin that does not exist. It would also be tamper-evident, which the other options are not.
- **Option 3, a floor recorded with the deletion.** The audit chain does this for its own retention (**READ** `chain_retention.go`: `floor_seq` and `floor_hash` in the head, in the deleting transaction). For workflow history it is not that simple:
  - **READ:** there is no single deleting transaction. There are four arms in two places (`runRetentionSweepAt`'s own-tenant half and `retentionOfOtherTenants`), and an arm batches with a commit per batch (`DeleteCompletedWorkflows`, UNMEASURED for the others).
  - **3a, a per-batch floor** writes inside every batch's transaction: four store methods on three dialects.
  - **3b, a per-(tenant, arm) cutoff record written before the arm deletes.** One committed write per (tenant, arm) in the sweep's helper, held as a running maximum, meaning "rows older than this may have been deleted". **DERIVED:** because it commits before any batch, a crash can leave it ahead of what was deleted (an over-statement, the safe direction for a record of deletion) but never behind, and a later sweep with a shorter cutoff cannot lower it. Written after the arm instead, a crash would lose it, and a later, longer window would leave the crashed run's deletions unrecorded.
  - The counts are written after the arm, and **a crash loses them**; the document says so rather than hiding it.
  - A workflow sweep deletes by completion age, not by a `seq` prefix, so its "floor" is a cutoff timestamp per arm, not a hash. **It is not tamper-evident.**
  - It lives in a small new table written on all three dialects (the sweep runs on all three), not in `tenant_settings`, whose writers are PostgreSQL only. It needs three things that are easy to miss (**READ**): an entry in `internal/tenantdrop/tables.go` (`PostgresTables`; `auth/tenant_drop_plan.go` only consumes the list, and the header of `tables.go` says to keep it in sync with `admin.drop_tenant`); a PostgreSQL migration that redefines `admin.drop_tenant`, whose `FOREACH v_core_table IN ARRAY` names exactly what it deletes (it is redefined in `migrations/postgres/001`, `005` and `014`, so the newest definition is the one to extend; SQL Server needs no migration for this: its `admin.drop_tenant` (`migrations/mssql/003_procedures.sql`) walks every table in `sys.tables` with a `tenant_id` column, so the new table is covered because it carries `tenant_id` (**READ**)); and a new `engine.WorkflowStore` method, on PostgreSQL, MySQL and SQL Server, to write another tenant's row-level-scoped record, because `retentionOfOtherTenants` reaches each other tenant only through that tenant's `WorkflowStore` (`cmd/cleat-worker/other_tenant_sweep.go`). A test: drop a tenant that has sweep records and none survive; the mutant is adding the table to `tables.go` only.
- **Recommendation: 3b.** #3707's comment calls the workflow-history equivalent of option 3 "unclear"; 3b is the answer to that. A manual sweep through the admin route writes the same record through the same helper. **Compliance (row 27):** none was found; the issue says that is what decides between 1 and 2. Unless a maintainer names a requirement that the record be tamper-evident, 3b suffices; if one is named, option 2 is the design to cost next.
- **Can a tenant read the record (row 29)?** Not in S7. The table is operator-readable first. A tenant route is a later decision, because it brings a tenant-scoped read policy the other slices do not need.

**The tests (proposed).**
- After a sweep, each (tenant, arm) record's cutoff equals the arm's cutoff. Mutant: write the record only in `retentionOfOtherTenants`, so the own tenant has none.
- An arm made to fail after its first batch commits leaves a record at least as late as the rows it deleted. Mutant: write the record after the arm.
- A later, shorter cutoff never lowers the record. Mutant: overwrite instead of taking the maximum.

---

## 8. Decision 5: cost and measurement (rows 30 and 31)

- **READ** (`queue.go`): 1,000 slots, 4 workers, a 1 s enqueue wait, and `buffer_full` as the loss reason, reported by the plugin's health check (**READ** #4543's design comment). **READ** (`chain_store.go`): each append takes one tenant's head-row lock, so one tenant's appends run one at a time.
- **DERIVED:** the access path is asynchronous, so a request waits on the log only when the queue is full (up to the 1 s wait). That is why `buffer_full` is the first signal and request latency the second.
- **Nothing is measured on a loaded stack** (**READ**, #4543's design comment says so too).
- **What would justify batching (row 30), UNMEASURED.** Batching means several appends under one head lock. The threshold: over a 10-minute run of `GET /api/...` at a fixed rate against one tenant, **any non-zero `buffer_full`**, or **p99 `GET` latency more than 10% worse with the plugin on than with it off**. **READ:** `cmd/cleat-bench` takes `--workflow`, `--count` and `--concurrency` and drives workflow executions, and `tests/scale` holds Go tests of workflows, so neither generates HTTP `GET`s at a fixed rate. The command is therefore proposed, not an existing one, for example `wrk2 -t2 -c16 -d600s -R 200 -H 'Authorization: Bearer <tenant key>' http://<worker>/api/<a read route>` (`wrk2`'s `-R` is the fixed rate; its installation is **UNMEASURED**); read `buffer_full` from the plugin's health output; repeat with the plugin disabled and compare p99. Neither threshold is measured; they are chosen, not derived.
- **Read-after-write (row 31).** **READ:** the synchronous domain path and the asynchronous access path (section 2.1). **READ** (#4543 item 4): a read right after a decision can miss its event. **INFERRED**, not observed: for a domain event this is probably a read made before the run had executed `record_event`, which is the run being asynchronous to the start request, not the writer; for an access row it is the queue. **Recommendation:** document that access rows are eventually written, and that domain events are readable once the host call returns. A flush or "wait for" option on the access path waits until someone asks for read-your-writes on access rows.

---

## 9. Decision 6: slicing into pull requests

**The ordering rule.** No slice writes a `domain` row before every statement that reads, verifies, exports or deletes the audit chain is stream-aware. **DERIVED** from section 2.1's fact that `chain_retention.go`, `verify.go` and `export.go` key on `tenant_id` alone: a domain head beside an access head would make `expiredPrefixEndOn` stop at the domain chain's recent `seq 1` (retention silently stops), or let the stream-agnostic `DELETE` and floor `UPDATE` reach both chains, and `/audit/verify` would walk two interleaved chains against one head and report a fork on an intact log. Rows deleted and floors overwritten that way cannot be restored by a revert. So the producer (S3) is the last audit slice, and **reverts run in the opposite order**: S3, then S2, then S1.

The table is the whole of this section; the prose was cut for time (section 10). **UNMEASURED:** every file in it was read by name at this commit, but the implementer of each slice re-runs `ls` and `git grep` for it and re-checks the open pull requests (`gh pr list --state open`, which printed none touching these files on 2026-12-03) and the open issues named in the last column (**READ**, `gh issue list --state open` titles, 2026-12-03).

| Slice | What | State after it alone | Files | Guards it trips | Depends on | Open work in the same files |
|---|---|---|---|---|---|---|
| S1 | Migration: `stream` (default `access`), `run_id`, head key `(tenant_id, stream)`, unique index `(tenant_id, stream, seq)` keeping its filter. Every tenant-keyed statement gains a stream predicate, every caller passing `access`; the exported `VerifyChain`, `ExportTenant`, `ChainedTenants` and `TenantsWithAuditRows` keep their signatures (an internal default of `access`) so `cmd/cleatctl/` still compiles, and S2 changes them. Release notes say "stop every older worker first". | No behaviour change: every row and append is `access`. The down step is still possible. | `plugins/auditlog/migrations.go`, `chain_store.go`, `plugin.go`, `chain_retention.go`, `verify.go`, `export.go`, `routes.go` | skip ledger (`scripts/skip-ledger.d/`) for the per-dialect migration test; `scripts/check-changelog-fragments.py`; `scripts/check-dead-exports.sh` | none | #3884 (MySQL `audit_events.metadata`, `migrations.go`) |
| S2 | Readers for both streams: the `stream` parameter and per-filter default, the cursor's stream and legacy phase, verify for both, export's `stream`, retention per (tenant, stream) (`cleanupRetention` and `expiredTenants` loop both streams; the `domain_retention_days` config value), the tenant-drop tombstone (a migration on PostgreSQL and SQL Server for the second head, the INSERT, and the read-back), `cleatctl audit`, the reference doc. | No domain rows exist yet, so every read returns what it returns today. Observable: verify's response shape and the checkpoint field, named in its changelog fragment. | `routes.go`, `events_cursor.go`, `verify.go`, `export.go`, `export_routes.go`, `chain_retention.go`, `background.go`, `plugin.go`, `auth/tenant_drop.go`, `auth/tenant_tombstone_delete.go`, a tombstone migration (`migrations/postgres/`, `migrations/mssql/`), `cmd/cleatctl/audit.go`, `cmd/cleatctl/audit_export.go`, `cmd/cleat-worker/api_admin_drop.go`, `cmd/cleat-worker/api_admin_tombstone.go`, `docs/reference/audit-log.md` | `scripts/check-changelog-fragments.py`; skip ledger for per-dialect route tests; `scripts/check-doc-consistency.sh` (reads docs) | S1 | #4543 (this design) |
| S3 | The producer, last: `chainEvent` gains `stream`; `appendChained`, `appendOnce`, `ensureHead` and `headsSeen` keyed `(tenant, stream)`; `recordEvent` writes `domain` and fills `run_id`; the `chainEvent` the middleware's rows use, built in `queue.go`, writes `access`. | Domain rows exist and every reader handles them. Reverting S3 leaves them readable. From here the migration's down step is refused. The break of section 4.2 takes effect, so its changelog fragment ships here. | `chain_store.go`, `plugin.go`, `host_functions.go`, `queue.go`, `middleware.go` | `scripts/check-changelog-fragments.py`; `scripts/check-generated-plugin-clients.sh` and `scripts/sdk-host-call-coverage.py` only if `record_event`'s input changes (UNMEASURED: read whether it does; the run id comes from the call context, so it should not) | S2 | #4550 (`details`), #4514 (actor on these rows), #3894 (more chain appends) |
| S4 | Read-logging policy: the floor row seeded `writes_only`, the tenant level, the cache, the after-handler decision, the floor's `cleatctl` writer. | Default `all` and the seeded floor change nothing until a tenant writes `writes_only`. | `plugins/auditlog/middleware.go`, the plugin's settings reader, the store writers, `cmd/cleatctl/` | skip ledger; `scripts/check-changelog-fragments.py`; `scripts/check-dead-exports.sh` | S5 (the writers); S3 only in order on `middleware.go` | #3739 (worker tests that assert on every recorded request) |
| S5 | Per-tenant values and bounds: the columns, writers on MySQL, SQL Server and `ShardedStore`, the tenant route, the bounds row seeded empty and its `cleatctl` writer. | Nothing reads the values yet. | `engine/tenant_settings.go`, `engine/store_tenant_settings_write.go`, the MySQL and SQL Server store files, `engine/sharded_store.go`, a `cmd/cleat-worker/` route, `cmd/cleatctl/` | skip ledger per dialect; `scripts/check-dead-exports.sh`; `scripts/check-changelog-fragments.py` | none (parallel to S1 to S3) | none found |
| S6 | The sweep uses per-tenant cutoffs: `runRetentionSweepAt`, `retentionOfOtherTenants`, `runRetentionSweepWindow`, `previewRetentionSweepWindow`; the admin route's floor check; the per-tenant preview; the operations doc. | With no values or bounds written, every cutoff comes from the flags, as today. | `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/api_admin.go`, `engine/retention_preview.go`, `docs/operations/workflow-retention.md` | `scripts/check-changelog-fragments.py`; skip ledger | S5 | #4553 (the sweeper, `setup.go`) |
| S7 | The per-(tenant, arm) cutoff record: a new table on three dialects, written before each arm, with its tenant-drop entry and its store method. | A new table with writes only; only an operator reads it. | the new migration, a migration redefining `admin.drop_tenant`, `internal/tenantdrop/tables.go`, a new `engine.WorkflowStore` method with PostgreSQL, MySQL and SQL Server implementations, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/other_tenant_sweep.go` | the tenant-drop list (`internal/tenantdrop` tests, which pin it against the migrations); skip ledger; `scripts/check-changelog-fragments.py` | S6 | #4553 (`setup.go`) |
| S8 | The change feed's sweeper (#4553). | per its own design | `cmd/cleat-worker/setup.go` (retention loop) | per its own design | in order with S6 and S7 on `setup.go` | #4553 itself |

**Serial and parallel, stated.** Serial, in this order: S1, S2, S3 (one set of files in `plugins/auditlog/`). Serial: S5, then S6, then S7 (the values, then the sweep that reads them, then the record the sweep writes). S4 needs S5's writers and, on `middleware.go`, follows S3. **Parallel:** S5 can run beside S1 to S3, since it touches no audit file. S8 shares `setup.go` with S6 and S7 and must not run at the same time as either; the order between them is the maintainers' to set. Every slice also trips `scripts/check-plan-references.py` only if it names a plan section, and `scripts/check-workflow-guards.py` only if it edits a workflow: none expected.

---

## 10. Not measured, and what would measure it

**READ** (this section's own statement of scope): cut for time, and marked here: **slicing is a table with no per-slice prose** (section 9). Nothing else was cut.

| Item | Label | What would settle it |
|---|---|---|
| An older worker against the widened head key fails the first append for a new tenant, and corrupts a chain once domain rows exist (section 4.1) | DERIVED | Start a worker built before S1 against a migrated database and append for a new tenant, then for both streams; known-positive: an unmigrated database. |
| The migration's effect on the row-level policy of `audit_chain_heads` on SQL Server (section 4.6) | UNMEASURED | `git grep -n TenantScoped -- plugin/ engine/`, then run the migration against SQL Server. |
| The hot-path effect of two head locks (section 4.6) | UNMEASURED | The load run of row 30, once with and once without separate streams. |
| The batching threshold, and p99 with the plugin on and off (row 30) | UNMEASURED | A 10-minute fixed-rate `GET` run against one tenant; read `buffer_full` from the plugin's health output; repeat with the plugin disabled. |
| The cache TTL (30 s proposed) and its per-request cost against a lookup per request (section 5.4) | UNMEASURED | A benchmark of the middleware with the cache and with a query per request. |
| Whether the plugin can be handed a settings reader without an interface change (section 5.5) | INFERRED | Read `plugin/plugin.go` and `(*Plugin).Init` in `plugins/auditlog/plugin.go`. |
| Whether the other three sweep methods, and the MySQL and SQL Server versions, batch like `DeleteCompletedWorkflows` (section 2.3) | UNMEASURED | Read the four methods on three dialects. |
| What #4543 item 4 observed (section 8) | INFERRED | Ask the reporter, or reproduce: start a run and read at once. |
| The cost of per-definition retention (section 6.1) | DERIVED | Read the SQL of the twelve methods. |
| Whether `record_event`'s host-call input changes in S3 (section 9) | UNMEASURED | Read `host_functions.go`'s input struct and `ABI.md`'s entry; run `scripts/check-doc-consistency.sh` on the slice. |
| Whether the preview can report other tenants (section 6.4) | UNMEASURED | Read `retentionOfOtherTenants`'s store access and `engine/retention_preview.go`. |
| That no document or pull request names per-definition retention (rows 21 and 22) | READ, on 2026-12-03 | Re-run the `gh issue list --milestone 0.7.0` search of section 6.1. |
| The attested-actor document's answer on `actor` (row 8) | UNMEASURED | Re-check `git ls-tree origin/develop docs/design/` for `attested-actor.md`; align or record the disagreement. |
