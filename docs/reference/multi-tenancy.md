# Multi-Tenancy in Cleat

## Tenant Resolution Modes

Cleat supports three tenant resolution modes via the `--tenant-resolver` flag:

1. **`single-tenant`** (default): All requests use the zero UUID. No per-tenant isolation.

2. **`header:<name>`**: The tenant UUID is extracted from the named HTTP header.
   Example: `--tenant-resolver=header:X-Tenant-ID`

3. **`api-key`**: The tenant is derived from the API key via `Authorization: Bearer <key>`.
   The key is SHA-256 hashed and looked up in `tenant_api_keys`.

## Tenant Propagation

1. HTTP request arrives → auth middleware resolves tenant → stored in request context
2. Workflow started → tenant stored in `workflow_instances.tenant_id`
3. Workflow executes → engine injects tenant into `plugin.CallContext`
4. Plugin host functions → extract tenant via `plugin.CallContextFromContext(ctx)`

## Which dialects are multi-tenant at all

`tiers.yaml` (D1, cleared 2026-08-06 by #333) grants:

```yaml
tenancy:
  multi_tenant:  [postgres, mssql]
  single_tenant: [postgres, mysql, mssql]
```

**MySQL is single-tenant only.** That is a decision, not an omission, and it is
why `engine/plugindb_tenant.go`'s `beginTenantTx` returns `(nil, nil)` for any
dialect that is not PostgreSQL or SQL Server: there is no per-tenant plugin-DB
routing on MySQL because MySQL is not offered for multiple tenants. Running
untrusted tenants against a MySQL deployment is outside what this project
claims, and nothing in the code will stop you.

## What actually enforces the tenant boundary

**On every dialect, the load-bearing layer is the same: statement-level tenant
predicates in the Go SQL.** Every statement against a tenant-scoped table must
say which tenant is asking. This is not a convention — it is gated at authoring
time, per dialect:

| gate | dialect |
|---|---|
| `engine/mssql_tenant_predicate_test.go` | SQL Server |
| `engine/mysql_tenant_predicate_test.go` | MySQL |
| `engine/postgres_rls_reachability_test.go` | PostgreSQL |

Row-level security is a **backstop underneath that layer**, not the mechanism.
`engine/mssql_tenant_predicate_test.go` says why, in its own words: on SQL
Server `dbo.fn_tenant_filter` is off for any `dbo.cleat_admin` connection, "so
the per-query predicate is the whole of the isolation there."

## Row-Level Security: the real coverage, per dialect

Measured 2026-09-17 against live databases built by running `migrations/` to
head, read from the catalogs (`pg_class`, `pg_policies`,
`sys.security_predicates`) rather than from the SQL files. **Updated
2026-10-09 for cleat#3245 Phase 3 step 1 (migration 016 (folded into
migrations/postgres/001_schema.sql by #3358),
`workflow_leases`/`workflow_payloads`), which is PostgreSQL only -- SQL
Server and MySQL are unchanged, so the three dialects no longer carry the
same tenant-bearing table count.**

| | PostgreSQL | SQL Server | MySQL |
|---|---|---|---|
| tenant-bearing tables | 32 | 30 | 29 |
| RLS / filter predicates | **24** (`ENABLE` + `FORCE`) | **19** | **0** |
| policies | 24 | 19 | — |
| **write-blocking predicates** | n/a (`FORCE` covers writes) | **19** (3 each: `AFTER INSERT`, `AFTER UPDATE`, `BEFORE UPDATE`) | 0 |
| backstop active for an admin connection | no (`FORCE` applies to the owner) | **no** | — |

MEASURED 2026-12-06: `TestTheDocumentedTenantCoverageIsMeasured` and
`TestTheTenantCoverageRatioIsConsistentEverywhereItIsCited` derive the 24/19
coverage counts from the shipped migrations. READ (`migrations/`): the tenant-bearing
totals include `workflow_retention_sweeps` on each dialect. UNMEASURED: fresh live
SQL Server and MySQL catalog counts at this head; the queries below would measure them.

Three things that table is meant to make impossible to miss:

**SQL Server had no `BLOCK` predicates until cleat#2205 (migration
`103_a_filtered_write_is_a_blocked_write.sql`, 2026-09-24).** Before it, a
`FILTER` predicate removed other tenants' rows from reads but did **not** stop
a write from placing a row outside the caller's tenant, or from moving one out
of it — so the backstop was read-side only. 103 adds `BLOCK` predicates,
reusing the same `dbo.fn_tenant_filter` predicate function FILTER already
uses, to every FILTER-bound table (READ from `migrations/mssql/`: 19 at 2026-12-06): `AFTER INSERT` and
`AFTER UPDATE` refuse a write whose new row fails the predicate, `BEFORE
UPDATE` refuses one whose old row does. Re-derive the live count with:

```sql
SELECT COUNT(DISTINCT target_object_id) FROM sys.security_predicates
WHERE predicate_definition LIKE '%fn_tenant_filter%' AND predicate_type_desc = 'BLOCK';
```

This is still consistent with the threat model in `SECURITY.md` — the database
is a trusted component, and cleat's own SQL never issues a cross-tenant write
because the statement-level gate above forbids it — but the backstop no longer
depends on that gate alone. It carries the same admin-bypass property FILTER
does: `dbo.cleat_admin` connections under the optional
predicate form (`migrations/mssql/optional/cross_tenant_claim.sql`, which admits
`cleat_admin` members; `--claim-across-tenants` does not need it) bypass BLOCK
exactly as they bypass FILTER, since both share the one predicate function.

**PostgreSQL's 24 of 32 is deliberate, not partial.** Administrative examples
without RLS include `admin.tenants`, `admin.tenant_api_keys`,
`admin.tenant_roles`, `admin.tenant_egress_allow` — which live in the `admin`
schema and describe tenants rather than belonging to one, plus
`admin.tenant_service_grants` (cleat#4515 S4), which carries an explicit
`tenant_id` predicate on every read instead of a policy.

**Re-derived 2026-12-04 (cleat#4515 S4).** The PostgreSQL cell is MEASURED on a
live database built from `migrations/` to head; non-partition tables with a
`tenant_id` column in `public` or `admin`:

```sql
SELECT count(*) FROM information_schema.columns c
  JOIN pg_class k ON k.relname = c.table_name
  JOIN pg_namespace n ON n.oid = k.relnamespace AND n.nspname = c.table_schema
 WHERE c.column_name = 'tenant_id' AND c.table_schema IN ('public','admin')
   AND k.relkind = 'r' AND NOT k.relispartition;   -- 30
```

MEASURED 2026-12-06 on a fresh PostgreSQL 17 database built from the current
migrations: the following query returned `32|24` (tenant-bearing tables / RLS).
It includes partitioned parents and excludes partition children, so the count
is of logical tables rather than storage partitions.

```sql
SELECT count(*), count(*) FILTER (WHERE k.relrowsecurity)
  FROM information_schema.columns c
  JOIN pg_class k ON k.relname = c.table_name
  JOIN pg_namespace n ON n.oid = k.relnamespace AND n.nspname = c.table_schema
 WHERE c.column_name = 'tenant_id' AND c.table_schema IN ('public','admin')
   AND k.relkind IN ('r','p') AND NOT k.relispartition;
```

That supersedes the 27 recorded on 2026-10-09, which had already drifted: the
change-feed tables (cleat#4553) landed after it was last measured — on
PostgreSQL in that release, and on SQL Server in migration 026 (this one,
cleat#4553's SQL Server producer slice). The SQL Server and MySQL cells are
DERIVED, not measured — the same count on those dialects' migrations, tables
with a `tenant_id` column in `dbo`/`admin` and in MySQL's single schema, 29 and
28 at 2026-12-05 — and are confirmed only when the multi-database CI jobs run. MySQL's three
are migration 018's `workflow_changes`, `workflow_change_heads` and `workflow_change_marks`
(cleat#4553); the switch and the counter carry no `tenant_id`. MEASURED 2026-12-05 on MySQL 8.4.11:
`SELECT COUNT(*) FROM information_schema.COLUMNS WHERE table_schema = DATABASE() AND column_name = 'tenant_id'`
read 25 on the chain to 017 and 28 after 018.
The live form of that count on SQL Server is:

```sql
SELECT COUNT(DISTINCT t.object_id) FROM sys.tables t
  JOIN sys.schemas s ON s.schema_id = t.schema_id
 WHERE s.name IN ('dbo', 'admin')
   AND EXISTS (SELECT 1 FROM sys.columns c
                WHERE c.object_id = t.object_id AND c.name = 'tenant_id');
```

**MySQL's zero is a property of MySQL.** There is no row-level security feature
to use: `CREATE POLICY` is a syntax error on 8.4. Emulating it through a view
was measured at **6.1×** the cost of the table scan (`IMPROVEMENT-PLAN.d/1.7`),
which is why it was not done, and why MySQL is single-tenant only rather than
multi-tenant with a weaker backstop.

> **Corrected 2026-09-17.** This section previously said SQL Server bound its
> filter predicate "on the same seven multi-tenant tables PostgreSQL forces RLS
> on". Both halves of that have drifted: PostgreSQL now forces RLS on 16 tables
> and SQL Server filters 13, so the sets are neither seven nor the same. The
> numbers above are checked on every run by
> `engine/the_documented_tenant_coverage_is_measured_test.go`, so this table
> fails rather than rots.
>
> An earlier correction on 2026-08-09 is still accurate as far as it goes: RLS
> is not PostgreSQL-only, SQL Server has a real `SECURITY POLICY`. What it did
> not say is that the SQL Server policy is filter-only and off for the admin
> role, which is the part that decides how much weight it can carry.
