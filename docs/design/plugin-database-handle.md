# The plugin database handle (cleat#4879)

**Status: Proposal.** Written 2026-12-12 against develop at
`c3c1599fe9867359cb7e75d7df3417ad685f9f3c`. The carrier change in §2
shipped in #4989 on 2026-12-13.

**READ** describes that baseline unless otherwise noted. **DERIVED** identifies
a conclusion from that evidence. **UNMEASURED** names an open question.
The recommendations describe the proposed feature.

## 1. Questions a maintainer must answer

| # | Question | Recommended answer | § |
|---|---|---|---|
| 1 | Which type and carrier should drivers use? | `plugin.PluginDB` on `Environment.DB`. Remove `CallContext.DB`. | §2 |
| 2 | What can a plugin rely on? | Adapter-managed transactions, tenant scope from the context, and statement rebinding. | §2 |
| 3 | How does the operator select the database? | Two worker DSN flags, PostgreSQL only, with no environment variable or new engine option. | §3 |
| 4 | Does it compose with sharding? | No per-shard plugin routing. All plugins use one database on the admin shard's cluster. | §3 |
| 5 | Where do plugin migrations run? | In the selected plugin database, with its own bootstrap, grants, migration history, and table registry. | §4 |
| 6 | What happens to existing plugin data? | Cut over explicitly by moving the data during a maintenance window or starting empty. | §4 |
| 7 | What enforces tenant isolation? | The existing transaction adapter sets the tenant and PostgreSQL row-level security enforces it. | §5 |
| 8 | What happens on tenant drop? | Commit the engine drop, then purge the plugin database through both production entry points, with retry after partial failure. | §6 |
| 9 | Is the change operator-visible only? | The option is operator-facing. Removing an exported Go field is a source compatibility break. | §7 |

## 2. The Go interface for in-tree drivers

The Go API serves in-tree drivers and is internal by intent, with no stability
promise (cleat#4940, 2026-12-13). Workflows can depend on the host-call surface
described in the [plugin developer guide](../contributor/plugins/plugin-developer-guide.md#plugins-are-part-of-the-os).

**READ.** `Environment.DB` was already typed as `PluginDB` at the proposal
baseline. In the current tree, see `plugin/plugin.go:145-160` and `:203`.
Built-in plugins keep that handle at initialization (search `rg -n '\.db = env\.DB' plugins`), and `pluginapi/pluginapi.go:10-17` re-exports
the scoped interface. The worker's `DatabaseAccess` switch supplies a writable
adapter, a read-only adapter, or nil for `DatabaseAccessNone`
(`cmd/cleat-worker/main.go:2244` at the proposal baseline). The two worker
adapters select the plugin pool when available (`cmd/cleat-worker/server.go:3762-3778`
at that baseline). At the same baseline, `CallContext.DB` held the engine pool
(`plugin/host_helpers.go:59`, `engine/plugin_call_context.go:76`). The in-tree
audit in `cmd/cleat-worker/setup.go:4843-4852` found no built-in plugin reading
it. #4989 removed that field and its assignment.

**DERIVED at the proposal baseline.** `Environment.DB` was the sole intended carrier. A new reader of the
raw field would skip the worker's access selection and the adapter's tenant
transaction. Retyping the field and adding an engine resolver would create a
second carrier with no identified consumer. Remove the field and its assignment.
Extend the interface comment to say that plugins receive a scoped handle in
`Environment.DB` at initialization, according to `DatabaseAccess`. Point the
`CallContext` comment to `Environment.DB` for database access. Describe
`engine.Engine.db` at `engine/engine.go:48` as the engine's database for engine
statements, flushes, and lifecycle work.

| Property | What an in-tree driver may rely on |
|---|---|
| Transactions | The adapter owns the scoped transaction used by a standalone statement. Close query rows and check their errors; the adapter completes the query transaction as the rows are consumed or closed. Use `Begin` and `PluginTx` for a multi-statement transaction. A plugin write and the run's event-history write commit independently. Cases where the adapter uses the pool directly still share no engine transaction. READ, `engine/plugindb_adapter.go:61-120`. |
| Tenant switching | Pass the context through to the handle. Use `plugin.ForTenant` to select a tenant deliberately and `plugin.AcrossAllTenants` with a reason for intentional sweeps. These helpers select transaction scope; the database's policies and privileges govern access. READ, `plugin/crosstenant.go:26`, `engine/plugindb_tenant.go:100`, `:296`. |
| Statement interception | Write queries in the supported PostgreSQL-style syntax and pass bind arguments to the interface. The adapter calls `plugin.RebindArgs` for the active dialect. Avoid manual rebinding. READ, `engine/plugindb_adapter.go:61-93`, `plugin/query.go:29`. |

The scoped driver interface exposes `PluginDB` methods such as `Exec` and
`Query`. The adapter manages the backing pool. `DatabaseAccessNone`
yields a nil `Environment.DB`. A nil handle tells the plugin only that it
received no database handle.

## 3. Worker configuration

**READ.** The worker already creates a dedicated plugin pool on the engine DSN
(or the admin shard DSN) when `--max-plugin-connections` is positive
(`cmd/cleat-worker/main.go:1201`, `:1349`, `:1400`, `:1451`).
The worker also creates the handle at plugin initialization, so pool selection
belongs there.

| Worker flag | Proposed behaviour |
|---|---|
| `--plugin-db` | New string, empty by default. With an empty value, use today's pool selection and migration paths. With a value, use that PostgreSQL connection URL for plugin runtime and verification. |
| `--plugin-migrate-db` | New string, empty by default. Supply the migration owner's URL to the same plugin database where the runtime role lacks DDL rights. An empty value uses `--plugin-db`. |
| `--migrate-only` | Applies core migrations to the engine database and plugin migrations to the selected plugin database. |
| `--migrate-db` | Supplies the engine migration URL. |
| `--migrate-on-start` | Applies subsequent migrations; first initialization of a plugin database requires `--migrate-only`. |
| `--max-plugin-connections` | Sizes the existing plugin pool. A configured plugin DSN requires a positive limit. |

The primary database's `--db` flag falls back to `CLEAT_DATABASE_URL`. For
the opt-in plugin database, the two worker flags are the only configuration
keys so a shared process environment cannot implicitly select a second
database. If environment support is added later,
use `CLEAT_PLUGIN_DATABASE_URL` for the runtime URL and keep generic DSN
variables out of the fallback chain (`cmd/cleat-worker/config.go:730-752`).
The operator supplies a `postgres://` URL with a database name, following the
existing PostgreSQL DSN format. The worker rejects these options with MySQL
and SQL Server drivers. Reject plugin migration credentials without a plugin
runtime URL. When a plugin URL is configured, an unusable pool or mismatched
migration target is a startup error. Falling back would send writes to the
engine database.

**DERIVED.** Reject `--plugin-db` on non-PostgreSQL drivers. MySQL's
database-per-tenant model has no shared plugin-table scoping in this migration
path (`plugin/migration.go:776-779`, `:787-788`). SQL Server has
session-context policies, but its drop tooling derives
tenant tables from the catalog of the database it is connected to. Supporting a
second SQL Server database would require its own catalog-based purge and
preview integration (`plugin/migration.go:784-785`, `:1077`,
`cmd/cleatctl/droptenant_mssql.go:35`).

Require a distinct database on the same PostgreSQL cluster as the engine
database, or as the first (admin) shard in a sharded deployment. There is no
per-shard plugin routing. The cluster requirement shares roles and membership,
including `cleat_sweep`, and keeps the existing plugin pool count in the
connection budget for the server hosting the admin database. Validate the
targets before applying DDL. Compare `pg_control_system().system_identifier`
on the engine/admin and plugin connections and check database identity to
reject the same database or a migration override pointing elsewhere. A
physical clone can retain the source's identifier, and a streaming standby
shares both the cluster identifier and the database OID. A standby can pass
the identity check and then reject writes. Operators must supply writable
primary endpoints on the same live cluster.

Probe each configured target using its own credentials, including any
migration override. Compare the cluster identifier and the current database's
catalog OID. Document the per-database `EXECUTE` grant on
`pg_catalog.pg_control_system()` as a provisioning step for roles without
access by default. The change-feed probe falls back when this check is
unavailable (READ, `engine/store_change_feed.go:151-172`); this feature
requires a successful check. A managed service that cannot provide that
access cannot enable the option. Errors identify the flag and failed check
without printing a DSN.

## 4. Migrations and data cutover

**READ.** The worker currently passes the engine migration connection and a
nil bootstrap to `plugin.RunMigrations` (`cmd/cleat-worker/main.go:2027`).
A normal boot verifies plugin migration history before serving
(`cmd/cleat-worker/schema_verify.go:27-51`). PostgreSQL plugin migrations install
RLS policies and register scoped tables in `admin.plugin_tables`
(`plugin/migration.go:780-849`, `:1077`).

With the option set, direct `RunMigrations` to the plugin migration connection
and `VerifyMigrations` to the plugin runtime connection. Use the same
`--schema` on both plugin connections. Create the configured schema on the
plugin migration connection before invoking the runner, which creates
`plugin_migrations` before it executes the bootstrap. Core migrations still
go to the engine database. MySQL's existing tenant-database migration call
remains part of its current path.

Production initialization and later DDL require `--plugin-migrate-db` with
an owner distinct from `cleat_app`. The DSN default keeps connection
selection simple, but it does not give the runtime role migration privileges.
Flag help and schema remediation must explain this requirement.

Pass an idempotent PostgreSQL bootstrap via `RunMigrations`' existing
`coreMigrations` argument, whose entries run without migration tracking
(`plugin/migration.go:482`, `:523-524`). Supply:

- The `cleat` and `admin` schemas.
- The newest `cleat.assert_tenant_set()` definition. READ, currently
  `migrations/postgres/001_schema.sql:2333`. Compare its body with the
  highest-numbered defining migration in a drift test. Generating the
  bootstrap from that migration would require a new build step for the
  worker's SQL constants, so keep the bootstrap in source and test for drift.
- `admin.plugin_tables` with the core columns `plugin_name`, `schema_name`,
  `table_name`, `tenant_scoped` and the three-column primary key on
  `(plugin_name, schema_name, table_name)` required by the registry upsert.
  Use the core defaults for schema and scope.
- Database-local privileges. Provision the runtime connection as
  `cleat_app`, without ownership, superuser or `BYPASSRLS`. Grant the runtime
  and sweep roles access to the database and usage on the schemas they use,
  and allow the runtime role to execute the tenant predicate and read migration
  history and the registry. Give the sweep role registry read access for
  previews and purges. Set the migration owner's default privileges on the
  configured plugin schema before creating plugin objects so the runtime role
  can use plugin tables, sequences and functions, and reconcile grants on
  existing objects on rerun. Keep migration history and the registry
  read-only to runtime. Keep the existing scoped and `SweepTables` DML
  grants for `cleat_sweep`, and provision the cluster membership for
  `SET LOCAL ROLE` without inheritance. READ, core's privilege precedents are
  in `migrations/postgres/001_schema.sql:2941-2960`, `:2995`, `:3104-3117`.

Each registry describes tables in its own database. Migration registration and
unregistration continue to run locally, using the existing registry contract.
The exported two-column `RegisterPluginTables` helper has no production
caller (READ, `plugin/migration.go:751-760`,
`plugin/migration_down.go:216-222`).
The engine registry continues to track legacy plugin tables so the engine
drop still covers those copies. The plugin database gets its own
`plugin_migrations` history through the normal migration runner.

Require an explicit `--migrate-only` initialization. With no plugin migration
history, `--migrate-on-start` refuses to initialize a deployment with pending
plugin migrations and directs the operator to `--migrate-only` with both
runtime DSNs and the relevant migration overrides. Normal verification names
the same flags in `PluginSchemaBehindError`. An installation with no
migrating plugins needs no plugin history.

**Adoption is a one-way cutover.** Existing plugin rows stay in the engine
database. Stop plugin writers across the fleet, take backups, initialize the
target schema, and copy the selected plugin data into it in dependency order.
If the old schema is behind, bring it to the matching plugin version before
copying. Preserve keys and tenant IDs, reset sequences as needed, and validate
row counts and representative tenant reads in the target before starting the
fleet with the new DSN. Use an authorized PostgreSQL superuser for the
cross-tenant copy, or run `SET LOCAL ROLE cleat_sweep` in the copy
transactions where the role has the required source and destination grants.
`FORCE ROW LEVEL SECURITY` subjects the migration owner to the policies, and
the sweep policy and grants permit cross-tenant DML on scoped tables
(`plugin/migration.go:798`, `:821-826`). Copy data only. The destination
gets its own migration history and registry. Warn during
initialization if the engine registry identifies legacy tables; name the
tables that may contain data and explain that initialization creates schema
only. Keeping this warning in the explicit migration step makes it visible
before the first worker starts on the new location. Unsetting `--plugin-db`
requires a reverse maintenance migration and schema validation; simply
removing the flag can expose stale schema and stale data.

## 5. Tenant isolation and verification

**READ.** `beginTenantTx` accepts the adapter's pool and sets
`cleat.tenant_id` within the PostgreSQL transaction for a tenant context
(`engine/plugindb_tenant.go:100`, `:224`). The plugin table policies enforce
the scope through `cleat.assert_tenant_set()`. For an explicit cross-tenant
sweep the adapter enters `cleat_sweep` and relies on its policy and grants.
Use the same adapter on the plugin pool. Update the `--tenant-isolation=role`
log and reference row to describe engine role scoping and plugin policy
scoping separately (`cmd/cleat-worker/setup.go:4838-4856`).

The future integration test should use a migrated engine scratch database and
a fresh second database that receives only the plugin bootstrap and plugin
migrations. `engine/testutil/scratch_database.go:29` currently applies the full
core schema. Reuse its database creation and cleanup with an empty fixture for
the second database. Follow `OpenPostgresRLSTestDB`
(`engine/testutil/schema.go:862`) for connecting to the correct database as a
restricted role, but let production bootstrap supply the database-local
privileges. The fixture must not supply grants the test is meant to check.

1. Run the full supported in-tree plugin migration set against the bootstrap
   as the owner. Check migration history, registry entries and plugin table
   location in the target catalog and the absence of those tables in the
   engine catalog.
2. Run an ordinary plugin write and read through the worker wiring as
   non-owner `cleat_app`, on a tenant-scoped table. Seed rows for tenants A
   and B, verify each tenant sees its own row, and verify that each tenant's
   query excludes the other's seeded row. Run a bare-context query against the
   populated table and require the missing-tenant error.
3. Exercise an explicit sweep as the same runtime login and verify the
   expected cross-tenant scope. Exercise the multi-pool drop test with the same
   registry and grants.
4. Mutate the pool selection to route to the engine, remove the tenant setting,
   remove the isolation policy, and omit a runtime grant one at a time. For
   each mutation verify the relevant assertion fails for the stated reason,
   then restore the code and rerun. The function body comparison belongs to
   the separate bootstrap drift test.

## 6. Tenant drop and recovery

**READ.** The worker admin API calls `auth.TenantStore.DropTenant`
(`cmd/cleat-worker/api_admin_drop.go:83`). The CLI independently calls
`admin.drop_tenant` (`cmd/cleatctl/droptenant.go:299`). PostgreSQL's drop
procedure enumerates local registered plugin tables and can warn on a stale
local entry (`migrations/postgres/024_a_retention_sweep_leaves_a_cutoff_record.sql:186-190`).
That warning cannot discover tables registered only in the second database.

Use one shared purge in `internal/tenantdrop`, wired to both callers. On the
plugin connection, enter `cleat_sweep` for the purge transaction, qualify
table names from the registry, and scope each deletion to the selected
tenant. Preserve the plugin foreign-key and cascade semantics. A missing
registered table or a failed delete fails the
purge and rolls back its plugin transaction. API and CLI previews enumerate
both databases and label their counts by database.

The API currently reads the access and domain audit chain heads inside the
engine transaction (`auth/tenant_drop.go:218-233`, `:367`). With a separate
database, read both streams in one snapshot on the plugin connection while
holding the engine tenant lock, after checking drop preconditions and before
writing the tombstone. Use the live plugin registry when configured; legacy
engine heads are historical and must not replace the live snapshot. If the
read fails, abort the engine transaction. Document in the tombstone contract
that the drop and tombstone still commit atomically on the engine database,
and that the recorded heads represent the plugin snapshot at read time. A
concurrent append after the snapshot can be absent from the tombstone. The
cutover and drop procedures must account for ongoing writers: quiesce
tenant-specific plugin writers for a drop, and have the drop tests cover
retry and concurrent attempts. Tenant IDs retained in tombstones must remain
ineligible for reuse while a retry can delete their rows.

Commit the engine drop first, then purge the plugin database in its own
transaction. An engine refusal leaves plugin rows intact. On purge failure,
`DropTenant` returns the committed tombstone alongside a typed partial
failure. The admin API responds with a retryable non-success status including
the committed drop status and tombstone, and logs affected plug-in table
identifiers and database diagnostics for the operator. The CLI exits nonzero
and names affected tables. Both paths must recognize an already-committed
drop and retry the purge for an authorized caller; the API's existing
`AlreadyDropped` path (`auth/tenant_drop.go:160-163`) becomes one such entry
point. The CLI needs the same tombstone-based retry even if the tenant is
absent from the live table. Repeating a completed purge succeeds with no
additional deletions.

**DERIVED.** Restore the engine and plugin databases to a coordinated recovery
point. Independent restores can give a plugin and its workflow history
different recovery horizons. Backup tooling should identify both targets;
it cannot infer consistency from two independently selected backups.

## 7. Compatibility and documentation

Removing the exported `CallContext.DB` field is a Go source break for callers
that reference it, including struct literals. Drivers should retain
`Environment.DB` at initialization and pass the operation's context to
`Exec` and `Query` so the adapter can derive the tenant scope. The option
itself is operator-facing. The support surface includes `cleatctl audit verify`,
`cleatctl audit export`, `cleatctl backup`, `cleatctl check-db`, and
`cleatctl drop-tenant`. These commands need the plugin
DSN for their plugin reads, backups, checks, or purges and should identify
which database they inspected. Engine-local tenant role grant/revoke helpers
would also need a plugin-database path before any production caller can use
them to grant plugin access.

**READ.** Documentation inventory for the implementation:

| File | Wording to update |
|---|---|
| `docs/contributor/plugins/plugin-contract.md:30` | Raw `*sql.DB` claim. |
| `docs/contributor/plugins/plugin-security.md:36` | Raw `*sql.DB` claim. |
| `docs/contributor/plugins/plugin-security.md:76-90` | Shared-schema diagram. |
| `docs/contributor/plugins/plugin-security.md:251-255` | Worker DSN login description. |
| `docs/contributor/plugins/plugin-security.md:944-951` | Table discovery query and target database. |
| `docs/contributor/plugins/plugin-migration-guide.md:341-343` | Core and plugin schema placement. |
| `docs/contributor/plugins/third-party-plugin-guide.md:282` | Raw `*sql.DB` claim. |
| `docs/contributor/plugins/third-party-plugin-guide.md:949-951` | Shared schema for WASM plugins. |
| `docs/reference/worker-config.md:77` | `--schema` effect on plugin migrations and tables. |
| `docs/reference/worker-config.md:2310-2318` | First-shard plugin migrations. |
| `docs/reference/worker-config.md:2319-2322` | First-shard plugin table placement. |
| `docs/incident-investigation-sketch.md:215-217` | Workflow and plugin state database boundaries. |
| `docs/playbooks/ai-agent-platform.md:253-256` | Same-database and single-backup assumptions. |
| `docs/playbooks/b2b-saas-control-plane.md:302-304` | Single-database layout. |
| `docs/sharding.md:184-185` | Plugin table placement on the admin shard. |
| `docs/contributor/design/event-routing-design.md:546-551` | Availability of the tenant predicate before plugin DDL. |

Also correct the raw pool description in the schema partitioning design and
update the plugin developer guide's `*sql.DB` examples to use its declared
`PluginDB` interface and explain independent transaction scope.

## 8. Implementation slices

| Slice | Scope | Depends on | Size |
|---|---|---|---|
| S1. Go contract | Remove `CallContext.DB`, its engine assignment and the `DB:` initializers in `CallContext` test literals in notifications and webhookingest, and update the carrier and engine database comments. | Maintainer acceptance of the public field removal | Small |
| S2. Worker configuration | Add and validate the two PostgreSQL DSN flags and select the plugin pool in sharded and unsharded worker startup. | None | Medium |
| S3. Migrations | Target the plugin database for plugin migrations and verification, with the bootstrap, grants, drift test, explicit initialization and adoption warning. | S2 | Large |
| S4. Tenant drop | Add the shared purge, audit snapshot, previews and retry semantics to the API and `cleatctl drop-tenant` with its plugin DSN. | S3 | Large |
| S5. Operator tools | Add the plugin DSN and database-specific output to `cleatctl audit verify`, `cleatctl audit export`, `cleatctl backup` and `cleatctl check-db`. | S2, S3 | Medium |
| S6. Verification | Exercise the full bootstrap and non-owner tenant isolation through the worker, including sweep, pool routing and purge failure/retry coverage. | S3, S4 | Medium |
| S7. Documentation | Update the inventory above and document flag usage, grants, transaction scope, maintenance cutover and paired recovery. | S1–S6 | Large |

Gate release of the option on all dependent slices. Pool routing alone can
leave migration verification pointed at the wrong database and tenant
deletion incomplete.

## 9. Unmeasured

- **UNMEASURED.** Out-of-tree use of `CallContext.DB` requires a search of
  downstream plugin code.
- **UNMEASURED.** The full migration set, bootstrap privileges, actual
  non-owner RLS behaviour and partial-drop recovery require the integration
  coverage in S6. No database was exercised for this proposal.
