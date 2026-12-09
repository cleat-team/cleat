# A durable, resumable change feed of published query state (cleat#4553)

**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.

Written 2026-11-30, code read on `develop` at `12b949a5`. #4552 (`state_version`) is in flight and was read as its issue text and claim comment stood on that date; re-read it before building.

**The labelling rule of this document.** Every claim is marked **READ** (a file and a function, never a line number), **INFERRED** (reasoned, not observed), or **MEASURED** (observed by a named test or command). A sentence about running behaviour is either backed by a measurement or says **not measured** and names the query or test that would measure it. At the original writing date, nothing in this document had been measured: no container, database or build was started to write it. Later measurements are explicitly labelled MEASURED. A number carries the command that re-derives it.

---

## 1. The short version

- **Producer.** Database triggers write an outbox table, `workflow_changes`, when a run is created, deleted, changes its published state, or changes status (except `ready`↔`running`). A trigger sees every `INSERT`, `UPDATE` and `DELETE` statement on the table whichever binary issued it (INFERRED); its limits are in §5. (§5)
- **Cursor.** The cursor is a position the database cannot hand out before its transaction is visible: PostgreSQL `xid8` below `pg_snapshot_xmin`, SQL Server `rowversion` below `MIN_ACTIVE_ROWVERSION()`, MySQL a counter row held to commit. It carries a database epoch. (§4)
- **What it guarantees** is narrower than the issue's "commit order": no committed row is skipped for a cursor of the current epoch, and per run the projection converges to the latest change. (§4)
- **Consumer key** is a per-run `change_seq`, not `(run_id, state_version)`, because `state_version` does not move on a status-only change. (§5)
- **Retention** deletes a prefix in cursor order and records a per-tenant low-water mark; a cursor below it, of another epoch, or above the database's high-water mark gets `410`. (§6)
- **Delivery.** Long-poll first; SSE only if a measurement says so. (§7)
- **Security.** Row-level security on every new table; sealed state is copied verbatim and opened with the helper `/query` uses. (§8)
- **One switch per database**, off at first. SQL Server first needs a preceding slice that rewrites four statements. (§5, §10)
- **Refused** on a sharded worker in v1. (§10)

## 2. What happens today (facts, with where they were read)

| fact | label, where |
|---|---|
| `#4552`'s `state_version` does not exist in the tree. `git grep -n state_version -- '*.go' '*.sql'` finds nothing | READ, tree on 2026-11-30 |
| the list filters by `def_name` in SQL | READ, `engine/workflow_list_query.go` `applyWorkflowFilters`; the handler reads `def_name` in `cmd/cleat-worker/server.go` |
| `/query` decrypts in the store: `handleGetQueryState` → `(*PostgresStore).ListQueryState` → `(*PostgresStore).decryptPayloadJSON`, which opens with `tenantForAAD(s.tenantID)` | READ, `engine/db.go`, `engine/encryption.go` |
| the AAD is the tenant only, not the run or the column, so a sealed blob copied verbatim into another table opens with the same call | READ, `decryptPayloadJSON`, `tenantForAAD` |
| the sealed form is a JSON **string** (base64); plaintext query state is a JSON **object** | READ, `(*tenantCipher).sealJSON` in `engine/encryption.go`, `looksSealed` in `engine/db.go` |
| sealing uses a random nonce, so sealing equal plaintext twice gives different bytes | READ, `engine/encryption.go` (`rand.Reader`) |
| only the PostgreSQL store seals `query_state`. SQL Server panics if encryption at rest is enabled, and MySQL "does not yet support encryption at rest" | READ, `engine/mssql_store.go`, `engine/mysql_store.go`; check with `git grep -n 'encryptJSONColumnForStorage(' -- engine \| grep -v _test` |
| PostgreSQL splits a run over `workflow_instances`, `workflow_leases` (`status`, `tenant_id`, `created_at`) and `workflow_payloads` (`query_state`, `def_name`, `tenant_id`). `def_name` is on the payload only | READ, `migrations/postgres/001_schema.sql` |
| MySQL and SQL Server keep a run, its status and `query_state` on one `workflow_instances` row | READ, `migrations/mysql/001_schema.sql`, `migrations/mssql/001_schema.sql` |
| PG publish takes the lease row `FOR SHARE`, then updates the payload | READ, `engine/store_publish_query_state.go` `PublishQueryState` |
| PG finalize is **two statements**: lease `status`, then payload `query_state`. 003 is the highest-numbered definition | READ, `migrations/postgres/003_procedures.sql` `finalize_workflow_status` (CLAUDE.md's comment-stripping script printed only that file on 2026-11-30) |
| MySQL and SQL Server finalize is one statement on `workflow_instances` | READ, `migrations/mysql/003_procedures.sql`, `migrations/mssql/003_procedures.sql` |
| a claim sets `status = 'running'`; finalize sets `ready` again | READ, `engine/store_lifecycle.go`, `engine/mysql_lifecycle.go`, `engine/mssql_lifecycle.go`; `git grep -n "SET status = 'running'" -- engine` |
| the status vocabulary is `ready`, `running`, `terminating`, `done`, `failed`, `dead_lettered`, `terminated`, `cancelled`; no CHECK enforces it | READ, `engine/status_vocabulary.go`, `engine/defer_phase.go` |
| status and `query_state` are written by many statements in many files | READ; census commands: `git grep -n -E "SET[[:space:]]+status[[:space:]]*=" -- 'engine/*.go' 'migrations/*.sql' \| grep -v _test`, and the same for `query_state[[:space:]]*=` |
| PG run deletion is one `DELETE FROM workflow_instances WHERE id = ANY($1)`; the lease and payload foreign keys are `ON DELETE CASCADE` | READ, `engine/db.go` batch helpers, `migrations/postgres/001_schema.sql` |
| MySQL and SQL Server delete `workflow_instances` directly | READ, `engine/mysql_ops.go`, `engine/mssql_schedules.go` `mssqlDeleteByWorkflowPrefix` |
| the two run-deleting retention flags default to 0 (off) | READ, `cmd/cleat-worker/config.go` |
| `admin.drop_tenant` is `SECURITY DEFINER`, takes the schema as a parameter, sets `cleat.tenant_id` before its deletes, and deletes from a fixed array of core tables plus a loop over `admin.plugin_tables`. **The live definition is the highest-numbered one, `migrations/postgres/005_workflow_libraries.sql`** (`CREATE OR REPLACE` at its `admin.drop_tenant`; 001 holds the original, and CLAUDE.md's comment-stripping script run over `CREATE OR REPLACE FUNCTION admin.drop_tenant` prints 001 and 005, 2026-11-30) | READ, both files; the table list is pinned by `cmd/cleatctl/the_preview_names_every_tenant_owned_table_test.go` against `internal/tenantdrop/tables.go` (`PostgresTables`), deriving its universe from `information_schema.columns` of a migrated database |
| SQL Server tenant drop deletes table by table under `SESSION_CONTEXT`; MySQL drops the tenant's database | READ, `cmd/cleatctl/droptenant_mssql.go`, `engine/mysql_store.go` `DropTenantDatabase` |
| the list cursor is base64 JSON with a hash of the query, refused across filters and tenants | READ, `cmd/cleat-worker/workflow_list_cursor.go` |
| the list refuses a response over a state-byte budget with `422` | READ, `cmd/cleat-worker/workflow_state_filter.go` `maxListedStateBytes`; `cmd/cleat-worker/server.go` `(*apiServer).writeWorkflows` |
| `GET /api/workflows/changes` today is read as a run id by the single-segment `GET` case | READ, `cmd/cleat-worker/server.go` `handleWorkflows` |
| `internal` definitions answer `404` through `refuseIfInternalDef` | READ, `cmd/cleat-worker/exposure_routes.go` |
| the audit plugin records the method and path only, skips infrastructure paths, and is installed only when healthy; `auth.WithAuditTarget` and `AuditTarget.Metadata` attach metadata, today on operator requests | READ, `plugins/auditlog/middleware.go` `(*Plugin).Middleware`, `cmd/cleat-worker/plugin_middleware.go` `wrapPluginMiddleware`, `auth/audit_target.go` |
| the API key travels in `Authorization` / `X-Cleat-API-Key`. That a browser `EventSource` cannot set a header is INFERRED (browser API) | READ, `auth/middleware.go` |
| there is no read-only tenant-key scope; scopes are operator scopes | READ, `auth/operator_scope.go` |
| LISTEN/NOTIFY exists on PostgreSQL only | READ, `engine/store_notify.go` |
| MySQL is single-tenant by design, with no row-level security | READ, `docs/explanation/security-model.md` |
| Azure SQL Database is the preferred Azure target and `READ_COMMITTED_SNAPSHOT` is set (so RCSI is the production configuration), and operators are told to enable it | READ, `docs/schema-partitioning-design.md` "Decision 5", `docs/reference/database-backends.md` section 8.5 ("SQL Server-Specific Tuning") |
| the SQL Server test containers run with RCSI off | READ, `docs/schema-partitioning-design.md` |
| version floors: PostgreSQL ≥ 16, MySQL ≥ 8.0, SQL Server ≥ 2022 | READ, `tiers.yaml` (`grep -n -E '(postgres\|mysql\|mssql): "' tiers.yaml`) |
| trigger precedents on all three dialects | READ, `admin.tenants_org_id_is_immutable` (PG `001_schema.sql`), `tenants_org_id_immutable` (MySQL `003_procedures.sql`), `admin.trg_tenants_org_id_immutable` (SQL Server `003_procedures.sql`) |
| migrations are forward-only (no down files) | READ, `ls migrations/postgres` |
| nothing in the tree uses `pg_current_xact_id`, `MIN_ACTIVE_ROWVERSION` or `CURRENT_TRANSACTION_ID`: `git grep -n -i -E 'pg_current_xact_id\|min_active_rowversion\|current_transaction_id' -- engine migrations cmd` | READ, 2026-11-30 |
| a sharded store hashes a run to a shard, so one tenant's runs can span shards | READ, `engine/sharded_store.go` `getShard`; `tiers.yaml` already excludes the sharded store from another feature (`grep -n -i shard tiers.yaml`) |

## 3. What the feed relies on from #4552, and changes none of

Quoted from #4552's claim comment (READ, the task's copy of the issue):

1. `state_version` is a per-run counter that increases at each publish.
2. It lives in `query_state_version BIGINT NOT NULL DEFAULT 0` and is bumped in the same statement as every write of `query_state`. The feed's triggers copy `NEW.query_state_version` into the feed row.
3. List items asked for with `include=state` carry `state_version`. The resync (§6) uses it to seed a consumer.
4. A tenant-wide cursor is left to #4553, which is this document.

**What the feed does not rely on:** the counter to decide *whether to emit*.
- The counter moves only on `query_state` writes. A status change with no state write does not move it.
- It may move on a write that changes nothing. Finalize writes the state unconditionally (READ, `migrations/postgres/003_procedures.sql` sets `query_state = p_query_state`), while other paths use `COALESCE(<arg>, query_state)` (READ, `engine/store_lifecycle.go` `writeErrorPayload`).

So `state_version` is carried in the row and is not its key (§5). **A question for #4552's author, not a change:** does a write that leaves the state equal bump the counter? The feed is correct either way. Until #4552 lands, `state_version` is NULL in the design's terms, and slices 1–2 wait for it (§10).

## 4. Decision 1: the cursor, and what order it gives

**The gap problem.** An auto-increment id or sequence value is assigned before its transaction commits. A consumer that has read past N can miss a row that commits later with a value below N (INFERRED, database semantics; not measured). A feed needs a position that a transaction cannot hold while invisible.

**What none of the options delivers is the issue's "commit order".** What the design guarantees instead:
- *no committed row is skipped for a cursor of the current epoch*;
- *per run, a consumer applying the rule in §5 converges to the latest change*.

| option | PostgreSQL | SQL Server | MySQL (single-tenant) | write cost (all INFERRED, not measured) |
|---|---|---|---|---|
| **(a) outbox + visibility bound (recommended)** | row stores `xid8 = pg_current_xact_id()` and `seq bigint GENERATED ALWAYS AS IDENTITY`; read rows with `xid < pg_snapshot_xmin(pg_current_snapshot())`, ordered `(xid, seq)` | `pos rowversion`; read rows with `pos < MIN_ACTIVE_ROWVERSION()` | no equivalent primitive, so a counter table (below) | one insert per emitting transaction; the counter serialises emitting transactions on MySQL |
| (b) one counter row on every dialect | commit order | commit order | commit order | serialises every emitting writer on every dialect |
| (c) `state_version` alone, or a view over `workflow_payloads` | cannot order across runs; shows only the latest state | same | same | none; **rejected** |
| (d) logical decoding / CDC | needs replication grants | needs CDC | no equivalent | **rejected** |

**PostgreSQL.** Use `xid8` from `pg_current_xact_id()` (PG ≥ 16, `tiers.yaml`), never `txid_current()` and never the 32-bit `xmin` column, which wraps (INFERRED, PG semantics). No row is skipped: every row below the bound belongs to a finished transaction, and a row that becomes visible later has an xid at or above the bound at the time of the read (INFERRED, PG snapshot semantics). The order is **xid-assignment order, not commit order**: an xid is taken at a transaction's first write, so a transaction that wrote something unrelated first can take a lower xid, wait on a run's lock and commit later. Two changes to one run can then come back newer-first. The consumer rule in §5 drops the older one. The bound is **cluster-wide**: any open transaction **that holds an xid** (it has written, or called `pg_current_xact_id()`) in any database on the server, or a prepared transaction, holds every feed back; a plain `BEGIN; SELECT …` does not (INFERRED, PG semantics). Mitigation: a feed-lag metric (age of the bound) and an operator note. Not measured: the stall (test 1 below).

**SQL Server.** `pos rowversion` is assigned when the outbox row is written, after the run-row write and after the head row is locked (§5), so per-run order follows the lock (INFERRED). **A coalesced row (§5) is updated, and updating a row gives its `rowversion` the update's value**, so its delivered position is its last update's, still after the head lock and still invisible until commit (INFERRED from `rowversion` semantics). Both the insert-time and update-time position are at or above `MIN_ACTIVE_ROWVERSION()` while the transaction is open, so the bound hides the row until it commits (INFERRED).

**SQL Server under read-committed snapshot isolation (RCSI), which is the production configuration (READ, §2).** Under RCSI a statement reads a snapshot taken when it starts (INFERRED, SQL Server documentation; not measured). If the page and the bound were one statement, a writer T in flight when the snapshot was taken could commit before `MIN_ACTIVE_ROWVERSION()` is evaluated: the bound would then be above T's position while T's row is missing from the snapshot, and the cursor would advance past a committed row. SQL Server does not document the order of the two (INFERRED). **The design therefore fixes the statement order:**
1. read the bound alone, `SELECT MIN_ACTIVE_ROWVERSION()`, in its own statement, outside any `SNAPSHOT`-isolation transaction;
2. then read the page with `pos > @cursor AND pos < @bound`, with that value as a parameter.

A row below a bound read earlier was committed before the page's snapshot was taken, so it is in the snapshot (INFERRED). An alternative is to read the page with `READCOMMITTEDLOCK`. The same rule holds for the `latest` cursor and for the `next` of a page that is not full. **PostgreSQL has no such race:** `pg_current_snapshot()` inside the reading statement is that statement's own snapshot (INFERRED), so the bound and the rows are consistent. Tests: the gap and boundary tests below run on SQL Server **with RCSI on and off** (`ALTER DATABASE … SET READ_COMMITTED_SNAPSHOT ON`), because the test containers run with it off (READ, §2). The width of the RCSI race window and whether a test would hit it are **not measured**; it is INFERRED to be narrow, so the order of the two statements is asserted by a test that reads the statements the store issues rather than by a race test. A measurement of the race: not measured; it would need a writer committing in a loop against a reader polling, counting skipped positions.

**MySQL.** A counter table of its own, `change_feed_counter` (§10 says why it is not the switch row), bumped by `UPDATE change_feed_counter SET pos = pos + 1` in the trigger and held to commit. Total order equals commit order and no bound is needed: no transaction can take a position until the holder of the previous one commits (INFERRED, InnoDB row locking). It serialises every *emitting* transaction in the database. Claims do not emit (§5), so claims are not serialised (INFERRED; not measured, §9). MySQL has no cheap transaction identity: `information_schema.innodb_trx` filtered on `trx_mysql_thread_id = CONNECTION_ID()` identifies one, but it reads a system view inside a trigger on every write, so the design does not coalesce on MySQL (INFERRED; the cost is not measured).

**The `latest` cursor and the boundary.** A strict `>` on the reader must not skip the row at the bound.
- PG: `after=latest` yields `(B, 0)` with `B = pg_snapshot_xmin(pg_current_snapshot())`. Since `seq ≥ 1`, a row `(B, seq)` that commits later satisfies `(xid, seq) > (B, 0)` and is delivered (INFERRED, PG snapshot semantics; not measured).
- SQL Server: `latest` yields `B − 1` with `B` the bound read first (above), as `bigint`; reads use `pos > @cursor AND pos < @bound`, so a row at `B` is delivered.
- MySQL: `latest` is the committed `pos` from a consistent read of `change_feed_counter`; any later row is above it (INFERRED, InnoDB locking; not measured).
- A page that is not full sets `next` to the same value `latest` would give, never past the bound (INFERRED, the argument above).

**Epoch: restore and failover.** All positions are positions in one database's history.
- **INFERRED:** a restore from backup, a dump into a new server, or an asynchronous failover that loses commits rewinds the history. New rows take positions a consumer has already passed and are skipped silently.
- **Decision:** the cursor carries an epoch, a hash of a feed-owned UUID in `change_feed_meta` and a dialect identity read when the feed answers:
  - PG: `system_identifier` (`pg_control_system()`) and the timeline (`pg_control_checkpoint()`). A point-in-time restore ends on a new timeline and a new cluster has a new identifier (INFERRED);
  - SQL Server: `recovery_fork_guid` from `sys.database_recovery_status` (INFERRED);
  - MySQL: `@@server_uuid` (INFERRED).
- **The cost of the timeline:** every PG promotion changes it, so a planned, lossless failover also sends every consumer through a full resync (INFERRED). Option: drop the timeline, so failovers are cheap and a point-in-time restore on the same cluster goes undetected. Recommended: keep it. A Question.
- **A cheap second detector that needs no privilege:** a cursor above the database's current high-water mark answers `410`. **The test is strict `>` on every dialect**: PG, cursor xid `> pg_snapshot_xmax(pg_current_snapshot())`; SQL Server, cursor `> @@DBTS`; MySQL, cursor `> ` the counter. Strictness is required: `latest` and a non-full page give `(B, 0)` with `B = pg_snapshot_xmin`, and on an idle database `xmin = xmax` (the next xid to be assigned; INFERRED, PG snapshot semantics), because the feed's own read transaction is read-only and takes no xid. A `≥` would answer `410` to a cursor the feed itself just issued, and the consumer would loop on resync. A cursor the feed issues is always `≤ xmax`, and `xmax` does not decrease (INFERRED). The detector catches a rollback only while the consumer is still ahead of the rewound history (INFERRED). **Known-positive test:** on an idle database, `after=latest` then an immediate second poll returns `200` with an empty page, not `410`.
- **Not detected** (stated): an asynchronous failover with lost commits on SQL Server or MySQL; a restore onto the same server for MySQL; **a crash-consistent volume-snapshot rollback on PG**, which keeps `system_identifier`, the timeline and `change_feed_meta`'s UUID, once new writes have passed the cursor (INFERRED).
- **If a probe is refused** (`pg_control_*` and `sys.database_recovery_status` may need privileges the application role lacks; not established): the epoch is the feed-owned UUID alone, automatic detection is off apart from the high-water check, and the restore runbook must run `cleatctl change-feed reset-epoch`, which regenerates the UUID.
- **Changing the epoch resets the position-bearing state.** A dump restored into a new PG cluster carries `workflow_change_marks.low_water`, the outbox's `xid` values and the heads' `last_xact`, all from the *old* cluster's xid space, and the new cluster's xids start far lower (INFERRED). Without a reset, a fresh `after=latest` cursor `(B_new, 0)` sits below the restored `low_water`, every poll answers `410`, and so does every resync, until the new cluster's xids pass the old mark. The restored outbox rows would sit above the visibility bound, invisible, and the sweeper (which deletes only below the bound) would never reach them. A head's `last_xact` could later equal a new transaction's xid, and the coalescing branch (§5) would then update an old outbox row instead of inserting, losing the change. SQL Server export/import regenerates `rowversion` and raises the same question for its marks (INFERRED). **So any epoch change, whether detected or through `reset-epoch`, in one transaction clears `workflow_change_marks`, truncates `workflow_changes`, and clears the heads' `last_xact`**; `change_seq` in the heads is kept, which is harmless because resync replaces the consumer's projection (§6). **Test:** dump a PG database with feed rows, restore into a new cluster, assert that a resync succeeds and the next poll is `200`.
- **MEASURED:** PostgreSQL 16 dump/restore into a new cluster by `TestADumpRestoredIntoANewClusterExpiresEveryCursorUntilTheEpochIsReset` (old and fresh cursors refused with a restored mark above the bound, three restored rows untouched by a sweep, reset clears the feed and new writes delivered) and `TestAResyncedConsumerOfARestoredClusterIsMovedBackByTheRestoredRows` (isolated epoch refusal; without a mark, advancing the bound delivered restored rows and temporarily regressed a resynced projection). `TestARestoreIntoASecondDatabaseOfTheSameClusterIsNotDetectedByTheProbe` also measured an unchanged identity and acceptance of a cursor above the mark until reset. **UNMEASURED:** base-backup/point-in-time restore on a new timeline, and SQL Server and MySQL probes under the application role.

**Tests for this decision.**
1. **The stall test:** session A opens a transaction and **takes an xid explicitly** (`SELECT pg_current_xact_id()`; without one nothing stalls and the test would fail as if the feed were wrong), B emits; B's row is not returned while A is open and is returned once A ends. Also with A in another database of the same PG server.
2. **The known-positive gap test:** a row with the lower position commits last, and the consumer still receives it.
3. **The boundary case:** take `after=latest` while a transaction T that has emitted is open (on PG T's xid is the bound); T commits; the next read from that cursor returns T's row. On SQL Server, with T's `rowversion` equal to `MIN_ACTIVE_ROWVERSION()`, with RCSI on and off.
4. **The per-run inversion test on PG:** T1 writes something unrelated (a lower xid), then blocks on run R's lock held by T2; T2 commits change n; T1 commits n+1. Assert the feed returns n+1 before n and a consumer applying §5's rule ends at n+1. On SQL Server and MySQL assert n then n+1.
5. The idle-database test and the epoch-reset test above.

## 5. Decision 2: what the feed row is, and what produces one

**Row.** Table `workflow_changes`: `tenant_id`, `def_name`, `run_id`; `change_seq` (per run); `state_version` (#4552's); `status`; `run_created_at` (the issue's `created_at`) and `changed_at`; the position (PG `xid xid8, seq bigint identity`; SQL Server `pos rowversion`; MySQL `pos bigint`); `kind` (`created` | `changed` | `deleted`); `state` (a copy). The issue's `created_at` is ambiguous between the run's and the change's, so both are carried (a Question).

**An outbox of its own, not a view over the existing rows:** a view cannot give an ordered cursor or a history of versions, only the latest state (INFERRED).

**No foreign key to the run.** The core run tables cascade from `workflow_instances`, but `event_history` has no foreign key back to it: `admin.drop_tenant`'s own comment says it was dropped deliberately, which is why that function deletes `event_history` first (READ, `migrations/postgres/001_schema.sql`, `admin.drop_tenant`); `workflow_memory_samples` and `workflow_memory_stats` cascade from nothing either. So `event_history` is the existing precedent for a table that outlives its run, and this one deliberately does not cascade. A feed row outlives its run, which is the point of copying the state, and a deleted run must leave a tombstone rather than disappear from the feed.

**Producer: options.**

| option | what it is | cost / risk |
|---|---|---|
| **(a) triggers (recommended)** | a trigger on the run tables | sees every row `INSERT`/`UPDATE`/`DELETE` whichever file issued it (INFERRED): the writers are a census across many files (§2 commands), and an explicit-insert design would miss admin force-complete and force-fail (`engine/store_admin.go`), parent-close terminate and retention deletes. An old binary writing to a migrated database still emits (INFERRED). **Limits (INFERRED, PG and MySQL semantics):** a PG row trigger does not fire on `TRUNCATE` or under `session_replication_role = replica`, and on MySQL a cascaded foreign-key action does not fire triggers. `git grep -n -i -E 'truncate|session_replication_role' -- engine cmd migrations | grep -v _test` is the command that finds a writer outside the trigger's reach on the run tables; it was not run for this document. Cost: logic hidden from Go readers; per-invocation overhead (not measured) |
| (b) an explicit insert in every writing statement | visible in Go | a missed writer **drops changes silently**; the guard is the census CLAUDE.md warns rots. Rejected, except as SQL Server option (ii) below |
| (c) query-state publishes only | no status changes | the status can be stale, which keeps the ghost rows the issue exists to remove. Rejected |

**Where the triggers go.**

| dialect | create | state / status change | delete |
|---|---|---|---|
| PG | `AFTER INSERT ON workflow_payloads` (inserted last on create, READ `engine/store_lifecycle.go`; reads status and `created_at` from the lease) | `AFTER UPDATE OF status ON workflow_leases` (reads `def_name` and state from the payload) and `AFTER UPDATE OF query_state ON workflow_payloads` (reads status from the lease) | **`AFTER DELETE ON workflow_payloads`**: `OLD` carries `id`, `tenant_id` and `def_name`, and a tombstone needs no status, so it does not depend on the order PG fires the two cascades (INFERRED, PG semantics; the retention-delete test settles it). Not on `workflow_leases`, which has no `def_name` |
| MySQL | row trigger on `workflow_instances` | `AFTER UPDATE` row trigger | `AFTER DELETE` row trigger |
| SQL Server | statement trigger `AFTER INSERT` | statement trigger `AFTER UPDATE` over `inserted`/`deleted`, **only after slice 0** | statement trigger `AFTER DELETE` |

**Trigger bodies must name their tables with a schema.** `admin.drop_tenant` is `SECURITY DEFINER` and its `search_path` is `pg_catalog` (READ, `migrations/postgres/005_workflow_libraries.sql`, `admin.drop_tenant`; the same in 001). The new `AFTER DELETE ON workflow_payloads` trigger fires inside that function when it deletes runs. A trigger function that names `workflow_changes` or `workflow_change_heads` without a schema resolves them against `pg_catalog` and raises, and the tenant drop fails (INFERRED). The table names cannot be fixed in the migration, because the schema is the deployment's `--schema` (READ, `drop_tenant`'s `p_schema` comment). **The PG trigger functions build their statements from `TG_TABLE_SCHEMA`** (the schema of the table the trigger fired on), using `format('… %I.workflow_changes …', TG_TABLE_SCHEMA)` and `EXECUTE`, or set `search_path` on the function from it (INFERRED; the tenant-drop test in slice 1 settles it).

**Tenant drop is a producer path.**
- **Decision: the drop lets the tombstones emit, and deletes the three feed tables after `workflow_instances`, so every row the drop's own delete emitted goes with it.** No suppression flag exists or is proposed: a session setting the trigger checks would be one more thing for a writer to get wrong (INFERRED). `admin.drop_tenant` sets `cleat.tenant_id` before its deletes (READ, 005), which is what lets the trigger's row-level-security-checked `INSERT` into `workflow_changes` pass `WITH CHECK` during a drop (INFERRED); §8 states the argument for a writer's session tenant, and this is the same argument for the drop's. Cost: rows written only to be deleted (not measured). Alternative, not recommended: a suppression flag.
- **Every dialect:** `workflow_changes` has no foreign key, so nothing cascades it. A dropped tenant's feed rows, including **plaintext state copies** on any unsealed deployment, would survive the drop (INFERRED: no foreign key, so nothing cascades). The drop must delete `workflow_changes`, `workflow_change_heads` and `workflow_change_marks` for the tenant **after** `workflow_instances`, so a tombstone the drop's own delete emitted is deleted as well.
- **PG:** slice 1's migration is a new `CREATE OR REPLACE FUNCTION admin.drop_tenant` that **starts from 005's body** (not 001's), so the `admin.plugin_tables` deletion loop is kept, and adds the three tables to its array after `workflow_instances`. It also adds them to `internal/tenantdrop.PostgresTables`, which `cmd/cleatctl`'s `TestThePreviewNamesEveryTenantOwnedTable` pins (READ). **Two existing tests will go red until their lists gain the tables, and that is expected:** that one, and `engine`'s `TestEveryTenantOwnedTableIsEmptiedByDropTenant` (`engine/a_dropped_tenants_rows_all_go_with_it_test.go`), which needs a seed row for every member of its universe. The slice-1 test also asserts a tenant-scoped `admin.plugin_tables` row is gone after the drop.
- **SQL Server:** `cmd/cleatctl/droptenant_mssql.go` deletes table by table under `SESSION_CONTEXT`, so the order matters there too: the feed tables go after `workflow_instances` (READ for the structure, INFERRED for the order's effect).
- **MySQL** drops the tenant's database (READ, `DropTenantDatabase`) and is unaffected.
- **Slice-1 test:** drop a tenant that has runs and feed rows; assert the drop succeeds and leaves zero rows in all three feed tables for that tenant.

**SQL Server and Msg 334.** A recorded measurement (READ, `engine/testutil/mssql_row_disappearance.go`, comment on `mssqlAuditedTables`, measured 2026-09-16): a trigger refuses, per DML type, a statement of that type that has `OUTPUT` without `INTO` (Msg 334): an `AFTER UPDATE` trigger refuses `UPDATE … OUTPUT`, and an `AFTER DELETE` trigger refuses `DELETE … OUTPUT` (the `blob_content` case in that record). The design installs `AFTER INSERT`, `AFTER UPDATE` and `AFTER DELETE` triggers on `workflow_instances`, so the guard below covers `OUTPUT` on all three DML types. The un-`INTO`'d `OUTPUT` statements on `workflow_instances` are both claims in `engine/mssql_lifecycle.go` and both defer-phase statements in `engine/mssql_defer_phase.go` (READ; re-derive with `git grep -n -i -E 'output[[:space:]]+(inserted|deleted)' -- '*.go' '*.sql' | grep -v _test`, repo-wide on purpose; a command, not a count). Installing the trigger as-is would stop SQL Server workers claiming work (INFERRED from the recorded measurement; not measured on these statements). Options:
- **(i) recommended:** a preceding slice (slice 0) rewrites each to `OUTPUT … INTO @t` followed by `SELECT … FROM @t`, and adds a guard. **This brings back a census**, of `OUTPUT` sites rather than of writers. It is accepted because its failure direction is the opposite one: a missed site fails **loudly** with Msg 334 the first time it runs (READ, the recorded measurement), where a missed explicit insert drops a change silently. The guard covers sites no test executes: a test using the AST string-literal extraction `engine/mssql_tenant_predicate_test.go` already uses, failing on any `OUTPUT INSERTED|DELETED` without `INTO` in a statement against a triggered table. It is mutated (§10) by reverting one rewrite. Cost: a table variable on the hottest SQL Server statement (not measured; slice 0 measures claim throughput before and after the rewrite alone).
- (ii) explicit inserts on SQL Server only: no rewrite, but the silent-miss census on one dialect and two producer designs to keep equivalent.
- (iii) no feed on SQL Server in v1: zero risk to the claim path; SQL Server answers a clear refusal and `tiers.yaml` says so.

**SQL Server trigger bodies return no result set.** The claim and defer-phase callers read their statement's `OUTPUT` through `tx.QueryContext` / `QueryRowContext` (READ, `engine/mssql_lifecycle.go`). A trigger that issues a bare `SELECT` sends an extra result set that can break those callers (INFERRED). Trigger bodies use only `INSERT … SELECT`, `UPDATE`, `SET` and assignment from `inserted`/`deleted`. The slice-1 test "the claim path, both defer-phase statements and every other `workflow_instances` update still work with the triggers installed" covers it.

**SQL Server grants.** The same file records, measured 2026-09-16, that "a DML trigger runs in the caller's security context and ownership chaining did not cover it": a delete through a non-owner pool failed with a permission error naming no audit object (READ, `InstallMSSQLRowDisappearanceAudit`). So the per-tenant role needs explicit `INSERT` and `UPDATE` on `workflow_changes` and `workflow_change_heads`, and the right to take `sp_getapplock` (INFERRED from that record). **Slice 1's SQL Server producer tests run through a per-tenant pool, not `sa`.**

**Which status changes emit (the claim-churn decision).** A claim sets `running` and every segment's finalize sets `ready` (READ, §2), so emitting every status change writes at least two feed rows per segment, adds trigger work to a write that happens at least twice per segment (READ, above; that it is the busiest write is INFERRED and not measured) and fills the feed with scheduler states.

| option | what it does |
|---|---|
| (a) every status change | complete, but trigger work on every claim, and on MySQL every claim takes the counter |
| **(b) all except a change whose old and new values are both in {`ready`, `running`} (recommended)** | entering or leaving `terminating` or any settled status emits, so an admin replay of a failed run (`reReplayableStatuses`, READ `engine/store_admin.go`) is seen. State changes, creation and deletion always emit. A consumer treats `ready` and `running` as one "active" value: a row's `status` is the run's status at its last *emitted* change (INFERRED from the rule) |
| (c) settled statuses plus state changes only | drops `terminating` and replay, so a projection can show a replayed run as failed |

Under (b) the claim **never reaches the switch lock, the counter or the head row**. On PG the trigger's `WHEN` clause excludes it before the function is called, and `AFTER UPDATE OF status` does not fire at all for a statement whose `SET` list lacks `status`, which covers both PG heartbeat statements (READ, `engine/db.go`, set only `heartbeat_at`; INFERRED for the trigger rule). On MySQL and SQL Server the trigger is invoked and returns after the transition test, its first step (INFERRED). The remaining claim cost there is the invocation, and on SQL Server the `inserted`/`deleted` materialisation; heartbeats on `workflow_instances` pay the same. Not measured (§9).

**One row per run per transaction (the finalize finding).** On PG, finalize writes the lease status, then the payload state (READ, §2), so two triggers fire, and the first would copy the payload's still-old state and emit `(done, old state)`, a combination never committed.
- **(a) recommended: coalesce.** The head row records the transaction that last emitted for the run (PG `pg_current_xact_id()`, SQL Server `CURRENT_TRANSACTION_ID()`, available on the ≥ 2022 floor; INFERRED. Assumption, stated: the id is not shown to be unique across a server restart, and a head row can outlive one, so a reused id would coalesce a new change into a committed row. Slice 1 therefore also compares the head's stored `changed_at` with the transaction's start time, or uses a non-repeating token; not measured). A trigger that finds its own transaction there **updates** the outbox row it already inserted (found by the head's `change_seq`, which the outbox row also carries), with the current status and state re-read from both sibling rows, instead of inserting. The row is invisible until commit, so a reader sees only the final combination (INFERRED). Finalize yields one row, `(done, new state)`. **The position of that row is the same on PG** (the `xid` is the transaction's and `seq` is not touched); **on SQL Server it is the update's `rowversion`** (above). It is harmless there: the value is still in flight and still at or above `MIN_ACTIVE_ROWVERSION()`.
- (b) a deferred constraint trigger that emits at commit: PG only, and it still queues one event per row write, so it needs the same de-duplication.
- (c) accept transient combinations and document them.
- **MySQL does not coalesce** (no cheap transaction identity, above). Its finalize and publish are each one statement (READ, §2), so each emits once. Whether any MySQL path writes one run's status and state in separate statements of one transaction is not established. The command: the two census commands of §2 restricted to `engine/mysql_*.go`. Such a path could return an intermediate combination that the next row supersedes.

**Per-run key `change_seq`.** A head table `workflow_change_heads(tenant_id, run_id PRIMARY KEY, change_seq, last_status, last_state_hmac, last_xact)`, upserted by the trigger (PG `INSERT … ON CONFLICT DO UPDATE`, SQL Server `UPDATE` then `INSERT`, MySQL `ON DUPLICATE KEY`). Its exclusive lock is held to commit, so `change_seq` follows the per-run lock order (INFERRED).

**Deadlock argument (INFERRED, to be tested).**
- **MySQL's counter is outside that argument, and it creates a cycle.** The counter is one global row taken exclusively by a trigger part-way through a transaction. `finalize_workflow_status` on MySQL updates the child's `status` (the trigger takes the counter), then runs `UPDATE workflow_instances SET next_wake_at = NOW(6)` on the **parent** row (READ, `migrations/mysql/003_procedures.sql`). A parent's own publish or finalize holds the parent row and waits on the counter. Child holds the counter and waits on the parent; parent holds the parent and waits on the counter; InnoDB rolls one back (INFERRED). No run-row lock order removes this, since the counter is global. **Decision:** the MySQL counter path must be retried like the other MySQL lock failures: the engine already classifies and retries 1213 and 1205 on its MySQL paths (READ, `isDeadlockError` and `isLockWaitTimeout` callers in `engine/mysql_lifecycle.go` and `engine/mysql_ops.go`), `finalizeWorkflowSegmentRetrying` (`engine/mysql_lifecycle.go`) already retries the whole finalize on 1213/1205 (READ), so slice 1 verifies that retry is reached for finalize; whether the publish path uses it is not established, and slice 1 must wire it **and prove it is reached** (CLAUDE.md §5: a classifier with no caller reads as done). **Test:** concurrent child finalize and parent publish over many rounds on MySQL, asserting both commit (after retry) and `pos` is gapless. This is a further reason MySQL stays tier 2 (§11 Q7).
- Publish takes the lease `FOR SHARE` then the payload (READ, `PublishQueryState`). Finalize takes the lease, then the head (lease trigger), then the payload (READ for the two statements, INFERRED for the trigger's place). The invariant claimed is **"the head row is taken after the lease row on every path that runs on a live run"**. It is READ for publish and finalize only; for every other status and state writer it is INFERRED, and the §2 census commands check it.
- The delete path takes the head after the payload row, possibly before the lease row. It is safe only because retention deletes settled runs, which no fenced writer can still update (INFERRED). The concurrency test includes a retention delete.
- The counter is **not** on the lease row because two publishers both hold the lease `FOR SHARE` and each would need to upgrade it, which deadlocks (INFERRED).

**Emit only on a real change**, independent of #4552's counter. One mechanism, branching on **the stored value's own shape**, not on store configuration (a migration-created trigger cannot see the latter):
- status: the transition rule above, with `IS DISTINCT FROM`;
- state **stored as a JSON object** (plaintext: every MySQL and SQL Server deployment and an unsealed PG one, READ §2): emit iff `OLD.query_state IS DISTINCT FROM NEW.query_state`. PG `jsonb` equality is semantic, MySQL `JSON` likewise; SQL Server compares `nvarchar` text, and `marshalQueryState` marshals a Go map, whose keys `encoding/json` sorts (all INFERRED);
- state **stored as a JSON string** (sealed; PG only, READ §2): the bytes differ on every seal, so compare through a digest. The store writes `query_state_digest` with every sealed write as `<binding>:<hmac>`: `hmac` is a keyed HMAC of the canonical plaintext under a per-tenant derived key, and `binding` is `sha256` of the exact base64 text written. The trigger computes `sha256` of `NEW.query_state #>> '{}'` and **suppresses the row only if the binding matches and the hmac equals the head's `last_state_hmac`**. Any other case emits: a writer that never wrote the digest, one that wrote a stale digest (bound to the previous ciphertext), and a switch between sealed and plaintext;
- so **a writer that forgets the digest costs a redundant row, never a lost change** (INFERRED from the rule above: every non-matching case emits). This is why the census of `query_state` writers is not a correctness census here;
- the digest is **PG-only on purpose** (only PG seals). It reveals equality between two states of one tenant to someone holding the database (INFERRED), and costs one HMAC and one SHA-256 per sealed write. Rejected alternative: accept a redundant row per segment on sealed tenants; §9 measures that rate.

**Sealed copy.** The trigger copies the ciphertext **verbatim**: no re-seal, and it opens with the same tenant AAD (READ, §2).

**Rotating the per-tenant HMAC key** changes `hmac`, so the first sealed write after a rotation differs from the head's stored `last_state_hmac` and emits one redundant row per run; the head then holds the new value and suppression resumes (INFERRED; harmless, since a redundant row is the stated failure direction).

**Key rotation does not reach the copy unless slice 1 makes it.** `cleatctl reseal-payloads` enumerates its tables explicitly, and `resealpayloads_sensitive_tables.go` exists because "a row already written to one of the six tables under a retired key is not touched by it" (READ). `workflow_changes` would be a seventh sealed table outside that list, so a rotation meant to retire a key could not complete, and once the old key is gone those rows fail to open (INFERRED). With §8's "error, never a skip", every poll whose page holds such a row would fail and the consumer would be stuck at that cursor until retention deleted it (INFERRED). **Decision: slice 1 adds `workflow_changes.state` (sealed rows only) to the reseal sweep, with its own primary key `(xid, seq)` handling, and a test in the shape of `cmd/cleatctl/reseal_sensitive_tables_test.go` that rotates a key and then reads the feed.** Also a Question for operators: until then, the documented rotation steps must say that the feed is not resealed and that retention (or `reset-epoch`) must clear it before a key is retired.

**Consumer rule** (it replaces the issue's `(run_id, state_version)` rule, which cannot see status-only changes). Per run, keep `(change_seq, state_version)`:
- **a `deleted` row removes the run unconditionally**, whatever its `state_version`: a deletion has no state, so the version guard is meaningless for it, and `state_version` may be NULL (until #4552 lands) or older, which would suppress the tombstone and leave the ghost row the feature exists to remove. The delete trigger copies the payload's last `query_state_version` into the tombstone when present (INFERRED; it is carried for information only);
- any other row is applied iff its `change_seq` is greater than the stored one **and** its `state_version` is greater than or equal to the stored one (a run seeded from the list has `change_seq = 0`);
- this absorbs duplicates, at-least-once redelivery and the PG inversion (§4) for live runs. It refines the issue's semantics, not #4552's.
- **A deleted run must not come back (INFERRED).** Removing the run also removes its stored `change_seq`, so a change that arrives *after* its tombstone has nothing to compare with. On PG the inversion can deliver the tombstone (lower xid) before an older change (higher xid): a retention batch delete takes its xid at its first row, blocks on run R's lock held by a writer, and that writer commits change k after. An admin re-replay of a failed run (`reReplayableStatuses`, READ `engine/store_admin.go`) is not a fenced writer and moves a settled run back to `ready`, so this race is reachable. **Rule: the consumer keeps a tombstone record `(run_id → change_seq of the tombstone)` and drops any later-delivered row of that run, other than a `created` row, with a lower `change_seq`. A `created` row is applied unconditionally and clears the record; a resync clears all of them.** Whether a caller can choose a run id is not established (a generated child id carries a random suffix, READ `engine/sharded_store.go`). If one can, a re-creation after the sweeper removed the head restarts `change_seq` at 1, and without the `created` exemption its rows would sit below the old record and be dropped with no `410` (INFERRED). On PG an inverted older change cannot be a `created` row, because a delete cannot block on a run whose insert has not committed (INFERRED). **Storage cost, stated:** the consumer holds one `(run_id, change_seq)` entry per deleted run until a created row or a resync clears it, so it grows with the number of deleted runs; a consumer that keeps it only in memory loses it on restart and reopens the race, so a consumer that must be exact persists it (INFERRED). **Test:** deliver the tombstone then an older change and assert the run stays removed; deliver the tombstone, then a swept-head re-creation (`created` at `change_seq` 1) and assert it appears.
- **Test:** a consumer seeded at `state_version = N` receives a tombstone carrying NULL, and separately one carrying N, and removes the run in both cases.

## 6. Decision 3: retention, the `410` and the resync

**Where retention is set.** Options: a worker flag, per definition, or per tenant. **Recommended: a database setting in `change_feed_meta`**, one value per database so workers cannot disagree, set through `cleatctl`, time-based. The default is a Question. Existing run retention is per store tenant (READ, `tenant_id = @tenant` in `mssqlDeleteByWorkflowPrefix`), so the sweeper is per tenant as well.

**The sweeper deletes a prefix in cursor order, chosen by time.** Per tenant:
- P = the highest position among the tenant's rows with `changed_at < cutoff` **and** position below the visibility bound (read first on SQL Server, §4);
- delete every row of the tenant with position ≤ P, including newer-by-time rows below P;
- in the same transaction, set the tenant's `low_water = P` in `workflow_change_marks(tenant_id, low_water)`.

No future row can land at or below P, because P is below the bound (INFERRED from §4's visibility argument). "The minimum retained position" is the wrong mark: on PG `now()` is the transaction start while the xid is taken at first write, so time order and xid order disagree (INFERRED), and a cursor between a deleted row and a kept row would skip silently.

**Heads.** PostgreSQL's and MySQL's sweepers are built, and so is SQL Server's (`engine/mssql_change_feed_sweep.go`, READ at `3c92894a`, not run), and what follows in this paragraph describes PostgreSQL's (READ at `c8906fc9`, not run: `sweepChangeFeed` on `PostgresStore`, `engine/store_change_feed_sweep.go`, and on `MySQLStore`, `engine/mysql_change_feed_sweep.go`; PostgreSQL's account below was READ at `307cec13`, after this document's `12b949a5`, `engine/store_change_feed_sweep.go`, `sweepChangeFeed` on `PostgresStore`; `migrations/mysql` now has the change-feed counter, switch, tables and row triggers, with MySQL's read method, sweeper and retention setter since built and the feed off there by default (READ at `c8906fc9`); and `migrations/mssql` now has the change-feed tables and the switch, with the feed off (this change, READ at `4a5d937b`); SQL Server's trigger (031), read method, sweeper and retention setter (032) are built, and the feed ships off there). A head has no `deleted` column (READ, `migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`, `CREATE TABLE workflow_change_heads`), so no column marks a head as a tombstone; the sweeper's code calls a head whose run is gone a tombstone head, and its last step deletes a head when its run no longer exists (no `workflow_payloads` row) **and** its `changed_at` is older than the cutoff (READ, `engine/store_change_feed_sweep.go`, the last step of `sweepChangeFeed`). The head of a live run is never swept, because deleting it would restart that run's `change_seq` (READ, the comment on that last step; the live-head-kept half is asserted by `TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest`, `engine/the_change_feed_sweep_is_tenant_isolated_test.go`, which ages a live run's head and two heads whose run does not exist and asserts that only the old head without a run is deleted; not run for this edit). A delete of a run's payload fires `change_feed_deleted`, whose `change_feed_capture()` leaves the head's `changed_at` at `now()`, so `changed_at < cutoff` keeps the head for at least one retention period after the delete, and that trigger's `INSERT … ON CONFLICT DO NOTHING` / `SELECT … FOR UPDATE` pair cannot find its head already deleted (READ, `migrations/postgres/016_the_change_feed_is_written_by_triggers.sql`, `change_feed_capture`, and the comment on the sweep's last step). A head exists only while the feed is on, because `admin.change_feed_enable` and `admin.change_feed_disable` truncate `workflow_change_heads` and the trigger writes none while the feed is off (READ, `migrations/postgres/015_the_change_feed_switch_refuses_a_missing_meta_row.sql`, and 016, `change_feed_capture`).

**"Too old"** is: position below `low_water`, or a different epoch, or a cursor above the high-water mark (§4, strict `>`). All answer `410 {"detail":"change_feed_cursor_expired", …}` with the resync path in the body.

**Known-positive for the `410` test:** seed the interleaving (a row with a later time and a lower xid, and a row with an earlier time and a higher xid) and a cursor between them.

**Resync.**
1. `GET /api/workflows/changes?def_name=…&after=latest` gives cursor C (§4's per-dialect definition), taken **first**.
2. Page `GET /api/workflows?def_name=…&include=state` (#4552 item 3 gives `state_version`). Build a **fresh** projection, or mark-and-sweep (mark every run, unmark each listed run, delete the marked). This is what removes ghost rows; a merge does not.
3. Seed each run with `(change_seq = 0, state_version)`.
4. Consume from C.

After an epoch change, old `change_seq` values are meaningless, so resync **replaces** the projection rather than merging.

**It converges; it is not monotone.** Rows after C that predate the list read can be applied to a run seeded from that read and briefly move its status backwards (a status-only row carries an equal `state_version`, so the rule applies it). Because C is taken first, every later change is also delivered, and the projection reaches the latest state (INFERRED). A reader should not expect monotone projections.

**Interaction with run retention.** With no foreign key, a purge emits a `deleted` row carrying `def_name` (§5). A feed whose retention is shorter than a consumer's downtime gets `410`, never a silent ghost (INFERRED from the `low_water` rule above; not measured, the sweeper tests settle it).

## 7. Decision 4: delivery

| | (a) long-poll first (recommended) | (b) SSE |
|---|---|---|
| idle cost per consumer (long-poll: MEASURED on PostgreSQL, below the table; SSE: INFERRED) | a request in flight; polling cost below, MEASURED 2026-12-03 (the paragraphs under this table) | one open connection; the same polling cost server-side (INFERRED) |
| proxies | plain HTTP; INFERRED to pass proxies that handle ordinary requests; not measured | buffering and idle-timeout problems (INFERRED) |
| resume | `after=<cursor>` | `Last-Event-ID`, the same cursor |
| auth | the same headers as every route (READ, `auth/middleware.go`) | `EventSource` cannot set them (INFERRED), so a browser client needs a query-string credential, which leaks into logs, or a server-side client |
| fan-out across replicas (INFERRED, not measured) | each request is independent | each connection pinned to a replica |

The measurement that decides whether SSE is worth a slice: the events per second per consumer at which long-poll's re-request overhead exceeds a stated share of worker CPU. **MEASURED on PostgreSQL, 2026-12-03, on one machine** (10 cores, machine load average 12–22, one process), in the slice-4 pull request, cleat#4768. [The operations page](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost) carries the full table and its conditions. **The harness that produced the figures is not in the tree** (READ, cleat#4768's body: it is behind a `measure` build tag and was pasted into that body rather than committed), so the figures are re-derived by restoring it from there. On a checkout a `-run` pattern for it selects nothing, and `go test` still exits 0. One consumer re-requesting as soon as it is answered, against a writer, with a writer-only CPU baseline subtracted, read 1.43 % of one core at 1 event/s, 3.03 % at 10/s and 11.98 % at 100/s. The share chosen is **10 % of one core**: on this 10-core machine, 1 % of the worker's whole CPU capacity. It is a choice, and it is crossed at about **80 events/s per consumer** by linear interpolation. Against 10 % of the whole machine (one core of the ten), the same interpolation puts the crossing near 800 events/s, which was not probed. The consumer client runs in the same process as the worker, so these figures are an upper bound on the worker's serving cost. The MySQL poll is a different statement, and its cost is not measured (READ, `docs/reference/change-feed.md`). SQL Server's poll is the two-statement form this section describes, so the PostgreSQL figures do not carry over to it either (INFERRED), and its cost is not measured. Measuring either needs a port of cleat#4768's harness, whose setup, enable call and connection count are PostgreSQL-specific (READ, that harness in cleat#4768's body).

**The change feed has no server-sent-events delivery** (READ: `cmd/cleat-worker/changes_route.go` answers the feed with JSON pages only; the `text/event-stream` route in `cmd/cleat-worker/stream_sse.go` is `GET /api/workflows/{id}/stream`, a different feature). **This measurement does not by itself demand one, and choosing the 10 % share is a choice, not a requirement** (INFERRED from the figures above). Long-poll serves a consumer below that rate within the chosen share, and a slice would be justified only for consumers above it, and only on that share (INFERRED from the figures above).

The same measurement found a cost that SSE would not remove, because SSE keeps the same server-side polling (INFERRED, the table's first row): **the worker's 15-connection pool is exhausted at 64 idle waiters, and at 256 an unrelated read's p95 is 243 ms against a 16.6 ms control** (MEASURED, same source and page). The waiter cap is still 256 (READ, `maxChangeFeedWaiters` in `cmd/cleat-worker/change_feed_wait.go`). A smaller cap or a concurrent-poll limit is the owner's call, decided at cleat#4679 (READ: cleat#4768's body, in its paragraph on the cap, names #4679 as where a poll limit is decided, and so does the comment on `maxChangeFeedWaiters`. As of 2026-12-09, #4679's own text, which concerns the `min_state_version` waits of #4552, does not mention the feed).

**API.** `GET /api/workflows/changes?def_name=<d>&after=<cursor|latest>&limit=<n>&wait=<ms>[&redact=true]`.
- **Routing:** the new case must precede the `:id` case in `handleWorkflows` (READ, §2). A run whose id is literally `changes` is shadowed, harmless for generated ids (INFERRED).
- **Limits:** `limit` default 100, maximum 1000; `wait` default 0, maximum 30000, mirroring #4552's `wait_ms`; the list's state-byte budget is reused (`422`). The numbers are proposals, not measured.
- **Envelope:** `{"changes":[{run_id, change_seq, state_version, status, created_at, changed_at, kind, state}], "next":"<cursor>"}`.
- `after=latest` returns no rows and the per-dialect `latest` cursor. A non-full page sets `next` as §4 says; a full page sets it to the last row's position.
- An unknown `def_name` returns an empty page, as an empty feed does (the list filters `def_name` in SQL, READ §2, so an unknown name yields no rows there; that the feed's empty page matches is INFERRED). An internal `def_name` returns `404` through `refuseIfInternalDef` (READ).
- **Cursor:** base64 JSON `{v, pos, epoch, h}`, `h` hashing (tenant, `def_name`) as `workflow_list_cursor.go` does; refused on a mismatch (READ for the model).

**The per-poll statement.** PG, in an RLS transaction (§8) with an explicit `tenant_id`:

```sql
SELECT run_id, change_seq, state_version, status, run_created_at, changed_at, kind, state, xid, seq
FROM   workflow_changes
WHERE  tenant_id = $1 AND def_name = $2
  AND  (xid, seq) > ($3, $4)
  AND  xid < pg_snapshot_xmin(pg_current_snapshot())
ORDER  BY xid, seq
LIMIT  $5;
```

with an index on `(tenant_id, def_name, xid, seq)` (INFERRED to serve it; `EXPLAIN` is not run).

**The statement must return the bound it used.** The page above selects no bound, and a `next` computed in a second statement under READ COMMITTED takes a *new* snapshot whose `pg_snapshot_xmin` can be above the page's bound: a row whose xid lies between the two was invisible to the page and is below the new cursor, so it would be skipped silently (INFERRED, PG snapshot semantics; the PG twin of the SQL Server statement-order problem in §4). So the same statement returns the bound: add `pg_snapshot_xmin(pg_current_snapshot()) AS bound` to the select list (one value per row, from the statement's own snapshot), and for an empty or non-full page carry the bound as **a CTE of the same statement**, e.g. `WITH b AS (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS bound) SELECT … FROM b, workflow_changes …`, using a `LEFT JOIN`/`UNION ALL` form so a page of zero rows still carries `bound`. Then `next = (bound, 0)` for a non-full page and the last row's `(xid, seq)` for a full one. The same shape serves `after=latest`. **Test:** a writer commits between the page and a would-be second statement; assert its row is delivered on the next poll. SQL Server runs two statements, in this order (§4): `SELECT MIN_ACTIVE_ROWVERSION();` then the page with `pos > @cursor AND pos < @bound ORDER BY pos` and `TOP (@limit)`. MySQL: `pos > ? ORDER BY pos LIMIT ?`, no bound.

**Waiting.**
- **(a) recommended:** each waiter polls from 10 ms backing off to 100 ms, as #4552 decided, with a waiter cap answering `429`. N waiters make up to N × 100 empty index probes per second at the fastest rate (INFERRED arithmetic, not measured).
- (b) one in-process poller per `(tenant, def_name)` per worker, fanning out: O(definitions) probes, at the price of shared state, cancellation and fairness code. Only if (a)'s measurement shows the probes dominate.
- (c) PG `NOTIFY` wake-up, later, PG only (READ, `engine/store_notify.go`).
- **Measurement:** 1, 16, 64 and 256 idle waiters against one PG, recording CPU, database connections and goroutines, beside a control that does not poll (the shape #4552's plan uses). MEASURED 2026-12-03 in cleat#4768 with a harness that is not in the tree; the result is under this section's table and on [the operations page](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost).

## 8. Decision 5: security

- **Row-level security.** PG: `FORCE ROW LEVEL SECURITY` and a tenant policy on `workflow_changes`, `workflow_change_heads`, `workflow_change_marks`, as on the run tables (READ, `migrations/postgres/001_schema.sql`). SQL Server: a `TenantFilter_` policy on each (READ, `migrations/mssql/003_procedures.sql`). An explicit `tenant_id` in every statement, as the list does. MySQL is single-tenant (READ, `security-model.md`). The trigger inserts under the writer's session tenant, so `WITH CHECK` holds (INFERRED; the cross-tenant test settles it). `change_feed_meta`, `change_feed_counter` and `change_feed_switch` hold no tenant data.
- **Tests.** The **cross-tenant known-positive**: seed a row of a **different** tenant and assert it is not returned. `engine/mssql_policy_coverage_test.go` compares declared policies with `sys.security_predicates`, so it cannot fail for a table that declares none (READ); it is not cited as coverage.
- **Decryption.** The feed reads its own table, so it does **not** call `ListQueryState`. It reuses the helper `ListQueryState` calls, `(*PostgresStore).decryptPayloadJSON`, which opens with `tenantForAAD(s.tenantID)`: the same function and the same tenant-only AAD as `/query` (READ, §2). A sealed value that does not open surfaces `ErrPayloadDecryption` as an error, never a skip (READ for the helper's contract). `redact=true` is honoured as `/query` does it (`wantsRedaction`, READ). On MySQL and SQL Server nothing is sealed (READ, §2).
- **The key.** Any tenant key that can call `/query` sees the feed. No read-only scope exists (READ, §2). A Question.
- **Audit (READ).** A poll is recorded as `GET /api/workflows/changes` with the tenant and subject, **without `def_name`, `after` or `limit`**, because the audit records the method and path only; nothing is recorded if the audit plugin is unhealthy. Recommended: extend `auth.WithAuditTarget` / `AuditTarget.Metadata` (today on operator requests) to tenant requests on this route and record `def_name`. The alternative is a path form `/api/definitions/{name}/changes`, which departs from the issue's URL. A Question. There is no per-row read audit.

## 9. Decision 6: costs, and what to measure before building

- **Write path, per transaction that changes a run (INFERRED, not measured).** PG: one or two trigger invocations (finalize fires two: the lease trigger inserts, the payload trigger updates that same row). SQL Server: one statement-trigger invocation per statement. MySQL: one per row per statement. Per emitting transaction: a sibling read on PG; the head-row upsert; one outbox insert (plus, on PG finalize, one update of it) copying the ciphertext verbatim; on sealed PG tenants one HMAC in Go and one SHA-256 in the trigger; the shared switch lock; on MySQL the counter.
- **Write path, per non-emitting update (claim, heartbeat).** PG: the trigger does not fire for a statement that does not set `status` (the heartbeats), and a claim is excluded by the `WHEN` test. MySQL and SQL Server: an invocation that returns after the transition and state tests; on SQL Server also the `OUTPUT … INTO` rewrite on claims.
- **Read path:** §7.

**Measurement table.** Every row is *not measured* except the poll cost at N waiters, MEASURED on PostgreSQL on 2026-12-03 as §7 records. Each reports its numbers, per dialect, with the statement or test.

| what | how |
|---|---|
| claim throughput (claims per second, p99 claim latency) at 1/16/64 workers, feed off and on; on SQL Server also before and after slice 0's rewrite alone | the existing claim benchmark in `benchmarks/` driven at those worker counts (find the harness before building) |
| heartbeat cost, feed off and on, MySQL and SQL Server | the same harness |
| publish and finalize p50/p99 at 1/16/64 writers, feed off and on (a PG finalize counted as one transaction with two invocations) | a loop of `PublishQueryState` / finalize with and without the triggers |
| trigger overhead when the switch is off | same loop, feed installed, switch off |
| the MySQL counter's serialisation of emitting writers | concurrent publishers on one MySQL, throughput against the count |
| the redundancy rate of sealed re-seals without the digest | count rows per segment on a sealed PG tenant with the digest disabled |
| poll cost at N waiters | MEASURED on PostgreSQL, 2026-12-03 (§7); MySQL and SQL Server are not measured, and §7 names what would measure them |
| the stall under a long transaction | test 1, §4 |
| the SQL Server RCSI skip | §4 |
| bytes per change | sum of `octet_length(state)` over a day's feed on a representative tenant |

## 10. Decision 7: slicing into PRs, the switch, and the dependencies

**The switch.** One per-database value, so workers cannot disagree (a worker flag is rejected for that reason). The race to close (INFERRED): a writer that read "off" commits after a consumer's resync list read, and its change is lost. So an emitting trigger reads `enabled` under a transaction-scoped **shared** lock, after the transition test (claims never take it):
- PG: `pg_advisory_xact_lock_shared`, chosen over `FOR SHARE` on the row, which would create a MultiXact on one hot tuple (INFERRED);
- SQL Server: `sp_getapplock` in Shared mode;
- MySQL: `SELECT enabled FROM change_feed_switch … LOCK IN SHARE MODE`, where **`change_feed_switch` is a table of its own, separate from `change_feed_counter`**. A shared lock then an exclusive lock on one row is the S→X upgrade §5 rejects for the lease, and two concurrent writers would deadlock (INFERRED). With two tables every emitting writer takes S on the switch, then X on the counter; the enabler takes only X on the switch; no lock is upgraded and the order is the same on every path (INFERRED). Rejected: reading the switch under the counter's `FOR UPDATE`, which would serialise every write, emitting or not, while the feed is off.

Enabling takes the exclusive form, waits for every in-flight writer (on PG an exclusive advisory-lock request queues ahead of new shared lockers, so emitting writers block for as long as the enable waits; INFERRED, not measured), flips `enabled`, and **generates a new epoch** (which also clears the position-bearing state, §4), so every earlier cursor gets `410`. Disabling also bumps the epoch; the endpoint then answers `409 change_feed_disabled`. The alternative is always-on once migrated: simpler, but it puts the trigger cost on every deployment, whether or not it uses the feed (INFERRED, not measured, §9), and migrations are forward-only (READ). A Question.

**Dependency.** Slices 1–2 need #4552's column and bump to have merged, because the trigger copies `query_state_version`. Recommended: wait for #4552 rather than land a NULL column. Slice 0 has no dependency.

**Slices, smallest first, each reversible.**
0. **SQL Server `OUTPUT … INTO` rewrite** of the four statements, with the guard test (mutated by reverting one rewrite) and the claim-throughput measurement before and after. Behaviour-preserving, reversible by a revert, independent of #4552, can land first. Dropped if the maintainers pick option (iii).
1. **Migrations, and the Go side of the digest:** `PublishQueryState`, finalize, `writeErrorPayload` and every other sealed `query_state` writer on the PG store write `query_state_digest` (and the per-tenant HMAC key derivation lives with the sealing code); a writer that omits it costs a redundant row only (§5). The tables, the triggers (schema-qualified, §5), the switch (off), the epoch, the counter (MySQL), the PG digest column, the tenant-drop changes (§5). Reversible by the switch: the table stays empty, and a forward migration can drop the triggers. Tests:
   - every producer path emits **exactly one row per transaction that changes a run**: admin force-fail and force-complete, parent-close terminate, finalize, publish, create, retention delete; the PG finalize row is `(done, new state)`;
   - **claims and heartbeats emit nothing**; on SQL Server the claim path and both defer-phase statements work with the triggers installed, through a per-tenant pool;
   - an unchanged state emits none (plaintext, and sealed with a digest);
   - **known-positive for the digest:** a raw statement that writes a changed sealed state without the digest still emits a row, and so does one that writes a stale digest bound to the previous ciphertext;
   - **retention-delete tombstone on PG** has `def_name`, through the cascade;
   - **tenant drop:** succeeds with runs and feed rows present and leaves zero rows in all three feed tables for the tenant (§5);
   - concurrent publish, finalize, force-fail and retention delete on one run over many rounds: no deadlock, `change_seq` strictly increasing; on MySQL, concurrent emitting writers plus an enable: no deadlock;
   - cross-tenant known-positive;
   - **mixed configuration:** a writer that read "off" holds its transaction, enable is issued, enable waits for it and changes the epoch;
   - skip-ledger fragments (CLAUDE.md rule 1);
   - each guard mutated (CLAUDE.md rule 6): drop one trigger, and that path's producer test goes red for that reason.
2. **Read method per dialect and `GET /api/workflows/changes` without `wait`:** cursor, epoch, strict high-water `410` and the idle-database test, `after=latest`, routing before `:id`, internal-def `404`, sealed round-trip, redaction, audit metadata, the consumer-rule tests (§5), and the gap, boundary, stall and inversion tests (§4), SQL Server with RCSI on and off.
3. **Sweeper, marks and `410`:** the interleaving known-positive (§6), the epoch-mismatch `410`, the epoch-reset restore test (§4), the resync documentation.
4. **`wait` and the waiter cap `429`**, with the waiter measurement.
5. **SSE**, only if §7's measurement says so. **Not built for the change feed** (READ, as §7 states). The measurement is in (§7, MEASURED on PostgreSQL 2026-12-03). It does not by itself demand SSE: a slice would be justified only for consumers above the rate §7 states, on §7's chosen share of worker CPU (INFERRED). The poll limit is decided first, at cleat#4679 (READ; §7 says where that link comes from).
6. **Sharded worker:** refused with a clear error until then (the `tiers.yaml` precedent, READ). A per-tenant feed spans shards and needs a per-shard position (INFERRED).

## 11. Questions for the maintainers (each with a recommended answer)

1. `created_at` = run creation, plus a separate `changed_at`? **Yes.**
2. Triggers rather than explicit inserts? **Triggers.**
3. SQL Server: rewrite the four `OUTPUT` statements, explicit inserts there, or no SQL Server in v1? **Rewrite (slice 0).**
4. Which status changes emit, and should `ready`/`running` be collapsed into one `active` value in the row? **All but `ready`↔`running`; do not collapse, keep the list's vocabulary and document it.**
5. The sealed-state digest, or a redundant row per sealed segment? **The digest.**
6. The consumer rule on `change_seq` rather than `state_version`, with a deletion applied unconditionally? **Yes.**
7. MySQL via a counter table, or not offered? **Offered, tier 2, until the counter's cost is measured.**
8. The epoch: keep the PG timeline (a full resync on every promotion) or drop it; are the probes' privileges acceptable; is `reset-epoch` part of the restore runbook? **Keep it; document `reset-epoch`.**
9. The retention default? **7 days, as a proposal; not derived from any measurement.**
10. A switch, or always-on once migrated? **Switch.**
11. A read-only key scope for feed consumers? **Later; not in v1.**
12. Audit metadata on the route, or a path form? **Metadata.**
13. Sharded workers? **Refused in v1.**
14. Does a #4552 write that leaves the state equal bump `state_version`? **Asked of that issue's author; the feed does not depend on the answer.**
15. A tenant drop emits tombstones and deletes the feed tables after `workflow_instances`, with no suppression flag? **Yes.**
16. The `tiers.yaml` tier? **Tier 2 until slice 4 is measured.**

## 12. Not measured, and what would measure it

Collected from above; every item is a test or query named in its section.
- the stall under a long transaction, PG and SQL Server (§4, test 1);
- the SQL Server RCSI skip, and that the bound-first order closes it (§4);
- the base-backup/point-in-time arm of the restore test and the SQL Server and MySQL epoch probes' privilege under the application role (§4);
- whether any MySQL path writes one run twice in one transaction (§5, command given);
- every unmeasured cost in §9, including the cost of the `OUTPUT … INTO` rewrite on a claim and trigger overhead on non-emitting updates;
- the poll cost at N waiters on MySQL and SQL Server (§7, which names what would measure it; PostgreSQL is MEASURED there);
- the lock-order invariant beyond publish and finalize (§5, commands given);
- whether `AFTER UPDATE OF status` does not fire when `status` is absent from the `SET` list on PG 16 (INFERRED from the PG documentation; the claim test settles it);
- whether #4552's counter bumps on a write that changes nothing (§3).
